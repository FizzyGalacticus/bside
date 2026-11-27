// Pickers for adding rounds: the built-in ideas library and copying rounds
// from another league.
import { api, qs } from '../api.js';
import { h, mount, modal, debounce, loading, plural, statusPill } from '../ui.js';

let ideasCache;
async function loadIdeas() {
  ideasCache ??= api.get('/round-ideas');
  return ideasCache;
}

/**
 * Lets the host browse round ideas. With multi, returns every checked idea;
 * otherwise returns the single idea picked. Resolves to [] if cancelled.
 */
export async function pickIdeas({ multi = true } = {}) {
  const ideas = await loadIdeas();
  const categories = ['All', ...new Set(ideas.map((i) => i.category))];
  let category = 'All';
  const chosen = new Set();
  let picked = null;

  const search = h('input', { type: 'search', placeholder: 'Search ideas', 'aria-label': 'Search ideas' });
  const chips = h('div.chips', { style: { margin: '10px 0' } });
  const list = h('ul.list.idea-list');
  const count = h('span.muted');

  const renderChips = () => mount(chips, categories.map((c) => h('button.chip', {
    type: 'button', class: c === category ? 'on' : '', style: { padding: '4px 12px' },
    onclick: () => { category = c; renderChips(); renderList(); },
  }, c)));

  function renderList() {
    const q = search.value.trim().toLowerCase();
    const shown = ideas.filter((i) => (category === 'All' || i.category === category)
      && (!q || `${i.title} ${i.description}`.toLowerCase().includes(q)));
    mount(list, shown.length ? shown.map((idea) => {
      const body = h('div.grow', h('strong', idea.title), h('div.muted', idea.description));
      if (!multi) {
        return h('li', body, h('button.btn.sm', { type: 'button', onclick: () => { picked = idea; dlgClose(); } }, 'Use this'));
      }
      const box = h('input', {
        type: 'checkbox', checked: chosen.has(idea), 'aria-label': `Add ${idea.title}`,
        onchange: (e) => { if (e.target.checked) chosen.add(idea); else chosen.delete(idea); count.textContent = `${plural(chosen.size, 'idea')} picked`; },
      });
      return h('li', h('label.check', { style: { margin: 0, flex: 1 } }, box, body));
    }) : h('li.muted', 'No ideas match that search.'));
  }
  search.addEventListener('input', debounce(renderList, 150));
  renderChips();
  renderList();
  count.textContent = 'Nothing picked yet';

  const surprise = h('button.btn.sm', {
    type: 'button',
    onclick: () => {
      const pool = ideas.filter((i) => category === 'All' || i.category === category);
      const idea = pool[Math.floor(Math.random() * pool.length)];
      if (!multi) { picked = idea; dlgClose(); return; }
      chosen.add(idea);
      count.textContent = `${plural(chosen.size, 'idea')} picked`;
      renderList();
    },
  }, 'Surprise me');

  let dlgClose = () => {};
  const body = h('div', search, chips, h('div.row.between', { style: { marginBottom: '8px' } }, multi ? count : h('span'), surprise),
    h('div.picker-scroll', list));
  const result = await modal('Round ideas', body, [
    { label: 'Cancel', kind: 'ghost', value: null },
    ...(multi ? [{ label: 'Add picked rounds', kind: 'primary', handler: () => [...chosen] }] : []),
  ], (close) => { dlgClose = () => close(picked ? [picked] : []); });
  return result || (picked ? [picked] : []);
}

/**
 * Lets the host pick rounds from another league they can see. Resolves to
 * the chosen rounds ({ id, title, description }), or [] if cancelled.
 */
export async function pickRoundsFromLeague(excludeLeagueId) {
  const box = h('div', loading());
  let chosen = new Set();
  let leagueRounds = [];

  async function showLeagues(q = '') {
    const [mine, pub] = await Promise.all([api.get('/leagues'), api.get('/leagues/discover' + qs({ q }))]);
    const seen = new Set();
    const leagues = [...mine, ...pub].filter((l) => l.id !== excludeLeagueId && !seen.has(l.id) && seen.add(l.id))
      .filter((l) => !q || l.name.toLowerCase().includes(q.toLowerCase()));
    const search = h('input', { type: 'search', placeholder: 'Search your leagues and public leagues', value: q, 'aria-label': 'Search leagues' });
    search.addEventListener('input', debounce(() => showLeagues(search.value), 250));
    mount(box, search, h('div.picker-scroll', { style: { marginTop: '10px' } }, h('ul.list', leagues.length ? leagues.map((l) => h('li',
      h('div.grow', h('strong', l.name), h('div.muted', `${plural(l.roundCount, 'round')}${l.myRole ? '' : ', public'}`)),
      statusPill(l.status),
      h('button.btn.sm', { type: 'button', onclick: () => showRounds(l) }, 'Choose rounds'),
    )) : h('li.muted', 'No leagues found.'))));
    setTimeout(() => search.focus(), 0);
  }

  async function showRounds(l) {
    mount(box, loading());
    const d = await api.get(`/leagues/${l.id}`);
    leagueRounds = d.rounds;
    chosen = new Set();
    mount(box,
      h('button.btn.ghost.sm', { type: 'button', onclick: () => showLeagues() }, 'Back to leagues'),
      h('h3', { style: { marginTop: '10px' } }, l.name),
      h('div.picker-scroll', h('ul.list', leagueRounds.length ? leagueRounds.map((r) => h('li',
        h('label.check', { style: { margin: 0, flex: 1 } },
          h('input', { type: 'checkbox', onchange: (e) => { if (e.target.checked) chosen.add(r.id); else chosen.delete(r.id); } }),
          h('div', h('strong', r.title), r.description ? h('div.muted', r.description) : null)),
      )) : h('li.muted', 'This league has no rounds.'))),
    );
  }

  showLeagues();
  const result = await modal('Copy rounds from a league', box, [
    { label: 'Cancel', kind: 'ghost', value: null },
    { label: 'Copy picked rounds', kind: 'primary', handler: () => leagueRounds.filter((r) => chosen.has(r.id)) },
  ]);
  return result || [];
}
