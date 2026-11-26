import { api } from '../api.js';
import { state, go } from '../state.js';
import {
  h, mount, icon, toast, confirmDialog, field, statusPill, fmtDate, fmtRelative, fmtLength, plural,
  userChip, sortable, debounce, durationInput, providerTag,
} from '../ui.js';
import { Player } from '../player.js';
import { hostPromptBanner } from './league.js';

export async function roundPage(id) {
  const v = await api.get(`/rounds/${id}`);
  const r = v.round;
  const isMember = !!v.myRole;
  const timers = [];
  let player = null;

  const deadline = r.status === 'submitting' ? r.submissionsDueAt : r.status === 'voting' ? r.votesDueAt : null;
  const countdown = h('span.countdown');
  const tickCountdown = () => {
    if (!deadline) return;
    countdown.textContent = deadline > Date.now() / 1000
      ? `${r.status === 'submitting' ? 'Submissions close' : 'Voting closes'} ${fmtRelative(deadline)}, ${fmtDate(deadline)}`
      : 'Closing now…';
  };
  tickCountdown();
  timers.push(setInterval(tickCountdown, 30_000));

  const head = h('div.page-head',
    h('div',
      h('a.crumb', { href: `#/l/${v.league.id}` }, v.league.name),
      h('h1', r.title),
      h('div.row', { style: { marginBottom: '8px' } }, statusPill(r.status), h('span.muted', `Round ${r.seq} of ${v.rounds.length}`), deadline ? h('span.muted', countdown) : null),
      r.description ? h('p', { style: { whiteSpace: 'pre-wrap' } }, r.description) : null,
    ),
  );

  let body;
  if (r.status === 'upcoming') {
    body = h('div.stack',
      h('div.callout', r.opensAt ? `This round opens ${fmtRelative(r.opensAt)} (${fmtDate(r.opensAt)}).` : 'This round opens after the league starts.'),
      isMember ? skipControls(v) : null,
      v.skipped.length ? h('div.panel', h('h3', 'Sitting this one out'), h('div.chips', v.skipped.map(userChip))) : null,
    );
  } else if (r.status === 'submitting') {
    body = isMember || state.me.isAdmin ? submittingView(v) : h('div.callout', 'Songs are being picked. Join the league to play along.');
  } else if (!isMember && !state.me.isAdmin && r.status === 'voting') {
    body = h('div.callout', 'Members are listening and voting. Results will appear here when voting closes.');
  } else {
    player = new Player();
    body = playlistView(v, player);
  }

  const prompt = v.prompt && (v.prompt.roundId === r.id || (r.status === 'finished' && v.prompt.kind === 'startNext')) ? v.prompt : null;
  return {
    el: h('div', head, hostPromptBanner(prompt, (p) => go(`#/r/${p.roundId}`)), v.canHost && r.status !== 'finished' ? hostTools(v) : null, body),
    cleanup: () => { timers.forEach(clearInterval); player?.stop(); document.body.style.removeProperty('--dock-h'); },
  };
}

// ---------- skipping ----------

function skipControls(v) {
  const r = v.round;
  if (v.skipping) {
    return h('div.callout.row.between',
      h('span', 'You\'re sitting this round out, so you won\'t vote in it. You can still listen and comment once the playlist is ready.'),
      h('button.btn.sm', {
        type: 'button',
        onclick: async () => {
          try { await api.del(`/rounds/${r.id}/skip`); toast('You\'re back in this round'); go(`#/r/${r.id}`); } catch (e) { toast(e.message, 'error'); }
        },
      }, 'Rejoin this round'));
  }
  if (v.mySubmissions.length) return null;
  return h('div.row', { style: { justifyContent: 'flex-end' } },
    h('button.btn.ghost.sm', {
      type: 'button',
      onclick: async () => {
        if (!(await confirmDialog('Skip this round?', 'You won\'t submit a song or vote this round, you won\'t get reminders, and nobody waits on you. You can still listen and comment, and you can rejoin any time before submissions close.', 'Skip this round'))) return;
        try { await api.post(`/rounds/${r.id}/skip`); toast('Skipped. See you next round!'); go(`#/r/${r.id}`); } catch (e) { toast(e.message, 'error'); }
      },
    }, 'Busy? Skip this round'));
}

