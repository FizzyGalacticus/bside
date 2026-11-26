// B-Side single-page app: hash router, top bar and notifications.
import { api } from './api.js';
import { state, go, refreshMe, push } from './state.js';
import { h, mount, icon, avatar, toast, loading, fmtRelative } from './ui.js';
import { authPage } from './pages/auth.js';
import { homePage, discoverPage } from './pages/home.js';
import { newLeaguePage } from './pages/newleague.js';
import { leaguePage } from './pages/league.js';
import { roundPage } from './pages/round.js';
import { profilePage, settingsPage } from './pages/profile.js';
import { adminPage } from './pages/admin.js';

const app = document.getElementById('app');
const topbar = document.getElementById('topbar');

const routes = [
  [/^#\/login$/, () => authPage('login'), { public: true }],
  [/^#\/register$/, () => authPage('register'), { public: true }],
  [/^#\/?$/, homePage],
  [/^#\/discover$/, discoverPage],
  [/^#\/new$/, newLeaguePage],
  [/^#\/l\/(\d+)(?:\/(\w+))?$/, (id, tab) => leaguePage(Number(id), tab || 'overview')],
  [/^#\/r\/(\d+)$/, (id) => roundPage(Number(id))],
  [/^#\/u\/([^/]+)$/, (name) => profilePage(decodeURIComponent(name))],
  [/^#\/settings$/, settingsPage],
  [/^#\/admin(?:\/(\w+))?$/, (tab) => adminPage(tab || 'users')],
];

let cleanup = null;
let renderSeq = 0;

async function render() {
  const hash = location.hash || '#/';
  const seq = ++renderSeq;
  cleanup?.();
  cleanup = null;
  for (const [re, page, opts = {}] of routes) {
    const m = hash.match(re);
    if (!m) continue;
    if (!opts.public && !state.me) {
      sessionStorage.setItem('bs:after-login', hash);
      return go('#/login');
    }
    if (opts.public && state.me) return go('#/');
    renderTopbar();
    mount(app, loading());
    try {
      const view = await page(...m.slice(1));
      if (seq !== renderSeq) return view?.cleanup?.();
      mount(app, view.el ?? view);
      cleanup = view.cleanup || null;
      view.after?.();
    } catch (e) {
      if (seq !== renderSeq) return;
      mount(app, h('div.empty', h('h3', e.status === 404 ? 'Not found' : 'Something went wrong'), h('p', e.message),
        h('a.btn', { href: '#/' }, 'Go to your leagues')));
    }
    window.scrollTo(0, 0);
    return;
  }
  mount(app, h('div.empty', h('h3', 'Page not found'), h('a.btn', { href: '#/' }, 'Go to your leagues')));
}

// ---------- top bar & notifications ----------

let notifPanel = null;
let unread = 0;
let badge = null;

function renderTopbar() {
  const hash = location.hash || '#/';
  const me = state.me;
  const link = (href, text, match) => h('a', { href, class: match.test(hash) ? 'active' : '' }, text);
  const nav = me ? h('nav', { id: 'mainnav' },
    link('#/', 'My leagues', /^#\/?$|^#\/[lr]\//),
    link('#/discover', 'Discover', /^#\/discover/),
    link('#/new', 'New league', /^#\/new/),
    me.isAdmin ? link('#/admin', 'Admin', /^#\/admin/) : null,
  ) : null;
  badge = h('span.badge', { class: unread ? '' : 'hidden' }, String(unread));
  mount(topbar,
    me ? h('button.icon-btn.menu-btn', { type: 'button', 'aria-label': 'Menu', onclick: () => nav.classList.toggle('open') }, icon('menu')) : null,
    h('a.wordmark', { href: '#/' }, h('img', { src: '/icon.svg', alt: '', width: 28, height: 28 }), 'B-Side'),
    nav,
    h('span.spacer'),
    me ? h('div.who',
      h('button.icon-btn', { type: 'button', 'aria-label': 'Notifications', onclick: toggleNotifications }, icon('bell'), badge),
      h('a', { href: `#/u/${me.username}`, title: 'Your profile', 'aria-label': 'Your profile' }, avatar(me)),
      h('a.btn.ghost.sm', { href: '#/settings' }, 'Settings'),
    ) : null,
  );
  nav?.addEventListener('click', (e) => { if (e.target.tagName === 'A') nav.classList.remove('open'); });
}

async function pollNotifications() {
  if (!state.me || document.hidden) return;
  try {
    const data = await api.get('/notifications?limit=1');
    unread = data.unread;
    if (badge) {
      badge.textContent = String(unread);
      badge.classList.toggle('hidden', !unread);
    }
  } catch { /* ignore transient errors */ }
}

async function toggleNotifications() {
  if (notifPanel) return closeNotifications();
  notifPanel = h('div.notif-panel', { role: 'dialog', 'aria-label': 'Notifications' }, loading());
  document.body.append(notifPanel);
  setTimeout(() => document.addEventListener('click', outsideClick), 0);
  const data = await api.get('/notifications?limit=40');
  const ids = data.items.filter((n) => !n.read).map((n) => n.id);
  mount(notifPanel,
    h('header', h('strong', 'Notifications'), ids.length ? h('button.btn.ghost.sm', {
      type: 'button',
      onclick: async () => { await api.post('/notifications/read', { ids: [] }); closeNotifications(); pollNotifications(); },
    }, 'Mark all read') : null),
    data.items.length ? data.items.map((n) => h('a.notif-item', {
      href: n.link || '#/', class: n.read ? '' : 'unread',
      onclick: () => { api.post('/notifications/read', { ids: [n.id] }).then(pollNotifications); closeNotifications(); },
    }, h('strong', n.title), n.body ? h('span', n.body) : null, h('div', h('small.faint', fmtRelative(n.createdAt)))))
      : h('div.dock-empty', "You're all caught up."),
  );
}

function outsideClick(e) {
  if (notifPanel && !notifPanel.contains(e.target) && !e.target.closest('.icon-btn')) closeNotifications();
}

function closeNotifications() {
  notifPanel?.remove();
  notifPanel = null;
  document.removeEventListener('click', outsideClick);
}

// ---------- boot ----------

window.addEventListener('hashchange', () => { closeNotifications(); render(); });
window.addEventListener('bside:unauthorized', () => {
  if (!state.me) return;
  state.me = null;
  toast('Your session ended. Please log in again.', 'error');
  go('#/login');
});
window.addEventListener('bside:auth', renderTopbar);
document.addEventListener('visibilitychange', pollNotifications);

(async function boot() {
  try {
    await refreshMe();
  } catch (e) {
    mount(app, h('div.empty', h('h3', "Can't reach B-Side"), h('p', e.message)));
    return;
  }
  // Messages from the sign-in provider round trip arrive as query params.
  const params = new URLSearchParams(location.search);
  const authError = params.get('auth_error'), authNotice = params.get('auth_notice');
  if (authError || authNotice) {
    history.replaceState(null, '', '/' + location.hash);
    setTimeout(() => toast(authError || authNotice, authError ? 'error' : 'info'), 300);
  }
  render();
  pollNotifications();
  setInterval(pollNotifications, 60_000);
  push.resync();
})();
