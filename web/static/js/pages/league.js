import { api, qs } from '../api.js';
import { state, go } from '../state.js';
import {
  h, mount, icon, toast, modal, confirmDialog, field, statusPill, fmtDate, fmtRelative, fmtDuration,
  plural, userChip, avatar, sortable, debounce, durationInput, empty,
} from '../ui.js';
import { leagueSettingsForm } from './newleague.js';
import { pickIdeas, pickRoundsFromLeague } from './pickers.js';

const reload = (id, tab) => go(`#/l/${id}${tab && tab !== 'overview' ? '/' + tab : ''}`);

/** For hosts: a banner offering to move on before the deadline. */
export function hostPromptBanner(prompt, after) {
  if (!prompt) return null;
  const copy = {
    startVoting: [`Everyone has submitted to "${prompt.roundTitle}".`, 'Start listening and voting now instead of waiting for the deadline?', 'Start voting now'],
    showResults: [`All votes are in for "${prompt.roundTitle}".`, 'Show the results now instead of waiting for the deadline?', 'Show results now'],
    startNext: [`"${prompt.roundTitle}" opens ${fmtRelative(prompt.opensAt)}.`, 'Ready to keep going? You can start it right away.', 'Start it now'],
  }[prompt.kind];
  if (!copy) return null;
  const btn = h('button.btn.primary', {
    type: 'button',
    onclick: async () => {
      btn.disabled = true;
      try {
        await api.post(`/rounds/${prompt.roundId}/advance`);
        toast(prompt.kind === 'startVoting' ? 'Voting is open' : prompt.kind === 'showResults' ? 'Results are in' : 'The round is open');
        after(prompt);
      } catch (e) { toast(e.message, 'error'); btn.disabled = false; }
    },
  }, copy[2]);
  return h('div.callout.prompt', h('div', h('strong', copy[0]), ' ', h('span.muted', copy[1])), btn);
}

export async function leaguePage(id, tab) {
  const d = await api.get(`/leagues/${id}`);
  const isMember = !!d.myRole;
  const tabs = [['overview', 'Rounds'], ['standings', 'Standings'], ['members', `Players (${d.memberCount})`]];
  if (d.canHost) tabs.push(['settings', 'Settings']);
  if (!tabs.some(([k]) => k === tab)) tab = 'overview';

  const head = h('div.page-head',
    h('div',
      h('a.crumb', { href: '#/' }, 'My leagues'),
      h('h1', d.name),
      h('div.row', { style: { marginBottom: '8px' } }, statusPill(d.status), h('span.pill', d.isPublic ? 'Public' : 'Invite only'),
        d.indefinite ? h('span.pill', 'Ongoing') : null),
      d.description ? h('p', { style: { whiteSpace: 'pre-wrap' } }, d.description) : null,
    ),
    h('div.row', joinControls(d)),
  );

  const body = { overview: overviewTab, standings: standingsTab, members: membersTab, settings: settingsTab }[tab](d);
  return h('div',
    head,
    h('nav.tabs', tabs.map(([k, label]) => h('a', { href: `#/l/${id}${k === 'overview' ? '' : '/' + k}`, class: k === tab ? 'active' : '' }, label))),
    body,
    !isMember && !state.me.isAdmin && d.status !== 'finished' && !d.invited && !d.requested && d.isPublic
      ? h('p.callout', { style: { marginTop: '24px' } }, d.acceptingRequests
        ? 'You can see this league because it\'s public. Ask to join to play along.'
        : 'You can see this league because it\'s public. It isn\'t taking join requests right now, but a host can invite you.') : null,
  );
}

function joinControls(d) {
  if (d.myRole) {
    const r = d.currentRound;
    if (r && (r.status === 'submitting' || r.status === 'voting')) {
      return h('a.btn.primary', { href: `#/r/${r.id}` }, r.status === 'submitting' ? (d.needsAction ? 'Submit your song' : 'Open the round') : (d.needsAction ? 'Listen and vote' : 'Open the playlist'));
    }
    return null;
  }
  if (d.status === 'finished') return null;
  if (d.invited) {
    return h('button.btn.primary', {
      type: 'button',
      onclick: async () => { await api.post(`/leagues/${d.id}/join`, {}); toast(`You joined ${d.name}`); reload(d.id); },
    }, 'Accept invite');
  }
  if (d.requested) {
    return h('button.btn', { type: 'button', onclick: async () => { await api.del(`/leagues/${d.id}/join`); reload(d.id); } }, 'Cancel request');
  }
  if (!d.isPublic) return null;
  if (!d.acceptingRequests) return h('span.pill', { title: 'Hosts can still invite people' }, 'Not taking join requests');
  return h('button.btn.primary', {
    type: 'button',
    onclick: async () => {
      try { await api.post(`/leagues/${d.id}/join`, {}); toast('Request sent. The host will get a notification.'); reload(d.id); } catch (e) { toast(e.message, 'error'); }
    },
  }, 'Ask to join');
}

