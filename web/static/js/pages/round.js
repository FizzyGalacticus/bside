import { api } from '../api.js';
import { state, go } from '../state.js';
import {
  h, mount, icon, toast, confirmDialog, field, statusPill, fmtDate, fmtRelative, fmtLength, plural,
  userChip, sortable, debounce, durationInput, providerTag,
} from '../ui.js';
import { Player } from '../player.js';
import { hostPromptBanner } from './league.js';
import { draftsPanel } from './drafts.js';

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
      isMember && !v.skipping ? draftsPanel(v) : null,
      isMember ? skipControls(v) : null,
      v.skipped.length ? h('div.panel', h('h3', 'Sitting this one out'), h('div.chips', v.skipped.map(userChip))) : null,
    );
  } else if (r.status === 'submitting') {
    body = isMember || state.me.isAdmin ? submittingView(v) : h('div.callout', 'Songs are being picked. Join the league to play along.');
  } else if (!isMember && !state.me.isAdmin && r.status === 'voting') {
    body = h('div.callout', 'Members are listening and voting. Results will appear here when voting closes.');
  } else if (v.visitor && r.status === 'finished' && !v.league.publicResults) {
    body = h('div.callout', 'The hosts only share round results with players in this league.');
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
      mine,
      isMember && !v.skipping && (left > 0 || v.myDrafts.length) ? draftsPanel(v) : null,
      isMember ? skipControls(v) : null,
      isMember && left <= 0 ? h('p.callout', 'You\'re all set. The playlist unlocks when submissions close.') : null),
    h('div.panel',
      h('h3', `${v.submitted?.length || 0} of ${plural(playing, 'player')} have submitted`),
      v.submitted?.length ? h('div.chips', v.submitted.map(userChip)) : h('p.muted', 'Nobody yet.'),
      v.autoReady?.length ? [h('h3', { style: { marginTop: '16px' } }, 'Auto-submitting at the deadline'), h('div.chips', v.autoReady.map(userChip))] : null,
      v.waiting?.length ? [h('h3', { style: { marginTop: '16px' } }, 'Still picking'), h('div.chips', v.waiting.map(userChip))] : null,
      v.skipped.length ? [h('h3', { style: { marginTop: '16px' } }, 'Sitting this one out'), h('div.chips', v.skipped.map(userChip))] : null,
      h('p.muted', { style: { marginTop: '12px', marginBottom: 0 } },
        v.canHost ? 'Songs stay hidden until voting starts. Voting starts at the deadline, or when you start it from this page.'
          : 'Songs stay hidden until voting starts.'),
    ),
  );
}

// ---------- listening, voting & results ----------