// ---------- host tools ----------

function hostTools(v) {
  const r = v.round;
  const phase = h('select', { style: { width: 'auto' }, 'aria-label': 'Which deadline' },
    r.status !== 'voting' ? h('option', { value: 'submitting' }, 'Submission deadline') : null,
    h('option', { value: 'voting' }, 'Voting deadline'));
  const amount = durationInput(86400);
  const push = async (sign) => {
    try {
      await api.post(`/rounds/${r.id}/push`, { phase: phase.value, seconds: sign * amount.get() });
      toast(sign > 0 ? 'Deadline pushed back. Players were notified.' : 'Deadline moved up. Players were notified.');
      go(`#/r/${r.id}`);
    } catch (e) { toast(e.message, 'error'); }
  };
  const advanceLabel = { upcoming: 'Open this round now', submitting: 'Close submissions now', voting: 'Close voting and show results' }[r.status];
  return h('details.fold', { style: { marginBottom: '22px' } },
    h('summary', h('strong', 'Host tools'), h('span.muted', 'Move deadlines or advance the round')),
    h('div.fold-body',
      h('div.row', { style: { alignItems: 'flex-end' } },
        field('Deadline', phase),
        field('By', amount.el),
        h('div.row', { style: { marginBottom: '16px' } },
          h('button.btn', { type: 'button', onclick: () => push(1) }, 'Push back'),
          h('button.btn.ghost', { type: 'button', onclick: () => push(-1) }, 'Move up')),
      ),
      h('p.muted', 'Pushing the submission deadline also moves voting by the same amount. Later rounds shift automatically.'),
      h('button.btn.danger', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog(advanceLabel + '?', 'This takes effect immediately and notifies everyone.', advanceLabel))) return;
          try { await api.post(`/rounds/${r.id}/advance`); go(`#/r/${r.id}`); } catch (e) { toast(e.message, 'error'); }
        },
      }, advanceLabel),
    ),
  );
}

// ---------- submitting ----------

