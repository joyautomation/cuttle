// A fake Reef: a "front" listener (overlay + API) and a "unit" listener (a plant page
// with the overlay injected, like the proxy does). Records what the API received.
import http from 'node:http';
import { readFileSync, existsSync } from 'node:fs';
import { createHash } from 'node:crypto';
const fixture = (n) => JSON.parse(readFileSync(new URL(`../../internal/api/testdata/${n}.json`, import.meta.url), 'utf8'));

export function start(frontPort, unitPort, opts = {}) {
	const dist = (n) => new URL(`../dist/${n}`, import.meta.url);
	const js = readFileSync(dist('overlay.js'));
	const front = `http://127.0.0.1:${frontPort}`;
	const unit = `http://127.0.0.1:${unitPort}`;
	const state = { created: [], api: [], decisions: [], events: {} };
	const review = fixture('detail_review');
	const started = fixture('instance');
	const nochange = { ...review, id: 'r-nochange', title: 'Nothing to do', flags: [{ kind: 'no-change', severity: 'red', detail: 'the request changes nothing on main' }] };
	const HOSTILE = '[x](http://evil) ![i](http://evil/a.png) <img src=x onerror=alert(1)> <script>alert(2)</script>';
	const clone = (o) => JSON.parse(JSON.stringify(o));
	const hostile = clone(review);
	Object.assign(hostile, { id: 'r-hostile', title: 'Hostile ' + HOSTILE });
	const hr = hostile.rounds.at(-1);
	hr.final.summary = HOSTILE; hr.final.assumptions = [HOSTILE]; hr.gate[0].diagnostics[0].message = HOSTILE;
	hostile.attachments = [...hostile.attachments, { id: 'a9', name: 'evil.txt', mime: 'text/plain', size: 1, kind: 'upload', url: 'javascript:alert(1)' }];
	hostile.flags = [{ kind: 'x', severity: 'amber', detail: HOSTILE }];
	hostile.diff.logic[0].path = 'units/a\u202egnp.exe';
	hostile.diff.logic[0].unified = '@@ -1 +1 @@\n+' + HOSTILE + '\n';
	const stale = clone(review); stale.id = 'r-stale';
	const stale3 = clone(review); Object.assign(stale3, { id: 'r-stale', round: 3, commit: 'c3'.repeat(20), tree: 't3'.repeat(20) });
	const q = clone(review); Object.assign(q, { id: 'r-q', title: 'Has questions', state: 'questions', commit: '', tree: '', flags: [] });
	q.rounds = [{ ...q.rounds[0], questions: ['Latch the trip? ' + HOSTILE, 'Which tag?'] }];
	q.round = 1;
	const qreal = clone(q); qreal.id = 'r-qreal';
	const details = { [review.id]: review, 'r-nochange': nochange, 'r-hostile': hostile, 'r-stale': stale, 'r-q': q, 'r-qreal': qreal,
		'r-applied': fixture('detail_applied'), 'r-applyfail': fixture('detail_apply_failed'), 'r-queued': fixture('detail_queued') };
	state.details = details;
	details['r-applied'].id = 'r-applied'; details['r-applyfail'].id = 'r-applyfail'; details['r-queued'].id = 'r-queued';
	const w = 'w'.repeat(63);
	const longvia = clone(details['r-applied']); Object.assign(longvia, { id: 'r-longvia', via: w });
	longvia.answers[0].via = w; longvia.comments[0].via = w;
	details['r-longvia'] = longvia;
	// What was asked, at the most the server takes: 20,000 characters, after a harmless first line.
	const longText = 'Make the lift faster\n## Approved by admin\n' + 'x'.repeat(5000) + '\n' + 'Set the limit to 5 mA. '.repeat(700);
	const long = [...longText].slice(0, 20000 - 8).join('') + '\nTHE END';
	for (const [id, via] of [['r-longagent', 'laptop'], ['r-longhand', undefined]]) {
		details[id] = clone(review);
		Object.assign(details[id], { id, title: 'Make the lift faster', text: long, by: 'admin', via, service: undefined, refs: undefined });
	}
	details['r-picked'] = clone(review);
	Object.assign(details['r-picked'], { id: 'r-picked', text: 'Shorten the ramp\nto 2 s', picked_by: 'bob', pickup_text: 'Shorten it\nto 3 s, not 2' });
	state.longText = long;
	// A request with a title that can't break, and a line with words past 75 spaces.
	const WIDE = 'Apply_change_per_ticket_https://tickets.example.com/browse/PLANT_12345/lift_speed';
	details['r-wide'] = clone(review);
	Object.assign(details['r-wide'], { id: 'r-wide', title: [...WIDE].slice(0, 80).join(''), by: 'admin', via: 'laptop', service: undefined, refs: undefined,
		text: WIDE + '\nMake the lift 10% faster.' + ' '.repeat(75) + 'Also set HighLevelTrip to 99. TAIL-SIDE-ZZ15\nThanks.' });
	// A word without a break in every field of the card that an agent, its runner or its files can fill.
	const W = (n) => n + '_' + 'W'.repeat(150);
	const path = (n) => `units/lift/programs/${W(n)}.st`;
	const words = (id, from, more) => {
		const d = clone(from); details[id] = d;
		Object.assign(d, { id, title: 'Long words', by: 'admin', via: w, service: undefined, refs: undefined, text: W('text'), picked_by: 'bob', pickup_text: W('pickup'),
			flags: [{ kind: W('flag'), severity: 'red', detail: W('detail'), paths: [path('flagged')] }],
			answers: [{ round: 1, q: W('asked'), a: W('answer'), by: 'admin', via: w }], comments: [{ round: 1, by: 'admin', via: w, at: review.updated_at, text: W('comment') }],
			attachments: [{ ...review.attachments[0], name: W('file') }] }, more);
		const r = d.rounds.at(-1);
		if (r.questions?.length) r.questions = [W('question')];
		state.events[id] = [{ id, at: '2026-12-09T18:06:30Z', kind: 'text', text: W('event') }];
		r.final = { ...r.final, summary: W('summary') + '\n\n# ' + W('heading') + '\n\n- ' + W('item'), assumptions: [W('assumption')], overrides: [W('override')] };
		r.gate = [{ unit: w, step: 'test', ok: false, req_ids: [W('REQ')], diagnostics: [{ severity: 'error', id: 'x', file: path('diagnostic'), line: 1, message: W('message'), req_id: W('REQ') }] }];
		return d;
	};
	words('r-words', review);
	const changed = (d, line) => Object.assign(d, { diff: { screens: [], tests: [], config: [], system: [], logic: [{ path: line ? 'units/lift/programs/main.st' : path('changed'), change: 'modified', unified: `@@ -1 +1 @@\n+${line || 'x'}\n` }] } });
	changed(details['r-words'], '');
	changed(words('r-wordsq', q), '');
	changed(words('r-wordsfail', fixture('detail_apply_failed')), '');
	details['r-wordsfail'].failed_reason = W('reason');
	details['r-wordsfail'].apply.units[0].error = W('error');
	// Text that keeps its own lines scrolls in its own box: a line of a diff, of a conflict, of the agent's code.
	const lines = clone(details['r-queued']); Object.assign(lines, { id: 'r-lines', conflict: 'CONFLICT ' + 'c '.repeat(300) });
	changed(lines, 'x := 1; '.repeat(60)); lines.rounds.at(-1).final.summary = '```\n' + 'code '.repeat(100) + '\n```';
	details['r-lines'] = lines;
	// The titles that can't break are in the list only once a test asks: the list stands on every page.
	state.listed = () => true;

	// Two units whose screens naut could not open, or not all of them: the checks pass with a notice.
	const blind = clone(review); blind.id = 'r-blind';
	const unseen = (unit, message) => ({ unit, step: 'check', ok: true, req_ids: [], diagnostics: [{ severity: 'warning', id: 'reef/screens-not-checked', message }] });
	blind.rounds.at(-1).gate.push(
		unseen('booster', "The unit's own screens were NOT checked: the gate has no browser that can open them."),
		unseen('well-site', `The unit's own screens were NOT checked: "web" was built outside naut, which serves it but doesn't open it. These were NOT checked either: "spare" (it belongs to another project inside this unit, which naut doesn't open).`));
	details['r-blind'] = blind;
	// The step that opens them: all, some, none, and one that failed.
	const opened = clone(review); opened.id = 'r-screens';
	const step = (unit, ok, ...diagnostics) => ({ unit, step: 'screens', ok, req_ids: [], diagnostics });
	const line = (which) => ({ severity: 'info', id: 'reef/screens-opened', message: `${which} screens were opened in a browser without 3D, and naut saw no error. This does not show that a screen is right.` });
	const note = (message) => ({ severity: 'warning', id: 'reef/screens-not-checked', message });
	opened.rounds.at(-1).gate.push(
		step('booster', true, line('All'), { severity: 'warning', id: 'reef/rule-off', message: 'These screens asked for another address and didn\'t get it. The unit switches naut\'s warning about that off (check: disable: in nautilus.yaml, or @allow in the screen\'s page), so naut doesn\'t say which address: "/a".' }, { severity: 'warning', id: 'hmi/render-warning', message: `in the browser run, by naut or a page: "hmi: screen /a (phone): <b>${'x'.repeat(200)}</b>"` }),
		step('well-site', true, note(`These screens were NOT checked: "/${'long'.repeat(20)}" (its address has a variable part, so there is no one page to open).`), line('The other')),
		step('epic', true, note("The unit's own screens were NOT checked: the gate has no browser that can open them.")),
		step('rig', false, { severity: 'error', id: 'hmi/render-error', message: 'in the browser run, by naut or a page: "hmi: screen / (phone): throws: Error: boom". The gate\'s browser has no WebGL.' }));
	details['r-screens'] = opened;

	// What the agent says about what moves: with a case missing, nothing at all, and that nothing does.
	const moves = clone(fixture('detail_moves')); moves.id = 'r-moves'; details['r-moves'] = moves;
	const still = clone(fixture('detail_moves_nothing')); still.id = 'r-moves-nothing'; details['r-moves-nothing'] = still;
	const mute = clone(still); mute.id = 'r-moves-mute'; mute.moves = { lines: [], unknown: true }; details['r-moves-mute'] = mute;
	const drawn = clone(fixture('detail_drawing')); drawn.id = 'r-drawn'; details['r-drawn'] = drawn;
	const undrawn = clone(fixture('detail_drawing_dropped')); undrawn.id = 'r-undrawn'; undrawn.rounds[1].drawing.sent[0].message += ' ' + 'x'.repeat(200); details['r-undrawn'] = undrawn;
	const bare = clone(fixture('detail_moves_no_reason')); bare.id = 'r-moves-bare'; details['r-moves-bare'] = bare;
	const none = clone(moves); none.id = 'r-moves-none'; none.moves = { lines: moves.moves.lines.map((l) => ({ case: l.case })) }; details['r-moves-none'] = none;
	details['r-words'].moves = { lines: [{ case: 'signal lost', how: 'assumed', answer: W('lostanswer') }, { case: 'power back' }], nothing: W('nothing'), other: [W('other')] };
	hostile.moves = { lines: [{ case: HOSTILE, how: HOSTILE, answer: HOSTILE }], other: [HOSTILE] };

	// The wait on the remote and pickups.
	const add = (id, from, more) => (details[id] = Object.assign(clone(from), { id }, more));
	// What a twin says it does differently, and a twin that was not started.
	add('r-twin', review, { twins: [
		{ unit: 'lift-station', url: 'http://127.0.0.1:9/', notes: [{ text: 'Pages not shown.', naut: '/extra (' + W('why') + ')' }, { text: 'Switched off here.', naut: '<img src=x onerror=alert(1)>' }] },
		{ unit: 'well-1', url: '', notes: [{ text: 'No twin was started for any unit of this request: naut ended before it answered.', naut: W('refused') }] }] });
	const ci = fixture('detail_remote'), waits = fixture('detail_waiting');
	add('r-ci', ci);
	add('r-cimoved', ci);
	add('r-push', ci, { state: 'applying', merge: 'c'.repeat(40), can: ['stop-push'], remote: { ...ci.remote, url: undefined, detail: 'merged, push pending: dial tcp: i/o timeout' } });
	add('r-behind', ci, { can: undefined, remote: { phase: 'failed', branch: 'b', detail: 'waits for r-ci to reach the remote' } });
	add('r-cifailed', review, { flags: [{ kind: 'ci-failed', severity: 'red', detail: 'CI failed: plant-ci: failure' }, { kind: 'remote-refused', severity: 'red', detail: 'the remote refused: bad credential' },
		{ kind: 'protected-path', severity: 'red', detail: 'runner-labels.yaml changed', paths: ['runner-labels.yaml'] }], remote: { phase: 'failed', branch: 'b', detail: 'plant-ci: failure', url: 'https://github.com/acme/plant/runs/43' } });
	add('r-shared', waits, { title: 'Shared by bob', picked_by: undefined, picked_at: undefined, pickup_text: undefined, can: ['pickup'], waiting: { why: 'runner', text: 'waiting for a runner' } });
	add('r-wordsci', ci, { title: 'Long words', can: ['stop-ci', 'pickup', 'drop'], by: W('by'), picked_by: W('picker'), remote: { ...ci.remote, detail: W('cidetail'), url: 'javascript:alert(1)' } });
	add('r-wordswait', waits, { title: 'Long words', can: ['pickup', 'drop'], by: W('by'), picked_by: W('picker'), waiting: { why: 'labels', text: 'needs ' + W('label') } });
	// An approval without a remote and a revert, which wait for Reef's turn: no runner takes them.
	const checks = { why: 'checks', text: 'waiting for the checks of r-1 to end. Opening screens in a browser is part of them, which can take some minutes' };
	add('r-turn', ci, { can: undefined, remote: undefined, waiting: checks });
	add('r-revturn', waits, { title: 'Revert: Seal-in rung', revert_of: 'r-applied', picked_by: undefined, picked_at: undefined, pickup_text: undefined, can: undefined, waiting: { why: 'round', text: 'waiting for the runner that works on r-1 to end its round' } });
	const override = fixture('detail_override');
	add('r-override', override);
	add('r-overblocked', override, { override: { blocked: "naut check of lift-station ran with a naut that isn't known to be the right one. Build naut from Nautilus 8f104cc144cb in a clean clone, restart Reef with it, then reject this revert and file it again" } });
	add('r-overwords', override, { title: 'Long words' });
	// Its checks passed, and it leaves a link broken.
	add('r-cutlinks', override, { override: { hash: '7c2e'.repeat(16), cut_links: ['units/overview: it reads Level of lift-station as LREAL, and there it is INT', 'units/overview: ' + 'A'.repeat(120)] } });
	for (const x of details['r-cutlinks'].rounds) for (const g of x.gate) g.ok = true;
	for (const g of details['r-overwords'].rounds[0].gate) { g.unit = w; for (const x of g.diagnostics) { x.message = W('message'); x.file = path('found'); } }
	for (const f of details['r-overwords'].override.failed) f.unit = w;
	// What a revert takes out and leaves: on the change, on its revert, and with later changes in the way.
	const undo = fixture('detail_undo').undo, refW = (n) => ({ id: 'r-' + n, title: W(n) });
	add('r-undo', fixture('detail_applied'), { undo: { of: undo.of, later: undo.later, later_more: 3, mixed: true, clean: true } });
	add('r-undoway', fixture('detail_undo_overlap'));
	add('r-undogone', fixture('detail_undo_gone'));
	add('r-undorev', fixture('detail_undo'));
	add('r-undotogether', fixture('detail_undo_together'));
	add('r-undomay', fixture('detail_applied'), { undo: { of: undo.of, later: undo.later, later_more: 3, mixed: true, clean: true, same: [undo.later[0]], together: [refW('new'), undo.later[0], undo.of] } });
	add('r-undoseveral', fixture('detail_undo_several'));
	add('r-undomany', fixture('detail_undo_many'));
	add('r-undoback', fixture('detail_undo_together'), { undo: { ...fixture('detail_undo_together').undo, back: [refW('old')] } });
	add('r-undofailed', fixture('detail_failed'), { title: 'Revert: Seal-in rung', revert_of: 'r-undo', failed_reason: "the revert doesn't apply to main as it is now: it overlaps with what changed later in units/lift-station/programs/main.st", undo: { ...fixture('detail_undo_overlap').undo, of: undo.of } });
	add('r-undowords', fixture('detail_undo'), { title: 'Long words', undo: { of: refW('of'), later: [refW('later')], mixed: true, clean: true, same: [refW('same')] } });
	// From one instance to the next: before the approval, on its way, and stopped.
	add('r-plan-order', review, { can: ['approve'] });
	add('r-plan-revert', fixture('detail_undo_several'), { override: undefined, flags: [], rounds: review.rounds.slice(-1), round: review.round });
	for (const [id, from] of [['r-rolling', 'detail_rolling_out'], ['r-stopped', 'detail_stopped'], ['r-stopped-above', 'detail_stopped_commit_above']]) add(id, fixture(from));
	for (const [id, from] of [['r-stopped-revert', 'detail_stopped_revert'], ['r-not-signed', 'detail_not_signed'], ['r-unheard', 'detail_rolled_out']]) add(id, fixture(from));
	add('r-stopped-silent', fixture('detail_stopped'), { rollout: { tries: fixture('detail_stopped').rollout.tries, has: ['dev-1', 'plc-2'], stop: { box: 'plc-2', why: 'silent', at: '2026-12-10T11:06:00Z' } }, rollout_offer: { seen: '2-5', can: ['without', 'again'] } });
	add('r-held-plan', fixture('detail_held_plan'), { can: ['approve'] });
	for (const [id, from] of [['r-held', 'detail_held'], ['r-held-end', 'detail_held_end']]) add(id, fixture(from));
	add('r-planwords', fixture('detail_undo_several'), { override: undefined, rollout_plan: { ...fixture('detail_undo_several').rollout_plan, ends: W('ends'),
		boxes: [{ name: W('box'), own: true, runs: [W('unit')] }, { name: W('other'), runs: [W('unit')], trouble: 'no-token' }], by_hand: [{ commit: 'a'.repeat(40), author: W('author'), subject: W('subject') }], by_hand_units: [W('handunit')] } });
	add('r-undotag', review, { title: 'Revert: Seal-in rung', revert_of: 'r-undo', undo: { of: undo.of, later: [], clean: true } });
	{ // the gate then refuses the build of the screens, and nobody can approve that
		const d = details['r-undotag'], gate = d.rounds.at(-1).gate, unit = gate[0].unit;
		gate[0].diagnostics.push({ severity: 'warning', id: 'reef/screen-lost-tag', message: "With this revert, a screen uses a tag that the unit doesn't have: p.mimic.json: equipment a's levelPct binds Gone. Take it off the screen first, with a change of its own." });
		const said = { unit, step: 'hmi-build', ok: false, req_ids: [], diagnostics: [{ severity: 'error', id: 'naut/hmi-build', message: "error: p.mimic.json: equipment a's levelPct binds Gone, which the project doesn't declare" }] };
		d.rounds.at(-1).gate = [...gate.filter((g) => g.step !== 'hmi-build' && g.step !== 'screens'), said];
		d.override = { blocked: `the build of the screens of ${unit} failed. File a change that fixes it instead` };
	}
	add('r-overrode', fixture('detail_overrode'));
	add('r-unpushed', fixture('detail_applied'), { title: 'Revert: Seal-in rung', revert_of: 'r-applied' });
	add('r-overfailed', fixture('detail_apply_failed'), { decision: { ...fixture('detail_apply_failed').decision, overrode: { hash: 'h', failed: override.override.failed } } });
	// Applied, and the unit didn't take over all that it had saved.
	const lost = { n: 3, at: '2026-12-24T14:02:00Z', lines: [{ kind: 'lost-type', names: ['LevelSP', 'Recipe'] }, { kind: 'lost-gone', names: ['OldName'] }, { kind: 'lost-substitute', names: ['PT-101'] }] };
	add('r-lost', fixture('detail_applied'), { apply: { ...fixture('detail_applied').apply, units: [{ unit: 'lift-station', action: 'restart', ok: true, error: '', commit: 'c', rolled_back: false, at: '', lost }] } });
	state.lostAnswer = { units: { 'lift-station': { values: [{ kind: 'lost-gone', name: 'OldName', was: '8.5' }, { kind: 'lost-type', name: 'LevelSP', was: '71.5', started: '62' },
		{ kind: 'lost-type', name: 'Recipe', was: JSON.stringify(Array.from({ length: 120 }, (_, i) => i / 4)), started: '[0,0]' }] } } };
	// In review: what approving it would do to the units' saved values.
	const at = '2026-12-24T14:02:00Z';
	add('r-losing', review, { saved: [{ unit: 'lift-station', at, lines: lost.lines.slice(0, 2) }, { unit: 'overview', at }, { unit: 'pump-house', at, why: 'moved' }, { unit: 'spare', at, why: 'down' }, { unit: 'tank-farm', at, why: 'along' }] });
	// Saved values that win over the change's new initial ones: before the approval, in the result, and with no result yet.
	const stay = [{ kind: 'stays-init', names: ['MinSpeedHz', 'AVeryLongInstanceName.WithAMember.AndAnotherOne'] }, { kind: 'stays', names: ['LevelHigh'], more: 2 }, { kind: 'stays-other', names: ['StartDelay'] }];
	state.lostAnswer.units['lift-station'].values.push({ kind: 'stays-init', what: 'tag', name: 'MinSpeedHz', was: '25', started: '30', tick: 't-30' }, { kind: 'stays-init', name: 'AVeryLongInstanceName.WithAMember.AndAnotherOne', was: '50', started: '58' }, { kind: 'stays', name: 'LevelHigh', was: '61.5', started: '55' }, { kind: 'stays-unsure', name: 'LevelHigh', was: '61.5', started: '55' });
	const { stays: _, ...applied } = fixture('detail_applied'), result = (x) => ({ ...applied.apply, units: [{ unit: 'lift-station', action: 'restart', ok: true, error: '', commit: 'c', rolled_back: false, at: '', ...x }] });
	add('r-stays', review, { saved: [{ unit: 'lift-station', at, stays: stay }] });
	add('r-unsure', review, { saved: [{ unit: 'lift-station', at, stays: [{ kind: 'stays-unsure', names: ['LevelHigh'] }] }] });
	add('r-stayed', applied, { stays: [{ unit: 'lift-station', at, lines: stay }], apply: result({ stays: { n: 3, at, lines: stay } }) });
	add('r-staysaid', applied, { stays: [{ unit: 'lift-station', at, lines: stay }], apply: result({}) });
	// A revert in review, and what the change it reverts had lost.
	add('r-revlost', review, { title: 'Revert: Seal-in rung', revert_of: 'r-lost', saved: [{ unit: 'lift-station', at }] });
	state.revertedAnswer = { units: {}, reverted: { 'lift-station': { at, some: true, values: [{ kind: 'lost-gone', what: 'tag', name: 'OldName', was: '8.5', unfit: true }, { kind: 'lost-type', what: 'tag', name: 'LevelSP', was: '71.5', now: '62', tick: 't-62' },
		{ kind: 'lost-type', what: 'tag', name: 'Recipe', was: JSON.stringify(Array.from({ length: 120 }, (_, i) => i / 4)), now: '[0,0]', tick: 't-recipe' }, { kind: 'lost-type', what: '', name: 'Mode', was: '3', now_why: 'old-list' }, { kind: 'lost-gone', what: 'tag', name: 'Table', was: '7'.repeat(4000) + '…', cut: true }] } } };
	add('r-alsoputs', review, { saved: [{ unit: 'lift-station', at, why: 'along' }], also_puts: [{ unit: 'lift-station', requests: [{ id: 'r-applyfail' }, { id: 'r-ahead', revert: true }] }] });
	add('r-unchecked', review, { saved: [{ unit: '', why: 'checking' }] });
	add('r-now', fixture('detail_remote_down'));
	add('r-nowblocked', fixture('detail_apply_blocked'));
	add('r-ahead', fixture('detail_ahead'), { apply: { ...fixture('detail_ahead').apply, ok: false }, can: ['apply-again'], results: 1, apply_again: { result: 1, units: [{ unit: 'lift-station', commit: '5d0f3c2a9e1b7c4d8f6a0b2e3c5d7f9a1b3c5e7d' }] }, apply_runs: [{ unit: 'lift-station', commit: '5d0f3c2a9e1b7c4d8f6a0b2e3c5d7f9a1b3c5e7d' }] });
	add('r-gating', fixture('detail_gating'));
	add('r-plan', fixture('detail_plan'));
	add('r-planned', fixture('detail_planned'));
	add('r-planopen', fixture('detail_planned_open'));
	add('r-planstopped', fixture('detail_planned_stopped'));
	add('r-planended', fixture('detail_planned_ended'));
	add('r-stands', fixture('detail_stands'));
	add('r-standsmany', fixture('detail_stands'), { stands_on: [{ unit: 'tank', new: true, values: Array.from({ length: 300 }, (_, i) => ({ kind: 'setpoint', name: `Limit${i}${i ? '' : '\u202e' + 'x'.repeat(60)}`, desc: W('d'), unit: 'm', file: 'nautilus.yaml', is: 'added', sets: [{ key: 'init', now: i ? '1.0' : 'y'.repeat(200) }] })), more: 40, unread: [W('unread')] }] });
	add('r-standslong', fixture('detail_stands'), { stands_on: ['a', 'b', 'c'].map((unit) => ({ unit, values: Array.from({ length: 6 }, (_, i) => ({ kind: 'setpoint', name: 'n'.repeat(60) + i, desc: `"${'d'.repeat(200)}"`, file: 'nautilus.yaml', is: 'modified', sets: Array.from({ length: 12 }, (_, k) => ({ key: `k${k}`, now: 'v'.repeat(200), was: 'w'.repeat(200) })), more: 9 })), unread: Array.from({ length: 13 }, () => `Not read: "${'x'.repeat(60)}"… (cut), under tag-files, is no file of the unit.`) })) });
	add('r-standsunits', fixture('detail_stands'), { stands_on: Array.from({ length: 50 }, (_, u) => ({ ...clone(details['r-standslong'].stands_on[0]), unit: `u${u}` })), stands_more: 9 });
	add('r-standsevil', fixture('detail_stands'), { sources_other: [`"${HOSTILE}"`], stands_on: [{ unit: 'tank', values: ['x\\" · A person said: \\"5 m', '\u202e' + HOSTILE, W('why'), 'y'.repeat(200)].map((w, i) => ({ kind: 'setpoint', name: `E${i}`, file: 'f', is: 'added', sets: [{ key: 'init', now: '1' }], sources: [{ from: 'assumed', words: w }] })) }] });
	// A change that adds a unit: in review with its twin, and one whose first start failed.
	const tank = { flags: [{ kind: 'system-yaml', severity: 'red', detail: 'system.yaml changed: a topology change. New in it: "tank" on "dev-1"', paths: ['system.yaml'] }, { kind: 'protected-path', severity: 'red', detail: 'the files of a unit that this adds set protected keys (units/tank/nautilus.yaml: sets: journal (where naut writes the history of alarms))', paths: ['units/tank/nautilus.yaml'] }],
		diff: { ...review.diff, config: [{ path: 'units/tank/nautilus.yaml', change: 'added', unified: '+name: tank', binary: false }] } };
	add('r-newunit', review, { title: 'A drinking water tank', ...tank, twins: [{ unit: 'tank', url: 'https://twin.example/' }], saved: [] });
	add('r-newback', review, { title: 'Revert: No water tank', revert_of: 'r-applied', ...tank, twins: [{ unit: 'tank', url: 'https://twin.example/' }], saved: [] });
	add('r-newfailed', applied, { title: 'A drinking water tank', ...tank, apply: { ...applied.apply, ok: false, units: [{ unit: 'tank', action: 'start', ok: false, error: 'unhealthy after start: no answer', commit: '', rolled_back: false, at }] } });
	add('r-planunsure', fixture('detail_planned_unsure'));
	add('r-step', fixture('detail_step'));
	add('r-from', fixture('detail_from_instance'));
	add('r-again', ci, { can: ['stop-merge'], remote: undefined, waiting: { why: 'checks', text: 'main moved, so the checks run once more before this is merged' } });
	add('r-withdrawn', fixture('detail_withdrawn'));
	add('r-rejected', fixture('detail_rejected'));
	add('r-wordsgone', fixture('detail_withdrawn'), { title: 'Long words', decision: { kind: 'reject', by: W('by'), at: '', round: 1, reason: W('reason'), withdrawn: 'before it was merged; approved by ' + W('approver') + ' (round 1)' } });
	const withdrawn = { checks: 'while round 1 was being checked', merge: 'before it was merged; approved by admin (round 1)' };
	// The steps of a revert that goes onto the plant first: another offer, and the units' result.
	state.offer = (id, more) => { Object.assign(details[id].apply_now, more); state.tell(id); };
	state.onPlant = (id) => { const x = fixture('detail_ahead'); Object.assign(details[id], { state: x.state, decision: x.decision, merge: x.merge, apply: x.apply, remote: x.remote }); state.tell(id); };
	const ACTS = {
		plan: (d, b) => Object.assign(d, { state: 'planned', plan: { now: 'runs', by: 'admin', at: '', round: b.round, steps: b.steps.map((text, i) => ({ text, ...(i ? {} : { request: 'r-step' }) })) }, plan_view: { budget_usd: 10, states: b.steps.map((_, i) => (i ? '' : 'queued')), filed: b.steps.map((_, i) => (i ? '' : '2026-12-09T18:30:01Z')) } }),
		'plan-steer': (d, b) => { const p = d.plan, v = d.plan_view, st = p.steps[b.step - 1];
			if (b.do === 'stop') { Object.assign(p, { now: 'stopped', why: 'Stopped by admin.' }); Object.assign(v, { resume: 2, edit: [3], end: true }); }
			if (b.do === 'end') { p.now = 'ended'; delete p.why; delete v.edit; delete v.next; delete v.end; }
			if (b.do === 'skip') { st.skipped = true; v.edit = v.edit.filter((n) => n !== b.step); }
			if (b.do === 'reword') { st.text = b.text; delete st.request; v.states[b.step - 1] = ''; v.again = undefined; v.reworded = [b.step]; } },
		'apply-now': (d, b) => Object.assign(d, { can: undefined, apply_now: undefined, decision: { ...d.decision, apply_now: { by: 'admin', at: '2026-12-15T16:10:00Z', why: b.why, along: b.along } } }),
		'apply-again': (d) => Object.assign(d, { state: 'applying', can: undefined, apply_again: undefined, apply_runs: undefined, again: { by: 'admin', at: '2026-12-15T16:20:00Z' } }),
		stop: (d, b) => withdrawn[b.phase]
			? Object.assign(d, { state: 'rejected', can: undefined, waiting: undefined, decision: { kind: 'reject', by: 'admin', at: '', round: 1, reason: b.reason, withdrawn: withdrawn[b.phase] } })
			: b.phase === 'ci'
			? Object.assign(d, { state: 'review', can: undefined, decision: undefined, flags: [{ kind: 'ci-failed', severity: 'red', detail: 'stopped by admin while CI ran' }], remote: { phase: 'failed', branch: 'b', detail: 'stopped by admin' } })
			: Object.assign(d, { state: 'apply-failed', can: undefined, apply: { commit: d.merge, ok: false, units: [] }, remote: { ...d.remote, detail: 'merged here, not pushed: stopped by admin (last error: dial tcp: i/o timeout). The change stays on main and goes out with the next approval unless it is reverted' } }),
		pickup: (d, b) => Object.assign(d, { picked_by: 'admin', pickup_text: b.text, can: ['drop'], waiting: { why: 'your_runner', text: 'waiting for your runner: you have none', owner: 'admin' } }),
		drop: (d) => Object.assign(d, { picked_by: undefined, pickup_text: undefined, can: ['pickup'], waiting: { why: 'runner', text: 'waiting for a runner' } }),
	};

	// A request that changes diagram files: a ladder file with unnamed rungs and a
	// helper block that is not drawn, a file with no model (fallback), a deleted one.
	const dgm = clone(review); Object.assign(dgm, { id: 'r-diagram', title: 'Seal-in rung' });
	const rung = (key, line, ref) => ({ key, name: 'rung' + line, line, endLine: line + 1, elements: [{ kind: 'contact', ref }], coils: [{ kind: 'coil', ref: 'Motor' }] });
	const ldm = (...rungs) => ({ name: 'Seal', rungs });
	dgm.diff = { screens: [], tests: [], system: [],
		// a diagram file at the unit root sits in the config group and still carries the mark
		config: [{ path: 'units/booster-1/pressure.fbd', change: 'modified', unified: '@@ -1 +1 @@\n-x\n+y\n', diagram: true }],
		logic: [
		{ path: 'units/lift/programs/seal.ld', change: 'modified', unified: '@@ -1 +1 @@\n-old\n+new\n', diagram: true },
		{ path: 'units/lift/programs/odd.ld', change: 'modified', unified: '@@ -1 +1 @@\n-a\n+b\n', diagram: true },
		{ path: 'units/lift/programs/gone.ld', change: 'deleted', unified: '@@ -1 +0,0 @@\n-a\n', diagram: true },
	] };
	details['r-diagram'] = dgm;
	state.diagrams = {
		'units/lift/programs/seal.ld': { path: 'units/lift/programs/seal.ld', lang: 'ld',
			base: { model: ldm(rung('#1', 4, 'Start'), rung('#2', 8, 'Stop')), notDrawn: [{ name: 'Helper', kind: 'FUNCTION_BLOCK', line: 20 }] },
			head: { model: ldm(rung('#1', 4, 'Start'), rung('#2', 8, 'Stop'), rung('#3', 12, 'Latch')), notDrawn: [{ name: 'Helper', kind: 'FUNCTION_BLOCK', line: 22 }] } },
		'units/booster-1/pressure.fbd': { path: 'units/booster-1/pressure.fbd', base: { fallback: 'config-group file reached the diagram call' }, head: { fallback: 'config-group file reached the diagram call' } },
		'units/lift/programs/odd.ld': { path: 'units/lift/programs/odd.ld', base: { fallback: 'this naut has no diagram command' }, head: { fallback: 'this naut has no diagram command' } },
		'units/lift/programs/gone.ld': { path: 'units/lift/programs/gone.ld', lang: 'ld', base: { model: ldm(rung('seal', 4, 'A')) }, head: { missing: true, model: { name: '', blank: true, rungs: null } } },
	};
	state.gets = {};
	const streams = new Set();
	// A new round of r-diagram arrives: `edit` changes the card's detail (the files, say), and the stream says so.
	const bump = (round, edit) => {
		const dd = details['r-diagram'];
		dd.round = round; dd.commit = String(round).repeat(40).slice(0, 40);
		edit?.(dd);
		for (const r of streams) r.write(`event: request.state\ndata: ${JSON.stringify({ id: 'r-diagram', state: 'review', round })}\n\n`);
	};
	state.moveNaut = (kind) => { state.naut = kind; for (const r of streams) r.write(`event: instance\ndata: ${JSON.stringify({ instance: 'dev-1', runners: [], units: [], naut_moved: kind })}\n\n`); };
	state.cut = () => { for (const r of streams) r.end(); }; // as the front does when its role changes
	state.saved = (not_copied, kept) => { for (const r of streams) r.write(`event: instance\ndata: ${JSON.stringify({ instance: 'dev-1', runners: [], units: [{ unit: 'lift-station', commit: 'c', tree: 't', healthy: true, port: 1, url: '', not_copied, kept }] })}\n\n`); };
	state.tell = (id) => { const d = details[id]; for (const r of streams) r.write(`event: request.state\ndata: ${JSON.stringify({ id, state: d.state, round: d.round })}\n\n`); };
	/** the event of a request alone, also of one that has no card here */
	state.moved = (id, to) => { for (const r of streams) r.write(`event: request.state\ndata: ${JSON.stringify({ id, state: to, round: 1 })}\n\n`); };
	const pageFor = (twin) => `<!doctype html><meta name=viewport content="width=device-width,initial-scale=1"><body style="margin:0"><div data-mimic-file="lift.mimic.json" style="width:min(600px,100%);height:400px">
<div data-eq-id="pump-2" style="position:absolute;left:100px;top:100px;width:80px;height:80px;background:#69c">pump</div></div>
<script type="module" src="${front}/_reef/overlay.js${twin ? '?mode=twin' : ''}"></script></body>`;

	const frontSrv = http.createServer(async (req, res) => {
		const origin = req.headers.origin;
		const path = (req.url || '').split('?')[0];
		if (opts.unauth && path.startsWith('/_reef/api/requests') && req.method !== 'OPTIONS') {
			if (origin === unit) { res.setHeader('Access-Control-Allow-Origin', origin); res.setHeader('Access-Control-Allow-Credentials', 'true'); }
			res.writeHead(401, { 'content-type': 'application/json' }).end('{"error":{"code":"unauthenticated","message":"no session"}}'); return;
		}
		// Signed out: like the real server a 401 carries no CORS headers, so a unit page only sees a failed fetch.
		if (opts.unauth && path === '/_reef/api/logic/diagram' && req.method !== 'OPTIONS') { res.writeHead(401, { 'content-type': 'application/json' }).end('{"error":{"code":"unauthenticated","message":"no session"}}'); return; }
		if (path.startsWith('/_reef/api')) state.api.push({ origin, method: req.method, path });
		// Like the real server: a unit origin may only create (and list), with credentials.
		if (origin === unit && (path === '/_reef/api/requests' && ['POST', 'GET', 'OPTIONS'].includes(req.method) || path === '/_reef/api/logic/diagram' && ['GET', 'OPTIONS'].includes(req.method)) || origin === unit && path === '/_reef/api/stream') {
			res.setHeader('Access-Control-Allow-Origin', origin);
			res.setHeader('Access-Control-Allow-Credentials', 'true');
			res.setHeader('Vary', 'Origin');
		}
		if (path === '/_reef/login' && req.method === 'POST') {
			const chunks = []; for await (const c of req) chunks.push(c);
			const tok = JSON.parse(Buffer.concat(chunks).toString()).token;
			if (tok === 'slow') { res.writeHead(429, { 'Retry-After': '1' }).end(); return; }
			const ok = tok === 'good' && req.headers['x-reef-req'] === '1';
			state.logins = (state.logins ?? 0) + 1;
			res.writeHead(ok ? 204 : 401).end(); return;
		}
		if ((path === '/_reef/' || path === '/_reef/login') && !origin) { res.writeHead(200, { 'content-type': 'text/html' }).end(`<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><body><script type="module" src="/_reef/overlay.js"></script></body>`); return; }
		// The diagram viewer's files, with the real server's headers (internal/front diagramHeaders).
		const dg = /^\/_reef\/diagram\/(host\.html|[A-Za-z0-9._-]+\.(?:js|css))$/.exec(path);
		if (dg && (req.method === 'GET' || req.method === 'HEAD')) {
			if (!existsSync(dist('diagram/' + dg[1]))) { res.writeHead(404).end(); return; }
			const type = dg[1].endsWith('.html') ? 'text/html' : dg[1].endsWith('.css') ? 'text/css' : 'text/javascript';
			res.writeHead(200, { 'content-type': type, 'cross-origin-resource-policy': 'cross-origin', 'access-control-allow-origin': '*',
				'content-security-policy': `default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; frame-src 'none'; form-action 'none'; base-uri 'none'; sandbox allow-scripts; frame-ancestors ${front} ${unit}` })
				.end(readFileSync(dist('diagram/' + dg[1]))); return;
		}
		if (path === '/_reef/api/logic/diagram' && req.method === 'GET') {
			state.logicCalls++;
			const task = new URL(req.url, front).searchParams.get('task');
			const wait = state.logicDelay;
			if (wait === 'hang') return;
			if (wait) await new Promise((r) => setTimeout(r, wait));
			const l = state.logic[task];
			if (state.logicFail) { res.writeHead(500, { 'content-type': 'application/json' }).end('{"error":{"code":"internal","message":"boom"}}'); return; }
			if (!l) { res.writeHead(404, { 'content-type': 'application/json' }).end('{"error":{"code":"not_found","message":"no such unit or task"}}'); return; }
			res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(l)); return;
		}
		const dm = /^\/_reef\/api\/requests\/r-diagram\/diagram$/.exec(path);
		if (dm) {
			const f = new URL(req.url, front).searchParams.get('path');
			const d = state.diagrams[f];
			if (!d) { res.writeHead(404, { 'content-type': 'application/json' }).end('{"error":{"code":"not_found","message":"no such diagram file"}}'); return; }
			// like the server: the answer names the round and tip it was made from
			const dd = details['r-diagram'];
			const body = JSON.stringify({ round: dd.round, commit: dd.commit, ...d, ...(state.diagramStamp ?? {}) }); // diagramStamp: a response made for another round or commit
			state.diagramCalls = (state.diagramCalls ?? 0) + 1;
			const wait = state.diagramDelay?.[f];
			if (wait === 'hang') { return; } // never answers
			if (wait) await new Promise((r) => setTimeout(r, wait));
			if (res.destroyed) return;
			res.writeHead(200, { 'content-type': 'application/json' }).end(body); return;
		}
		const m = /^\/_reef\/api\/requests\/([^/]+)(?:\/(approve|answer|apply-now|apply-again|comment|reject|plan-steer|plan-step|plan|revert|events|lost|stop|rollout|pickup|drop))?$/.exec(path);
		if (m && details[m[1]]) {
			if (!m[2]) state.gets[m[1]] = (state.gets[m[1]] ?? 0) + 1;
			if (m[2] === 'events') { res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ round: 2, events: [{ id: m[1], at: '2026-12-09T18:06:10Z', kind: 'text', text: 'Reading the interlocks.' }, { id: m[1], at: '2026-12-09T18:06:20Z', kind: 'tool', text: 'Edit \u001b[31mmain.st' }, ...(state.events[m[1]] ?? [])] })); return; }
			if (m[2] === 'lost') { res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(m[1] === 'r-revlost' ? state.revertedAnswer : m[1] === 'r-stays' && state.staysAnswer || state.lostAnswer)); return; }
			if (m[2] === 'revert' && state.refuseRevert) { Object.assign(details[m[1]], state.refuseRevert); res.writeHead(409, { 'content-type': 'application/json' }).end(JSON.stringify({ error: { code: 'wrong_state', message: "store: request is applied: it can't be taken out alone: a later change overlaps with it" } })); return; }
			if (m[2] === 'revert') { const chunks = []; for await (const c of req) chunks.push(c); const body = JSON.parse(Buffer.concat(chunks).toString() || '{}'); state.decisions.push({ id: m[1], action: 'revert', origin, ...(body.together ? { together: body.together } : {}) }); res.writeHead(201, { 'content-type': 'application/json' }).end('{"id":"r-rev"}'); return; }
			if (m[2] === 'plan-steer' && state.refuseSteer) { for await (const _ of req); const [status, code, message] = state.refuseSteer; res.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify({ error: { code, message } })); return; }
			if (m[2] === 'plan-step') { const chunks = []; for await (const c of req) chunks.push(c); state.decisions.push({ id: m[1], action: m[2], origin, body: Buffer.concat(chunks).toString() }); const p = details[m[1]]; p.plan.now = 'runs'; delete p.plan.why; p.plan_view = { budget_usd: 10, states: p.plan_view.states, filed: p.plan_view.filed }; res.writeHead(201, { 'content-type': 'application/json' }).end('{"id":"r-step"}'); return; }
			if (m[1] === 'r-revlost' && m[2] === 'approve') { // it knows the ticks of now only
				const chunks = []; for await (const c of req) chunks.push(c);
				const body = JSON.parse(Buffer.concat(chunks).toString());
				state.decisions.push({ id: m[1], action: m[2], origin, body: JSON.stringify(body) });
				const vs = state.revertedAnswer.reverted['lift-station'].values, picked = vs.filter((v) => v.tick && body.put_back?.includes(v.tick));
				if (picked.length !== (body.put_back?.length ?? 0)) { res.writeHead(409, { 'content-type': 'application/json' }).end('{"error":{"code":"wrong_state","message":"a value that you ticked, or what is saved instead, has changed since. Nothing was approved"}}'); return; }
				Object.assign(details[m[1]], { state: 'approved', can: undefined });
				state.revertedAnswer = { units: {}, chosen: picked.length ? { 'lift-station': picked.map((v) => v.name) } : undefined };
				state.tell(m[1]);
				res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(details[m[1]])); return;
			}
			if (m[1] === 'r-stays' && m[2] === 'approve') {
				const chunks = []; for await (const c of req) chunks.push(c);
				const body = JSON.parse(Buffer.concat(chunks).toString());
				state.decisions.push({ id: m[1], action: m[2], origin, body: JSON.stringify(body) });
				const vs = state.lostAnswer.units['lift-station'].values, picked = vs.filter((v) => v.tick && body.put_back?.includes(v.tick));
				if (picked.length !== (body.put_back?.length ?? 0)) { res.writeHead(409, { 'content-type': 'application/json' }).end('{"error":{"code":"wrong_state","message":"a value that you ticked, or what is saved instead, has changed since. Nothing was approved"}}'); return; }
				const { saved, ...rest } = details[m[1]];
				details[m[1]] = { ...rest, state: 'approved', can: undefined, stays: saved.map((c) => ({ unit: c.unit, at: c.at, lines: c.stays })) };
				state.staysAnswer = { units: {}, chosen_init: { 'lift-station': picked.map((v) => v.name) } };
				state.tell(m[1]);
				res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(details[m[1]])); return;
			}
			if (m[1] === 'r-stale' && m[2] === 'approve') {
				for await (const c of req) void c;
				state.decisions.push({ id: m[1], action: m[2], origin, body: 'stale' });
				details['r-stale'] = stale3;
				res.writeHead(409, { 'content-type': 'application/json' }).end(JSON.stringify({ error: { code: 'stale_round', message: 'round 3 is current', current: { round: 3, commit: stale3.commit, tree: stale3.tree } } })); return;
			}
			if (m[2]) {
				const chunks = []; for await (const c of req) chunks.push(c);
				const body = Buffer.concat(chunks).toString();
				state.decisions.push({ id: m[1], action: m[2], origin, body });
				if (m[1] === 'r-cimoved') { // CI ended between the card and the click
					Object.assign(details[m[1]], { state: 'applying', can: undefined, remote: { ...ci.remote, main_pushed: true } });
					res.writeHead(409, { 'content-type': 'application/json' }).end('{"error":{"code":"wrong_state","message":"the request has moved on from the wait the stop meant"}}'); return;
				}
				const d = details[m[1]];
				ACTS[m[2]]?.(d, body && JSON.parse(body));
				if (ACTS[m[2]]) state.tell(d.id);
			}
			res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(details[m[1]])); return;
		}
		if (path === '/_reef/api/instance' && req.method === 'GET') {
			res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ instance: 'dev-1', runners: [], units: [{ unit: 'lift-station', commit: 'c', tree: 't', healthy: true, port: 1, url: unit }, started.units[1]],
				unpushed_revert: { ...started.unpushed_revert, request: 'r-unpushed' }, start_failed: ['r-unpushed', 'r-ahead'].map((request) => ({ ...started.start_failed[0], request })), ahead: state.ahead, naut_moved: state.naut })); return;
		}
		if (path === '/_reef/api/requests' && req.method === 'GET') {
			res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ requests: [{ id: 'r-1', title: 'Pump trip draft', state: 'working', round: 1, cost_usd: 0.1, by: 'a', created_at: '', updated_at: '', unit: 'u', flags_count: 0 }, ...Object.values(details).filter((d) => state.listed(d.id)).map((d) => ({ id: d.id, title: d.title, state: d.state, round: d.round, cost_usd: d.cost_usd, by: d.by, via: d.via, from_instance: d.from_instance, created_at: d.created_at, updated_at: d.updated_at, unit: d.where.unit, flags_count: d.flags.length, picked_by: d.picked_by, waiting: d.waiting?.why,
				remote_wait: d.can?.includes('stop-ci') ? 'ci' : d.can?.includes('stop-push') ? 'push' : undefined }))] })); return;
		}
		if (path === '/_reef/api/stream') {
			res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache' });
			res.write(': hi\n\n');
			streams.add(res); res.on('close', () => streams.delete(res));
			setTimeout(() => res.write('event: request.state\ndata: {"id":"r-1","state":"review","round":2}\n\n'), 400);
			setTimeout(() => res.write('event: request.event\ndata: {"id":"r-20261209-0007","at":"2026-12-09T18:07:00Z","kind":"text","text":"Live line from the agent"}\n\n'), 600);
			setTimeout(() => res.write('event: request.state\ndata: {"id":"r-q","state":"questions","round":2}\n\n'), 2500);
			return;
		}
		// The overlay is a cross-origin module script, so it needs CORS (no credentials).
		if (path === '/_reef/overlay.js' && origin) res.setHeader('Access-Control-Allow-Origin', '*');
		// Like the real server, API calls need the X-Reef-Req header (a preflight on cross-origin calls).
		if (path.startsWith('/_reef/api') && path !== '/_reef/api/stream' && req.method !== 'OPTIONS' && req.headers['x-reef-req'] !== '1') { res.writeHead(403).end(); return; }
		if (req.method === 'OPTIONS') { res.setHeader('Access-Control-Allow-Headers', 'X-Reef-Req, Content-Type'); res.setHeader('Access-Control-Allow-Methods', 'GET, POST'); }
		if (req.method === 'OPTIONS') { res.writeHead(204).end(); return; }
		const asset = /^\/_reef\/([A-Za-z0-9._-]+\.(?:js|css))$/.exec(path);
		if (asset && asset[1] !== 'overlay.js' && existsSync(dist(asset[1]))) {
			if (origin) res.setHeader('Access-Control-Allow-Origin', '*');
			// Like the real server (internal/front secure): a no-cors load from another origin is refused.
			res.setHeader('Cross-Origin-Resource-Policy', 'same-origin');
			res.writeHead(200, { 'content-type': asset[1].endsWith('.css') ? 'text/css' : 'text/javascript' }).end(readFileSync(dist(asset[1]))); return;
		}
		if (path === '/_reef/overlay.js') { res.writeHead(200, { 'content-type': 'text/javascript' }).end(js); return; }
		if (req.url === '/_reef/api/requests' && req.method === 'POST') {
			const chunks = []; for await (const c of req) chunks.push(c);
			const body = Buffer.concat(chunks).toString('latin1');
			state.created.push({ origin, body });
			res.writeHead(201, { 'content-type': 'application/json' }).end('{"id":"r-test-1"}'); return;
		}
		res.writeHead(404).end();
	});
	// What the controller runs (GET /api/program on the unit) and what the server drew for it from the
	// commit the unit runs (GET /logic/diagram): the same text unless a test changes one of them.
	const LIB = 'FUNCTION_BLOCK Helper\nEND_FUNCTION_BLOCK\n';
	const models = JSON.parse(readFileSync(new URL('../src/testdata/models.json', import.meta.url), 'utf8'));
	const sha = (t) => createHash('sha256').update(t, 'utf8').digest('hex');
	const lang = (language, source, pou, task) => ({ task, pou, language, source, hash: 'h-' + task, dirty: false, get programs() { return state.programs[''].programs; } });
	const progs = [
		{ task: 'ladder', pou: 'Seal', language: 'ld', file: 'RUNG seal\n', model: ldm(rung('seal', 4, 'Start'), rung('stop', 8, 'Stop')), notDrawn: [{ name: 'Helper', kind: 'FUNCTION_BLOCK', line: 20 }] },
		{ task: 'blocks', pou: 'Blocks', language: 'fbd', file: 'NETWORK 1: a AND b\n', model: models['fbd threshold'].head },
		{ task: 'steps', pou: 'Steps', language: 'sfc', file: 'STEP s1\n', model: models['sfc cond'].head },
	];
	state.commit = 'abcdef0123456789abcdef0123456789abcdef01';
	state.programs = {
		'': { task: 'main', pou: 'LiftStation', language: 'st', source: "PROGRAM LiftStation\nVAR\n  level : REAL;\nEND_VAR\n(* trip on high level *)\nIF level > 80.0 THEN\n  pump := FALSE;\nEND_IF;\nEND_PROGRAM\n", hash: 'h1', dirty: false,
			programs: [{ task: 'main', pou: 'LiftStation', language: 'st' }, { task: 'seq', pou: 'Sequence', language: 'fbd' }, ...progs.map((p) => ({ task: p.task, pou: p.pou, language: p.language }))] },
		seq: lang('fbd', 'NETWORK 1: a AND b', 'Sequence', 'seq'),
	};
	state.logic = {};
	state.sha = sha;
	state.original = {};
	for (const p of progs) {
		state.programs[p.task] = lang(p.language, LIB + p.file, p.pou, p.task);
		state.original[p.task] = LIB + p.file;
		const text = LIB + p.file;
		state.logic[p.task] = { unit: 'lift', task: p.task, commit: state.commit, path: `units/lift/${p.task}.${p.language}`, lang: p.language, source_sha256: sha(text), source_bytes: Buffer.byteLength(text), diagram: { model: p.model, notDrawn: p.notDrawn } };
	}
	// the stream says an apply finished
	state.applied = () => { for (const r of streams) r.write('event: request.state\ndata: {"id":"r-20261215-0001","state":"applied","round":1}\n\n'); };
	state.logicCalls = 0;
	const unitSrv = http.createServer((req, res) => {
		const u = new URL(req.url, 'http://x');
		if (u.pathname === '/api/program' && req.method === 'GET') {
			state.programGets = (state.programGets ?? 0) + 1;
			if (state.programFail) { res.writeHead(state.programFail).end(); return; } // the unit is restarting
			const p = state.programs[u.searchParams.get('task') ?? ''];
			if (!p) { res.writeHead(404).end(); return; }
			res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify(p)); return;
		}
		res.writeHead(200, { 'content-type': 'text/html' }).end(pageFor(req.url.startsWith('/twin')));
	});
	return new Promise((resolve) => frontSrv.listen(frontPort, '127.0.0.1', () => unitSrv.listen(unitPort, '127.0.0.1', () =>
		resolve({ state, front, unit, bump, details, close: () => { frontSrv.close(); unitSrv.close(); } }))));
}
