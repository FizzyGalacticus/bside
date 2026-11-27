// Song drafts: private, auto-saved picks for a round, with optional
// auto-submit when submissions close.
import { api } from '../api.js';
import { state, go } from '../state.js';
import { h, mount, icon, toast, confirmDialog, field, check, sortable, debounce, plural, providerTag, fmtLength } from '../ui.js';

export function draftsPanel(v) {
  const r = v.round;
  const open = r.status === 'submitting';
  const perUser = v.league.submissionsPerUser;
  const left = Math.max(0, perUser - v.mySubmissions.length);
  const cards = [];
  const list = h('ol.draft-list');

  const auto = check('Auto-submit my drafts when submissions close', state.me.autoSubmit,
    `Your top ${plural(perUser, 'complete draft')} go in automatically, but only if you have enough to cover every song this round (otherwise nothing is submitted and you can't vote). This setting applies to all your leagues.`);
  const autoStatus = h('p.auto-status');
  auto.input.addEventListener('change', async () => {
    try {
      state.me = await api.patch('/me', { autoSubmit: auto.input.checked });
      toast(auto.input.checked ? 'Auto-submit is on' : 'Auto-submit is off');
    } catch (e) {
      toast(e.message, 'error');
      auto.input.checked = !auto.input.checked;
    }
    refresh();
  });

  function refresh() {
    const ordered = [...list.children].map((li) => cards.find((c) => c.li === li)).filter(Boolean);
    const complete = ordered.filter((c) => c.draft?.track);
    const queued = new Set(state.me.autoSubmit && complete.length >= left ? complete.slice(0, left) : []);
    ordered.forEach((c) => c.setQueued(queued.has(c)));
    ordered.forEach((c) => c.setCanSubmit(open && left > 0));
    let text;
    if (left === 0) text = 'You\'ve submitted all your songs for this round.';
    else if (!state.me.autoSubmit) text = 'Drafts save as you type and only you can see them.';
    else if (complete.length >= left) text = `Your top ${plural(left, 'draft')} will be submitted when submissions close. Drag to change which ones.`;
    else text = `Auto-submit needs ${plural(left, 'complete draft')}; you have ${complete.length}. Nothing will be submitted unless you add more.`;
    autoStatus.textContent = text;
    autoStatus.className = 'auto-status ' + (state.me.autoSubmit && left > 0 && complete.length < left ? 'warn' : 'muted');
  }

  function addCard(draft) {
    const c = draftCard(r, draft, { onChange: refresh, onRemove: () => { cards.splice(cards.indexOf(c), 1); c.li.remove(); refresh(); } });
    cards.push(c);
    list.append(c.li);
    return c;
  }
  v.myDrafts.forEach(addCard);
  if (!v.myDrafts.length && left > 0) addCard(null);

  sortable(list, {
    onEnd: async () => {
      refresh();
      const refs = [...list.children].map((li) => li.dataset.id).filter(Boolean);
      if (refs.length !== cards.filter((c) => c.draft).length) return; // a new card hasn't saved yet
      try { await api.put(`/rounds/${r.id}/drafts/order`, { ids: refs }); } catch (e) { toast(e.message, 'error'); }
    },
  });
  refresh();

  return h('div.panel',
    h('h2', left > 1 ? `Pick ${left} songs` : left === 1 ? 'Pick your song' : 'Your drafts'),
    h('p.muted', open
      ? 'Paste a song link from Spotify, Apple Music or YouTube. Everything saves as a private draft while you type; submit when you\'re happy with it.'
      : 'This round hasn\'t opened yet, but you can line up drafts now. Only you can see them.'),
    list,
    h('div.row', { style: { margin: '4px 0 18px' } },
      h('button.btn.sm', { type: 'button', onclick: () => { const c = addCard(null); c.focus(); refresh(); } }, 'Add another draft')),
    h('div.auto-box', auto.el, autoStatus),
  );
}

