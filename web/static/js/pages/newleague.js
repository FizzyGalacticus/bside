import { api } from '../api.js';
import { go } from '../state.js';
import { h, field, check, durationInput, sortable, icon, toast } from '../ui.js';
import { pickIdeas, pickRoundsFromLeague } from './pickers.js';

const DEFAULTS = {
  name: '', description: '', isPublic: false, indefinite: false, submissionsPerUser: 1, pointsPerVoter: 10,
  maxPointsPerSong: 5, submissionSecs: 3 * 86400, votingSecs: 2 * 86400, gapSecs: 0,
  anonymous: true, penalizeNoVote: true, earlyAdvance: true,
  acceptingRequests: true, publicMembers: true, publicStandings: true, publicResults: true, publicComments: false,
};

/** League rules form, shared by "new league" and the league settings tab. */
export function leagueSettingsForm(league = DEFAULTS, { isNew = false } = {}) {
  const name = h('input', { type: 'text', value: league.name, required: true, maxlength: 100, placeholder: 'e.g. Tuesday Night B-Sides' });
  const desc = h('textarea', { maxlength: 5000, placeholder: 'What is this league about? House rules?' }, league.description);
  const num = (v, min, max) => h('input', { type: 'number', min, max, value: String(v), required: true });
  const perUser = num(league.submissionsPerUser, 1, 10);
  const points = num(league.pointsPerVoter, 1, 100);
  const cap = num(league.maxPointsPerSong, 1, 100);
  const sub = durationInput(league.submissionSecs);
  const vote = durationInput(league.votingSecs);
  const gap = durationInput(league.gapSecs, { allowZero: true });
  const pub = check('Public league', league.isPublic, 'Anyone can find it in Discover and look around.');
  const accepting = check('Accept requests to join', league.acceptingRequests,
    'When off, the league still shows up in Discover, but people can only join if a host invites them.');
  const showMembers = check('The players list', league.publicMembers);
  const showStandings = check('Standings', league.publicStandings);
  const showResults = check('Results and playlists of finished rounds', league.publicResults,
    'Also controls whether this league shows up on players\' profile pages for visitors.');
  const showComments = check('Comments on songs', league.publicComments);
  const visibility = h('div.visibility-opts',
    accepting.el,
    h('h4', 'People who aren\'t in the league can see'),
    showMembers.el, showStandings.el, showResults.el, showComments.el);
  const syncVisibility = () => visibility.classList.toggle('hidden', !pub.input.checked);
  pub.input.addEventListener('change', syncVisibility);
  syncVisibility();
  const indefinite = check('Keep it going indefinitely', league.indefinite, 'No final round: hosts add rounds as they go, and end the league whenever they like.');
  const anon = check('Hide who submitted what until results', league.anonymous, 'Names on songs and on "show now" comments appear once voting closes.');
  const penalize = check("Zero out points for players who don't vote", league.penalizeNoVote, 'Their song still shows its votes, but they score nothing for the round.');
  const early = check('Move on automatically when everyone is done', league.earlyAdvance,
    'Starts voting as soon as everyone (except players skipping the round) has submitted, and shows results once every submitter has voted. When off, hosts get a notification and a button to move on early instead.');
  const applyUpcoming = isNew ? null : check(
    'Update rounds that haven\'t started yet',
    false,
    'The windows above are the defaults for new rounds. Check this to also give every upcoming round these submission and voting windows, replacing any custom lengths. Rounds that are open or finished keep their deadlines; use Push back on the round page to change those.',
  );

  const el = h('div',
    h('fieldset', h('legend', 'Basics'),
      field('League name', name),
      field('Theme or description', desc),
      pub.el, visibility, indefinite.el),
    h('fieldset', h('legend', 'Songs and voting'),
      h('div.form-grid',
        field('Songs per player, per round', perUser),
        field('Points each voter hands out', points),
        field('Max points on one song', cap)),
      anon.el, penalize.el),
    h('fieldset', h('legend', 'Timing'),
      h('div.form-grid',
        field('Submission window', sub.el, 'How long players have to pick a song.'),
        field('Listening and voting window', vote.el),
        field('Break between rounds', gap.el, 'Use 0 to start the next round right away.')),
      early.el, applyUpcoming?.el),
  );
  return {
    el,
    values: () => ({
      name: name.value, description: desc.value, isPublic: pub.input.checked, indefinite: indefinite.input.checked,
      submissionsPerUser: Number(perUser.value), pointsPerVoter: Number(points.value), maxPointsPerSong: Number(cap.value),
      submissionSecs: sub.get(), votingSecs: vote.get(), gapSecs: gap.get(),
      anonymous: anon.input.checked, penalizeNoVote: penalize.input.checked, earlyAdvance: early.input.checked,
      applyToUpcoming: applyUpcoming?.input.checked || false,
      acceptingRequests: accepting.input.checked,
      publicMembers: showMembers.input.checked,
      publicStandings: showStandings.input.checked,
      publicResults: showResults.input.checked,
      publicComments: showComments.input.checked,
    }),
  };
}

