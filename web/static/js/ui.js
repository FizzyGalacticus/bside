// Small DOM and formatting helpers. Everything is built with DOM APIs and
// textContent, so user content is never interpreted as HTML.

/**
 * h('div.card#main', {onclick, attrs...}, child, [children], 'text')
 */
export function h(tag, props, ...children) {
  const [name, ...rest] = tag.split(/(?=[.#])/);
  const el = document.createElement(name || 'div');
  for (const part of rest) {
    if (part[0] === '.') el.classList.add(part.slice(1));
    else el.id = part.slice(1);
  }
  if (props && (typeof props !== 'object' || props instanceof Node || Array.isArray(props))) {
    children.unshift(props);
    props = null;
  }
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className += (el.className ? ' ' : '') + v;
    else if (k === 'style' && typeof v === 'object') Object.assign(el.style, v);
    else if (k === 'dataset') Object.assign(el.dataset, v);
    else if (k in el && typeof v !== 'string') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  append(el, children);
  return el;
}

function append(el, children) {
  for (const c of children.flat(Infinity)) {
    if (c == null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
}

export function mount(target, ...children) {
  target.replaceChildren();
  append(target, children);
}

const SVG_NS = 'http://www.w3.org/2000/svg';
const ICONS = {
  play: 'M8 5v14l11-7z',
  pause: 'M7 5h4v14H7zM13 5h4v14h-4z',
  stop: 'M6 6h12v12H6z',
  next: 'M6 18l8.5-6L6 6v12zM16 6h2v12h-2z',
  prev: 'M6 6h2v12H6zm3.5 6l8.5 6V6z',
  bell: 'M12 22a2 2 0 0 0 2-2h-4a2 2 0 0 0 2 2zm6-6V11a6 6 0 0 0-5-5.9V4a1 1 0 0 0-2 0v1.1A6 6 0 0 0 6 11v5l-2 2v1h16v-1z',
  grip: 'M9 5a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0zm0 7a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0zm0 7a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0zm9-14a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0zm0 7a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0zm0 7a1.5 1.5 0 1 1-3 0 1.5 1.5 0 0 1 3 0z',
  menu: 'M3 6h18v2H3zm0 5h18v2H3zm0 5h18v2H3z',
  x: 'M6.4 5 5 6.4 10.6 12 5 17.6 6.4 19l5.6-5.6 5.6 5.6 1.4-1.4-5.6-5.6L19 6.4 17.6 5 12 10.6z',
  chat: 'M4 4h16v12H7l-3 3z',
  external: 'M14 3h7v7h-2V6.4l-9.3 9.3-1.4-1.4L17.6 5H14zM5 5h6v2H7v10h10v-4h2v6H5z',
  chevron: 'M7 10l5 5 5-5z',
};

export function icon(name) {
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('fill', 'currentColor');
  const path = document.createElementNS(SVG_NS, 'path');
  path.setAttribute('d', ICONS[name] || '');
  svg.append(path);
  return svg;
}

// ---------- toasts & dialogs ----------

export function toast(message, kind = 'info') {
  const el = h('div.toast', { class: kind === 'error' ? 'error' : '', role: kind === 'error' ? 'alert' : 'status' }, message);
  document.getElementById('toasts').append(el);
  setTimeout(() => el.remove(), kind === 'error' ? 6000 : 3500);
}

/** Shows a dialog. onReady(close) lets the body close it with a value. */
export function modal(title, body, actions, onReady) {
  return new Promise((resolve) => {
    const dlg = h('dialog.modal');
    const close = (v) => { dlg.close(); dlg.remove(); resolve(v); };
    onReady?.(close);
    const buttons = actions.map((a) => h('button.btn', {
      type: 'button', class: a.kind || '', onclick: async () => {
        if (a.handler) {
          try { const out = await a.handler(dlg); if (out === false) return; close(out ?? a.value); } catch (e) { toast(e.message, 'error'); }
        } else close(a.value);
      },
    }, a.label));
    mount(dlg, h('h2', title), body, h('div.actions', buttons));
    dlg.addEventListener('cancel', () => close(undefined));
    document.body.append(dlg);
    dlg.showModal();
  });
}

export function confirmDialog(title, message, confirmLabel = 'Confirm', danger = false) {
  return modal(title, h('p.muted', message), [
    { label: 'Cancel', kind: 'ghost', value: false },
    { label: confirmLabel, kind: danger ? 'danger' : 'primary', value: true },
  ]);
}

// ---------- formatting ----------

const dateFmt = new Intl.DateTimeFormat(undefined, { weekday: 'short', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });
const dayFmt = new Intl.DateTimeFormat(undefined, { month: 'long', day: 'numeric', year: 'numeric' });

export const fmtDate = (ts) => (ts ? dateFmt.format(new Date(ts * 1000)) : 'not scheduled');
export const fmtDay = (ts) => (ts ? dayFmt.format(new Date(ts * 1000)) : '');

export function fmtDuration(secs) {
  secs = Math.max(0, Math.round(secs));
  const d = Math.floor(secs / 86400), hr = Math.floor((secs % 86400) / 3600), m = Math.floor((secs % 3600) / 60);
  if (d) return hr ? `${d}d ${hr}h` : `${d}d`;
  if (hr) return m ? `${hr}h ${m}m` : `${hr}h`;
  if (m) return `${m}m`;
  return `${secs}s`;
}

export function fmtRelative(ts) {
  if (!ts) return '';
  const diff = ts - Date.now() / 1000;
  if (Math.abs(diff) < 60) return 'just now';
  return diff > 0 ? `in ${fmtDuration(diff)}` : `${fmtDuration(-diff)} ago`;
}

export const fmtLength = (ms) => {
  if (!ms) return '';
  const s = Math.round(ms / 1000);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
};

export const plural = (n, word, many = word + 's') => `${n} ${n === 1 ? word : many}`;

export const ordinal = (n) => {
  const s = ['th', 'st', 'nd', 'rd'], v = n % 100;
  return n + (s[(v - 20) % 10] || s[v] || s[0]);
};

const PROVIDER_NAMES = { spotify: 'Spotify', youtube: 'YouTube', applemusic: 'Apple Music' };
export const providerName = (p) => PROVIDER_NAMES[p] || p;
export const providerTag = (p) => h('span.provider', { class: p }, h('i'), providerName(p));

// A stable color per user, from a small palette that reads on the dark theme.
const HUES = ['#f2b544', '#6fc2b0', '#e8697f', '#9b8cf2', '#7fb4f0', '#f29a6b', '#c9e07a', '#e88fd0'];
export function hueFor(key) {
  let n = 0;
  for (const ch of String(key)) n = (n * 31 + ch.charCodeAt(0)) >>> 0;
  return HUES[n % HUES.length];
}

export function avatar(user, size = '') {
  const name = user?.displayName || user?.username || '?';
  const initials = name.split(/\s+/).map((w) => w[0]).join('').slice(0, 2).toUpperCase();
  return h('span.avatar', { class: size, style: { background: hueFor(user?.username || name) }, 'aria-hidden': 'true' }, initials);
}

export function userChip(user) {
  if (!user) return h('span.chip', h('span.avatar.sm', { style: { background: 'var(--sleeve-3)' } }, '?'), 'Anonymous');
  return h('a.chip', { href: `#/u/${encodeURIComponent(user.username)}` }, avatar(user, 'sm'), user.displayName);
}

export const statusPill = (status) => {
  const labels = { upcoming: 'Upcoming', submitting: 'Submissions open', voting: 'Listening & voting', finished: 'Finished', draft: 'Draft', active: 'In progress' };
  return h('span.pill', { class: status }, labels[status] || status);
};

// ---------- form helpers ----------

export function field(label, input, hint) {
  return h('label.field', h('span', label), input, hint ? h('small.muted', hint) : null);
}

export function check(label, checked, hint, name) {
  const input = h('input', { type: 'checkbox', checked: !!checked, name });
  return { el: h('label.check', input, h('div', h('span', label), hint ? h('small.muted', hint) : null)), input };
}

const UNITS = [['minutes', 60], ['hours', 3600], ['days', 86400]];

/** A number + unit input for durations. Returns { el, get() } in seconds. */
export function durationInput(secs, { allowZero = false } = {}) {
  let unit = 86400;
  if (secs % 86400 !== 0) unit = secs % 3600 === 0 ? 3600 : 60;
  if (secs === 0) unit = 3600;
  const num = h('input', { type: 'number', min: allowZero ? 0 : 1, step: 'any', value: String(secs / unit), required: true });
  const sel = h('select', UNITS.map(([name, mult]) => h('option', { value: mult, selected: mult === unit }, name)));
  return { el: h('div.duration', num, sel), get: () => Math.round(Number(num.value) * Number(sel.value)) };
}

export function debounce(fn, ms) {
  let t;
  return (...args) => { clearTimeout(t); t = setTimeout(() => fn(...args), ms); };
}

/** Make a list drag-sortable with auto-scroll. onEnd receives the new order of data-id values. */
export function sortable(listEl, { handle = '.drag-handle', onEnd, filter } = {}) {
  if (!window.Sortable) return null;
  return window.Sortable.create(listEl, {
    handle,
    filter,
    animation: 160,
    scroll: true,
    forceAutoScrollFallback: true,
    scrollSensitivity: 90,
    scrollSpeed: 14,
    bubbleScroll: true,
    fallbackOnBody: true,
    delayOnTouchOnly: true,
    delay: 120,
    onEnd: () => onEnd?.([...listEl.children].map((li) => li.dataset.id).filter(Boolean)),
  });
}

export function loading() {
  return h('div.loading', h('div.spinner-disc'), 'Loading…');
}

export function empty(title, text, ...actions) {
  return h('div.empty', h('h3', title), text ? h('p', text) : null, actions.length ? h('div.row', { style: { justifyContent: 'center' } }, actions) : null);
}