function submittingView(v) {
  const r = v.round;
  const perUser = v.league.submissionsPerUser;
  const left = perUser - v.mySubmissions.length;
  const isMember = !!v.myRole;

  const url = h('input', { type: 'url', placeholder: 'https://open.spotify.com/track/…', required: true, 'aria-label': 'Song link' });
  const preview = h('div');
  const title = h('input', { type: 'text', maxlength: 300 });
  const artist = h('input', { type: 'text', maxlength: 300 });
  const note = h('textarea', { maxlength: 1000, placeholder: 'Optional: why this song? (shown anonymously during voting)' });
  const submit = h('button.btn.primary', { type: 'submit' }, 'Submit song');

  const showPreview = debounce(async () => {
    const link = url.value.trim();
    if (!link) return mount(preview);
    try {
      const t = await api.post('/preview', { url: link });
      title.placeholder = t.title;
      artist.placeholder = t.artist || 'Unknown artist';
      mount(preview, h('div.preview',
        t.artworkUrl ? h('img', { src: t.artworkUrl, alt: '' }) : h('div.disc'),
        h('div', h('div.entry-title', t.title), h('div.entry-artist', t.artist || 'Unknown artist'),
          h('div.entry-meta', providerTag(t.provider), t.durationMs ? fmtLength(t.durationMs) : null))));
    } catch (e) {
      mount(preview, h('p.callout.warn', e.message));
    }
  }, 400);
  url.addEventListener('input', showPreview);

  const form = h('form.panel', {
    onsubmit: async (e) => {
      e.preventDefault();
      submit.disabled = true;
      try {
        await api.post(`/rounds/${r.id}/submissions`, { url: url.value, note: note.value, title: title.value, artist: artist.value });
        toast('Song submitted!');
        go(`#/r/${r.id}`);
      } catch (err) { toast(err.message, 'error'); submit.disabled = false; }
    },
  },
  h('h2', left > 1 ? `Pick ${left} songs` : 'Pick your song'),
  h('p.muted', 'Paste a song link from Spotify, Apple Music or YouTube.'),
  field('Song link', url),
  preview,
  h('details', { style: { marginBottom: '14px' } }, h('summary.muted', { style: { cursor: 'pointer' } }, 'Fix the title or artist'),
    h('div.form-grid', { style: { marginTop: '10px' } }, field('Title', title), field('Artist', artist))),
  field('Note', note),
  submit,
  );

  const mine = v.mySubmissions.length ? h('div.panel',
    h('h2', v.mySubmissions.length === 1 ? 'Your song' : 'Your songs'),
    h('ul.list', v.mySubmissions.map((s) => h('li',
      s.artworkUrl ? h('img.entry-art', { src: s.artworkUrl, alt: '', style: { width: '48px', height: '48px' } }) : null,
      h('div.grow', h('div.entry-title', s.title), h('div.entry-artist', s.artist), h('div.entry-meta', providerTag(s.provider))),
      h('button.btn.ghost.sm', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog('Withdraw this song?', 'You can submit a different one while submissions are open.', 'Withdraw'))) return;
          await api.del(`/submissions/${s.id}`);
          go(`#/r/${r.id}`);
        },
      }, 'Withdraw'),
    ))),
  ) : null;

  const playing = v.members - v.skipped.length;
  return h('div.grid-2',
    h('div.stack',
      isMember && left > 0 && !v.skipping ? form : null, mine,
      isMember ? skipControls(v) : null,
      isMember && left <= 0 ? h('p.callout', 'You\'re all set. The playlist unlocks when submissions close.') : null),
    h('div.panel',
      h('h3', `${v.submitted?.length || 0} of ${plural(playing, 'player')} have submitted`),
      h('div.chips', (v.submitted || []).map(userChip)),
      v.skipped.length ? [h('h3', { style: { marginTop: '16px' } }, 'Sitting this one out'), h('div.chips', v.skipped.map(userChip))] : null,
      h('p.muted', { style: { marginTop: '12px', marginBottom: 0 } }, 'Songs stay hidden until listening starts.'),
    ),
  );
}

// ---------- listening, voting & results ----------