function roundRow(r = {}) {
  const title = h('input', { type: 'text', placeholder: 'Theme, e.g. Ocean songs', value: r.title || '', maxlength: 120, 'aria-label': 'Round theme' });
  const desc = h('textarea', { placeholder: 'Optional details', maxlength: 5000, 'aria-label': 'Round details' }, r.description || '');
  const li = h('li', { dataset: { id: Math.random().toString(36).slice(2) } },
    h('span.drag-handle', { title: 'Drag to reorder' }, icon('grip')),
    h('div.inputs', title, desc),
    h('button.icon-btn', { type: 'button', 'aria-label': 'Remove round', onclick: () => li.remove() }, icon('x')),
  );
  li.values = () => ({ title: title.value.trim(), description: desc.value.trim() });
  li.isEmpty = () => !title.value.trim() && !desc.value.trim();
  li.fill = (r) => { title.value = r.title || ''; desc.value = r.description || ''; };
  return li;
}

/** Puts rounds into the editor, filling empty rows before adding new ones. */
function addToEditor(list, rounds) {
  const empties = [...list.children].filter((li) => li.isEmpty?.());
  for (const r of rounds) {
    const li = empties.shift();
    if (li) li.fill(r); else list.append(roundRow(r));
  }
}

export function newLeaguePage() {
  const settings = leagueSettingsForm();
  const list = h('ul.round-editor');
  for (let i = 0; i < 3; i++) list.append(roundRow());
  sortable(list);

  async function create(start) {
    const values = settings.values();
    const rows = [...list.children].map((li) => li.values());
    if (!rows.length) return toast('Add at least one round.', 'error');
    const rounds = rows.map((r, i) => ({ title: r.title || `Round ${i + 1}`, description: r.description }));
    try {
      const league = await api.post('/leagues', { ...values, rounds });
      if (start) await api.post(`/leagues/${league.id}/start`, {});
      toast(start ? 'League started. The first round is open!' : 'League created. Invite people, then start it when you\'re ready.');
      go(`#/l/${league.id}${start ? '' : '/members'}`);
    } catch (e) { toast(e.message, 'error'); }
  }

  const form = h('form', { onsubmit: (e) => { e.preventDefault(); create(false); } },
    h('div.grid-2',
      h('div.panel', settings.el),
      h('div.panel',
        h('h2', 'Rounds'),
        h('p.muted', 'Each round has a theme. Drag to change the order; you can edit, add and rearrange upcoming rounds later too.'),
        list,
        h('div.row',
          h('button.btn.sm', { type: 'button', onclick: () => { const li = roundRow(); list.append(li); li.querySelector('input').focus(); } }, 'Add a round'),
          h('button.btn.sm', { type: 'button', onclick: async () => addToEditor(list, await pickIdeas()) }, 'Add from ideas'),
          h('button.btn.sm', { type: 'button', onclick: async () => addToEditor(list, await pickRoundsFromLeague()) }, 'Copy from a league')),
      ),
    ),
    h('div.row', { style: { marginTop: '20px', justifyContent: 'flex-end' } },
      h('button.btn', { type: 'submit' }, 'Create, start later'),
      h('button.btn.primary', { type: 'button', onclick: (e) => { if (e.target.form.reportValidity()) create(true); } }, 'Create and start now'),
    ),
  );

  return h('div',
    h('div.page-head', h('div', h('h1', 'Start a league'), h('p', 'Set the rules and line up some themes. Players join before or during the league.'))),
    form,
  );
}

