import { api, qs } from '../api.js';
import { state } from '../state.js';
import { h, mount, toast, modal, confirmDialog, field, check, avatar, fmtDay, debounce, loading, statusPill, plural } from '../ui.js';

export async function adminPage(tab) {
  if (!state.me.isAdmin) throw Object.assign(new Error('Only superusers can open the admin area.'), { status: 403 });
  const tabs = [['users', 'Users'], ['leagues', 'Leagues'], ['site', 'Site']];
  const body = { users: usersTab, leagues: leaguesTab, site: siteTab }[tab] || usersTab;
  return h('div',
    h('div.page-head', h('div', h('h1', 'Admin'), h('p', 'Superuser controls for every account and league on this server.'))),
    h('nav.tabs', tabs.map(([k, label]) => h('a', { href: `#/admin/${k}`, class: k === tab ? 'active' : '' }, label))),
    await body(),
  );
}

async function usersTab() {
  const search = h('input', { type: 'search', placeholder: 'Search users', 'aria-label': 'Search users' });
  const table = h('div.table-wrap');

  async function load() {
    mount(table, loading());
    const users = await api.get('/admin/users' + qs({ q: search.value }));
    mount(table, h('table.table',
      h('thead', h('tr', h('th', 'User'), h('th', 'Joined'), h('th', 'Superuser'), h('th', 'Disabled'), h('th', ''))),
      h('tbody', users.map((u) => {
        const self = u.id === state.me.id;
        const toggle = (key, label) => h('input', {
          type: 'checkbox', checked: u[key], disabled: self, 'aria-label': `${label} for ${u.username}`,
          onchange: async (e) => {
            try { await api.patch(`/admin/users/${u.id}`, { [key]: e.target.checked }); toast('Saved'); } catch (err) { toast(err.message, 'error'); e.target.checked = !e.target.checked; }
          },
        });
        return h('tr',
          h('td', h('div.row', avatar(u, 'sm'), h('a', { href: `#/u/${u.username}` }, u.displayName), h('small.muted', `@${u.username}`))),
          h('td', fmtDay(u.createdAt)),
          h('td', toggle('isAdmin', 'Superuser')),
          h('td', toggle('disabled', 'Disabled')),
          h('td', h('div.row',
            h('button.btn.ghost.sm', { type: 'button', onclick: () => resetPassword(u) }, 'Reset password'),
            self ? null : h('button.btn.danger.sm', {
              type: 'button',
              onclick: async () => {
                if (!(await confirmDialog(`Delete @${u.username}?`, 'Their memberships, songs, votes and comments are removed. Leagues they created stay with their co-hosts.', 'Delete user', true))) return;
                await api.del(`/admin/users/${u.id}`);
                toast('User deleted');
                load();
              },
            }, 'Delete'))),
        );
      })),
    ));
  }
  search.addEventListener('input', debounce(load, 250));
  await load();

  return h('div.stack',
    h('div.row', h('div', { style: { flex: 1 } }, search), h('button.btn.primary', { type: 'button', onclick: createUser }, 'Create user')),
    h('div.panel', table),
  );

  async function resetPassword(u) {
    const pw = h('input', { type: 'text', minlength: 8, autocomplete: 'off', value: Math.random().toString(36).slice(2, 12) });
    const ok = await modal(`New password for @${u.username}`, h('div', field('Password', pw, 'Share it with them privately. They\'ll be signed out everywhere.')), [
      { label: 'Cancel', kind: 'ghost', value: false },
      { label: 'Set password', kind: 'primary', handler: async () => { await api.patch(`/admin/users/${u.id}`, { password: pw.value }); return true; } },
    ]);
    if (ok) toast('Password reset');
  }

  async function createUser() {
    const username = h('input', { type: 'text', required: true, autocapitalize: 'none' });
    const display = h('input', { type: 'text' });
    const pw = h('input', { type: 'text', minlength: 8, value: Math.random().toString(36).slice(2, 12) });
    const admin = check('Superuser', false);
    const ok = await modal('Create user', h('div', field('Username', username), field('Display name', display), field('Password', pw), admin.el), [
      { label: 'Cancel', kind: 'ghost', value: false },
      {
        label: 'Create user', kind: 'primary',
        handler: async () => {
          await api.post('/admin/users', { username: username.value, displayName: display.value, password: pw.value, isAdmin: admin.input.checked });
          return true;
        },
      },
    ]);
    if (ok) { toast('User created'); load(); }
  }
}

async function leaguesTab() {
  const search = h('input', { type: 'search', placeholder: 'Search leagues', 'aria-label': 'Search leagues' });
  const list = h('div.panel.table-wrap');
  async function load() {
    mount(list, loading());
    const leagues = await api.get('/admin/leagues' + qs({ q: search.value }));
    mount(list, h('table.table',
      h('thead', h('tr', h('th', 'League'), h('th', 'Owner'), h('th', 'Status'), h('th', 'Players'), h('th', ''))),
      h('tbody', leagues.map((l) => h('tr',
        h('td', h('a', { href: `#/l/${l.id}` }, l.name), l.isPublic ? h('small.muted', ' (public)') : null),
        h('td', l.ownerName || h('span.faint', 'none')),
        h('td', statusPill(l.status)),
        h('td', String(l.memberCount)),
        h('td', h('div.row',
          h('a.btn.ghost.sm', { href: `#/l/${l.id}/settings` }, 'Manage'),
          h('button.btn.danger.sm', {
            type: 'button',
            onclick: async () => {
              if (!(await confirmDialog(`Delete ${l.name}?`, 'Every round, song, vote and comment in it is removed.', 'Delete league', true))) return;
              await api.del(`/leagues/${l.id}`);
              toast('League deleted');
              load();
            },
          }, 'Delete'))),
      ))),
    ));
  }
  search.addEventListener('input', debounce(load, 250));
  await load();
  return h('div.stack', search, list, h('p.muted', 'As superuser you can open any league and use every host control in it.'));
}

async function siteTab() {
  const settings = await api.get('/admin/settings');
  const signups = check('Allow new sign-ups', settings.signupsOpen, 'When off, only superusers can create accounts.');
  signups.input.addEventListener('change', async () => {
    try { await api.put('/admin/settings', { signupsOpen: signups.input.checked }); toast('Saved'); } catch (e) { toast(e.message, 'error'); }
  });
  const title = h('input', { type: 'text', maxlength: 120 });
  const body = h('textarea', { maxlength: 1000 });
  return h('div.grid-2',
    h('div.panel', h('h2', 'Accounts'), signups.el),
    h('div.panel',
      h('h2', 'Message everyone'),
      h('p.muted', 'Sends a notification to every active user.'),
      field('Title', title), field('Message', body),
      h('button.btn.primary', {
        type: 'button',
        onclick: async () => {
          if (!(await confirmDialog('Send to everyone?', `"${title.value}" will go to every user.`, 'Send'))) return;
          try { const res = await api.post('/admin/broadcast', { title: title.value, body: body.value }); toast(`Sent to ${plural(res.sent, 'user')}`); title.value = body.value = ''; } catch (e) { toast(e.message, 'error'); }
        },
      }, 'Send message'),
    ),
  );
}