// ---------- rounds ----------

function roundLine(r) {
  switch (r.status) {
    case 'submitting': return `Submissions close ${fmtRelative(r.submissionsDueAt)} (${fmtDate(r.submissionsDueAt)})`;
    case 'voting': return `Voting closes ${fmtRelative(r.votesDueAt)} (${fmtDate(r.votesDueAt)})`;
    case 'finished': return `Finished ${fmtDate(r.votesDueAt)}`;
  }
  if (!r.opensAt) return `${fmtDuration(r.submissionSecs)} to submit, ${fmtDuration(r.votingSecs)} to vote`;
  return `Opens ${fmtDate(r.opensAt)}`;
}

function overviewTab(d) {
  const current = d.rounds.find((r) => r.status !== 'finished');
  const canSee = d.myRole || state.me.isAdmin;
  const upcomingIds = d.rounds.filter((r) => r.status === 'upcoming').map((r) => r.id);
  const draggable = d.canHost && upcomingIds.length > 1;

  const list = h('ol.rounds', d.rounds.map((r) => {
    const isCurrent = current && r.id === current.id && d.status === 'active';
    const canOpen = canSee || r.status === 'finished';
    const li = h('li.round-item', {
      class: [r.status, isCurrent ? 'current' : '', draggable && r.status === 'upcoming' ? 'draggable' : ''].join(' '),
      dataset: r.status === 'upcoming' ? { id: r.id } : {},
    },
    draggable && r.status === 'upcoming' ? h('span.drag-handle', { title: 'Drag to reorder', 'aria-label': 'Drag to reorder' }, icon('grip'))
      : (draggable ? h('span') : null),
    h('span.seq', String(r.seq)),
    h('div', { style: { minWidth: 0 } },
      h('h3', canOpen && r.status !== 'upcoming' ? h('a', { href: `#/r/${r.id}` }, r.title) : r.title),
      h('p', roundLine(r)),
      r.description ? h('p.faint', r.description) : null,
    ),
    h('div.row', statusPill(r.status),
      d.canHost && r.status !== 'finished' ? h('button.btn.ghost.sm', { type: 'button', onclick: () => editRound(d, r) }, 'Edit') : null),
    );
    return li;
  }));

  if (draggable) {
    sortable(list, {
      onEnd: async (ids) => {
        try {
          await api.put(`/leagues/${d.id}/rounds/order`, { ids: ids.map(Number) });
          toast('Round order saved. Dates were updated to match.');
          reload(d.id);
        } catch (e) { toast(e.message, 'error'); reload(d.id); }
      },
    });
  }

  return h('div',
    hostPromptBanner(d.prompt, (p) => go(`#/r/${p.roundId}`)),
    d.status === 'draft' ? h('div.callout', { style: { marginBottom: '18px' } },
      h('strong', 'This league hasn\'t started. '),
      d.canHost ? 'Invite players, then start it from Settings. Rounds are scheduled back to back from the start time.'
        : 'The host will start it soon.') : null,
    d.rounds.length ? list : empty('No rounds yet', d.canHost ? 'Add a round to get things going.' : 'The host hasn\'t added any rounds yet.'),
    d.canHost && d.status !== 'finished' ? h('div.row', { style: { marginTop: '14px' } },
      h('button.btn', { type: 'button', onclick: () => editRound(d, null) }, 'Add a round'),
      h('button.btn', {
        type: 'button',
        onclick: async () => {
          const ideas = await pickIdeas();
          if (!ideas.length) return;
          try {
            await api.post(`/leagues/${d.id}/rounds/bulk`, { rounds: ideas.map((i) => ({ title: i.title, description: i.description })) });
            toast(`Added ${plural(ideas.length, 'round')}`);
            reload(d.id);
          } catch (e) { toast(e.message, 'error'); }
        },
      }, 'Add from ideas'),
      h('button.btn', {
        type: 'button',
        onclick: async () => {
          const rounds = await pickRoundsFromLeague(d.id);
          if (!rounds.length) return;
          try {
            await api.post(`/leagues/${d.id}/rounds/copy`, { roundIds: rounds.map((r) => r.id) });
            toast(`Copied ${plural(rounds.length, 'round')}`);
            reload(d.id);
          } catch (e) { toast(e.message, 'error'); }
        },
      }, 'Copy from another league'),
      draggable ? h('small.muted', 'Drag upcoming rounds to change their order.') : null) : null,
  );
}

