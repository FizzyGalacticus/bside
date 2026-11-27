import { api } from '../api.js';
import { state, go, refreshMe, push } from '../state.js';
import { h, mount, toast, field, check, avatar, fmtDay, plural, ordinal, providerTag, userChip, empty, confirmDialog } from '../ui.js';

function podium(p, label) {
  return h('div.panel',
    h('h3', label),
    h('div.podium',
      [['1', p.first], ['2', p.second], ['3', p.third]].map(([rank, n]) => h('div',
        h('span.rank-badge', { class: `rank-${rank}`, title: `${ordinal(Number(rank))} place` }, rank),
        h('b', String(n)),
        h('small.muted', `${ordinal(Number(rank))} place`)))),
  );
}

export async function profilePage(username) {
  const s = await api.get(`/users/${encodeURIComponent(username)}`);
  const me = state.me.id === s.user.id;
  const best = s.bestSong;

  return h('div',
    h('div.page-head',
      h('div.row', { style: { gap: '18px' } },
        h('div', { style: { transform: 'scale(1.8)', transformOrigin: 'left center', marginRight: '28px' } }, avatar(s.user)),
        h('div', h('h1', { style: { marginBottom: '2px' } }, s.user.displayName),
          h('p', `@${s.user.username}, playing since ${fmtDay(s.memberSince)}`))),
      me ? h('a.btn', { href: '#/settings' }, 'Edit profile') : null,
    ),
    h('div.stat-row',
      [[s.leagues, 'leagues'], [s.rounds, 'rounds played'], [s.submissions, 'songs scored'], [s.totalPoints, 'points earned'],
        [s.votesReceived, 'votes received'], [s.avgPoints.toFixed(1), 'points per song']]
        .map(([n, label]) => h('div.stat', h('b', String(n)), h('span', label)))),
    h('div.grid-2', { style: { marginTop: '24px' } },
      h('div.stack',
        h('div.form-grid', { style: { gap: '16px' } }, podium(s.roundPodiums, 'Round finishes'), podium(s.leaguePodiums, 'League finishes')),
        h('h2', { style: { marginTop: '28px' } }, 'By league'),
        s.perLeague.length ? s.perLeague.map(leagueFold) : empty('No leagues yet', me ? 'Join or start a league to start building your record.' : null),
        s.hiddenLeagues ? h('p.muted', 'Some private leagues are counted in the totals but not listed here.') : null,
      ),
      h('div.stack',
        best ? h('div.panel',
          h('h3', 'Best-scoring song'),
          h('div.preview', { style: { marginBottom: 0 } },
            best.artworkUrl ? h('img', { src: best.artworkUrl, alt: '' }) : h('div.disc'),
            h('div', h('div.entry-title', best.title), h('div.entry-artist', best.artist),
              h('div.entry-meta', `${best.points} points in "${best.roundTitle}"`)))) : null,
        h('div.panel',
          h('h3', 'Biggest fans'),
          s.topFans.length ? h('ul.list', s.topFans.map((f) => h('li', h('div.grow', userChip(f.user)), h('strong', `${f.points} pts`))))
            : h('p.muted', 'Nobody has voted for these songs yet.')),
      ),
    ),
  );
}

function leagueFold(l) {
  return h('details.fold',
    h('summary',
      h('div', { style: { flex: 1 } }, h('strong', l.league.name), h('div.muted', `${plural(l.roundsPlayed, 'round')} played, ${l.points} points`)),
      l.rank ? h('span.rank-badge', { class: `rank-${l.rank}`, title: `${ordinal(l.rank)} of ${l.of}` }, String(l.rank)) : null,
    ),
    h('div.fold-body',
      h('p', h('a', { href: `#/l/${l.league.id}` }, 'Open league'), h('span.muted', ` (${l.status === 'finished' ? 'final' : 'current'} place: ${l.rank ? ordinal(l.rank) : 'none'} of ${l.of})`)),
      l.rounds.length ? h('ul.list', l.rounds.map((r) => h('li',
        h('span.rank-badge', { class: `rank-${r.rank}` }, String(r.rank)),
        h('div.grow',
          h('a', { href: `#/r/${r.roundId}` }, r.title),
          r.songs.map((s) => h('div.muted', { style: { fontSize: '.9rem' } }, `${s.title} by ${s.artist || 'unknown'} `, providerTag(s.provider),
            s.penalized ? h('small.faint', ' (zeroed: didn\'t vote)') : null))),
        h('strong', `${r.points} pts`)))) : h('p.muted', 'No finished rounds yet.'),
    ),
  );
}

