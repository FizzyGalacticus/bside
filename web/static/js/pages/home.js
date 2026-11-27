import { api, qs } from '../api.js';
import { state, go } from '../state.js';
import { h, mount, toast, empty, statusPill, fmtRelative, plural, hueFor, debounce, modal, field, loading } from '../ui.js';

export function leagueCard(l, extra) {
  const r = l.currentRound;
  let line = l.description ? l.description.split('\n')[0] : '';
  if (r) {
    line = r.status === 'submitting' ? `${r.title}: submissions close ${fmtRelative(r.submissionsDueAt)}`
      : r.status === 'voting' ? `${r.title}: voting closes ${fmtRelative(r.votesDueAt)}`
        : `${r.title} opens ${fmtRelative(r.opensAt)}`;
  } else if (l.status === 'draft') line = 'Not started yet';
  else if (l.status === 'active' && l.indefinite) line = 'Waiting for the next round';
  const action = l.needsAction === 'submit' ? h('span.pill.submitting', 'Submit your song')
    : l.needsAction === 'vote' ? h('span.pill.voting', 'Time to vote') : statusPill(l.status);
  return h('a.league-card', { href: `#/l/${l.id}`, class: l.needsAction ? 'action' : '' },
    h('div.disc', { style: { '--hue': hueFor(l.name) } }),
    h('div', { style: { minWidth: 0 } },
      h('h3', l.name),
      h('p', line),
      h('p.faint', `${plural(l.memberCount, 'player')}, ${l.indefinite ? 'ongoing' : `${l.finishedRounds} of ${l.roundCount} rounds played`}`),
    ),
    extra || action,
  );
}

export async function homePage() {
  const [leagues, invites] = await Promise.all([api.get('/leagues'), api.get('/invites')]);
  const el = h('div');

  const inviteList = invites.length ? h('div.panel', { style: { marginBottom: '28px' } },
    h('h2', invites.length === 1 ? 'You have an invite' : 'You have invites'),
    h('ul.list', invites.map((inv) => h('li',
      h('div.grow', h('strong', inv.league.name), h('div.muted', inv.invitedBy ? `Invited by ${inv.invitedBy.displayName}` : 'Invitation')),
      h('a.btn.ghost.sm', { href: `#/l/${inv.league.id}` }, 'View'),
      h('button.btn.sm', { type: 'button', onclick: async () => { await api.del(`/invites/${inv.id}`); go('#/'); } }, 'Decline'),
      h('button.btn.primary.sm', {
        type: 'button',
        onclick: async () => {
          const res = await api.post(`/invites/${inv.id}/accept`);
          toast(`You joined ${inv.league.name}`);
          go(`#/l/${res.leagueId}`);
        },
      }, 'Join'),
    ))),
  ) : null;

  const todo = leagues.filter((l) => l.needsAction);
  mount(el,
    h('div.page-head',
      h('div', h('h1', `Hey ${state.me.displayName}`),
        h('p', todo.length ? `${plural(todo.length, 'league')} ${todo.length === 1 ? 'needs' : 'need'} you right now.` : 'Nothing waiting on you. Go dig up something good.')),
      h('div.row', h('a.btn', { href: '#/discover' }, 'Find a league'), h('a.btn.primary', { href: '#/new' }, 'Start a league')),
    ),
    inviteList,
    leagues.length ? h('div.league-list', leagues.map((l) => leagueCard(l)))
      : empty('No leagues yet', 'Start one and invite your friends, or find a public league to join.',
        h('a.btn.primary', { href: '#/new' }, 'Start a league'), h('a.btn', { href: '#/discover' }, 'Browse public leagues')),
  );
  return el;
}

export async function discoverPage() {
  const results = h('div.league-list');
  const search = h('input', { type: 'search', placeholder: 'Search public leagues by name or theme', 'aria-label': 'Search public leagues' });

  const joinButton = (l) => {
    if (l.myRole) return h('span.pill.active', 'Joined');
    if (l.invited) return h('button.btn.primary.sm', { type: 'button', onclick: (e) => join(e, l) }, 'Accept invite');
    if (l.requested) return h('span.pill', 'Request sent');
    if (l.status === 'finished') return h('span.pill.finished', 'Finished');
    if (!l.acceptingRequests) return h('span.pill', { title: 'Hosts can still invite people' }, 'Invite only for now');
    return h('button.btn.primary.sm', { type: 'button', onclick: (e) => join(e, l) }, 'Ask to join');
  };

  async function join(e, l) {
    e.preventDefault();
    e.stopPropagation();
    let message = '';
    if (!l.invited) {
      const input = h('textarea', { maxlength: 500, placeholder: 'Optional: say hi to the host' });
      const ok = await modal(`Ask to join ${l.name}`, field('Message', input), [
        { label: 'Cancel', kind: 'ghost', value: false },
        { label: 'Send request', kind: 'primary', value: true },
      ]);
      if (!ok) return;
      message = input.value;
    }
    try {
      const res = await api.post(`/leagues/${l.id}/join`, { message });
      toast(res.joined ? `You joined ${l.name}` : 'Request sent. The host will get a notification.');
      if (res.joined) go(`#/l/${l.id}`); else load(search.value);
    } catch (err) { toast(err.message, 'error'); }
  }

  async function load(q) {
    mount(results, loading());
    const leagues = await api.get('/leagues/discover' + qs({ q }));
    mount(results, leagues.length ? leagues.map((l) => leagueCard(l, joinButton(l)))
      : empty(q ? `No public leagues match "${q}"` : 'No public leagues yet', 'Start one and make it public so others can find it.',
        h('a.btn.primary', { href: '#/new' }, 'Start a league')));
  }
  search.addEventListener('input', debounce(() => load(search.value), 250));
  await load('');

  return h('div',
    h('div.page-head', h('div', h('h1', 'Discover leagues'), h('p', 'Public leagues anyone can ask to join.'))),
    h('div', { style: { marginBottom: '18px' } }, search),
    results,
  );
}