async function editRound(d, r) {
  const title = h('input', { type: 'text', value: r?.title || '', maxlength: 120, required: true, placeholder: 'The theme for this round' });
  const desc = h('textarea', { maxlength: 5000 }, r?.description || '');
  const upcoming = !r || r.status === 'upcoming';
  const sub = durationInput(r?.submissionSecs ?? d.submissionSecs);
  const vote = durationInput(r?.votingSecs ?? d.votingSecs);
  const body = h('div',
    h('div.row.between', { style: { alignItems: 'flex-end' } },
      h('div', { style: { flex: 1 } }, field('Theme', title)),
      h('button.btn.sm', {
        type: 'button', style: { marginBottom: '16px' },
        onclick: async () => {
          const [idea] = await pickIdeas({ multi: false });
          if (idea) { title.value = idea.title; desc.value = idea.description; }
        },
      }, 'Browse ideas')),
    field('Details', desc),
    upcoming ? h('div.form-grid', field('Submission window', sub.el), field('Voting window', vote.el))
      : h('p.muted', 'This round is open, so its deadlines can only be pushed (from the round page).'),
  );
  const actions = [{ label: 'Cancel', kind: 'ghost', value: null }];
  if (r && (r.status === 'upcoming' || state.me.isAdmin)) {
    actions.unshift({
      label: 'Delete round', kind: 'danger',
      handler: async () => {
        if (!(await confirmDialog('Delete this round?', `"${r.title}" and anything submitted to it will be removed.`, 'Delete', true))) return false;
        await api.del(`/rounds/${r.id}`);
        return 'deleted';
      },
    });
  }
  actions.push({
    label: r ? 'Save round' : 'Add round', kind: 'primary',
    handler: async () => {
      const payload = { title: title.value, description: desc.value };
      if (upcoming) Object.assign(payload, { submissionSecs: sub.get(), votingSecs: vote.get() });
      if (r) await api.patch(`/rounds/${r.id}`, payload);
      else await api.post(`/leagues/${d.id}/rounds`, payload);
      return 'saved';
    },
  });
  const out = await modal(r ? 'Edit round' : 'Add a round', body, actions);
  if (out) { toast(out === 'deleted' ? 'Round deleted' : 'Round saved'); reload(d.id); }
}

// ---------- standings ----------

function standingsTab(d) {
  if (d.visitor && !d.publicStandings) return empty('Standings are private', 'The hosts only share standings with players in this league.');
  const rows = d.standings.filter((s) => s.member || s.points > 0);
  if (!d.rounds.some((r) => r.status === 'finished')) {
    return empty('No results yet', 'Standings appear once the first round\'s votes are in.');
  }
  return h('div.panel.table-wrap',
    h('table.table',
      h('thead', h('tr', h('th', 'Place'), h('th', 'Player'), h('th', 'Points'), h('th', 'Rounds won'), h('th', 'Rounds played'))),
      h('tbody', rows.map((s) => h('tr',
        h('td', h('span.rank-badge', { class: `rank-${s.rank}` }, String(s.rank))),
        h('td', userChip(s.user), s.member ? null : h('small.faint', ' (left)')),
        h('td', h('strong', String(s.points))),
        h('td', String(s.roundWins)),
        h('td', String(s.roundsPlayed)),
      ))),
    ),
    d.status === 'finished' && rows[0] ? h('p', { style: { marginTop: '14px', marginBottom: 0 } },
      `Final result: ${rows.filter((s) => s.rank === 1).map((s) => s.user.displayName).join(' and ')} won with ${rows[0].points} points.`) : null,
  );
}

// ---------- members ----------

