import { api } from '../api.js';
import { state, go, refreshMe } from '../state.js';
import { h, field, toast } from '../ui.js';

function afterLogin(welcome) {
  const after = sessionStorage.getItem('bs:after-login');
  sessionStorage.removeItem('bs:after-login');
  go(after && !/^#\/(login|register)/.test(after) ? after : '#/');
  if (welcome) toast(`Welcome to B-Side, ${state.me.displayName}!`);
}

function providerButtons(verb) {
  const providers = state.config.loginProviders || [];
  if (!providers.length) return null;
  const next = sessionStorage.getItem('bs:after-login') || '#/';
  return h('div.stack', { style: { marginBottom: '18px' } },
    providers.map((p) => h('a.btn.provider-btn', {
      class: p.id,
      href: `/api/auth/oauth/${encodeURIComponent(p.id)}/start?next=${encodeURIComponent(next)}`,
    }, h('i', { 'aria-hidden': 'true' }), `${verb} with ${p.name}`)),
  );
}

const divider = (text) => h('div.divider', h('span', text));

export async function authPage(mode) {
  const isLogin = mode === 'login';
  const cfg = state.config;

  // Coming back from a provider for the first time: pick a username.
  if (!isLogin) {
    const pending = await api.get('/auth/oauth/pending');
    if (pending.pending) return finishProviderSignup(pending);
  }

  const passwordAllowed = cfg.passwordLogin || cfg.firstRun;
  const closed = !isLogin && !cfg.signupsOpen && !cfg.firstRun;
  const username = h('input', { type: 'text', name: 'username', autocomplete: 'username', required: true, autocapitalize: 'none', spellcheck: false });
  const display = h('input', { type: 'text', name: 'displayName', autocomplete: 'nickname', maxlength: 64 });
  const password = h('input', { type: 'password', name: 'password', autocomplete: isLogin ? 'current-password' : 'new-password', required: true, minlength: isLogin ? 1 : 8 });
  const submit = h('button.btn.primary', { type: 'submit', style: { width: '100%' } }, isLogin ? 'Log in' : 'Create account');

  const form = h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      submit.disabled = true;
      try {
        await api.post(isLogin ? '/auth/login' : '/auth/register', {
          username: username.value, password: password.value, displayName: display.value,
        });
        await refreshMe();
        afterLogin(!isLogin);
      } catch (err) {
        toast(err.message, 'error');
        submit.disabled = false;
      }
    },
  },
  field('Username', username, isLogin ? null : '3-32 characters: letters, numbers, dots, dashes, underscores.'),
  isLogin ? null : field('Display name', display, 'What friends see. You can change it later.'),
  field('Password', password, isLogin ? null : 'At least 8 characters.'),
  submit,
  );

  const providers = closed ? null : providerButtons(isLogin ? 'Continue' : 'Sign up');
  let body;
  if (closed) {
    body = h('p.callout.warn', 'Sign-ups are closed on this server. Ask an admin to create an account for you.');
  } else if (passwordAllowed) {
    body = h('div', providers, providers ? divider(isLogin ? 'or use your password' : 'or pick a password') : null, form);
  } else {
    // Passwords are off for players; superusers can still use theirs.
    body = h('div', providers, isLogin
      ? h('details', { style: { marginTop: '8px' } }, h('summary.muted', { style: { cursor: 'pointer' } }, 'Admin? Sign in with a password'), h('div', { style: { marginTop: '14px' } }, form))
      : null);
  }

  return h('section.auth',
    h('div.panel',
      h('div.auth-hero',
        h('div.record.spinning', h('div.label-art')),
        h('h1', isLogin ? 'Welcome back' : 'Join B-Side'),
        h('p.muted', isLogin ? 'Log in to submit songs, listen and vote.' : cfg.firstRun ? 'You\'re the first one here, so this account will be the superuser.' : 'Pick songs for themed rounds, listen to everyone\'s picks, and vote for the best ones.'),
      ),
      body,
      h('p.muted', { style: { textAlign: 'center', marginTop: '18px', marginBottom: 0 } },
        isLogin ? ["Don't have an account? ", h('a', { href: '#/register' }, 'Create one')]
          : ['Already have an account? ', h('a', { href: '#/login' }, 'Log in')]),
    ),
    h('p.faint.auth-foot', h('a', { href: '/privacy' }, 'Privacy policy')));
}

function finishProviderSignup(p) {
  const username = h('input', { type: 'text', value: p.suggestedUsername || '', required: true, autocapitalize: 'none', spellcheck: false });
  const display = h('input', { type: 'text', value: p.name || '', maxlength: 64 });
  const submit = h('button.btn.primary', { type: 'submit', style: { width: '100%' } }, 'Create account');
  return h('section.auth',
    h('div.panel',
      h('div.auth-hero',
        h('div.record.spinning', h('div.label-art')),
        h('h1', 'Almost there'),
        h('p.muted', `You signed in with ${p.providerName}${p.email ? ` as ${p.email}` : ''}. Pick a username to finish creating your account.`),
      ),
      h('form', {
        onsubmit: async (e) => {
          e.preventDefault();
          submit.disabled = true;
          try {
            await api.post('/auth/oauth/complete', { username: username.value, displayName: display.value });
            await refreshMe();
            afterLogin(true);
          } catch (err) {
            toast(err.message, 'error');
            submit.disabled = false;
          }
        },
      },
      field('Username', username, '3-32 characters: letters, numbers, dots, dashes, underscores. Friends use it to find you.'),
      field('Display name', display, 'What friends see. You can change it later.'),
      submit),
      h('p.muted', { style: { textAlign: 'center', marginTop: '18px', marginBottom: 0 } },
        h('button.btn.ghost.sm', {
          type: 'button',
          onclick: async () => { await api.del('/auth/oauth/pending'); go('#/login'); },
        }, 'Cancel')),
    ));
}