export async function settingsPage() {
  const me = state.me;
  const display = h('input', { type: 'text', value: me.displayName, maxlength: 64, required: true });
  const current = h('input', { type: 'password', autocomplete: 'current-password', required: me.hasPassword });
  const next = h('input', { type: 'password', autocomplete: 'new-password', minlength: 8, required: true });

  const pushBox = h('div');
  async function renderPush() {
    const status = await push.status();
    const messages = {
      unsupported: 'This browser doesn\'t support notifications. On iPhone and iPad, add B-Side to your Home Screen first (Share, then Add to Home Screen), then open it from there.',
      insecure: 'Notifications need a secure (https) connection. Ask your admin to put B-Side behind HTTPS.',
      denied: 'Notifications are blocked for this site. Allow them in your browser\'s site settings, then come back here.',
      off: 'Get a notification on this device when rounds open, deadlines get close, and results are in.',
      enabled: 'This device will get notifications.',
    };
    const actions = [];
    if (status === 'off') {
      actions.push(h('button.btn.primary', {
        type: 'button',
        onclick: async () => {
          try { await push.enable(); toast('Notifications turned on'); } catch (e) { toast(e.message, 'error'); }
          renderPush();
        },
      }, 'Turn on notifications'));
    }
    if (status === 'enabled') {
      actions.push(
        h('button.btn', { type: 'button', onclick: async () => { await api.post('/push/test'); toast('Test sent. It should arrive in a few seconds.'); } }, 'Send a test'),
        h('button.btn.ghost', { type: 'button', onclick: async () => { await push.disable(); toast('Notifications turned off for this device'); renderPush(); } }, 'Turn off'),
      );
    }
    mount(pushBox, h('p.muted', messages[status]), h('div.row', actions));
  }
  renderPush();

  const autoSubmit = check('Auto-submit my drafts when submissions close', me.autoSubmit,
    'In every league, your top drafts go in automatically when a round\'s submissions close, but only if you have enough drafts to cover all the songs the round needs.');
  autoSubmit.input.addEventListener('change', async () => {
    try {
      state.me = await api.patch('/me', { autoSubmit: autoSubmit.input.checked });
      toast(autoSubmit.input.checked ? 'Auto-submit is on' : 'Auto-submit is off');
    } catch (e) { toast(e.message, 'error'); autoSubmit.input.checked = !autoSubmit.input.checked; }
  });

  const privateToggle = check('Keep me out of player search', me.private,
    'Hosts won\'t find you when searching for people to invite. They can still invite you if they know your exact username, and you\'ll get the invite as usual.');
  privateToggle.input.addEventListener('change', async () => {
    try {
      state.me = await api.patch('/me', { private: privateToggle.input.checked });
      toast(privateToggle.input.checked ? 'You\'re hidden from search' : 'You\'re visible in search');
    } catch (e) { toast(e.message, 'error'); privateToggle.input.checked = !privateToggle.input.checked; }
  });

  const loginsBox = h('div');
  async function renderLogins() {
    const data = await api.get('/me/logins');
    const linked = new Set(data.logins.map((l) => l.provider));
    const connectable = data.available.filter((p) => !linked.has(p.id));
    mount(loginsBox,
      data.logins.length ? h('ul.list', data.logins.map((l) => h('li',
        h('div.grow', h('strong', l.providerName), h('div.muted', l.email || l.name || 'Connected'),
          h('small.faint', `Connected ${fmtDay(l.createdAt)}, last used ${fmtDay(l.lastLoginAt)}`)),
        h('button.btn.ghost.sm', {
          type: 'button',
          onclick: async () => {
            if (!(await confirmDialog(`Disconnect ${l.providerName}?`, 'You won\'t be able to sign in with it until you connect it again.', 'Disconnect', true))) return;
            try { await api.del(`/me/logins/${l.id}`); toast(`${l.providerName} disconnected`); renderLogins(); } catch (e) { toast(e.message, 'error'); }
          },
        }, 'Disconnect'),
      ))) : h('p.muted', 'No sign-in providers are connected yet.'),
      connectable.length ? h('div.row', { style: { marginTop: '12px' } }, connectable.map((p) => h('a.btn.provider-btn', {
        class: p.id, style: { width: 'auto' }, href: `/api/auth/oauth/${encodeURIComponent(p.id)}/start?mode=link`,
      }, h('i', { 'aria-hidden': 'true' }), `Connect ${p.name}`))) : null,
    );
  }
  renderLogins();

  return h('div',
    h('div.page-head', h('div', h('h1', 'Settings'), h('p', `Signed in as @${me.username}`))),
    h('div.grid-2',
      h('div.stack',
        h('form.panel', {
          onsubmit: async (e) => {
            e.preventDefault();
            try { await api.patch('/me', { displayName: display.value }); await refreshMe(); toast('Profile saved'); } catch (err) { toast(err.message, 'error'); }
          },
        }, h('h2', 'Profile'), field('Display name', display), h('button.btn.primary', { type: 'submit' }, 'Save profile')),
        h('div.panel', h('h2', 'Submitting songs'), autoSubmit.el),
        h('div.panel', h('h2', 'Privacy'), privateToggle.el),
        h('form.panel', {
          onsubmit: async (e) => {
            e.preventDefault();
            try {
              await api.post('/me/password', { current: current.value, new: next.value });
              current.value = next.value = '';
              toast(me.hasPassword ? 'Password changed' : 'Password set');
              if (!me.hasPassword) { await refreshMe(); go('#/settings'); }
            } catch (err) { toast(err.message, 'error'); }
          },
        }, h('h2', 'Password'),
        me.hasPassword ? field('Current password', current)
          : h('p.muted', 'You sign in with a connected account. Set a password if you\'d like another way in.'),
        field('New password', next, 'At least 8 characters.'),
        h('button.btn', { type: 'submit' }, me.hasPassword ? 'Change password' : 'Set password')),
      ),
      h('div.stack',
        h('div.panel', h('h2', 'Notifications'), pushBox),
        h('div.panel', h('h2', 'Connected accounts'),
          h('p.muted', 'Sign in with these instead of a password. Accounts are only connected when you do it here; B-Side never links them by email.'),
          loginsBox),
        h('div.panel', h('h2', 'Sign out'),
          h('button.btn', {
            type: 'button',
            onclick: async () => { await push.disable().catch(() => {}); await api.post('/auth/logout'); await refreshMe(); go('#/login'); },
          }, 'Sign out')),
        h('p.faint', { style: { margin: 0, fontSize: '.9rem' } }, h('a', { href: '/privacy' }, 'Privacy policy')),
      ),
    ),
  );
}