function userSearch(onPick, placeholder = 'Search by username or name') {
  const input = h('input', { type: 'search', placeholder, autocomplete: 'off', 'aria-label': placeholder });
  const results = h('div.search-results.hidden');
  input.addEventListener('input', debounce(async () => {
    const q = input.value.trim();
    if (!q) return results.classList.add('hidden');
    const users = await api.get('/users' + qs({ q }));
    results.classList.toggle('hidden', !users.length);
    mount(results, users.map((u) => h('button', {
      type: 'button',
      onclick: () => { onPick(u); input.value = ''; results.classList.add('hidden'); },
    }, avatar(u, 'sm'), h('span', u.displayName, h('small.muted', ` @${u.username}`)))));
  }, 200));
  return h('div', input, results);
}

// Private players don't appear in search, so hosts can invite by exact username.
function inviteByUsername(d) {
  const input = h('input', { type: 'text', placeholder: 'exact username', autocapitalize: 'none', spellcheck: false, 'aria-label': 'Exact username' });
  const send = async (e) => {
    e.preventDefault();
    const username = input.value.trim().replace(/^@/, '');
    if (!username) return;
    try {
      const res = await api.post(`/leagues/${d.id}/invites`, { username });
      toast(res.joined ? `@${username} had asked to join, so they're in` : `Invited @${username}`);
      reload(d.id, 'members');
    } catch (err) { toast(err.message, 'error'); }
  };
  return h('form', { onsubmit: send, style: { marginTop: '14px' } },
    h('small.muted', { style: { display: 'block', marginBottom: '6px' } }, 'Some players keep themselves out of search. Invite them by their exact username:'),
    h('div.row', h('div', { style: { flex: 1 } }, input), h('button.btn.sm', { type: 'submit' }, 'Invite')));
}

function membersTab(d) {
  const roleLabel = { owner: 'Owner', cohost: 'Co-host', member: 'Player' };
  const isOwner = d.myRole === 'owner' || state.me.isAdmin;

  const memberRow = (m) => {
    const controls = [];
    if (isOwner && m.role !== 'owner') {
      controls.push(h('select', {
        'aria-label': `Role for ${m.displayName}`, style: { width: 'auto' },
        onchange: async (e) => {
          const role = e.target.value;
          if (role === 'owner' && !(await confirmDialog('Transfer ownership?', `${m.displayName} will become the owner and you'll become a co-host.`, 'Transfer'))) {
            e.target.value = m.role; return;
          }
          try { await api.patch(`/leagues/${d.id}/members/${m.id}`, { role }); toast('Role updated'); reload(d.id, 'members'); } catch (err) { toast(err.message, 'error'); }
        },
      }, ['member', 'cohost', 'owner'].map((r) => h('option', { value: r, selected: r === m.role }, roleLabel[r]))));
    } else {
      controls.push(h('span.pill', roleLabel[m.role]));
    }
    const canRemove = m.role !== 'owner' && (isOwner || (d.myRole === 'cohost' && m.role === 'member'));
    if (m.id === state.me.id && m.role !== 'owner') {
      controls.push(h('button.btn.danger.sm', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog('Leave this league?', 'Your past results stay in the standings.', 'Leave', true))) return;
          await api.del(`/leagues/${d.id}/members/${m.id}`);
          go('#/');
        },
      }, 'Leave'));
    } else if (canRemove) {
      controls.push(h('button.btn.ghost.sm', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog(`Remove ${m.displayName}?`, 'Their past results stay in the standings.', 'Remove', true))) return;
          await api.del(`/leagues/${d.id}/members/${m.id}`);
          reload(d.id, 'members');
        },
      }, 'Remove'));
    }
    return h('li', avatar(m), h('div.grow', h('a', { href: `#/u/${m.username}` }, m.displayName), h('div.muted', `@${m.username}`)), ...controls);
  };

  const hostTools = d.canHost ? h('div.stack',
    h('div.panel',
      h('h3', 'Invite players'),
      h('p.muted', 'They\'ll get a notification and can join with one tap.'),
      userSearch(async (u) => {
        try {
          const res = await api.post(`/leagues/${d.id}/invites`, { userId: u.id });
          toast(res.joined ? `${u.displayName} had asked to join, so they're in` : `Invited ${u.displayName}`);
          reload(d.id, 'members');
        } catch (e) { toast(e.message, 'error'); }
      }),
      inviteByUsername(d),
    ),
    d.requests?.length ? h('div.panel',
      h('h3', 'Asking to join'),
      h('ul.list', d.requests.map((r) => h('li',
        avatar(r.user), h('div.grow', h('strong', r.user.displayName), r.message ? h('div.muted', `"${r.message}"`) : h('div.muted', `@${r.user.username}`)),
        h('button.btn.ghost.sm', { type: 'button', onclick: async () => { await api.post(`/join-requests/${r.id}`, { approve: false }); reload(d.id, 'members'); } }, 'Decline'),
        h('button.btn.primary.sm', { type: 'button', onclick: async () => { await api.post(`/join-requests/${r.id}`, { approve: true }); toast(`${r.user.displayName} joined`); reload(d.id, 'members'); } }, 'Approve'),
      ))),
    ) : null,
    d.invites?.length ? h('div.panel',
      h('h3', 'Invited'),
      h('ul.list', d.invites.map((i) => h('li',
        avatar(i.user), h('div.grow', h('strong', i.user.displayName), h('div.muted', `Invited ${fmtRelative(i.createdAt)}`)),
        h('button.btn.ghost.sm', { type: 'button', onclick: async () => { await api.del(`/invites/${i.id}`); reload(d.id, 'members'); } }, 'Cancel invite'),
      ))),
    ) : null,
  ) : null;

  return h('div.grid-2',
    d.visitor && !d.publicMembers
      ? h('div.panel', h('h2', plural(d.memberCount, 'player')), h('p.muted', 'The hosts only share the player list with people in this league.'))
      : h('div.panel', h('h2', plural(d.members.length, 'player')), h('ul.list', d.members.map(memberRow))),
    hostTools || h('div'),
  );
}