function playlistView(v, player) {
  const r = v.round;
  const voting = r.status === 'voting';
  const finished = r.status === 'finished';
  const canVote = voting && !!v.myRole && !v.skipping;

  // Personal play order (drag to reorder), remembered per round.
  const orderKey = `bs:order:${r.id}`;
  let entries = v.entries;
  if (!finished) {
    try {
      const saved = JSON.parse(localStorage.getItem(orderKey) || '[]');
      const pos = new Map(saved.map((sid, i) => [sid, i]));
      entries = [...entries].sort((a, b) => (pos.get(a.id) ?? 1e9) - (pos.get(b.id) ?? 1e9));
    } catch { /* ignore */ }
  }

  const ballot = new Map(v.myBallot.map((b) => [b.submissionId, b.points]));
  const required = v.requiredPoints;
  const cap = v.league.maxPointsPerSong;
  const spent = () => [...ballot.values()].reduce((a, b) => a + b, 0);
  const pointsLeft = h('span.points-left');
  const saveBtn = h('button.btn.primary', { type: 'button', onclick: saveBallot }, v.myBallot.length ? 'Update ballot' : 'Save ballot');
  const steppers = [];

  function refreshBallot() {
    const left = required - spent();
    pointsLeft.textContent = String(left);
    pointsLeft.classList.toggle('done', left === 0);
    saveBtn.disabled = left !== 0;
    steppers.forEach((s) => s.update(left));
  }

  async function saveBallot() {
    saveBtn.disabled = true;
    try {
      await api.post(`/rounds/${r.id}/ballot`, { votes: [...ballot].map(([submissionId, points]) => ({ submissionId, points })) });
      toast('Ballot saved. You can change it until voting closes.');
      saveBtn.textContent = 'Update ballot';
    } catch (e) { toast(e.message, 'error'); }
    refreshBallot();
  }

  const stepper = (entry) => {
    const out = h('output', String(ballot.get(entry.id) || 0));
    const wrap = h('div.stepper');
    const minus = h('button', { type: 'button', 'aria-label': `Remove a point from ${entry.title}` }, '−');
    const plus = h('button', { type: 'button', 'aria-label': `Give a point to ${entry.title}` }, '+');
    const set = (n) => { if (n > 0) ballot.set(entry.id, n); else ballot.delete(entry.id); refreshBallot(); };
    minus.onclick = () => set((ballot.get(entry.id) || 0) - 1);
    plus.onclick = () => set((ballot.get(entry.id) || 0) + 1);
    const s = {
      update(left) {
        const n = ballot.get(entry.id) || 0;
        out.textContent = String(n);
        minus.disabled = n <= 0;
        plus.disabled = n >= cap || left <= 0;
        wrap.classList.toggle('has-points', n > 0);
      },
    };
    steppers.push(s);
    mount(wrap, minus, out, plus);
    return wrap;
  };

  const rows = new Map();
  const list = h('ol.playlist', entries.map((e, i) => {
    const playBtn = h('button.play-btn', { type: 'button', 'aria-label': `Play ${e.title}`, onclick: () => player.play(player.queue.indexOf(e)) }, icon('play'));
    let right = null;
    if (finished && e.score) {
      right = h('div.score', h('b', String(e.score.points)), h('small.muted', e.score.penalized ? `${e.score.rawPoints} pts, zeroed (didn't vote)` : plural(e.score.voters, 'voter')));
    } else if (canVote && !e.mine) {
      right = stepper(e);
    } else if (e.mine) {
      right = h('span.pill', 'Your song');
    }
    const commentCount = h('span', String(e.comments.length));
    const comments = commentsSection(v, e, commentCount);
    const li = h('li.entry', { dataset: { id: e.id } },
      h('div.entry-main',
        finished && e.score ? h('div.row', { style: { flexDirection: 'column', gap: '6px' } }, h('span.rank-badge', { class: `rank-${e.score.rank}` }, String(e.score.rank)), playBtn)
          : h('div.row', { style: { flexDirection: 'column', gap: '4px' } }, h('span.drag-handle', { title: 'Drag to change play order' }, icon('grip')), playBtn),
        e.artworkUrl ? h('img.entry-art', { src: e.artworkUrl, alt: '', loading: 'lazy' }) : h('div.entry-art'),
        h('div', { style: { minWidth: 0 } },
          h('div.entry-title', e.title),
          h('div.entry-artist', e.artist || 'Unknown artist'),
          h('div.entry-meta',
            providerTag(e.provider),
            e.durationMs ? h('span', fmtLength(e.durationMs)) : null,
            h('a', { href: e.url, target: '_blank', rel: 'noopener', title: 'Open in the app' }, 'Open'),
            h('button.btn.ghost.sm', { type: 'button', onclick: () => comments.classList.toggle('hidden') }, icon('chat'), commentCount),
          ),
          e.submitter && (finished || !e.mine) ? h('div', { style: { marginTop: '6px' } }, userChip(e.submitter)) : null,
        ),
        right,
      ),
      e.note ? h('p.entry-note', e.note) : null,
      finished && e.votesFrom?.length ? h('div.votes-from', e.votesFrom.map((vf) => h('span', `${vf.user.displayName} `, h('b', `+${vf.points}`)))) : null,
      comments,
    );
    rows.set(e.id, li);
    return li;
  }));

  player.onChange = (cur) => rows.forEach((li, sid) => li.classList.toggle('playing', cur?.id === sid));
  player.setQueue(entries);

  if (!finished) {
    sortable(list, {
      onEnd: (ids) => {
        const order = ids.map(Number);
        localStorage.setItem(orderKey, JSON.stringify(order));
        const byId = new Map(entries.map((e) => [e.id, e]));
        entries = order.map((sid) => byId.get(sid)).filter(Boolean);
        player.setQueue(entries);
      },
    });
  }

  const placements = finished && v.placements?.length ? h('div.panel', { style: { marginBottom: '16px' } },
    h('h3', 'Round results'),
    h('ul.list', v.placements.slice(0, 5).map((p) => h('li',
      h('span.rank-badge', { class: `rank-${p.rank}` }, String(p.rank)),
      h('div.grow', userChip(p.user)),
      h('strong', `${p.points} pts`)))),
  ) : null;

  const ballotBar = canVote ? h('div.ballot-bar',
    h('div', pointsLeft, h('div.muted', { style: { fontSize: '.85rem' } }, 'points left')),
    h('div.muted', { style: { flex: '1 1 200px', fontSize: '.9rem' } },
      `Hand out exactly ${required} points, at most ${cap} per song. You can't vote for your own.`),
    saveBtn,
  ) : null;
  if (canVote) refreshBallot();

  const voted = voting ? h('div.panel', { style: { marginTop: '16px' } },
    h('h3', `${v.voted?.length || 0} have voted`),
    h('div.chips', (v.voted || []).map(userChip)),
  ) : null;

  return h('div.grid-2',
    h('div', placements, ballotBar,
      voting && v.skipping ? h('p.callout', { style: { marginBottom: '14px' } }, 'You sat this round out, so you can listen and comment but not vote.') : null,
      h('div.row.between', { style: { marginBottom: '10px' } },
        h('h2', { style: { margin: 0 } }, finished ? 'The playlist, ranked' : 'The playlist'),
        h('button.btn.sm', { type: 'button', onclick: () => player.play(0) }, icon('play'), 'Play all')),
      list),
    h('div', player.el, finished ? null : h('p.muted', { style: { fontSize: '.88rem', marginTop: '10px' } },
      'Tip: drag songs to change your listening order. Only you see it.'), voted),
  );
}

