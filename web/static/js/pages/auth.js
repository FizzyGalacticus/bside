import { api } from '../api.js';
import { state, go, refreshMe } from '../state.js';
import { h, field, toast } from '../ui.js';

export function authPage(mode) {
  const isLogin = mode === 'login';
  const closed = !isLogin && !state.config.signupsOpen && !state.config.firstRun;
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
        const after = sessionStorage.getItem('bs:after-login');
        sessionStorage.removeItem('bs:after-login');
        go(after && after !== '#/login' ? after : '#/');
        if (!isLogin) toast(`Welcome to B-Side, ${state.me.displayName}!`);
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

  return h('section.auth',
    h('div.panel',
      h('div.auth-hero',
        h('div.record.spinning', h('div.label-art')),
        h('h1', isLogin ? 'Welcome back' : 'Join B-Side'),
        h('p.muted', isLogin ? 'Log in to submit songs, listen and vote.' : state.config.firstRun ? 'You\'re the first one here, so this account will be the superuser.' : 'Pick songs for themed rounds, listen to everyone\'s picks, and vote for the best ones.'),
      ),
      closed ? h('p.callout.warn', 'Sign-ups are closed on this server. Ask an admin to create an account for you.') : form,
      h('p.muted', { style: { textAlign: 'center', marginTop: '18px', marginBottom: 0 } },
        isLogin ? ["Don't have an account? ", h('a', { href: '#/register' }, 'Create one')]
          : ['Already have an account? ', h('a', { href: '#/login' }, 'Log in')]),
    ));
}