// ---------- settings (hosts) ----------

function settingsTab(d) {
  const form = leagueSettingsForm(d);
  const save = h('button.btn.primary', { type: 'submit' }, 'Save settings');
  const startAt = h('input', { type: 'datetime-local' });

  const lifecycle = [];
  if (d.status === 'draft') {
    lifecycle.push(h('div.panel',
      h('h3', 'Start the league'),
      h('p.muted', 'Round 1 opens at the start time; each following round opens when the previous one\'s voting closes, plus the break.'),
      field('Start time (leave empty for now)', startAt),
      h('button.btn.primary', {
        type: 'button',
        onclick: async () => {
          const ts = startAt.value ? Math.floor(new Date(startAt.value).getTime() / 1000) : null;
          try { await api.post(`/leagues/${d.id}/start`, { startAt: ts }); toast('League started'); reload(d.id); } catch (e) { toast(e.message, 'error'); }
        },
      }, 'Start league'),
    ));
  }
  if (d.status === 'active') {
    lifecycle.push(h('div.panel',
      h('h3', 'End the league'),
      h('p.muted', 'Finishes the league now and removes rounds that haven\'t opened. The current round has to finish first.'),
      h('button.btn.danger', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog('End this league?', 'Final standings will be locked in.', 'End league', true))) return;
          try { await api.post(`/leagues/${d.id}/end`); toast('League ended'); reload(d.id, 'standings'); } catch (e) { toast(e.message, 'error'); }
        },
      }, 'End league'),
    ));
  }
  const title = h('input', { type: 'text', maxlength: 120, placeholder: 'e.g. Round 3 starts Friday!' });
  const body = h('textarea', { maxlength: 1000 });
  lifecycle.push(h('div.panel',
    h('h3', 'Message the players'),
    h('p.muted', 'Sends a notification to everyone in the league.'),
    field('Title', title), field('Message', body),
    h('button.btn', {
      type: 'button',
      onclick: async () => {
        try { await api.post(`/leagues/${d.id}/broadcast`, { title: title.value, body: body.value }); toast('Message sent'); title.value = body.value = ''; } catch (e) { toast(e.message, 'error'); }
      },
    }, 'Send message'),
  ));
  if (d.myRole === 'owner' || state.me.isAdmin) {
    lifecycle.push(h('div.panel',
      h('h3', 'Delete the league'),
      h('p.muted', 'Removes every round, song, vote and comment. This can\'t be undone.'),
      h('button.btn.danger', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog(`Delete ${d.name}?`, 'Everything in this league will be permanently removed.', 'Delete league', true))) return;
          await api.del(`/leagues/${d.id}`);
          toast('League deleted');
          go('#/');
        },
      }, 'Delete league'),
    ));
  }

  return h('div.grid-2',
    h('form.panel', {
      onsubmit: async (e) => {
        e.preventDefault();
        save.disabled = true;
        try { await api.patch(`/leagues/${d.id}`, form.values()); toast('Settings saved'); reload(d.id, 'settings'); } catch (err) { toast(err.message, 'error'); save.disabled = false; }
      },
    }, form.el, save),
    h('div.stack', lifecycle),
  );
}