function playlistView(v, player) {
  const r = v.round;
  const voting = r.status === 'voting';
  const finished = r.status === 'finished';
  const canVote = voting && v.canVote;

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

  const hasDraft = v.myBallotDraft?.length > 0;
  let submitted = v.myBallot.length > 0;
  const ballot = new Map((hasDraft ? v.myBallotDraft : v.myBallot).map((b) => [b.submissionId, b.points]));
  const ballotStatus = h('div.ballot-status');
  const setBallotStatus = (text) => { ballotStatus.textContent = text; };
  setBallotStatus(hasDraft
    ? (submitted ? 'You have changes that aren\'t submitted. Your submitted ballot counts unless you submit again.'
      : 'Draft saved. If you don\'t submit, it\'s submitted as-is when voting closes.')
    : (submitted ? 'Ballot submitted. You can change it until voting closes.' : 'Your points save as a draft as you go.'));
  const required = v.requiredPoints;
  const cap = v.league.maxPointsPerSong;
  const spent = () => [...ballot.values()].reduce((a, b) => a + b, 0);
  const pointsLeft = h('span.points-left');
  const saveBtn = h('button.btn.primary', { type: 'button', onclick: saveBallot }, submitted ? 'Update ballot' : 'Submit ballot');
  const steppers = [];

  function refreshBallot() {
    const left = required - spent();
    pointsLeft.textContent = String(left);
    pointsLeft.classList.toggle('done', left === 0);
    saveBtn.disabled = left !== 0;
    steppers.forEach((s) => s.update(left));
  }

  const ballotVotes = () => [...ballot].map(([submissionId, points]) => ({ submissionId, points }));
  let draftSaving = Promise.resolve();
  const saveDraftSoon = debounce(() => {
    draftSaving = draftSaving.then(async () => {
      try {
        await api.put(`/rounds/${r.id}/ballot/draft`, { votes: ballotVotes() });
        setBallotStatus(submitted
          ? 'Changes saved as a draft. Submit again to replace your submitted ballot.'
          : 'Draft saved. If you don\'t submit, it\'s submitted as-is when voting closes.');
      } catch (e) {
        setBallotStatus('Draft not saved.');
        toast(e.message, 'error');
      }
    });
  }, 600);

  async function saveBallot() {
    saveBtn.disabled = true;
    await draftSaving;
    try {
      await api.post(`/rounds/${r.id}/ballot`, { votes: ballotVotes() });
      toast('Ballot submitted. You can change it until voting closes.');
      submitted = true;
      saveBtn.textContent = 'Update ballot';
      setBallotStatus('Ballot submitted. You can change it until voting closes.');
    } catch (e) { toast(e.message, 'error'); }
    refreshBallot();
  }

  const stepper = (entry) => {
    const out = h('output', String(ballot.get(entry.id) || 0));
    const wrap = h('div.stepper');
    const minus = h('button', { type: 'button', 'aria-label': `Remove a point from ${entry.title}` }, '−');
    const plus = h('button', { type: 'button', 'aria-label': `Give a point to ${entry.title}` }, '+');
    const set = (n) => {
      if (n > 0) ballot.set(entry.id, n); else ballot.delete(entry.id);
      refreshBallot();
      setBallotStatus('Saving draft…');
      saveDraftSoon();
    };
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
    const playBtn = h('button.play-btn', {
      type: 'button',
      'aria-label': `Play ${e.title}`,
      onclick: () => (player.current?.id === e.id && player.canPause ? player.togglePause() : player.play(player.queue.indexOf(e))),
    }, icon('play'));
    player.subscribe((p) => {
      const on = p.current?.id === e.id && p.playing;
      mount(playBtn, icon(on ? 'pause' : 'play'));
      playBtn.setAttribute('aria-label', `${on ? 'Pause' : 'Play'} ${e.title}`);
    });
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
            typeof e.votes === 'number' ? h('span', { title: 'Who voted for what is revealed with the results' }, plural(e.votes, 'vote')) : null,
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
        const order = ids;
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
    h('div', { style: { flex: '1 1 220px', fontSize: '.9rem' } },
      h('div.muted', `Hand out exactly ${required} points, at most ${cap} per song. You can't vote for your own.`),
      ballotStatus),
    saveBtn,
  ) : null;
  if (canVote) refreshBallot();

  const voted = voting ? h('div.panel', { style: { marginTop: '16px' } },
    h('h3', `${v.voted?.length || 0} of ${plural(v.voters, 'voter')} have voted`),
    h('p.muted', { style: { fontSize: '.88rem' } }, 'Only players who submitted every song this round can vote.'),
    h('div.chips', (v.voted || []).map(userChip)),
  ) : null;

  return h('div.grid-2',
    h('div', placements, ballotBar,
      voting && v.myRole && !v.canVote && v.voteBlocked ? h('p.callout', { style: { marginBottom: '14px' } }, v.voteBlocked) : null,
      h('div.row.between', { style: { marginBottom: '10px' } },
        h('h2', { style: { margin: 0 } }, finished ? 'The playlist, ranked' : 'The playlist'),
        playAllButton(player)),
      list),
    h('div', player.el, finished ? null : h('p.muted', { style: { fontSize: '.88rem', marginTop: '10px' } },
      'Tip: drag songs to change your listening order. Only you see it.'), voted),
  );
}

// playAllButton starts the playlist from the top, and turns into a stop
// button while anything is playing.
function playAllButton(player) {
  const btn = h('button.btn.sm', { type: 'button', onclick: () => (player.current ? player.stop() : player.play(0)) });
  player.subscribe((p) => mount(btn, p.current ? [icon('stop'), 'Stop'] : [icon('play'), 'Play all']));
  return btn;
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