function draftCard(r, draft, { onChange, onRemove }) {
  const url = h('input', { type: 'url', placeholder: 'https://open.spotify.com/track/…', value: draft?.url || '', 'aria-label': 'Song link' });
  const note = h('textarea', { maxlength: 1000, placeholder: 'Optional: why this song? (shown anonymously during voting)', 'aria-label': 'Note' }, draft?.note || '');
  const title = h('input', { type: 'text', maxlength: 300, value: draft?.title || '' });
  const artist = h('input', { type: 'text', maxlength: 300, value: draft?.artist || '' });
  const preview = h('div');
  const status = h('small.draft-status');
  const queuedTag = h('span.pill.submitting.hidden', 'Will be auto-submitted');
  const submitBtn = h('button.btn.primary.sm', { type: 'button' }, 'Submit this song');
  const li = h('li.draft-card', { dataset: draft ? { id: draft.id } : {} },
    h('span.drag-handle', { title: 'Drag to set auto-submit priority', 'aria-label': 'Drag to reorder' }, icon('grip')),
    h('div.draft-body',
      field('Song link', url),
      preview,
      h('details', h('summary.muted', { style: { cursor: 'pointer', marginBottom: '10px' } }, 'Fix the title or artist'),
        h('div.form-grid', field('Title', title), field('Artist', artist))),
      field('Note', note),
      h('div.row.between',
        h('div.row', submitBtn, queuedTag, status),
        h('button.btn.ghost.sm', {
          type: 'button',
          onclick: async () => {
            if (current?.id) {
              if (!(await confirmDialog('Delete this draft?', 'It will be removed for good.', 'Delete draft', true))) return;
              try { await api.del(`/drafts/${current.id}`); } catch (e) { return toast(e.message, 'error'); }
            }
            onRemove();
          },
        }, 'Delete'),
      ),
    ),
  );

  let current = draft;
  let saving = Promise.resolve();

  function renderPreview() {
    const t = current?.track;
    if (t) {
      title.placeholder = t.title;
      artist.placeholder = t.artist || 'Unknown artist';
      const shownTitle = title.value.trim() || t.title, shownArtist = artist.value.trim() || t.artist || 'Unknown artist';
      mount(preview, h('div.preview',
        t.artworkUrl ? h('img', { src: t.artworkUrl, alt: '' }) : h('div.disc'),
        h('div', h('div.entry-title', shownTitle), h('div.entry-artist', shownArtist),
          h('div.entry-meta', providerTag(t.provider), t.durationMs ? fmtLength(t.durationMs) : null))));
    } else if (current?.problem && url.value.trim()) {
      mount(preview, h('p.callout.warn', current.problem));
    } else {
      mount(preview);
    }
  }

  function save() {
    saving = saving.then(async () => {
      const body = { url: url.value, note: note.value, title: title.value, artist: artist.value };
      const empty = !Object.values(body).some((x) => x.trim());
      if (!current && empty) return;
      status.textContent = 'Saving…';
      try {
        current = current
          ? await api.patch(`/drafts/${current.id}`, body)
          : await api.post(`/rounds/${r.id}/drafts`, body);
        li.dataset.id = current.id;
        status.textContent = 'Draft saved';
        renderPreview();
        onChange();
      } catch (e) {
        status.textContent = 'Not saved';
        toast(e.message, 'error');
      }
    });
    return saving;
  }
  const saveSoon = debounce(save, 700);
  [url, note, title, artist].forEach((el) => {
    el.addEventListener('input', () => { status.textContent = 'Editing…'; saveSoon(); });
    el.addEventListener('blur', () => save());
  });

  submitBtn.addEventListener('click', async () => {
    submitBtn.disabled = true;
    await save();
    if (!current?.track) {
      toast('Add a working song link first.', 'error');
      submitBtn.disabled = false;
      return;
    }
    try {
      await api.post(`/drafts/${current.id}/submit`);
      toast('Song submitted!');
      go(`#/r/${r.id}`);
    } catch (e) {
      toast(e.message, 'error');
      submitBtn.disabled = false;
    }
  });

  renderPreview();
  return {
    li,
    get draft() { return current; },
    focus: () => url.focus(),
    setQueued: (on) => queuedTag.classList.toggle('hidden', !on),
    setCanSubmit: (on) => {
      submitBtn.classList.toggle('hidden', !on);
      submitBtn.disabled = !current?.track;
    },
  };
}