function commentsSection(v, e, countEl) {
  const finished = v.round.status === 'finished';
  const canComment = (!!v.myRole || state.me.isAdmin);
  const list = h('div');
  const renderList = () => mount(list, e.comments.length ? e.comments.map((c) => h('div.comment',
    h('div', { style: { flex: 1, minWidth: 0 } },
      h('div.who', c.author ? c.author.displayName : 'Anonymous',
        c.visibility === 'results' && !finished ? h('small.faint', ' (shown to others when results are in)') : null),
      h('div.body', c.body)),
    c.mine || v.canHost ? h('button.btn.ghost.sm', {
      type: 'button', 'aria-label': 'Delete comment',
      onclick: async () => {
        await api.del(`/comments/${c.id}`);
        e.comments = e.comments.filter((x) => x.id !== c.id);
        countEl.textContent = String(e.comments.length);
        renderList();
      },
    }, icon('x')) : null,
  )) : h('p.muted', { style: { margin: '6px 0' } }, 'No comments yet.'));
  renderList();

  const text = h('textarea', { maxlength: 2000, placeholder: 'Say something about this song', 'aria-label': 'Comment' });
  const vis = h('select', { 'aria-label': 'When others see it' },
    h('option', { value: 'immediate' }, v.league.anonymous && !finished ? 'Show now (anonymously)' : 'Show now'),
    finished ? null : h('option', { value: 'results' }, 'Show with results'));
  const form = canComment ? h('form.comment-form', {
    onsubmit: async (ev) => {
      ev.preventDefault();
      if (!text.value.trim()) return;
      try {
        const c = await api.post(`/submissions/${e.id}/comments`, { body: text.value, visibility: vis.value });
        c.author = { displayName: `${state.me.displayName} (you)` };
        e.comments.push(c);
        countEl.textContent = String(e.comments.length);
        text.value = '';
        renderList();
      } catch (err) { toast(err.message, 'error'); }
    },
  }, text, vis, h('button.btn.sm', { type: 'submit' }, 'Post')) : null;

  return h('div.comments', { class: e.comments.length ? '' : 'hidden' }, list, form);
}

