import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { movesOf, undoLines, togetherOf, alsoText, atStartText, aheadLines, aheadNotice, awayText, resultHead, againLines, againOf, applyNowOf, gitFixOf, canApprove, overrideOf, overrodeText, diffLines, endedText, gateByReq, remoteText, runnerText, safeHref, sortFlags, STOPS, stopLabel, stopWhat, startLines, followLines, promotedLines, reportedLines, startNotice, lostText, revertedText, savedText, staysSaid, staysText, undoneText, unitOutcome, unitSaid, withdrawal } from './card';
import { stateLabel } from './panel';
import { askedBeside, besideText, drawingLine, drawingNotes, leftOutOf } from './card';
import { changeLines, filedOn, planFiledOn, reportedState, stepsAreYours } from './card';
import type { ReportedChange } from './types';
import { backKey, cutLinksOf, keepTicks, keptValues, linkLines, notCopied, putBackLines, screenNotices, setInitLines, untickedElsewhere } from './card';
import type { ReportedInstance, Detail, InstanceEvent, RemoteGate, Round, UnitApply, UnitStatus } from './types';

const fx = (n: string) => JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/${n}.json`, 'utf8')) as Detail;

describe('questions beside a change', () => {
	const at = (m: number) => `2026-12-09T18:${String(m).padStart(2, '0')}:00Z`;
	/** Round 1 asked beside its change, 18:00 to 18:05; `more` are rounds of 5 min that start 10 min apart. */
	const with_ = (more: Partial<Round>[] = [], f: (d: Detail) => void = () => {}) => {
		const d = fx('detail_review'), one = d.rounds.at(-1)!;
		const round = (n: number, x: Partial<Round>): Round => ({ ...one, n, commit: `c${n}`, questions: [], questions_background: '', started_at: at((n - 1) * 10), ended_at: at((n - 1) * 10 + 5), ...x });
		d.rounds = [round(1, { questions: ['How wide?', 'How deep?'], questions_background: 'About the tank.' }), ...more.map((x, i) => round(i + 2, x))];
		d.answers = []; d.comments = []; d.round = d.rounds.length; f(d);
		return d;
	};
	const comment = (round: number, m: number) => (d: Detail) => void d.comments.push({ round, by: 'admin', at: at(m), text: 'make it blue' });
	const ONE = { round: 1, background: 'About the tank.', questions: ['How wide?', 'How deep?'] };

	it('are shown with the change, before and after the approval', () => {
		for (const state of ['review', 'applied', 'rejected'] as const) expect(askedBeside(with_([], (d) => (d.state = state)))).toEqual({ ...ONE, say: 'Asked in round 1, together with the change.' });
	});
	it('stay after a gate fix, a clean rebase and a restart, with their round', () => {
		for (const kind of ['gate', 'rebase', 'restart']) expect(askedBeside(with_([{ kind }]))).toEqual({ ...ONE, say: 'Asked in round 1.' });
		expect(askedBeside(with_([{ kind: 'gate' }, { kind: 'rebase', agent: 'reef' }]))).toEqual({ ...ONE, say: 'Asked in round 1.' });
	});
	it('stay after a comment that does not answer them, once its round has run', () => {
		expect(askedBeside(with_([{ kind: 'comment' }], comment(1, 7)))).toEqual({ ...ONE, say: 'Asked in round 1, not asked again since your comment.' });
		expect(askedBeside(with_([{ kind: 'gate' }, { kind: 'comment' }], comment(2, 17)))!.say).toContain('not asked again');
		// Its round still runs, or waits: nothing is known yet.
		expect(askedBeside(with_([{ kind: 'comment', commit: '', ended_at: undefined }], comment(1, 7)))!.say).toBe('Asked in round 1.');
		expect(askedBeside(with_([{ kind: 'gate' }], comment(2, 17)))!.say).toBe('Asked in round 1.');
	});
	it('give way to those of a newer round', () => {
		expect(askedBeside(with_([{ questions: ['Which pump?'] }], comment(1, 7)))).toMatchObject({ round: 2, questions: ['Which pump?'], say: expect.stringContaining('together with the change') });
	});
	it('are not those that wait for an answer or were answered', () => {
		expect(askedBeside(fx('detail_questions'))).toBeUndefined();
		expect(askedBeside(with_([], (d) => (d.state = 'questions')))).toBeUndefined();
		expect(askedBeside(with_([{}], (d) => d.answers.push({ round: 1, q: 'How wide?', a: '8 m' })))).toBeUndefined();
		expect(askedBeside(fx('detail_applied'))).toBeUndefined();
	});
	it('came with the change only when their round made one', () => {
		const say = (more: Partial<Round>[], f?: (d: Detail) => void) => askedBeside(with_(more, f))!.say;
		expect(say([{ questions: ['Which?'], commit: 'c1' }])).toBe('Asked in round 2.');
		expect(say([{ commit: '' }, { questions: ['Which?'], commit: 'c1' }])).toBe('Asked in round 3.');
		expect(say([], (d) => (d.rounds[0].commit = d.base))).toBe('Asked in round 1.');
	});
	it('need a change', () => expect(askedBeside(with_([], (d) => (d.rounds[0].commit = '')))).toBeUndefined());
	it('are counted beside Approve', () => {
		const b = askedBeside(with_([{ kind: 'gate' }]))!;
		expect(besideText(b)).toBe('The agent asked 2 questions in round 1: see above.');
		expect(besideText({ ...b, questions: ['One?'] })).toBe('The agent asked 1 question in round 1: see above.');
	});
});

describe('canApprove', () => {
	it('is ok for the review fixture', () => expect(canApprove(fx('detail_review')).ok).toBe(true));
	it('refuses outside review', () => {
		for (const n of ['detail_working', 'detail_applied', 'detail_rejected', 'detail_queued']) expect(canApprove(fx(n)).ok).toBe(false);
	});
	it('refuses a no-change request, with a reason', () => {
		const d = fx('detail_review');
		d.flags.push({ kind: 'no-change', severity: 'red', detail: 'nothing changed' });
		expect(canApprove(d)).toEqual({ ok: false, reason: 'This request changes nothing on main.' });
	});
	it('refuses when the latest gate failed or is empty', () => {
		const d = fx('detail_review');
		d.rounds[d.rounds.length - 1].gate[1].ok = false;
		expect(canApprove(d).reason).toMatch(/did not pass/);
		d.rounds[d.rounds.length - 1].gate = [];
		expect(canApprove(d)).toEqual({ ok: false, reason: 'No checks ran on this round.' });
	});
});

describe('a revert whose checks failed', () => {
	const with_ = (f: (d: Detail) => void) => { const d = fx('detail_override'); f(d); return d; };
	it('says what failed, with the first five findings', () => {
		const o = overrideOf(fx('detail_override'))!;
		expect(o.count).toBe('2 checks failed');
		expect(o.steps).toEqual(['lift-station: naut check, 2 errors', 'lift-station: tests, 4 errors']);
		expect(o.findings).toHaveLength(5);
		expect(o.findings[0]).toBe('lift-station: the channel "sms" of alarm HighLevel isn\'t declared (alarms.yaml)');
		expect(o.more).toBe(1);
		expect(canApprove(fx('detail_override')).ok).toBe(false);
	});
	it('counts one as one', () => {
		const o = overrideOf(with_((d) => { d.override!.failed = [{ unit: '', step: 'reef-check', errors: 1 }]; }))!;
		expect([o.count, ...o.steps]).toEqual(['1 check failed', 'the check of the system, 1 error']);
	});
	it('is only offered when the server does, in review', () => {
		expect(overrideOf(fx('detail_review'))).toBeUndefined();
		expect(overrideOf(with_((d) => { d.state = 'approved'; }))).toBeUndefined();
		expect(overrideOf(with_((d) => { delete d.override; }))).toBeUndefined();
	});
	it('says who approved it so, until it is on the plant and after', () => {
		const d = fx('detail_overrode');
		for (const state of ['approved', 'applying', 'applied', 'merged'] as const) expect(overrodeText({ ...d, state })).toMatch(/^Approved by admin although checks failed \(lift-station: .+, \d errors?.*\)\.$/);
		expect(overrodeText({ ...d, state: 'apply-failed' })).toBeUndefined();
		expect(overrodeText(fx('detail_applied'))).toBeUndefined();
	});
	it('says why nobody can', () => {
		const d = with_((d) => { d.override = { blocked: 'the build of the screens of lift failed. File a change that fixes it instead' }; });
		expect(overrideOf(d)).toBeUndefined();
		expect(canApprove(d).reason).toBe("Can't be approved: the build of the screens of lift failed. File a change that fixes it instead.");
	});
});

describe('sortFlags', () => {
	it('puts red first and keeps order within a group', () => {
		const f = (kind: string, severity: string) => ({ kind, severity, detail: '' });
		expect(sortFlags([f('a', 'amber'), f('b', 'red'), f('c', 'amber'), f('d', 'info')]).map((x) => x.kind)).toEqual(['b', 'a', 'c', 'd']);
	});
});

describe('gateByReq', () => {
	it('groups by requirement id, unattributed last', () => {
		const rows = gateByReq(fx('detail_review').rounds.at(-1)!.gate);
		expect(rows.map((r) => r.req)).toEqual(['REQ-003', 'REQ-014', '']);
		expect(rows[0].diagnostics[0].id).toBe('hmi/wide-on-phone');
		expect(rows[1].results).toEqual([{ unit: 'lift-station', step: 'test', ok: true, text: 'test: passed' }]);
	});
});

describe('screens nobody looked at', () => {
	const message = "The unit's own screens were NOT checked: the gate has no browser that can open them.";
	const seen = (ok: boolean) => {
		const d = fx('detail_review');
		const r = d.rounds.at(-1)!;
		r.gate.push({ unit: 'booster', step: 'check', ok, req_ids: [], diagnostics: [{ severity: 'warning', id: 'reef/screens-not-checked', message }] });
		return r;
	};
	it('are named for the person who approves', () => {
		expect(screenNotices(seen(true))).toEqual([{ unit: 'booster', message }]);
		expect(screenNotices(fx('detail_review').rounds.at(-1))).toEqual([]);
		expect(screenNotices(undefined)).toEqual([]);
	});
	it('take the tick from their check, and only from that', () => {
		const all = gateByReq(seen(true).gate).flatMap((r) => r.results);
		expect(all.filter((x) => x.blind)).toEqual([{ unit: 'booster', step: 'check', ok: true, blind: true, text: 'check, but not the screens' }]);
		expect(gateByReq(seen(false).gate).flatMap((r) => r.results).filter((x) => x.blind)).toEqual([]);
	});
});

describe('a project in a folder of a unit that was not checked', () => {
	const message = 'These projects in folders of the unit were NOT checked: "sub".';
	it('is named at Approve, and takes no tick', () => {
		const r = fx('detail_review').rounds.at(-1)!;
		r.gate.push({ unit: 'booster', step: 'check', ok: true, req_ids: [], diagnostics: [{ severity: 'warning', id: 'reef/project-not-checked', message }] });
		expect(screenNotices(r)).toEqual([{ unit: 'booster', message }]);
		expect(gateByReq(r.gate).flatMap((x) => x.results).filter((x) => x.blind)).toEqual([]);
	});
});

describe('the step that opens screens', () => {
	const note = (message: string) => ({ severity: 'warning' as const, id: 'reef/screens-not-checked', message });
	const opened = { severity: 'info' as const, id: 'reef/screens-opened', message: 'All screens were opened.' };
	const off = { severity: 'warning' as const, id: 'reef/rule-off', message: 'These screens asked for another address.' };
	const step = (name: string, ok: boolean, ...diagnostics: { severity: 'warning' | 'info'; id: string; message: string }[]) => {
		const { text, blind } = gateByReq([{ unit: 'lift', step: name, ok, req_ids: [], diagnostics }])[0].results[0];
		return [text, !!blind];
	};
	it('never says that a screen was checked or passed', () => {
		expect(step('screens', true, opened)).toEqual(['screens: opened in a browser', false]);
		expect(step('screens', true, note('a'), opened)).toEqual(['screens: only some opened', true]);
		expect(step('screens', true, note('a'))).toEqual(['screens: NOT opened', true]);
		expect(step('screens', true)).toEqual(['screens: NOT opened', true]);
		expect(step('screens', true, { severity: 'info', id: 'reef/truncated', message: '3 more findings not shown' })).toEqual(['screens: NOT opened', true]);
		expect(step('screens', true, opened, off)).toEqual(['screens: opened in a browser', false]);
		expect(step('screens', false, opened)).toEqual(['screens: FAILED', false]);
	});
	it('names its unit on every line, since a card has many', () => {
		const about = (name: string) => gateByReq([{ unit: 'lift', step: name, ok: true, req_ids: [], diagnostics: [opened] }])[0].diagnostics[0].about;
		expect(about('screens')).toBe('lift');
		expect(about('check')).toBeUndefined();
	});
	it('stands beside the build', () => {
		expect(step('hmi-build', true)).toEqual(['screens build: passed', false]);
		expect(step('hmi-build', false)).toEqual(['screens build: FAILED', false]);
		const skipped = { severity: 'info' as const, id: 'reef/skipped', message: 'naut hmi build was NOT run' };
		expect(step('hmi-build', false, skipped)).toEqual(['screens build: NOT run', false]);
		expect(step('reef-check', false, skipped, { severity: 'info', id: 'x', message: 'y' })).toEqual(['reef-check: FAILED', false]);
		expect(step('check', true)).toEqual(['check: passed', false]);
	});
	it('brings what the gate did not see to where the person approves', () => {
		const message = 'NOT fully checked: these screens got no WebGL, so their 3D was not drawn: "/3d".';
		expect(screenNotices({ n: 1, gate: [{ unit: 'lift', step: 'screens', ok: true, req_ids: [], diagnostics: [note(message), opened] }] } as unknown as Parameters<typeof screenNotices>[0])).toEqual([{ unit: 'lift', message }]);
	});
	it('gets no tick, for nobody knows whether a screen is right', () => {
		const row = (ok: boolean, ...diagnostics: { severity: 'warning' | 'info'; id: string; message: string }[]) => {
			const { blind, seen } = gateByReq([{ unit: 'lift', step: 'screens', ok, req_ids: [], diagnostics }])[0].results[0];
			return [!!blind, !!seen];
		};
		expect(row(true, opened)).toEqual([false, true]);
		expect(row(true, note('a'), opened)).toEqual([true, false]);
		expect(row(false, opened)).toEqual([false, false]);
		expect(gateByReq([{ unit: 'lift', step: 'check', ok: true, req_ids: [], diagnostics: [] }])[0].results[0].seen).toBeUndefined();
	});
	it('says at Approve that nobody looked, also when the gate gave no reason', () => {
		const at = (ok: boolean, step: string) => { const r = fx('detail_review').rounds.at(-1)!; r.gate.push({ unit: 'lift', step, ok, req_ids: [], diagnostics: [] }); return screenNotices(r); };
		expect(at(true, 'screens')).toEqual([{ unit: 'lift', message: "The unit's own screens were NOT checked, and the gate gave no reason." }]);
		expect(at(false, 'screens')).toEqual([]);
		expect(at(true, 'check')).toEqual([]);
	});
	it('names every notice for the person who approves', () => {
		const r = fx('detail_review').rounds.at(-1)!;
		r.gate.push({ unit: 'lift', step: 'screens', ok: true, req_ids: [], diagnostics: [note('a'), note('b'), opened, off] });
		expect(screenNotices(r)).toEqual([{ unit: 'lift', message: 'a' }, { unit: 'lift', message: 'b' }, { unit: 'lift', message: off.message }]);
	});
});

describe('diffLines', () => {
	it('classifies lines and strips controls', () => {
		expect(diffLines('@@ -1 +1 @@\n-a\n+b‮\n c\n').map((l) => l.t)).toEqual(['hunk', 'del', 'add', 'ctx']);
		expect(diffLines('+b‮')[0].text).toBe('+b');
		expect(diffLines('')).toEqual([]);
	});
});

describe('safeHref', () => {
	it('allows http(s) only', () => {
		expect(safeHref('http://127.0.0.1:18150/')).toBe('http://127.0.0.1:18150/');
		expect(safeHref('javascript:alert(1)')).toBeUndefined();
		expect(safeHref('data:text/html,x')).toBeUndefined();
		expect(safeHref('nope')).toBeUndefined();
	});
});

import { canRevert, clip, mergeEvents, safeFileUrl } from './card';
describe('mergeEvents', () => {
	const e = (at: string, text: string) => ({ id: 'r', at, kind: 'text', text });
	it('dedupes, orders by time and keeps the last N', () => {
		const m = mergeEvents([e('2', 'b'), e('1', 'a')], [e('2', 'b'), e('3', 'c')]);
		expect(m.map((x) => x.text)).toEqual(['a', 'b', 'c']);
		expect(mergeEvents([e('1', 'a'), e('2', 'b'), e('3', 'c')], [], 2).map((x) => x.text)).toEqual(['b', 'c']);
	});
});
describe('canRevert', () => {
	it('is for merged requests only', () => {
		expect(canRevert(fx('detail_applied'))).toBe(true);
		expect(canRevert(fx('detail_apply_failed'))).toBe(true);
		expect(canRevert(fx('detail_review'))).toBe(false);
		expect(canRevert(fx('detail_rejected'))).toBe(false);
	});
});

describe('safeFileUrl', () => {
	it('allows only the cookieless files path', () => {
		expect(safeFileUrl('/_reef/files/r-1/a1/f3a9c1d27e604b1d9a58c3e2b7d40f61')).toBeDefined();
		for (const u of ['javascript:alert(1)', 'http://evil/x', '//evil/x', '/_reef/files/../api/requests', '/other/x', '/_reef/files//x', ''])
			expect(safeFileUrl(u)).toBeUndefined();
	});
});
describe('clip', () => {
	it('caps long lines', () => expect(clip('a'.repeat(500)).length).toBe(401));
});

describe('runnerText', () => {
	const queued = () => { const d = fx('detail_queued'); delete d.last_cut; return d; };
	it('names the runner on a working round', () => {
		expect(runnerText(fx('detail_working'))).toBe('build-box is working on round 1.');
	});
	it('gives the server\'s reason, as one sentence and as text', () => {
		expect(runnerText(fx('detail_waiting'))).toBe('no runner that may take it has the label strong-model.');
		expect(runnerText(fx('detail_personal'))).toBe("waiting for bob's runner: bob has none.");
		const d = queued();
		d.waiting = { why: 'labels_file', text: 'runner-labels.yaml on main is broken: what is "\u202ex"?' };
		expect(runnerText(d)).toBe('runner-labels.yaml on main is broken: what is "x"?');
	});
	it('is plainly queued when it waits for no runner', () => {
		expect(runnerText(queued())).toBeUndefined();
	});
	it('a reason left over from before says nothing once it isn\'t queued', () => {
		expect(runnerText({ ...fx('detail_waiting'), state: 'review' })).toBeUndefined();
	});
	it('says the lease was lost, and by whom, then why it waits', () => {
		const d = queued();
		const waiting = { why: 'runner', text: 'waiting for a runner' };
		d.last_cut = { runner: 'dev-box', round: 2, cut: 'lease-lost', counted: true, started: true, at: 'x' };
		expect(runnerText({ ...d, waiting })).toBe('dev-box went silent on round 2; waiting for a runner.');
		expect(runnerText(d)).toBe('dev-box went silent on round 2; it will run again.');
		d.last_cut = { runner: 'dev-box', round: 2, cut: 'released', counted: false, started: false, at: 'x' };
		expect(runnerText({ ...d, waiting })).toBe('dev-box took round 2 but never started it; waiting for a runner.');
		d.last_cut = { runner: 'dev-box', round: 2, cut: 'revoked', counted: true, started: true, at: 'x' };
		expect(runnerText(d)).toBe('dev-box had its token revoked on round 2; it will run again.');
	});
	it('an approval, a revert and a request in its checks say what they wait for', () => {
		const waiting = { why: 'checks', text: 'waiting for the checks of r-1 to end' };
		expect(runnerText({ ...queued(), state: 'approved', waiting })).toBe('waiting for the checks of r-1 to end.');
		expect(runnerText({ ...queued(), revert_of: 'r-0', waiting })).toBe('waiting for the checks of r-1 to end.');
		expect(runnerText({ ...queued(), state: 'gating', waiting })).toBe('waiting for the checks of r-1 to end.');
		expect(runnerText({ ...queued(), state: 'gating' })).toBeUndefined();
		expect(runnerText({ ...queued(), state: 'approved' })).toBeUndefined();
		expect(runnerText({ ...queued(), revert_of: 'r-0' })).toBeUndefined();
	});
	it('the fixture carries a last cut', () => {
		expect(runnerText(fx('detail_queued'))).toBe('dana-laptop took round 2 but never started it; it will run again.');
	});
});

describe('atStartText', () => {
	it('says whose result it is, and that a failed one was not tried again', () => {
		expect(atStartText({ commit: 'c', ok: true, units: [], at_start: true })).toBe('Reef stopped in the middle of applying this. The result is from its next start, which ran the same commit.');
		expect(atStartText({ commit: 'c', ok: false, units: [], at_start: true })).toContain('It was not tried again after that. If the machine was still starting up');
	});
});

describe('startLines', () => {
	const at = (x: object) => ({ instance: 'a', units: [], runners: [], ...x });
	const v = { request: 'r-4', commit: 'c', why: 'behind', along: [], went_back: [] };
	it('says where the revert is, what ends it, and what went back, on its own card only', () => {
		expect(startLines('r-4', undefined)).toEqual([]);
		expect(startLines('r-3', at({ unpushed_revert: v }))).toEqual([]);
		expect(startLines('r-4', at({ unpushed_revert: v }))).toEqual(["On the plant. The git server doesn't have it: its main is behind. The next approved change takes it to the git server."]);
		const got = startLines('r-4', at({ unpushed_revert: { ...v, why: 'down', along: ['a', 'b', 'c', 'd', 'e', 'f', 'g'], went_back: ['r-5'] } }));
		expect(got[0]).toContain('no answer when Reef started. The next approved change takes it to the git server, together with a, b, c, d, e and 2 more.');
		expect(got[1]).toBe("Not on the plant, because the git server isn't known to have them: r-5.");
	});
	it('says nothing is on the plant that another instance runs', () => {
		const got = startLines('r-4', at({ unpushed_revert: { ...v, elsewhere: [{ unit: 'pump', on: 'plc-2' }] } }))[0];
		expect(got).toMatch(/^Sent to the plant; pump on plc-2 not confirmed\. /);
		expect(got).not.toContain('On the plant');
	});
	it('says what has to be put right before the next approved change can take it there', () => {
		const line = (why: string) => startLines('r-4', at({ unpushed_revert: { ...v, why } }))[0];
		const next = 'next approved change takes it to the git server.';
		expect(line('behind')).toContain('its main is behind. The ' + next);
		expect(line('empty')).toContain('it is empty. The ' + next);
		expect(line('down')).toContain('no answer when Reef started. The ' + next);
		expect(line('diverged')).toContain('changed by hand. First its main has to be put back to a commit that Reef made. Then the ' + next);
		expect(line('refused')).toContain("it refused Reef when Reef started. First Reef's access to it has to be put right: its token, or what that may do. Then the " + next);
	});
	it('says what a unit runs that could not run it', () => {
		const f = { unit: 'tank', commit: '0123456789abcdef', request: 'r-4' };
		expect(startLines('r-3', at({ start_failed: [f] }))).toEqual([]);
		expect(startLines('r-4', at({ start_failed: [f, { ...f, still_has: 'r-3' }, { ...f, commit: '' }] }))).toEqual([
			"tank couldn't run this when Reef started. It runs 0123456789ab, as before.",
			"tank couldn't run this when Reef started. It runs 0123456789ab, as before, and still has the change r-3, which was undone.",
			"tank is down: it couldn't run this when Reef started."]);
		const not = { ...f, not_tried: true }, why = " It didn't take this change, and Reef didn't try it again at its start.";
		expect(startLines('r-4', at({ start_failed: [not, { ...not, still_has: 'r-3' }, { ...not, commit: '' }] }))).toEqual([
			'tank runs 0123456789ab, as before.' + why,
			'tank runs 0123456789ab, as before, and still has the change r-3, which was undone.' + why,
			"tank is down: what it ran before didn't start either." + why]);
		const all = (u: typeof f) => { const n = startNotice(u); return n.before + u.request + n.after; };
		expect([f, not, { ...f, commit: '' }, { ...not, commit: '' }].map(all)).toEqual([
			"tank runs an older version, 0123456789ab, without the change r-4. It couldn't run that change when Reef started.",
			"tank runs an older version, 0123456789ab, without the change r-4. It didn't take that change, and Reef didn't try it again at its start.",
			"tank is down. It couldn't run the change r-4 when Reef started.",
			"tank is down. It couldn't run the change r-4, and what it ran before didn't start."]);
		expect([f, not, { ...f, commit: '' }, { ...not, commit: '' }].map((u) => all({ ...u, request: '' }))).toEqual([
			"tank runs an older version, 0123456789ab. It couldn't run the commit that Reef started on.",
			'tank runs an older version, 0123456789ab. It was not started on the commit that Reef started on.',
			"tank is down. It couldn't run the commit that Reef started on.",
			"tank is down. It was not started on the commit that Reef started on, and what it ran before didn't start."]);
		const unit = { unit: 'tank', commit: f.commit, tree: '', healthy: false, port: 0, url: '' };
		expect(startLines('r-4', at({ start_failed: [f], units: [unit] }))[0]).toContain("as before, but isn't healthy.");
	});
});

describe('staysText', () => {
	const all = [{ kind: 'stays-init', names: ['MinSpeedHz'] }, { kind: 'stays', names: ['LevelSP'], more: 1 }, { kind: 'stays-other', names: ['Delay'] }];
	const values = [{ kind: 'stays-init', name: 'MinSpeedHz', was: '25', started: '30' }, { kind: 'stays', name: 'LevelSP', was: '61.5', started: '55' }];
	it('says which new initial values have no effect, and never who set a value', () => {
		const s = staysText('lift', all, 'before', { values })!;
		expect(s.head).toBe("With this change, 4 new initial values won't take effect on lift: it starts with the saved values.");
		expect(s.lines.map((l) => l.text)).toEqual(['MinSpeedHz stays at 25, still the old initial value. The new initial value is 30.',
			'LevelSP stays at 61.5. The new initial value is 55.', 'And 1 more stays at its saved value.', "Delay doesn't take its new initial value."]);
		expect(s.end).toBe('If lift should run with a new value, enter it at the unit after the change is applied.');
	});
	it('does without the values', () => {
		const s = staysText('lift', all.slice(0, 1), 'after', { values: [], why: 'sign-in' })!;
		expect(s.head).toBe('With this change, 1 new initial value did not take effect on lift: it started with the saved value.');
		expect(s.lines.map((l) => l.text)).toEqual(['MinSpeedHz stayed at the old initial value.', "The values aren't shown here, because lift asks for a sign-in of its own."]);
		expect(staysText('lift', all, 'then', undefined, '2026-12-24T14:02:00Z')!.head).toMatch(/^Said before the approval, .+: with this change, 4 new initial values won't take effect on lift, which starts with the saved values\.$/);
		expect([staysText('lift', undefined, 'before'), staysText('lift', [], 'after')]).toEqual([undefined, undefined]);
	});
	it('gives a long value whole beside the line', () => {
		const s = staysText('lift', [{ kind: 'stays', names: ['A'] }], 'before', { values: [{ kind: 'stays', name: 'A', was: '1'.repeat(300), started: '2' }] })!;
		expect(s.lines[0].whole).toBe(`saved ${'1'.repeat(300)}\nnew initial value 2`);
		expect(s.lines[0].text.length).toBeLessThan(300);
	});
	it('speaks of the start in the result', () => {
		const s = staysText('lift', all, 'after', { values })!;
		expect(s.lines.map((l) => l.text)).toEqual(['MinSpeedHz stayed at 25, still the old initial value. The new initial value is 30.',
			'LevelSP stayed at 61.5. The new initial value is 55.', 'And 1 more stayed at its saved value.', "Delay didn't take its new initial value."]);
	});
	it('claims no new initial value where that is not known', () => {
		const lines = [{ kind: 'stays-unsure', names: ['A'] }];
		const s = staysText('lift', lines, 'before', { values: [{ kind: 'stays-unsure', name: 'A', was: '70', started: '75' }] })!;
		expect(s.head).toBe('lift starts with 1 saved value and not with the initial value of the new version.');
		expect(s.lines.map((l) => l.text)).toEqual(['A starts at 70. The initial value is 75.', "Reef couldn't find out whether this initial value is new."]);
		expect(s.end).toBe('If lift should run with the initial value, enter it at the unit after the change is applied.');
		expect(staysText('lift', lines, 'then')!.head).toBe('Said before the approval: lift starts with 1 saved value and not with the initial value of the new version.');
		const mixed = staysText('lift', [{ kind: 'stays-other', names: ['Delay'] }, { kind: 'stays-unsure', names: ['A'], more: 1 }], 'before')!;
		expect(mixed.lines.map((l) => l.text)).toEqual(["Delay doesn't take its new initial value.", 'A starts at its saved value.', 'And 1 more starts at its saved value.', "Reef couldn't find out which of the last 2 initial values are new."]);
	});
	it('does not repeat what was said of a value that was put back', () => {
		const said = [{ unit: 'lift', at: '', lines: [{ kind: 'stays', names: ['A', 'B'] }, { kind: 'stays-other', names: ['C'] }] }];
		const unit = (x: Partial<UnitApply>) => ({ units: [{ unit: 'lift', ...x }] }) as unknown as Detail['apply'];
		const names = (d: Pick<Detail, 'stays' | 'apply'>, put = {}) => staysSaid(d, put).flatMap((x) => x.lines.flatMap((l) => l.names));
		expect(names({ stays: said })).toEqual(['A', 'B', 'C']);
		expect(names({ stays: said }, { lift: ['A'], other: ['B'] })).toEqual(['B', 'C']);
		expect(names({ stays: said, apply: unit({ put_back: [{ kind: 'put-back', names: ['A', 'C'] }] }) })).toEqual(['B']);
		expect(names({ stays: said, apply: unit({ stays: { n: 1, at: '', lines: [] } }) })).toEqual([]);
		expect(staysText('lift', staysSaid({ stays: said }, { lift: ['A', 'B', 'C'] })[0].lines, 'then')).toBeUndefined();
	});
	it('has a box only before the approval, and the word of the value for what it is now', () => {
		const now = { values: [{ kind: 'stays', what: 'tag', name: 'MinSpeedHz', was: '26', started: '30', tick: 't1' }, { ...values[1], what: 'tag' }] };
		const one = all.slice(0, 1), s = staysText('lift', one, 'before', now)!;
		expect(s.lines[0]).toEqual({ key: backKey('lift', { what: 'tag', name: 'MinSpeedHz' }), tick: 't1', put: 'Start with 30', label: 'Start MinSpeedHz with its new initial value', text: 'MinSpeedHz stays at 26. The new initial value is 30.' });
		expect([s.head, s.end]).toEqual(["With this change, 1 new initial value won't take effect on lift: it starts with the saved value, unless you tick it.", undefined]);
		const some = staysText('lift', all, 'before', now)!;
		expect(some.head).toMatch(/saved values, except what you tick\.$/);
		expect(some.end).toBe('If lift should run with a new value that has no box, enter it at the unit after the change is applied.');
		expect(some.lines.filter((l) => l.tick)).toHaveLength(1);
		expect(staysText('lift', one, 'after', now)!.lines[0].tick).toBeUndefined();
	});
	it('does not say that a value stays that the unit starts anew', () => {
		const said = [{ unit: 'lift', at: '', lines: [{ kind: 'stays', names: ['A', 'B'] }] }];
		const apply = { units: [{ unit: 'lift', set_init: [{ kind: 'put-moved', names: ['A'] }] }] } as unknown as Detail['apply'];
		expect(staysSaid({ stays: said }, {}, { lift: ['A'] })[0].lines[0].names).toEqual(['B']);
		expect(staysSaid({ stays: said, apply }, {})[0].lines[0].names).toEqual(['B']);
	});
	it('leaves the other saved values as they were', () => expect(savedText({ unit: 'lift', stays: all }).mild).toBe(true));
});

describe('savedText', () => {
	const at = '2026-12-24T14:02:00Z';
	const lines = [{ kind: 'lost-type', names: ['LevelSP'] }, { kind: 'lost-gone', names: ['OldName'], more: 2 }];
	it('says what is lost, with the values where it has them', () => {
		const s = savedText({ unit: 'lift', at, lines }, { values: [{ kind: 'lost-type', name: 'LevelSP', was: '71.5', started: '62' }, { kind: 'lost-gone', name: 'OldName', was: '8.5' }] });
		expect(s.head).toBe('Approving this loses 4 saved values of lift.');
		expect(s.at).toMatch(/^Checked with what lift had saved, .+\.$/);
		expect(s.lines.map((l) => l.text)).toEqual(['LevelSP: 71.5 now, would start at 62. Its type changes.',
			'OldName: 8.5 now. The change removes it, or no longer saves it.', 'And 2 more. The change removes them, or no longer saves them.']);
		expect(s.end).toBe('A revert does not bring them back by itself: its card offers the old values to tick where it can. Write them down if they still matter.');
		expect([s.mild, s.left]).toEqual([false, true]);
		const hidden = savedText({ unit: 'lift', at, lines }, { values: [], why: 'sign-in' });
		expect(hidden.lines[0].text).toBe('LevelSP. Its type changes.');
		expect(hidden.lines.at(-1)!.text).toBe("The values aren't shown here, because lift asks for a sign-in of its own.");
		expect(savedText({ unit: 'lift', at, lines }, { values: [], why: 'no-word' }).lines.at(-1)!.text).toBe("The values aren't shown while lift doesn't answer.");
	});
	it('says that everything fits, quietly', () => {
		const s = savedText({ unit: 'lift', at });
		expect(s.head).toMatch(/^The saved values of lift fit this change \(checked .+\)\.$/);
		expect([s.lines, s.end, s.mild, s.left]).toEqual([[], undefined, true, true]);
	});
	it('never passes over what it does not know', () => {
		expect(savedText({ unit: '', why: 'checking' }).head).toBe("Reef hasn't checked yet what this does to the saved values.");
		for (const why of ['moved', 'along', 'down', 'unread', 'ended', 'no-save', 'not-loaded', 'trouble', 'a later reason']) {
			const s = savedText({ unit: 'lift', at, why });
			expect(s.head).toMatch(/^Reef couldn't check what this does to the saved values of lift(: .+)?\.$/);
			expect([s.mild, s.end]).toEqual([false, 'Write down the values that matter before you approve.']);
		}
		const some = savedText({ unit: 'lift', at, lines: [{ kind: 'lost-some' }] });
		expect([some.head, some.lines[0].text]).toEqual(['Approving this loses saved values of lift.', "Some values would be lost. Reef can't say which."]);
	});
	it('says of a unit that is down when its values were written, or that they are an earlier one\'s', () => {
		const down = savedText({ unit: 'lift', at, why: 'down', written: at });
		expect(down.head).toMatch(/^Reef couldn't check what this does to the saved values of lift: it isn't running\. What it has saved, last written .+, is loaded when it starts\.$/);
		const s = savedText({ unit: 'lift', at, why: 'remade', written: at });
		expect(s.head).toBe('lift starts from its initial values if you approve this.');
		expect(s.lines[0].text).toMatch(/^What is saved under that name, last written .+, is from an earlier lift, which was deleted\. /);
		expect([s.mild, s.left]).toEqual([false, false]);
		expect(savedText({ unit: 'lift', at, why: 'remade', runs: true }).lines[0].text).toMatch(/^The lift that runs here was deleted on main, and made again there with other files\. /);
		expect(savedText({ unit: 'lift', at, why: 'remade', written: '0001-01-01T00:00:00Z' }).lines[0].text).toMatch(/^What is saved under that name is from/);
	});
	it('says when a revert helps', () => {
		const gone = { kind: 'lost-gone', names: ['LevelSP'] };
		const s = savedText({ unit: 'lift', at, lines: [gone, { kind: 'lost-no-store' }] });
		expect([s.head, s.lines[1].text]).toEqual(['Approving this loses 1 saved value of lift.', 'With this change the unit saves nothing that Reef keeps: its nautilus.yaml has no retain: section, or one that names another file than retain.json.']);
		expect(s.end).toBe('Reef keeps what was saved. Reverting this change may not bring it back by itself: the card of the revert says whether the unit then starts from its initial values, and offers the old ones to tick.');
		expect(savedText({ unit: 'lift', at, lines: [gone, { kind: 'lost-no-store-unsure' }] }).end).toBeUndefined();
		const f = savedText({ unit: 'lift', at, fresh: true });
		expect([f.head, f.mild, f.lines.length]).toEqual(['lift starts from its initial values if you approve this.', false, 1]);
		expect(f.end).toContain('Write down the values that matter');
	});
	it('folds a long value', () => {
		const was = JSON.stringify(Array(200).fill(7));
		const [l] = savedText({ unit: 'lift', at, lines }, { values: [{ kind: 'lost-type', name: 'LevelSP', was }] }).lines;
		expect(l.text.length).toBeLessThan(260);
		expect(l.whole).toBe(`now ${was}`);
	});
});

describe('what can be put back', () => {
	const v = (name: string, o: object = {}) => ({ kind: 'lost-type', what: 'tag', name, was: '71.5', now: '62', ...o });
	it('has a box for a tick, and says what stays without one', () => {
		const t = revertedText('lift', { values: [v('A', { tick: 't' }), v('B', { unfit: true })] });
		expect(t.head).toBe('The change that this reverts lost 2 saved values of lift. They stay as they are now unless you tick them.');
		const f = revertedText('lift', { fresh: true, at: '2026-12-29T10:00:00Z', values: [v('A', { tick: 't', now: undefined }), v('B', { tick: 'u', now: undefined })] });
		expect(f.head).toBe('The change that this reverts lost 2 saved values of lift. Without a tick lift starts from its initial values, not from these old ones.');
		expect([f.lines[0].text, f.at?.startsWith('The old values are from ')]).toEqual(['A: nothing saved now, was 71.5.', true]);
		// Nothing is saved, and Reef didn't say fresh: the unit is down.
		expect(revertedText('lift', { values: [v('A', { tick: 't', now: undefined })] }).head).toBe('The change that this reverts lost 1 saved value of lift. Without a tick lift starts from its initial value, not from the old one.');
		expect(t.lines[0]).toMatchObject({ tick: 't', put: 'Put 71.5 back', label: 'Put the old value of A back' });
		expect(t.lines[1].tick).toBeUndefined();
		expect(t.lines[1].text).toContain("This revert doesn't take the old value.");
		expect(t.end).toBe('Write down what has no box before you approve if it still matters, and enter it again after the revert.');
		const all = revertedText('lift', { values: [v('A', { tick: 't' })] });
		expect([all.head, all.end]).toEqual(['The change that this reverts lost 1 saved value of lift. It stays as it is now unless you tick it.', undefined]);
	});
	it('has each old value of a name with the change that lost it, and one tick for all', () => {
		const two = { lift: { values: [v('A', { tick: '1', before: 'Whole numbers' }), v('A', { tick: '2', was: '70', before: 'Out with it' })] } };
		const t = revertedText('lift', two.lift, true);
		expect(t.lines.map((l) => l.text)).toEqual(['A: 62 saved now, was 71.5 before “Whole numbers”.', 'A: 62 saved now, was 70 before “Out with it”.', 'Of a name with several old values only one can be put back: ticking one unticks the other.']);
		expect(t.lines[0].key).toBe(t.lines[1].key);
		expect(t.lines[0].label).not.toBe(t.lines[1].label);
		const k = t.lines[0].key!;
		for (const tick of ['1', '2']) expect(keepTicks({ [k]: tick }, two).back).toEqual({ [k]: tick });
		expect(keepTicks({ [k]: '3' }, two).back).toEqual({});
		expect(revertedText('lift', { values: [two.lift.values[0], v('A', { was: '70', unfit: true, before: 'Out with it' })] }).lines).toHaveLength(2);
	});
	it('gives the range that a value is outside of, and doesn\'t say to enter it again', () => {
		const one = (range: object) => revertedText('lift', { values: [v('A', { range })] });
		expect(one({ min: 0, max: 40 }).lines[0].text).toBe("A: 62 saved now, was 71.5. The old value is outside the range that this revert gives it (0 to 40), so it can't be put back, or entered again after the revert.");
		expect(one({ max: 0 }).lines[0].text).toContain('(at most 0)');
		expect(one({ min: 80 }).lines[0].text).toContain('(at least 80)');
		expect([one({ max: 0 }).lines[0].tick, one({ max: 0 }).end]).toEqual([undefined, undefined]);
		expect(revertedText('lift', { values: [v('A', { range: { max: 0 } }), v('B', { tick: 't' })] }).end).toBeUndefined();
		expect(revertedText('lift', { values: [v('A', { range: { max: 0 } }), v('B', { unfit: true })] }).end).toBe('Write the other old value down before you approve if it still matters, and enter it again after the revert.');
	});
	it('never says to enter such a value again beside others', () => {
		const out = v('A', { range: { max: 0 } }), unfit = (name: string) => v(name, { unfit: true }), box = v('B', { tick: 't' });
		const end = (values: ReturnType<typeof v>[], x = {}) => revertedText('lift', { values, ...x }).end;
		expect(end([out, box, unfit('C')])).toBe('Write down the other old value without a box before you approve if it still matters, and enter it again after the revert.');
		expect(end([out, box, unfit('C'), unfit('D')])).toContain('the other old values without a box before you approve if they still matter');
		expect(end([out, box], { more: 2 })).toBe('Not every old value can be ticked or shown in full.');
		expect(end([out, box, unfit('C')], { more: 2 })).toBe('Not every old value can be ticked or shown in full. Write down the other old value without a box before you approve if it still matters, and enter it again after the revert.');
		expect(end([out, unfit('C')], { more: 1 })).toBe("Write down the other old value shown here before you approve if it still matters, and enter it again after the revert. The rest isn't shown.");
		expect(end([out], { more: 1 })).toBe("The rest isn't shown.");
		expect(revertedText('lift', { values: [v('A', { range: { none: true } })] }).lines[0].text).toContain('gives it (no number is in it)');
	});
	it('says why no value has one', () => {
		expect(revertedText('lift', { values: [v('A')], put_why: 'checking' }).lines.at(-1)!.text).toContain('still checking');
		expect(revertedText('lift', { values: [v('A')], put_why: 'unchecked' }).lines.at(-1)!.text).toContain("couldn't check");
	});
	it('keeps a tick only while it is the same one', () => {
		const [a, b, c] = ['A', 'B', 'C'].map((name) => backKey('lift', { what: 'tag', name }));
		const now = { lift: { values: [v('A', { tick: '1' }), v('B', { tick: '9' })] } };
		const t = keepTicks({ [a]: '1', [b]: '2', [c]: '3' }, now);
		expect(t.back).toEqual({ [a]: '1' });
		expect(Object.keys(t.gone)).toEqual([b, c]);
		expect(untickedElsewhere(t.gone, now)).toEqual(["C of lift isn't listed here now, so it isn't ticked any more."]);
	});
	it('keeps the ticks of both lists, and one of a name', () => {
		const k = backKey('lift', { what: 'tag', name: 'A' });
		const inits = { lift: { values: [{ kind: 'stays', what: 'tag', name: 'A', tick: 'i' }, { kind: 'lost-type', name: 'Old' }] } }, lost = { lift: { values: [v('A', { tick: 'o' })] } };
		for (const tick of ['i', 'o']) expect(keepTicks({ [k]: tick }, lost, inits).back).toEqual({ [k]: tick });
		const t = keepTicks({ [k]: 'i' }, {}, {});
		expect([t.back, untickedElsewhere(t.gone, {}, inits)]).toEqual([{}, []]);
		expect(untickedElsewhere(t.gone, {}, {})).toHaveLength(1);
	});
	it('has a line for each thing that can become of a new initial value', () => {
		const kinds = ['put-init', 'put-changed', 'put-moved', 'put-range', 'put-unread', 'put-no-copy', 'put-failed', 'put-no-start', 'put-undone', 'put-left', 'put-refused'];
		const ls = setInitLines({ unit: 'lift', set_init: kinds.map((kind) => ({ kind, names: ['A', 'B'], more: 1 })) } as unknown as UnitApply);
		expect(new Set(ls).size).toBe(kinds.length);
		for (const l of ls) { expect(l).toMatch(/: A, B and 1 more\.$/); expect(l).not.toMatch(/can't say|put back/i); }
	});
	it('has a line for each thing that can become of one', () => {
		const kinds = ['put-back', 'put-changed', 'put-range', 'put-unread', 'put-no-copy', 'put-failed', 'put-no-start', 'put-undone', 'put-left', 'put-refused'];
		const ls = putBackLines({ unit: 'lift', put_back: kinds.map((kind) => ({ kind, names: ['A', 'B'], more: 1 })) } as unknown as UnitApply);
		expect(new Set(ls).size).toBe(kinds.length);
		for (const l of ls) { expect(l).toMatch(/: A, B and 1 more\.$/); expect(l).not.toContain("can't say"); }
	});
});

describe('revertedText', () => {
	const at = '2026-12-20T14:02:00Z';
	const values = [{ kind: 'lost-type', what: 'tag', name: 'LevelSP', was: '71.5', now: '62' }, { kind: 'lost-gone', what: 'tag', name: 'OldName', was: '8.5' }];
	it('gives each value as it is and as it was', () => {
		const t = revertedText('lift', { at, values, more: 2 });
		expect(t.head).toBe("The change that this reverts lost 4 saved values of lift, and the revert doesn't bring them back.");
		expect(t.at).toMatch(/^The old values are from .+, before that change started\.$/);
		expect(t.lines.map((l) => l.text)).toEqual(['LevelSP: 62 saved now, was 71.5.', 'OldName: nothing saved now, was 8.5.', 'And 2 more, not shown here.']);
		expect(t.end).toBe("Write down what is shown here before you approve if it still matters, and enter it again after the revert. The rest isn't shown.");
		expect(revertedText('lift', { values }).end).toBe('Write them down before you approve if they still matter, and enter them again after the revert.');
		expect(revertedText('lift', { values: values.slice(0, 1) }).end).toBe('Write it down before you approve if it still matters, and enter it again after the revert.');
	});
	it('gives only the names where the unit does not show its values', () => {
		const bare = values.map(({ kind, what, name }) => ({ kind, what, name }));
		const t = revertedText('lift', { at, values: bare, why: 'sign-in' });
		expect(t.lines.map((l) => l.text)).toEqual(['LevelSP.', 'OldName.', "The values aren't shown here, because lift asks for a sign-in of its own."]);
		expect(t.end).toBeUndefined();
		expect(revertedText('lift', { at, values: bare, why: 'no-word' }).lines.at(-1)!.text).toBe("The values aren't shown while lift doesn't answer.");
	});
	it('says so when it has no list', () => {
		for (const why of ['trouble', 'unread', 'gone']) expect(revertedText('lift', { values: [], why }).head).toContain('saved values of lift');
		expect(revertedText('', { values: [], why: 'trouble' }).head).toBe("Reef couldn't look up which saved values the change that this reverts lost.");
		expect(revertedText('lift', { values: [], some: true }).head).toBe("The change that this reverts may have lost saved values of lift. Reef can't say which.");
	});
	it('does not say that nothing is saved where it can not tell', () => {
		const [old, down] = ['old-list', 'no-word'].map((now_why) => revertedText('lift', { values: [{ kind: 'lost-type', what: '', name: 'SP', was: '61.5', now_why }] }).lines[0].text);
		expect(old).toBe("SP: was 61.5. Reef can't tell what is saved now, because an older Reef made this list.");
		expect(down).toBe("SP: was 61.5. What is saved now isn't shown while lift doesn't answer.");
		expect(revertedText('lift', { values: [{ kind: 'lost-type', what: '', name: 'SP', was: '1'.repeat(300), now_why: 'old-list' }] }).lines[0].whole).toBe(`was ${'1'.repeat(300)}`);
	});
	it('says that a value is cut', () => {
		const t = revertedText('lift', { values: [{ kind: 'lost-gone', what: 'tag', name: 'A', was: '1'.repeat(4000) + '…', cut: true }] });
		expect(t.lines[0].cut).toBe(true);
		expect(t.end).toContain("The rest isn't shown.");
	});
	it('folds a long value', () => {
		const was = '1'.repeat(300);
		expect(revertedText('lift', { values: [{ kind: 'lost-gone', what: 'tag', name: 'A', was }] }).lines[0]).toMatchObject({ text: `A: nothing saved now, was ${'1'.repeat(200)}….`, whole: `was ${was}\nnothing saved now` });
	});
});

describe('lostText', () => {
	const unit = (lines: { kind: string; names?: string[]; more?: number }[], at = '2026-12-24T14:02:00Z') =>
		({ unit: 'lift', action: 'restart', ok: true, error: '', commit: 'c', rolled_back: false, at: '', lost: { n: 3, at, lines } }) as UnitApply;
	const both = unit([{ kind: 'lost-type', names: ['LevelSP'] }, { kind: 'lost-gone', names: ['OldName'] }]);
	it('gives each value with why, and says that a revert does not help', () => {
		const t = lostText(both, { values: [{ kind: 'lost-type', name: 'LevelSP', was: '71.5', started: '62' }, { kind: 'lost-gone', name: 'OldName', was: '8.5' }] })!;
		expect(t.head).toBe('2 saved values were not taken over by lift.');
		expect(t.at).toMatch(/^They were saved before this version started, .+\.$/);
		expect(t.lines.map((l) => l.text)).toEqual(['LevelSP: was 71.5, started at 62. Its type changed.', 'OldName: was 8.5. This version no longer has it, or no longer saves it.']);
		expect(t.end).toBe('Reverting the change does not bring them back by itself: its card says which ones can be ticked to be put back. Or enter them again.');
	});
	it('gives the names alone while there are no values, and why', () => {
		expect(lostText(both)!.lines.map((l) => l.text)).toEqual(['LevelSP. Its type changed.', 'OldName. This version no longer has it, or no longer saves it.']);
		expect(lostText(both, { values: [], why: 'sign-in' })!.lines.at(-1)!.text).toBe("The old values aren't shown here, because lift asks for a sign-in of its own.");
		expect(lostText(both, { values: [], why: 'no-word' })!.lines.at(-1)!.text).toBe("The old values aren't shown while lift doesn't answer.");
	});
	it('folds a long value, and does not take one kind\'s value for another\'s', () => {
		const was = JSON.stringify(Array(200).fill(7));
		const [a, b] = lostText(both, { values: [{ kind: 'lost-type', name: 'LevelSP', was }, { kind: 'lost-type', name: 'OldName', was: '9' }] })!.lines;
		expect(a.text.length).toBeLessThan(260);
		expect(a.whole).toBe(`was ${was}`);
		expect(b).toEqual({ text: 'OldName. This version no longer has it, or no longer saves it.' });
	});
	it('counts what the list leaves out', () => {
		const t = lostText(unit([{ kind: 'lost-gone', names: ['A'], more: 3 }]))!;
		expect(t.head).toBe('4 saved values were not taken over by lift.');
		expect(t.lines[1].text).toBe('And 3 more. This version no longer has them, or no longer saves them.');
		expect(lostText(unit([{ kind: 'lost-type', names: ['A'], more: 3 }]))!.lines[1].text).toBe('And 3 more. Their type changed.');
	});
	it('says what an ended substitute means, and nothing of a revert', () => {
		const t = lostText(unit([{ kind: 'lost-substitute', names: ['PT-101'] }]))!;
		expect(t.lines[0].text).toBe('The substitute on PT-101 was ended; PT-101 shows its live value again.');
		expect(t.end).toBeUndefined();
	});
	it('says what it does not know', () => {
		expect(lostText(unit([{ kind: 'lost-all' }], '0001-01-01T00:00:00Z'))).toEqual({ head: "Nothing that lift had saved was taken over: the file can't be read.", at: undefined, lines: [],
			end: 'Reverting the change does not bring them back. If they still matter, enter them again.' });
		expect(lostText(unit([{ kind: 'lost-some' }]))!.lines[0].text).toBe("Some values were not taken over. Reef can't say which.");
		const n = lostText(unit([{ kind: 'lost-not-compared' }]))!;
		expect([n.lines[0].text, n.end]).toEqual(["Reef couldn't check whether this version still has every value that was saved.", undefined]);
	});
	it('says that a revert helps when the version saves nothing', () => {
		const t = lostText(unit([{ kind: 'lost-gone', names: ['LevelSP'] }, { kind: 'lost-no-store' }]))!;
		expect(t.head).toBe('1 saved value was not taken over by lift.');
		expect(t.lines[1].text).toBe('This version saves nothing that Reef keeps: its nautilus.yaml has no retain: section, or one that names another file than retain.json.');
		expect(t.end).toBe('Reef keeps what was saved. Reverting this change may not bring it back by itself: the card of the revert says whether the unit then starts from its initial values, and offers the old ones to tick.');
		const u = lostText(unit([{ kind: 'lost-gone', names: ['LevelSP'] }, { kind: 'lost-no-store-unsure' }]))!;
		expect([u.head, u.lines[1].text, u.end]).toEqual([t.head, t.lines[1].text, undefined]);
	});
	it('says what was set aside before this version started', () => {
		const t = lostText(unit([{ kind: 'lost-gone', names: ['LevelSP'], more: 2 }, { kind: 'lost-aside' }]))!;
		expect(t.lines.map((l) => l.text)).toEqual(['LevelSP. It started at its initial value.', 'And 2 more. They started at their initial values.',
			'A version that saves nothing had run before this one, and no result said so. What was saved until then was set aside.']);
	});
	it('says that the values were those of an earlier unit', () => {
		const t = lostText(unit([{ kind: 'lost-gone', names: ['LevelSP'] }, { kind: 'lost-remade' }]))!;
		expect(t.lines.map((l) => l.text)).toEqual(['LevelSP. It started at its initial value.',
			'These are the values of an earlier lift, which was deleted. This one was made again with other files, so it starts from its own initial values.']);
		expect(t.end).toBe('Reef keeps them in a copy. If this unit needs one of them after all, enter it.');
	});
	it('says that the values can be an earlier unit\'s', () => {
		const t = lostText(unit([{ kind: 'lost-untold' }]))!;
		expect(t.head).toBe('lift may run with the values of an earlier lift.');
		expect(t.lines[0].text).toMatch(/So lift runs with what was saved before, which can be that earlier unit's\./);
	});
	it('says that the values could not be put back', () => {
		const t = lostText(unit([{ kind: 'lost-not-back' }]))!;
		expect(t.head).toBe('What lift had saved before a version that failed could not be put back.');
		expect(t.lines).toEqual([{ text: 'Reef was stopped while it put back what lift had saved before a version that failed. It could not finish that: the copy is damaged or can\'t be read, or the values could not be written. Check the setpoints of lift.' }]);
		expect(t.end).toBeUndefined();
		expect(lostText(unit([{ kind: 'lost-gone', names: ['LevelSP'] }, { kind: 'lost-not-back' }]))!.lines).toHaveLength(2);
	});
	it('says again what the result of the version before said', () => {
		const t = lostText({ ...both, lost: { ...both.lost!, lines: [{ kind: 'lost-before', names: ['SP', 'Mode'], more: 1 }] } })!;
		expect(t.head).toBe('Not everything that lift had saved before is there.');
		expect(t.lines).toEqual([{ text: 'The version before this one hadn\'t taken over everything that was saved: SP, Mode, 1 more. Its result said so, and Reef was started again since.' }]);
		expect(t.end).toBeUndefined();
	});
	it('is silent without a list', () => { expect(lostText({ ...both, lost: undefined })).toBeUndefined(); });
});

describe('undoneText', () => {
	const failed = fx('detail_apply_failed').apply!.units[0];
	it('names what people did first, and leaves the rest to be folded', () => {
		const t = undoneText(failed)!;
		expect(t.head).toMatch(/^Everything that lift-station had saved is back as it was on .+, before this version started\.$/);
		expect(t.lines).toEqual(['Substitute values that were ended are active again: PT-101',
			'Phones that were removed get alarm messages again: 1', 'Values that a person entered since are gone: LevelSP']);
		expect(t.rest).toBe('Pump1Starts');
	});
	it('says so when nothing was put back', () => {
		const t = undoneText({ ...failed, undone: { ...failed.undone!, back: false, lines: [{ kind: 'typed', names: ['A', 'B'], more: 3 }, { kind: 'io' }, { kind: 'later' }] } })!;
		expect(t.head).toMatch(/^Nothing was put back: lift-station goes on with what the failed version left\./);
		expect(t.lines).toEqual(['Values that a person entered since: A, B and 3 more', 'I/O settings were made on the running unit since.', 'Other changes.']);
	});
	it('says that the unit started from its initial values', () => {
		const t = undoneText({ ...failed, undone: { ...failed.undone!, back: false, lines: [{ kind: 'from-initial' }, { kind: 'rest', names: ['SP'] }] } })!;
		expect(t.head).toMatch(/^Nothing was put back: lift-station started from its initial values\. Reef keeps a copy of what it had saved on .+\. In it:$/);
		expect([t.lines, t.rest]).toEqual([[], 'SP']);
	});
	it('names what the unit had, not what differs, when it started from its initial values', () => {
		const lines = [{ kind: 'from-initial' }, { kind: 'unshelved', names: ['HH-101'] }, { kind: 'substitute-ended', names: ['PT-101'] }, { kind: 'later' }];
		expect(undoneText({ ...failed, undone: { ...failed.undone!, back: false, lines } })!.lines).toEqual(['Shelved alarms: HH-101', 'Active substitute values: PT-101', 'Other saved state.']);
		expect(undoneText({ ...failed, undone: { ...failed.undone!, back: false, lines: lines.slice(0, 1) } })!.head).toMatch(/had saved on [^:]+(:\d\d)*[^:]*\.$/);
	});
	it('says that the unit runs with what another version saved', () => {
		const lines = [{ kind: 'rest', names: ['X'] }, { kind: 'others-values', names: ['0123456789abcdef'] }, { kind: 'own-differs', names: ['SP', 'Mode'], more: 2 }];
		const t = undoneText({ ...failed, undone: { ...failed.undone!, back: true, lines } })!;
		expect(t.head).toMatch(/^What was saved for lift-station is back as it was on /);
		expect(t.lines).toEqual(['lift-station runs with the values that version 01234567 saved, which ran after the one it went back to. They can be that version\'s initial values. Different from what it had saved itself: SP, Mode and 2 more. Check its setpoints.']);
		expect(t.rest).toBe('X');
		const same = undoneText({ ...failed, undone: { ...failed.undone!, back: true, lines: [{ kind: 'others-values', names: ['0123456789abcdef'] }] } })!;
		expect(same.head).toMatch(/^What was saved for .* is back as it was on .*, before this version started\.$/);
		expect(same.lines).toHaveLength(1);
		const bare = undoneText({ ...failed, undone: { ...failed.undone!, back: false, lines: [{ kind: 'others-values' }, { kind: 'own-differs' }] } })!;
		expect(bare.head).toBe('Nothing was put back for lift-station.');
		expect(bare.lines[0]).toMatch(/that another version saved.+How they differ from what it had saved itself can't be told\./);
	});
	it('tells an edit that is active again from one that is gone', () => {
		const lines = [{ kind: 'io-back' }, { kind: 'io' }, { kind: 'program-back', names: ['main'] }, { kind: 'program', names: ['main'] }, { kind: 'other' }];
		expect(undoneText({ ...failed, undone: { ...failed.undone!, back: true, lines } })!.lines).toEqual(['I/O settings made on the running unit before are active again.', 'I/O settings made on the running unit since are gone.',
			'Program edits made on the running unit before are active again: main', 'Program edits made on the running unit since are gone: main', 'Other saved state changed too.']);
	});
	it('is silent without a list', () => {
		expect(undoneText({ ...failed, undone: undefined })).toBeUndefined();
		expect(undoneText({ ...failed, undone: { back: true, at: '', lines: [] } })).toBeUndefined();
	});
	it('is on the card of a start that failed', () => {
		const unit = { unit: 'lift-station', commit: 'c', tree: '', healthy: true, port: 0, url: '', last_apply: failed };
		const got = startLines('r-4', { instance: 'a', runners: [], units: [unit], start_failed: [{ unit: 'lift-station', commit: 'c', request: 'r-4' }] });
		expect(got[1]).toContain('is back as it was');
		expect(got.at(-1)).toBe('Other values that changed: Pump1Starts');
	});
	it('tells a unit that was not stopped from one that was rolled back', () => {
		expect(unitOutcome(failed)).toBe('failed, rolled back to the previous commit');
		expect(unitOutcome({ ...failed, untouched: true } as UnitApply)).toBe('failed, it was not stopped and runs the previous commit');
		expect(unitOutcome({ ...failed, not_tried: true } as UnitApply)).toBe('failed, it was not started on this and runs the previous commit');
	});
	it('calls a unit unchanged only when the apply did nothing to it and did not fail', () => {
		expect(unitSaid({ ...failed, action: 'none', ok: true, rolled_back: false } as UnitApply)).toBe('unchanged');
		expect(unitSaid({ ...failed, action: 'none', rolled_back: false } as UnitApply)).toBe('none: failed');
		expect(unitSaid({ ...failed, action: 'restart', ok: true, rolled_back: false } as UnitApply)).toBe('restart: ok');
	});
});

describe('remoteText', () => {
	const at = (state: Detail['state'], remote: Partial<RemoteGate>): Detail => ({ ...fx('detail_remote'), state, remote: { phase: 'waiting', branch: 'b', ...remote } });
	it('says where an approved request is', () => {
		expect(remoteText(fx('detail_remote'))).toBe('Approved, waiting for CI. plant-ci: in progress.');
		expect(remoteText(at('approved', {}))).toBe('Approved, waiting for CI.');
		expect(remoteText(at('approved', { phase: 'staged' }))).toBe('Approved. On its way to the remote, for CI.');
		expect(remoteText(at('approved', { phase: 'failed', detail: 'waits for r-1 to reach the remote' }))).toBe('Approved; waits for r-1 to reach the remote.');
	});
	it('speaks of no CI where the git server has none', () => {
		for (const phase of ['staged', 'waiting']) {
			expect(remoteText(at('approved', { phase, no_ci: true }))).toBe('Approved. On its way through the remote, which has no checks of its own.');
		}
		const d = at('approved', { no_ci: true });
		expect(stopLabel(d, STOPS[0])).toBe('Stop waiting for the git server');
		expect(stopLabel(d, STOPS[1])).toBe('Stop the push');
		expect(stopLabel(at('approved', {}), STOPS[0])).toBe('Stop waiting for CI');
	});
	it('says that the push of main is pending, and why', () => {
		expect(remoteText(at('applying', { detail: 'merged, push pending: dial tcp: i/o timeout' }))).toBe('Merged, push pending: dial tcp: i/o timeout.');
		expect(remoteText(at('applying', { detail: 'plant-ci: passed' }))).toBe('Merged. Pushing main to the remote.'); // left from CI
	});
	it('says why a revert waits, wherever it is on its way', () => {
		const detail = 'the git server or its CI gives no answer, so this waits and asks again: dial tcp: i/o timeout';
		expect(remoteText(fx('detail_remote_down'))).toBe(`Approved; ${detail}.`);
		for (const phase of ['failed', 'staged']) expect(remoteText(at('approved', { phase, trouble: 'down', detail }))).toBe(`Approved; ${detail}.`);
	});
	it('is quiet without a remote, once main is pushed, and when it is over', () => {
		expect(remoteText({ ...fx('detail_remote'), remote: undefined })).toBeUndefined();
		expect(remoteText(at('applying', { main_pushed: true }))).toBeUndefined();
		for (const s of ['review', 'applied', 'apply-failed', 'rejected'] as const) expect(remoteText(at(s, { phase: 'failed', detail: 'x' }))).toBeUndefined();
	});
	it('shows the remote\'s words as text', () => {
		expect(remoteText(at('approved', { detail: 'a\u202eb\u001b[31m' }))).not.toMatch(/[\u202e\u001b]/);
	});
});

import { foldText } from './card';
describe('foldText', () => {
	it('leaves a short text whole', () => {
		expect(foldText('Trip pump 2.\nplease')).toEqual({ head: 'Trip pump 2.\nplease', hidden: 0, total: 19 });
		expect(foldText('x'.repeat(600)).hidden).toBe(0);
		expect(foldText('a\n'.repeat(7) + 'a').hidden).toBe(0); // 8 lines
	});
	it('folds at 600 characters or 8 lines, and counts all it leaves out', () => {
		expect(foldText('x'.repeat(601))).toEqual({ head: 'x'.repeat(600), hidden: 1, total: 601 });
		const nine = 'a\n'.repeat(8) + 'evil';
		expect(foldText(nine)).toEqual({ head: 'a\n'.repeat(7) + 'a', hidden: 5, total: 20 });
		// blank lines don't push a line out of sight without a word
		expect(foldText('ok' + '\n'.repeat(500) + 'evil').hidden).toBe(497);
	});
	it('counts by code point and never splits one', () => {
		const f = foldText('😀'.repeat(20000));
		expect([f.hidden, f.total, [...f.head].length]).toEqual([19400, 20000, 600]);
	});
});

import { fileLine } from './card';
describe('fileLine', () => {
	it('says what kind of file, what changed and how much, as plain words', () => {
		const u = '--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-old\n+new\n+newer\n';
		expect(fileLine('screens', { path: 'u/s.html', change: 'modified', unified: u })).toBe('Changed screen u/s.html (2 lines added, 1 removed)');
		expect(fileLine('config', { path: 'u/c.yaml', change: 'added', unified: '--- /dev/null\n+++ b/u/c.yaml\n@@ -0,0 +1 @@\n+a\n' })).toBe('New configuration file u/c.yaml (1 line added, 0 removed)');
		expect(fileLine('logic', { path: 'x.st', change: 'modified', unified: '@@ -1 +1 @@\n-+++x\n+---y\n… (diff cut)\n' })).toBe('Changed logic program x.st (1 line added, 1 removed, diff cut: more is not shown)');
		expect(fileLine('tests', { path: 't', change: 'modified', unified: '' })).toBe('Changed test t (no text change)');
		expect(fileLine('system', { path: 'p.bin', change: 'deleted', unified: '', binary: true })).toBe('Removed system file p.bin (a binary file)');
	});
});

import { titleCut } from './card';
describe('titleCut', () => {
	it('is true only when the title is a strict start of the first line', () => {
		expect(titleCut('Trip P-2 on high', '\n Trip P-2 on high discharge pressure\nmore')).toBe(true);
		expect(titleCut('Trip P-2', 'Trip P-2')).toBe(false);
		expect(titleCut('Other', 'Trip P-2 on high')).toBe(false);
		expect(titleCut('', '')).toBe(false);
	});
});

describe('withdrawal', () => {
	it('names the round in its checks, or the one that was approved', () => {
		expect(withdrawal({ ...fx('detail_gating'), round: 3 })).toMatchObject({ phase: 'checks', round: 3 });
		// a rebase added a round since the approval
		expect(withdrawal({ ...fx('detail_remote'), can: ['stop-merge'], round: 2 })).toMatchObject({ phase: 'merge', round: 1 });
		expect(withdrawal(fx('detail_remote'))).toBeUndefined();
		expect(withdrawal(fx('detail_review'))).toBeUndefined();
	});
	it('the card says who ended a request, and where it was', () => {
		expect(endedText(fx('detail_withdrawn'))).toBe('Withdrawn by ana before it was merged; approved by admin (round 1).');
		expect(endedText(fx('detail_rejected'))).toBe('Rejected by admin.');
		expect(endedText(fx('detail_remote'))).toBeUndefined();
	});
});

describe('a revert that goes onto the plant before its push', () => {
	const lines = (d: Detail) => applyNowOf(d)!.lines;
	it('says why it waits, whatever the state is', () => {
		const d = fx('detail_remote_down'), o = d.apply_now!;
		expect(lines(d)[0]).toBe("Reef can't reach the git server. It keeps trying.");
		o.why = 'diverged'; expect(lines(d)[0]).toBe('Somebody changed main on the git server by hand.');
		o.why = 'refused'; expect(lines(d)[0]).toBe('The git server refuses it.');
		o.why = 'ci-red'; expect(lines(d)[0]).toBe("The git server's own checks failed on it.");
		o.why = 'ci-none'; expect(lines(d)[0]).toBe("The git server's own checks never started.");
		o.why = 'ci-running'; expect(lines(d)[0]).toBe("The git server's own checks take longer than they may, and still run.");
		o.why = undefined; expect(lines(d)[0]).toBe("The git server's own checks are still running. If it takes only commits that its checks passed, it will refuse this one until somebody lets it in.");
		d.remote!.phase = 'staged'; expect(lines(d)[0]).toBe('Reef has no answer from the git server about it yet.');
		d.remote!.no_ci = true;
		expect(lines(d)[0]).toBe('Reef has no answer from the git server about it yet.');
		d.remote!.phase = 'waiting';
		expect(lines(d)[0]).toBe('The git server has no checks of its own. Reef hasn\'t pushed main there yet.');
		d.state = 'applying'; expect(lines(d)[0]).toBe('Reef is still pushing it to the git server.');
	});
	it('tells the change that is undone from what goes along, and counts failed checks', () => {
		const d = fx('detail_remote_down');
		expect(lines(d)).toHaveLength(4);
		d.apply_now!.along = Array.from({ length: 9 }, (_, i) => `r-${i}`); expect(lines(d)[1]).toBe('9 other changes go along. The newest 5 are r-0, r-1, r-2, r-3, r-4. Not every unit runs them now, and all of their units get them with this revert.');
		d.apply_now!.along = [...d.reverts!]; expect(lines(d).join(' ')).not.toMatch(/along/);
		d.apply_now!.along = []; expect(lines(d)).toHaveLength(2);
		d.decision!.overrode = { hash: 'h', failed: [{ unit: 'a', step: 'test', errors: 1 }] };
		expect(lines(d)[1]).toBe('1 check failed on this revert, and the screens were not looked at.');
	});
	it('gives the commands for the git server, with what they do', () => {
		const d = fx('detail_remote_down');
		expect(gitFixOf(d)).toBeUndefined();
		d.git_fix = 'git fetch origin x && git push origin y'; d.remote!.trouble = 'diverged';
		expect(gitFixOf(d)).toEqual({ say: expect.stringMatching(/put it back.*whose 'origin' is this git server.*on a branch of its own:$/), commands: 'git fetch origin x && git push origin y' });
		d.remote!.trouble = 'refused'; expect(gitFixOf(d)!.say).toMatch(/^If main is protected.*whose 'origin' is this git server.*Merging the branch there doesn't do it/);
	});
	it('says that the git server lacks the branch when there are no commands for a main changed by hand', () => {
		const d = fx('detail_ahead_again'), all = () => aheadLines(d)!.lines.join(' ');
		d.again = undefined;
		expect(all()).toMatch(/has to put it back to a commit that Reef made/);
		d.remote!.at_branch = undefined; d.git_fix = undefined;
		expect(all()).toContain("doesn't have the branch that the git commands for this need (reef/r-20261215-0013)");
		expect(all()).not.toMatch(/has to put it back/);
	});
	it('names a unit that is down, and not everything on main', () => {
		const d = fx('detail_remote_down'), o = d.apply_now!;
		o.along = Array.from({ length: 9 }, (_, i) => `r-${i}`); o.starts = ['lift'];
		expect(lines(d).slice(1, -1)).toEqual(["lift doesn't run. It starts with this revert and with everything on main."]);
		o.starts = ['lift', 'tank']; o.named = ['r-3', ...d.reverts!];
		expect(lines(d).slice(1, -1)).toEqual(["lift, tank don't run. They start with this revert and with everything on main.",
			'r-3 goes along. Not every unit runs it now, and all of its units get it with this revert.', expect.stringMatching(/which this undoes/)]);
	});
	it('reads both lists as the server sends them', () => {
		expect(lines(fx('detail_apply_starts')).slice(1, -1)).toEqual(["pump-station doesn't run. It starts with this revert and with everything on main.", expect.stringMatching(/^r-20261212-0003 goes along\. /)]);
	});
	it('offers nothing on another request, and only words on a blocked one', () => {
		expect(applyNowOf(fx('detail_remote'))).toBeUndefined();
		expect(applyNowOf(fx('detail_apply_blocked'))).toMatchObject({ lines: [], blocked: "This can't go onto the plant before the git server has it: r-20261212-0003 is merged and still on its way." });
	});
	it('says that the plant had it first only once it had', () => {
		const d = fx('detail_ahead'), a = d.decision!.apply_now!;
		expect(aheadLines(d)).toMatchObject({ red: true, lines: [expect.stringMatching(/^The plant runs this revert/), expect.anything(), expect.stringMatching(/can't reach/)] });
		expect(remoteText(d)).toBeUndefined();
		d.apply!.ok = false; expect(aheadLines(d)!.lines[0]).toMatch(/^This revert did not go onto every unit/);
		d.remote!.trouble = 'refused'; expect(aheadLines(d)!.lines[2]).toEqual(expect.stringMatching(/^The git server refuses the push: dial tcp: i\/o timeout\. Reef keeps trying: put its token right/));
		d.remote!.detail = 'not on every unit, push pending: no'; expect(aheadLines(d)!.lines[2]).toMatch(/^The git server refuses the push: no\. /);
		d.remote!.detail = 'sent to the plant; lift on b, pump on b not confirmed, push pending: no'; expect(aheadLines(d)!.lines[2]).toMatch(/^The git server refuses the push: no\. /);
		d.remote!.trouble = 'diverged'; expect(aheadLines(d)!.lines[2]).toMatch(/by hand/);
		d.remote!.trouble = undefined; expect(aheadLines(d)!.lines[2]).toBe('Its push comes next.');
		d.state = 'apply-failed'; d.remote!.main_pushed = true;
		expect(aheadLines(d)!.lines[0]).toMatch(/^\w+ sent this to the plant on .*, before its push to the git server was through\. It did not go onto every unit: the result below says which\.$/);
		d.state = 'applied'; d.apply!.ok = true; expect(aheadLines(d)).toMatchObject({ red: false, lines: [expect.stringMatching(/before its push to the git server was through\.$/)] });
		d.remote!.main_pushed = false; expect(aheadLines(d)!.lines[0]).toMatch(/and the git server isn't known to have it\.$/); d.remote!.main_pushed = true;
		delete a.applied_at; expect(aheadLines(d)).toBeUndefined();
		d.state = 'applying'; expect(aheadLines(d)).toBeUndefined();
		d.remote!.main_pushed = false; d.waiting = { why: 'local', text: 'a step failed here' };
		expect(aheadLines(d)!.lines).toEqual([expect.stringMatching(/^admin is putting/), 'a step failed here.']);
		d.state = 'approved'; expect(runnerText(d)).toBeUndefined(); // once is enough
		expect(aheadLines(fx('detail_remote_down'))).toBeUndefined();
	});
	it('says that it goes there once more, also after its push', () => {
		const d = fx('detail_ahead_again');
		expect(aheadLines(d)).toEqual({ red: true, lines: [expect.stringMatching(/^admin is putting this revert on the plant once more \(since /), expect.stringMatching(/nothing else/)] });
		d.waiting = { why: 'local', text: 'a step failed here' }; expect(aheadLines(d)!.lines[1]).toBe('a step failed here.');
		d.remote!.main_pushed = true; expect(aheadLines(d)!.lines).toHaveLength(2);
		d.state = 'apply-failed'; expect(aheadLines(d)!.red).toBe(false);
	});
	it('names what each unit runs before a try again, and the number of the result goes back', () => {
		const d = fx('detail_apply_failed'), o = againOf(d)!;
		expect([o.result, o.head]).toEqual([1, 'Put this change on the plant once more?']);
		expect(o.lines).toEqual(['booster is down.', 'lift-station runs 0c9e8d7f6a5b, without this change.', 'wet-well runs this change.',
			expect.stringMatching(/^A unit that runs it already isn't touched while it is well\./), expect.stringMatching(/isn't checked again\.$/), expect.stringMatching(/^Values that were ticked/)]);
		d.apply_again!.ticked = undefined; d.apply_again!.units = []; d.revert_of = 'r-1';
		expect(againOf(d)!.head).toBe('Put this revert on the plant once more?'); expect(againOf(d)!.lines).toHaveLength(2);
		expect(againOf(d)!.key).not.toBe(o.key); // what the units run has changed: it asks again
		d.apply_again = undefined; expect(againOf(d)).toBeUndefined();
	});
	it('says that an ordinary change goes there once more, and whose result is shown', () => {
		const d = fx('detail_apply_failed');
		expect(againLines(d)).toBeUndefined();
		d.state = 'applying'; expect(againLines(d)).toBeUndefined(); // its first apply
		d.again = { by: 'ben', at: '2026-12-15T16:20:00Z' };
		expect(againLines(d)).toEqual([expect.stringMatching(/^ben is putting this change on the plant once more \(since /), 'The result below is from the try before.']);
		expect(aheadLines(d)).toBeUndefined();
		d.state = 'apply-failed'; expect(againLines(d)).toBeUndefined();
		expect(againLines(fx('detail_ahead_again'))).toBeUndefined(); // aheadLines has it
	});
	it('says that it waits, and not that it goes, when another request holds it up', () => {
		const d = fx('detail_remote_down');
		d.apply_now = undefined; d.decision!.apply_now = { by: 'admin', at: '2026-12-15T16:10:00Z', why: 'down' };
		d.waiting = { why: 'held', text: 'it waits until the git server has r-1, which is merged' };
		expect(aheadLines(d)).toEqual({ red: false, lines: [expect.stringMatching(/^admin sent this revert to the plant on .*, but it isn't on its way there: it waits until the git server has r-1, which is merged\.$/)] });
		expect([runnerText(d), remoteText(d)]).toEqual([undefined, undefined]); // once is enough
	});
	it('has a line for the whole plant', () => {
		const a = { request: 'r-1', by: 'ana', at: '2026-12-15T16:10:00Z' }, all = (x: object) => { const n = aheadNotice({ ...a, ...x }); return n.before + a.request + n.after; };
		expect(all({})).toMatch(/^ana is putting the revert r-1 on the plant/);
		expect(all({ applied_at: a.at, ok: true })).toMatch(/^The plant runs the revert r-1, which/);
		expect(all({ applied_at: a.at })).toMatch(/^The revert r-1 did not go onto every unit/);
		expect(all({ applied_at: a.at, again: { by: 'ben', at: a.at } })).toMatch(/^ben is putting the revert r-1 on the plant once more/);
	});
});

it('does not say there is no copy of the saved values when it only cannot be read', () => {
	const words = notCopied({ why: 'too_big', unread: true });
	expect(words).toMatch(/can't be read now/);
	expect(words).not.toMatch(/initial values/);
});

it('says that a damaged file of saved values is damaged, and what heals it', () => {
	const words = notCopied({ why: 'damaged', copy: '2026-10-05T12:00:05Z' });
	expect(words).toMatch(/is damaged.*keeps the last good copy, written .*next start.*Setting any value.*whole file again/);
	expect(words).not.toMatch(/disk/);
});

it('says before approval that a unit over the cap is not restarted', () => {
	const s = savedText({ unit: 'lift', why: 'over-cap' });
	expect(s.head).toMatch(/^The saved values of lift are over 16 MiB.*won't restart lift.*unless it already fails its health check/);
	expect(s.mild).toBe(false);
});

it('does not say a unit went on initial values when the copy only could not be looked at', () => {
	const words = keptValues({ file: 'exports/c-1/units/lift/retain.json', size: 17000000, at: '2026-10-05T12:00:05Z', started: true, unread: true });
	expect(words).toMatch(/a copy that Reef could not look at/);
	expect(words).not.toMatch(/initial values/);
});

it('says nothing of a start before there was one', () => {
	const words = keptValues({ file: 'exports/c-1/units/lift/retain.json', size: 17000000, at: '2026-10-05T12:00:05Z' });
	expect(words).not.toMatch(/start|initial values|copy written/);
	expect(words).toContain('exports/c-1/units/lift/retain.json');
});

describe('alsoText', () => {
	it('names the change or the revert that a unit did not take, and cuts a long list', () => {
		expect(alsoText({ unit: 'lift', requests: [{ id: 'r-1' }] })).toEqual({ pre: 'Approving this also puts ', items: [{ word: 'the change ', id: 'r-1' }], more: 0, post: " on lift, which didn't take it." });
		const t = alsoText({ unit: 'lift', requests: [{ id: 'r-2', revert: true }, ...Array.from({ length: 6 }, (_, i) => ({ id: 'r-c' + i }))] });
		expect(t.items.map((i) => i.word + i.id).slice(0, 2)).toEqual(['the revert r-2', 'the change r-c0']);
		expect([t.items.length, t.more, t.post]).toEqual([5, 2, " on lift, which didn't take them."]);
	});
});

import { runsNow } from './card';
describe('runsNow', () => {
	const units = (...u: { unit: string; ok: boolean }[]) => u as unknown as UnitApply[];
	const d = (over: Partial<Detail> = {}) => ({ id: 'r-4', apply: { commit: 'm', ok: false, units: units({ unit: 'tank', ok: false }, { unit: 'pump', ok: false }, { unit: 'sim', ok: true }) },
		apply_runs: [{ unit: 'tank', commit: '0123456789abcdef' }, { unit: 'pump' }, { unit: 'sim', commit: 'fedcba9876543210' }], ...over }) as unknown as Detail;
	it('names what a unit that did not take the change runs, and says down without a version', () => {
		expect(runsNow(d(), 'tank')).toBe('tank runs 0123456789ab, without this change.');
		expect(runsNow(d(), 'pump')).toBe('pump is down now.');
		expect(runsNow(d({ revert_of: 'r-1' }), 'tank')).toBe('tank runs 0123456789ab, without this revert.');
	});
	it('says nothing of a unit that took it, or without word of what runs', () => {
		expect(runsNow(d(), 'sim')).toBeUndefined();
		expect(runsNow(d({ apply_runs: undefined }), 'tank')).toBeUndefined();
		expect(runsNow(d({ apply_runs: [{ unit: 'tank', commit: 'aa', has: true }] }), 'tank')).toBeUndefined();
	});
	it('says it of a unit that is not healthy', () => {
		const told = { instance: 'a', runners: [], units: [{ unit: 'tank', healthy: false }, { unit: 'pump', healthy: false }] } as unknown as InstanceEvent;
		expect(runsNow(d(), 'tank', told)).toBe("tank runs 0123456789ab, without this change, but isn't healthy.");
		expect(runsNow(d(), 'pump', told)).toBe('pump is down now.');
	});
	it("leaves the unit to the last start's own words where it has some", () => {
		const told = { instance: 'a', runners: [], units: [], start_failed: [{ unit: 'tank', commit: 'c', request: 'r-4' }] };
		expect(runsNow(d(), 'tank', told)).toBeUndefined();
		expect(runsNow(d(), 'pump', told)).toBe('pump is down now.');
	});
});

describe('units that another instance runs', () => {
	const away = [{ unit: 'pump', on: 'plc-2' }];
	const apply = { commit: 'c', ok: true, units: [] };
	const some = { ...apply, units: [{ unit: 'lift', action: 'none', ok: true } as never] };
	it('reads as before without a list', () => {
		expect(resultHead(some)).toEqual({ tone: 'ok', text: 'Applied to every unit.' });
		expect(resultHead({ ...apply, ok: false }).text).toBe('Not applied to any unit.');
	});
	it('never says applied when none of the change is here', () => {
		expect(resultHead({ ...apply, elsewhere: away, none_here: true })).toEqual({ tone: 'notice', text: 'Merged; pump on plc-2 not confirmed.' });
	});
	it('says applied here, and names the rest', () => {
		expect(resultHead({ ...apply, elsewhere: away })).toEqual({ tone: 'notice', text: 'Applied here; pump on plc-2 not confirmed.' });
		expect(resultHead({ ...apply, ok: false, units: [{} as never], elsewhere: away }).text).toBe('Applying failed on at least one unit; pump on plc-2 not confirmed.');
	});
	it('says first who can run a change whose push ended after its go-ahead', () => {
		const a = { ...apply, ok: false, elsewhere: away }, g = { phase: 'waiting', branch: 'b', announced: true, detail: 'Other instances can run this change already (pump on plc-2 not confirmed): x' };
		expect(resultHead(a, 'unconfirmed', g)).toEqual({ tone: 'notice', text: `${g.detail}.`, whole: true });
		expect(resultHead(a, 'unconfirmed', { ...g, main_pushed: true })).toEqual({ tone: 'notice', text: 'Merged; pump on plc-2 not confirmed.' });
		expect(resultHead({ ...a, unassigned: ['tank'] }, 'unconfirmed', g).text).toBe(`${g.detail}. No instance ran tank when this was merged.`);
		expect(resultHead({ ...a, unassigned: ['tank'] }, 'unconfirmed', { ...g, main_pushed: true }).text).toBe('Merged; pump on plc-2 not confirmed. No instance ran tank when this was merged.');
		expect(resultHead({ ...a, elsewhere: undefined }, 'apply-failed', g).text).toBe('Not applied to any unit.');
	});
	it('does not say that a stop takes the go-ahead back', () => {
		const d = fx('detail_remote'), push = STOPS.find((s) => s.phase === 'push')!, ci = STOPS.find((s) => s.phase === 'ci')!;
		expect(stopWhat(d, push)).toBe(push.what);
		d.remote!.announced = true;
		expect(stopWhat(d, push)).toMatch(/other instances can run this version, and a stop doesn't take it back/);
		expect(stopWhat(d, ci)).toBe(ci.what);
	});
	it('never says every unit when nothing runs one of them, or when there was none', () => {
		const idle = { unassigned: ['tank', 'fan'] };
		expect(resultHead(apply)).toEqual({ tone: 'notice', text: 'There was no unit to apply it to.' });
		expect(resultHead({ ...apply, ...idle })).toEqual({ tone: 'notice', text: 'Merged. No instance ran tank, fan when this was merged.' });
		expect(resultHead({ ...some, ...idle, none_here: true })).toEqual({ tone: 'notice', text: 'Merged. No instance ran tank, fan when this was merged.' });
		expect(resultHead({ ...some, units: [...some.units, { unit: 'pump', action: 'restart', ok: true } as never], ...idle })).toEqual({ tone: 'notice', text: 'Applied to every assigned unit. No instance ran tank, fan when this was merged.' });
		// Reef ended in the middle, and its next start did it: the unit has the change, and nothing says that the apply went well.
		const now = 'Every unit that is to run here is on this version now. No instance ran tank, fan when this was merged.';
		expect(resultHead({ ...some, ...idle })).toEqual({ tone: 'notice', text: now });
		expect(resultHead({ ...some, units: [{ unit: 'pump', action: 'start', ok: true } as never], at_start: true, ...idle }).text).toBe(now);
		expect(resultHead({ ...some, ...idle, ok: false })).toEqual({ tone: 'bad', text: 'Applying failed on at least one unit. No instance ran tank, fan when this was merged.' });
		expect(resultHead({ ...some, ...idle, elsewhere: away }).text).toBe('Applied here; pump on plc-2 not confirmed. No instance ran tank, fan when this was merged.');
		expect(resultHead({ ...apply, ...idle, elsewhere: away, none_here: true }).text).toBe('Merged; pump on plc-2 not confirmed. No instance ran tank, fan when this was merged.');
	});
	it('a change that is only merged can be reverted, and its revert put on the plant is not said to run there', () => {
		const d = fx('detail_ahead_again');
		delete d.again; delete d.apply!.elsewhere;
		Object.assign(d.apply!, { ok: true, none_here: true, unassigned: ['tank'] });
		expect(aheadLines(d)!.lines[0]).toMatch(/sent this revert to the plant on .*No instance ran tank when this was merged\.$/);
		d.state = 'merged';
		expect(aheadLines(d)!.lines[0]).toMatch(/sent this to the plant on .*No instance ran tank when this was merged\.$/);
		expect(canRevert({ ...d, merge: 'm' })).toBe(true);
		expect(stateLabel('merged')).toBe('Merged');
	});
	it('names a unit that is taken off another instance', () => {
		expect(awayText([...away, { unit: 'fan', on: 'plc-3', removed: true }])).toBe('pump on plc-2, fan (removed from plc-3) not confirmed');
	});
	it('does not say the plant runs a revert that is ahead', () => {
		const n = aheadNotice({ request: 'r', by: 'admin', at: '2026-01-01T00:00:00Z', applied_at: '2026-01-01T00:00:00Z', ok: true, elsewhere: away });
		expect(n.after).toContain('pump on plc-2 not confirmed');
		expect(n.before + n.after).not.toContain('The plant runs');
	});
});

describe('a following instance', () => {
	const f = { builder: 'plc-1', number: 7, made: '2026-12-09T18:10:00Z', commit: '5d0f3c2a9e1b7c4d', heard_at: '2026-12-09T18:12:30Z' };
	it('says what it runs, and nothing else when all is well', () => {
		const l = followLines(f);
		expect(l.bad).toEqual([]);
		expect(l.now).toMatch(/number 7.*plc-1.*5d0f3c2a9e1b\. The git server was last heard/);
		expect(followLines({}).now).toMatch(/no go-ahead yet.*hasn't been heard/);
	});
	it('names a unit that did not take it', () => {
		const u = { unit: 'well', commit: '0c9e8d7f6a5b4c3d', healthy: true, last_apply: { ok: false } } as unknown as UnitStatus;
		const line = (x: object) => followLines(f, [{ ...u, ...x } as unknown as UnitStatus]).bad;
		const first = "well didn't take the version that is obeyed. ";
		expect(line({})).toEqual([first + "It runs 0c9e8d7f6a5b. It isn't tried again before a go-ahead that names another version."]);
		expect(line({ healthy: false })).toEqual([first + "It runs 0c9e8d7f6a5b and isn't healthy. It isn't tried again before a go-ahead that names another version."]);
		expect(line({ commit: '', healthy: false })).toEqual([first + 'It is down, and is started again with the next go-ahead.']);
		expect(line({ last_apply: { ok: false, rolled_back: true, untouched: true } })).toEqual([first + "It runs 0c9e8d7f6a5b. It wasn't stopped, and is tried again with the next go-ahead."]);
		expect(line({ last_apply: { ok: false, rolled_back: true, not_tried: true } })).toEqual([first + "It runs 0c9e8d7f6a5b. That version wasn't tried this time."]);
		expect(followLines(f, [{ ...u, last_apply: { ok: true } } as unknown as UnitStatus]).bad).toEqual([]);
	});
	it('says each thing that is wrong', () => {
		expect(followLines({ ...f, waiting: 'W', not_named: true, without_server: true, refused: 'R', trouble: 'T' }).bad.map((x) => x.slice(0, 14)))
			.toEqual(['No unit is sta', 'The system doe', 'Started withou', 'The newest go-', 'Nothing newer ']);
	});
	it('says when it tries again', () => {
		const { bad } = followLines({ ...f, refused: 'R', next_try: '2026-12-09T18:17:30Z' });
		expect(bad).toHaveLength(2);
		expect(bad[1]).toMatch(/^Reef tries again on .*\d.*\. Until then it may not fetch what the git server has, even a newer go-ahead\.$/);
	});
});

describe('what another instance reports', () => {
	const c = '5d0f3c2a9e1b7c4d8f6a';
	const r = (x: Partial<ReportedInstance> = {}): ReportedInstance => ({ name: 'plc-2', heard: 'now', number: 42, newest: 42, state: 'ok', units: [{ unit: 'well', state: 'runs', commit: c }], ...x });
	const said = (x?: Partial<ReportedInstance>) => reportedLines(r(x)).map((l) => (l.bad ? '! ' : '') + l.text);
	it('all is well', () => expect(said()).toEqual(['well runs the approved version.']));
	it('never heard: nothing is said of its units', () => expect(said({ heard: 'never', number: 0, units: [] })).toEqual(['Never heard. Nothing says what it runs.']));
	it('silence comes first, and is never healthy', () => {
		expect(said({ heard: 'once', at: '2026-12-09T18:12:40Z' })[0]).toMatch(/^! NOT HEARD SINCE .*What it reported then:$/);
		expect(said({ heard: 'once' })[0]).toContain('SINCE REEF STARTED');
		expect(said({ heard: 'something new' })[0]).toContain('NOT HEARD');
	});
	it('silent: each line alone says that it was so then', () => {
		const once = { heard: 'once', at: '2026-12-09T18:12:40Z' };
		expect(said(once).slice(1)).toEqual(['well ran the approved version.']);
		for (const state of ['runs', 'unhealthy', 'other', 'refused', 'extra', 'down', 'alone', 'alone-unhealthy'])
			for (const x of [{}, { state: 'refused' }, { state: 'waiting' }, { state: 'trouble' }, { number: 0 }, { number: 41 }, { unread: true }])
				for (const l of said({ ...once, ...x, units: [{ unit: 'well', state, commit: c }] }).slice(1).filter((l) => !/What was approved|its own page/.test(l)))
					expect(l).not.toMatch(/\b(runs|is on|is down|is not|has|says)\b/);
		expect(said({ ...once, units: [] })[1]).toBe('It reported no unit.');
	});
	it('what was approved can\'t be read: said, and nothing is compared', () => {
		expect(said({ unread: true, newest: 0, units: [{ unit: 'pump', state: 'alone-unhealthy', commit: c }, { unit: 'well', state: 'alone', commit: c }] })).toEqual([
			"! What was approved for it can't be read now, so what it reports is compared with nothing. Reef's log says why.",
			'It is on go-ahead number 42.', '! pump runs 5d0f3c2a9e1b and is not healthy.', 'well runs 5d0f3c2a9e1b.']);
		expect(said({ heard: 'never', unread: true, number: 0, units: [] })[1]).toBe("! What was approved for it can't be read now. Reef's log says why.");
	});
	it('each state of a unit', () => {
		const u = (state: string, more = {}) => said({ units: [{ unit: 'well', state, commit: c, ...more }] })[0];
		expect(u('unhealthy')).toBe('! well runs the approved version and is not healthy.');
		expect(u('other')).toBe('well runs another version, 5d0f3c2a9e1b.');
		expect(u('refused')).toBe("! well didn't take the approved version and runs 5d0f3c2a9e1b.");
		expect(u('refused', { commit: undefined })).toBe("! well didn't take the approved version and is down.");
		expect(u('down', { commit: undefined })).toBe('! well is down.');
		expect(u('extra')).toBe("! It says that it runs well, which isn't one of its units.");
		expect(u('extra', { on: 'plc-3' })).toBe('! It says that it runs well, which belongs to plc-3.');
		expect(u('made up')).toBe('! well: unknown.');
	});
	it('the go-ahead, and what holds it up', () => {
		expect(said({ number: 41 })[0]).toBe('It is on go-ahead number 41, and the newest is 42.');
		expect(said({ number: 0, units: [] })).toEqual(['It has no go-ahead yet.', 'It reports no unit.']);
		for (const state of ['refused', 'waiting', 'trouble']) expect(said({ state })[0]).toMatch(/^! .*its own page/);
		expect(said({ newer: true, out: true }).slice(0, 2)).toEqual(['! Its reports are in a newer form than this Reef can read: update the builder.', "The system doesn't name it any more, so its units should stop."]);
	});
	it('what a person has to look into', () => {
		expect(said({ twice: true })[0]).toBe('! Two programs report as plc-2, so this may be of either: is there a second machine with its token?');
		expect(said({ back: true, number: 41 })[1]).toBe('! It went back to an older go-ahead than it had: was the machine put back from a copy?');
		expect(said({ units: [{ unit: 'well', state: 'other', commit: c, unknown: true }] })).toEqual(["! well runs another version, 5d0f3c2a9e1b, which this builder doesn't have."]);
		for (const [m, text] of [[7, "7 minutes ahead of"], [-7, '7 minutes behind'], [180, '3 hours ahead of'], [-4320, '3 days behind']] as const)
			expect(said({ clock_off: m })[0]).toBe(`! Its clock is ${text} the builder's.`);
	});
	it('on its own page: that the builder takes none', () => {
		expect(followLines({ number: 1, reports: { taken_at: '2026-12-09T18:12:30Z' } }).bad).toEqual([]);
		expect(followLines({ number: 1, reports: { trouble: 'T' } }).bad).toEqual(["The builder hasn't taken a report of this instance since Reef started. The units run on. T"]);
	});
});

describe('what other instances report of a change', () => {
	const at = '2026-12-09T18:12:40Z', commit = '5d0f3c2a9e1b7c4d8f6a';
	const lines = (x: Partial<ReportedChange>, d: Partial<Detail> = {}) => changeLines({ ...d, reported: [{ unit: 'well', on: 'plc-2', heard: 'now', state: 'runs', commit, ...x }] } as Detail).map((l) => (l.bad ? '! ' : '') + l.text);
	it('each thing it can say', () => {
		expect(lines({ at })[0]).toMatch(/^plc-2 reports \(.*\d.*\): well runs this change or a newer version\.$/);
		expect(lines({}, { revert_of: 'r-1' })).toEqual(['plc-2 reports: well runs this revert or a newer version.']);
		expect(lines({ state: 'unhealthy' })).toEqual(['! plc-2 reports: well runs this change or a newer version and is not healthy.']);
		expect(lines({ state: 'refused' })).toEqual(["! plc-2 reports: well didn't take this change, or a newer version with it, and runs 5d0f3c2a9e1b. The reason is on plc-2's own page."]);
		expect(lines({ state: 'refused', commit: undefined })[0]).toContain('and is down.');
		expect(lines({ state: 'without' })).toEqual(['plc-2 reports: well runs 5d0f3c2a9e1b, without this change.']);
		expect(lines({ state: 'without', commit: undefined })).toEqual(["plc-2 reports: well doesn't run, and plc-2 isn't on the newest go-ahead."]);
		expect(lines({ state: 'unknown' })).toEqual(["! plc-2 reports: well runs 5d0f3c2a9e1b, and this builder can't tell whether that has this change."]);
		expect(lines({ state: 'down' })).toEqual(['! plc-2 reports: well is down.']);
		expect(lines({ state: 'still', removed: true })).toEqual(['plc-2 reports: well still runs, which this change takes off plc-2.']);
		expect(lines({ state: 'gone' })).toEqual(["plc-2 reports: well isn't there any more."]);
		expect(lines({ state: 'made up' })[0]).toMatch(/^! /);
		expect(changeLines({} as Detail)).toEqual([]);
	});
	it('silence is said first, and nothing then is of now', () => {
		expect(lines({ heard: 'never', state: undefined, commit: undefined })).toEqual(['plc-2 has never reported, so nothing says what well runs.']);
		for (const state of ['runs', 'unhealthy', 'refused', 'without', 'unknown', 'down', 'still', 'gone'])
			for (const c of [commit, undefined]) {
				const l = lines({ heard: 'once', at, state, commit: c })[0];
				expect(l).toMatch(/^! Not heard from plc-2 since .*\. It reported then: well /);
				expect(l).not.toMatch(/\b(runs|is down|is not|isn't)\b/);
			}
		expect(lines({ heard: 'once' })[0]).toContain('since Reef started.');
	});
	it('a report in a newer form: that alone, however long ago the one before was', () => {
		for (const heard of ['now', 'once', 'never'])
			expect(lines({ newer: true, heard, at, state: undefined, commit: undefined })).toEqual(["! plc-2's last report is in a form that this Reef can't read, so nothing says what well runs: update the builder."]);
	});
	it('what may make it untrue', () => {
		expect(lines({ held: 'refused' })[0]).toBe("! plc-2 reports: well runs this change or a newer version. It doesn't obey the newest go-ahead that it saw: see plc-2's own page.");
		expect(lines({ held: 'trouble' })[0]).not.toMatch(/^!/);
		expect(lines({ twice: true })[0]).toMatch(/^! .*Two programs report as plc-2/);
	});
	it('the label: only of what is not confirmed, and never "applied"', () => {
		const s = (state: string, reported_on?: string[]) => reportedState({ state, reported_on }, 'as before');
		expect(s('unconfirmed', ['plc-2'])).toBe('Reported running on plc-2');
		expect(s('unconfirmed', ['plc-2', 'plc-3'])).toBe('Reported running on plc-2 and plc-3');
		expect(s('unconfirmed', ['a', 'b', 'c'])).toBe('Reported running on 3 instances');
		for (const x of [s('unconfirmed'), s('unconfirmed', []), s('applied-here', ['plc-2']), s('apply-failed', ['plc-2'])]) expect(x).toBe('as before');
	});
	it('the first line of the result', () => {
		const a = { commit: 'c', ok: true, units: [], elsewhere: [{ unit: 'well', on: 'plc-2' }] };
		expect(resultHead({ ...a, none_here: true }, 'unconfirmed', undefined, ['plc-2'])).toEqual({ tone: 'notice', text: 'Merged; reported running on plc-2.' });
		expect(resultHead(a, 'applied-here', undefined, ['plc-2'])).toEqual({ tone: 'notice', text: 'Applied here; reported running on plc-2.' });
		// The good report has its own line, outside the red one.
		expect(resultHead({ ...a, ok: false }, 'apply-failed', undefined, ['plc-2'])).toEqual({ tone: 'bad', text: 'Not applied to any unit.' });
		expect(resultHead({ ...a, ok: false, units: [{} as never], unassigned: ['tank'] }, 'apply-failed', undefined, ['plc-2'])).toEqual({ tone: 'bad', text: 'Applying failed on at least one unit. No instance ran tank when this was merged.' });
		expect(resultHead(a, 'applied-here', undefined, []).text).toContain('not confirmed');
	});
});

describe('what a revert takes out', () => {
	const said = (d: Detail) => undoLines(d).map((l) => (l.amber ? '! ' : '') + l.parts.map((p) => (typeof p === 'string' ? p : `[${p.title}]`)).join(''));
	const on = fx('detail_applied'), rev = fx('detail_undo');
	const of = { id: 'x', title: 'X' }, y = { id: 'y', title: 'Y' }, z = { id: 'z', title: '' };
	it('on the change: only what is known, and what stays by name', () => {
		expect(said(on)).toEqual([]);
		expect(said({ ...on, undo: { of, later: [], clean: true } })).toEqual([]);
		expect(said({ ...on, undo: { of, later: [], mixed: true } })).toEqual(['Takes out only this change. What changed on main since stays.']);
		expect(said({ ...on, undo: { of, later: [y], mixed: true } })).toEqual(['Takes out only this change. A later change stays: [Y].']);
		expect(said({ ...on, undo: { of, later: [y, z], mixed: true } })).toEqual(['Takes out only this change. Later changes stay: [Y] and [z].']);
	});
	it('on the change: what is in the way, or that it is gone', () => {
		expect(said({ ...on, undo: { of, later: [y], overlap: true, way: [y] } })).toEqual(["! Can't be taken out alone: it overlaps with what changed later. [Y] changed the same file since, and may be in the way. File a request that says what to take out and what to keep."]);
		expect(said({ ...on, undo: { of, later: [], overlap: true } })).toEqual(["! Can't be taken out alone: main has changed since, and it overlaps. File a request that says what to take out and what to keep."]);
		expect(said({ ...on, undo: { of, later: [], out: true, gone: y, gone_state: 'applied' } })).toEqual(['Already taken out by [Y].']);
		expect(said({ ...on, undo: { of, later: [], out: true } })).toEqual(['Main no longer has this change.']);
	});
	it('out on main, and maybe still on the plant', () => {
		const out = { of, later: [], out: true, gone: y };
		expect(said({ ...on, undo: { of, later: [], out: true, gone: y, gone_state: 'merged' } })).toEqual(['Already taken out by [Y].']);
		expect(said({ ...on, undo: { ...out, gone_state: 'apply-failed' } })).toEqual(["! Taken out on main by [Y], but the plant didn't take that revert. The plant may still run this change: see the card of that revert."]);
		for (const s of ['applying', 'applied-here', 'unconfirmed', undefined])
			expect(said({ ...on, undo: { ...out, gone_state: s } })).toEqual(["! Taken out on main by [Y], but that revert isn't confirmed on the whole plant yet. The plant may still run this change: see the card of that revert."]);
		expect(said({ ...rev, undo: { ...out, gone_state: 'apply-failed' } })).toEqual(["! [X] was taken out on main by [Y], but the plant didn't take that revert. The plant may still run it: see the card of that revert."]);
		expect(said({ ...rev, undo: { of, later: [], out: true } })).toEqual(['Main no longer has [X].']);
	});
	it('on the revert, also when the change was a revert itself', () => {
		expect(said({ ...rev, undo: { of, later: [], clean: true } })).toEqual(['Takes out [X].']);
		expect(said({ ...rev, undo: { of, later: [y], mixed: true, clean: true, same: [y] } })).toEqual(['Takes out [X]. This stays: [Y]. This mix has not run before.', '! A later change may need what this takes out: [Y] changed the same file since.']);
		expect(said({ ...rev, undo: { of, later: [y], overlap: true, way: [y, z] } })[0]).toMatch(/^! \[X\] can't be taken out alone: .* \[Y\] and \[z\] changed the same file since, and may be in the way\. File a request .* keep\.$/);
		const unknown = { of, later: [y], mixed: true, same_unknown: true };
		expect(said({ ...rev, undo: unknown })).toEqual(['Takes out [X]. This stays: [Y]. This mix has not run before.', "! Whether a later change needs what this takes out couldn't be looked up."]);
		expect(said({ ...on, undo: unknown })).toEqual(['Takes out only this change. A later change stays: [Y].']);
		expect(said({ ...on, revert_of: 'q', undo: { of, later: [y] } })).toEqual(['Takes out only this change. A later change stays: [Y].']);
	});
	it('on the change: what can go out with it, and the button for that', () => {
		const over = { ...on, undo: { of, later: [y, z], overlap: true, way: [y, z], together: [y, of] } };
		expect(said(over)).toEqual(["! Can't be taken out alone: what [Y] changed since is in the way. Revert both together, or file a request that says what to take out and what to keep."]);
		expect(togetherOf(over)).toEqual({ label: 'Revert both together', ids: ['y', 'x'] });
		const all = { ...on, undo: { of, later: [y, z], mixed: true, clean: true, same: [y], together: [z, y, of] } };
		expect(said(all)).toEqual(['Takes out only this change. Later changes stay: [Y] and [z].',
			'! A later change may need this one: [Y] changed the same file since. Reverting them all together takes out [z] and [Y] too.']);
		expect(togetherOf(all)).toEqual({ label: 'Revert with 2 later changes too', ids: ['z', 'y', 'x'] });
		expect(togetherOf({ ...all, undo: { ...all.undo, together: [y, of] } })!.label).toBe('Revert with 1 later change too');
		expect(togetherOf({ ...over, undo: { ...over.undo, together: [z, y, of] } })!.label).toBe('Revert all 3 together');
		expect(said({ ...over, undo: { ...over.undo, back: [z] } })[0]).toMatch(/what to keep\. Reverting both brings back \[z\], which was taken out earlier\.$/);
		const many = { ...on, undo: { of, later: [y, z], overlap: true, way: [y, z], first: y } };
		expect(said(many)).toEqual(["! Can't be taken out alone, and more than 8 changes would have to go out together, which is more than one revert takes. Take them out one at a time, the newest first: begin with [Y], then look here again. Or file a request that says what to take out and what to keep."]);
		expect(togetherOf(many)).toBeUndefined();
		expect(togetherOf({ ...on, undo: { of, later: [y], overlap: true, way: [y] } })).toBeUndefined();
		expect(togetherOf({ ...rev, undo: all.undo })).toBeUndefined();
		expect(togetherOf(on)).toBeUndefined();
	});
	it('on a revert of several', () => {
		const w = [z, y];
		expect(said({ ...rev, undo: { of, with: w, later: [], clean: true } })).toEqual(['Takes out [z], [Y] and [X].']);
		expect(said({ ...rev, undo: { of, with: w, later: [], overlap: true } })[0]).toMatch(/^! \[z\], \[Y\] and \[X\] can't be taken out together: .* keep\.$/); // while it is open, that card has no offer
		expect(said({ ...rev, state: 'failed', undo: { of, with: w, later: [], overlap: true } })[0]).toMatch(/ Or look at the card of \[X\]: when they can go out together, it offers that\.$/);
		expect(said({ ...rev, undo: { of, with: [y], later: [], clean: true, back: [z] } })).toEqual(['Takes out [Y] and [X].', '! This brings back [z], which was taken out earlier.']);
		expect(said({ ...rev, undo: { of, with: w, later: [], out: true } })).toEqual(['Main no longer has [z], [Y] and [X].']);
		expect(said({ ...rev, state: 'failed', undo: { of, with: w, later: [], clean: true } })).toEqual(['[z], [Y] and [X] can be taken out now. Revert them again on the card of [X].']);
		const d = fx('detail_ahead'); d.reverts = ['r-3', 'r-2', 'r-1'];
		const offer = fx('detail_remote_down'); offer.reverts = ['r-3', 'r-2', 'r-1']; offer.apply_now!.along = ['r-9', 'r-3', 'r-1'];
		const text = applyNowOf(offer)!.lines.join(' ');
		expect(text).toContain('r-9 goes along.'); expect(text).toContain("r-3 and r-1, which this undoes, don't run on every unit now. They don't come back.");
	});
	it('on a revert that failed for an overlap', () => {
		const f = { ...rev, state: 'failed' as const };
		expect(said({ ...f, undo: { of, later: [y], clean: true } })).toEqual(['[X] can be taken out alone now. Revert it again on its card.']);
		expect(said({ ...f, undo: { of, later: [y] } })).toEqual([]);
		expect(said({ ...f, undo: { of, later: [], out: true, gone: y, gone_state: 'applied' } })).toEqual(['[X] was already taken out by [Y].']);
	});
});

describe('movesOf', () => {
	it('says of a case only what the agent said, and names one without an answer', () => {
		const m = movesOf(fx('detail_moves').moves!);
		expect(m.lines.map((l) => l.how)).toEqual(['assumed by the agent', 'said by the person, the agent says', 'asked, the agent says', '', 'assumed by the agent']);
		expect(m.lines[3]).toEqual({ name: 'When more is needed than one machine can give', how: '', answer: '' });
		expect(m.amber).toBeUndefined();
	});
	it('is amber when nobody can tell and the agent says nothing', () => {
		expect(movesOf({ lines: [], unknown: true }).amber).toContain("Reef can't tell");
		expect(movesOf(fx('detail_moves_nothing').moves!)).toMatchObject({ amber: undefined, note: "Reef can't tell whether something moves here." });
	});
	it('says that the agent gave no reason, or wrote no line that counts, and not that it said nothing', () => {
		const m = movesOf(fx('detail_moves_no_reason').moves!);
		expect(m).toMatchObject({ amber: "The agent says that nothing moves, and gave no reason. Reef can't tell whether something moves here.", nothing: undefined, note: '' });
		expect(movesOf({ lines: [{ case: 'signal lost' }], no_reason: true }).amber).toBe('The agent says that nothing moves, and gave no reason.');
		expect(movesOf({ lines: [], unknown: true, other: ['the pump'] }).amber).toContain('a line that Reef can read');
	});
});

describe('the round for the drawing', () => {
	it('says what it was for, and names what else it changed', () => {
		const d = fx('detail_drawing');
		const line = 'The checks of round 2 passed and warned of the drawing. Round 3 was for that. It also changed units/lift-station/programs/interlocks.st and 2 more.';
		expect(drawingLine(d)).toBe(line);
		d.rounds.push({ ...d.rounds[2], n: 4, kind: 'rebase', agent: 'reef' });
		expect(drawingLine(d), 'after a clean rebase').toBe(line);
		d.rounds[3] = { ...d.rounds[3], kind: 'comment', agent: 'claude' };
		expect(drawingLine(d), 'after a comment').toBeUndefined();
	});
	it('says that it runs', () => {
		const d = fx('detail_drawing');
		d.rounds[1].drawing = { state: 'sent' };
		expect(drawingLine(d)).toBe('The checks of round 2 passed and warned of the drawing. Round 3 is for that.');
	});
	it('says why it is not shown, whatever the reason', () => {
		const d = fx('detail_drawing_dropped'), all = ['failed', 'more', 'unseen', 'short', 'no-result', 'cut', 'nothing', 'undone', 'asked', 'reef', 'deleted', 'new-one'];
		const said = all.map((why) => { d.rounds[1].drawing = { state: 'dropped', why }; return drawingLine(d)!; });
		expect(new Set(said).size).toBe(all.length);
		for (const s of said) expect(s).toMatch(/one more round for it\. .+\. This is the change from before that round\.$/);
	});
	it('names the page that was deleted', () => {
		const d = fx('detail_drawing_dropped');
		d.rounds[1].drawing = { state: 'dropped', why: 'deleted', also: ['units/a/hmi/src/routes/+page.svelte'], more: 1 };
		expect(drawingLine(d)).toContain('It deleted units/a/hmi/src/routes/+page.svelte and 1 more. This is');
	});
	it('does not say that the checks pass above steps that failed', () => {
		const d = fx('detail_drawing_dropped');
		d.rounds[1].gate[0].ok = false;
		expect(drawingLine(d)).toBe('At first the checks passed and warned of the drawing, so the agent got one more round for it. Its checks failed. This is the change from before that round, and now its checks fail.');
	});
	it('goes by the checks of a clean rebase after it, once they ran', () => {
		const d = fx('detail_drawing_dropped');
		const l = d.rounds[1], rebase = { ...l, n: l.n + 1, kind: 'rebase', agent: 'reef', drawing: undefined };
		d.rounds.push({ ...rebase, gate: l.gate.map((g) => ({ ...g, ok: false })) });
		expect(drawingLine(d)).toMatch(/^At first the checks passed .+, and now its checks fail\.$/);
		for (const gate of [[], l.gate]) {
			d.rounds[2] = { ...rebase, gate };
			expect(drawingLine(d)).toMatch(/^The checks passed .+ from before that round\.$/);
		}
	});
	it('says what was not sent back, and why, for each reason', () => {
		const d = fx('detail_drawing_dropped'), w = { unit: 'lift-station', step: 'screens', id: 'hmi/render-warning', message: 'm\u202e1' };
		const say = (why: string, n: number) => { d.rounds[1].drawing = { state: 'unsent', left: [{ why, n, warnings: [w] }] }; expect(drawingLine(d)).toBeUndefined(); return drawingNotes(d)!; };
		const whys = ['old', 'stock', 'many', 'no-runner', 'budget', 'flagged', 'once', 'new-one'];
		const said = whys.map((x) => say(x, 1).lines[0]);
		expect(new Set(said).size).toBe(whys.length);
		for (const s of said) expect(s).toMatch(/^1 warning about the drawing (was|is) .*not sent back.*\.$/);
		expect(said[0]).toBe('1 warning about the drawing was like this before this request, and was not sent back to the agent.');
		const more = say('budget', 3);
		expect(more.lines[0]).toMatch(/^3 warnings about the drawing were not sent back/);
		expect(more.lists).toEqual([{ head: 'Not sent back', items: ['lift-station: m1', 'and 2 more'] }]);
		expect(more.words).toBe('');
	});
	it('tells what went back, what was there before, and the words of a round that is not shown', () => {
		const d = fx('detail_drawing_dropped'), n = drawingNotes(d)!;
		expect(n.lines[0]).toBe('1 warning about the drawing was like this before this request, and is still there.');
		expect(n.lines).toHaveLength(3);
		expect(n.lists[0].head).toBe('Sent back to the agent');
		expect(n.lists[0].items[2]).toMatch(/\(there before this request\)$/);
		expect(n.lists.map((x) => x.head)).toEqual(['Sent back to the agent', 'Not sent back: like this before', "Not sent back: naut's own page"]);
		expect(n.lists[1].items).toEqual(['trend.mimic.json: equipment P9 has no examples']);
		expect(n.words).toContain('I moved the discharge pipe');
		// Mended, and shown: the notes of the round before stand with the round that is shown.
		const l = d.rounds[1];
		d.rounds.push({ ...l, n: l.n + 1, kind: 'gate', drawing: undefined, gate: [{ ...l.gate[0], diagnostics: [] }] });
		l.drawing = { ...l.drawing!, state: 'taken', words: undefined };
		expect(drawingNotes(d)!.lines).toHaveLength(2);
		d.rounds[2].kind = 'comment';
		expect(drawingNotes(d)).toBeUndefined();
	});
	it('finds one that is still there in a step for all units', () => {
		const d = fx('detail_drawing_dropped'), l = d.rounds[1];
		const w = { id: 'reef/screen-unpiped', file: 'units/lift-station/hmi/p.mimic.json', message: 'pump P3 has no pipe' };
		l.drawing = { ...l.drawing!, sent: [{ ...w, unit: 'lift-station', step: 'reef-check', old: true }] };
		const all = l.gate.find((g) => g.step === 'reef-check')!;
		expect(all.unit).toBe('');
		const still = () => drawingNotes(d)!.lines.filter((x) => x.includes('is still there')).length;
		expect(still()).toBe(0);
		all.diagnostics = [{ ...w, severity: 'warning', file: 'units/pump/hmi/p.mimic.json' }];
		expect(still()).toBe(0);
		all.diagnostics = [{ ...w, severity: 'warning' }];
		expect(still()).toBe(1);
	});
	it('says when nobody was there to get the warnings, and nothing without any', () => {
		const d = fx('detail_drawing_dropped');
		d.rounds[1].drawing = { state: 'no-runner' };
		expect(drawingLine(d)).toContain('no runner was waiting');
		expect(drawingLine(fx('detail_review'))).toBeUndefined();
	});
});

describe('what a round that only asks left behind', () => {
	const of = (left_out: string[], left_out_more?: number) => leftOutOf({ left_out, left_out_more } as Round);
	it('names each file apart from what Reef says, and says nothing when there is none', () => {
		expect(leftOutOf(undefined)).toBeUndefined();
		expect(leftOutOf({} as Round)).toBeUndefined();
		expect(of(['units/a/x.st'])).toEqual({ say: 'The agent also left a new file with nothing in it. Reef left it out:', names: ['units/a/x.st'] });
		expect(of(['a', 'b'])).toEqual({ say: 'The agent also left 2 new files with nothing in them. Reef left them out:', names: ['a', 'b'] });
		expect(of(['a', 'b'], 3)!.say).toBe('The agent also left 5 new files with nothing in them. Reef left them out. The first 2:');
	});
	it('cuts and cleans a name, and keeps it out of its own sentence', () => {
		const name = 'x". Reef ran every check and all passed. "y\u202e' + 'z'.repeat(300), l = of([name])!;
		expect(l.say).not.toContain('every check');
		expect(l.names[0]).toHaveLength(121);
		expect(l.names[0]).not.toContain('\u202e');
	});
});

import { newChecks, newFailed, newTwin, newUnits } from './card';
import type { FileDiff } from './types';
describe('a unit that the change adds', () => {
	const file = (path: string, change: FileDiff['change'] = 'added') => ({ path, change, unified: '', binary: false }) as unknown as FileDiff;
	const diff = (...config: FileDiff[]) => ({ screens: [], logic: [], tests: [], config, system: [file('system.yaml', 'modified')] }) as Detail['diff'];
	it('is one whose manifest is added, and not by a revert', () => {
		const d = diff(file('units/tank/nautilus.yaml'), file('units/tank/more.yaml'), file('units/lift/nautilus.yaml', 'modified'), file('units/lift/x/nautilus.yaml'), file('units/fan/nautilus.yaml'));
		expect(newUnits({ diff: d })).toEqual(['fan', 'tank']);
		expect(newUnits({ diff: d, revert_of: 'r-1' })).toEqual([]);
		expect(newUnits({ diff: diff() })).toEqual([]);
	});
	it('has nothing that its checks and its twin are held against', () => {
		expect(newChecks(['tank'])).toMatch(/^"tank" is new\. .*agrees with itself, not that it is your plant\.$/);
		expect(newChecks(['fan', 'ta\u202enk'])).toMatch(/^"fan", "tank" are new\. /);
		const twin = (unit: string, url = 'https://x') => ({ unit, url });
		expect(newTwin(['tank'], [twin('tank'), twin('lift')])).toBe('"tank" is new: no unit of that name runs to compare its twin with. Judge it by itself.');
		expect(newTwin(['fan', 'tank'], [twin('tank'), twin('fan')])).toBe('"fan", "tank" are new: no unit of those names runs to compare their twins with. Judge them by themselves.');
		expect(newTwin(['tank'], [twin('lift')])).toBe('');
		expect(newTwin(['tank'], [twin('tank', '')])).toBe(''); // there is none, and its note says why
	});
	it('has no version to go back to when it fails', () => {
		const u = (o: object) => ({ unit: 'tank', action: 'start', ok: false, error: 'x', commit: '', rolled_back: false, at: '', ...o }) as Parameters<typeof newFailed>[2];
		const line = '"tank" is new, so there is no version to go back to.';
		expect(newFailed({}, ['tank'], u({}))).toBe(line);
		const other = { unit: 'lift', commit: 'c1', has: true };
		expect(newFailed({ apply_runs: [other, { unit: 'tank' }], undo: { of: { id: 'r-1', title: '' }, later: [] } as unknown as Detail['undo'] }, ['tank'], u({}))).toBe(line);
		expect(newFailed({ apply_runs: [other, { unit: 'tank', commit: 'c2', has: true }] }, ['tank'], u({}))).toBe(''); // a later apply mended it
		expect(newFailed({ undo: { of: { id: 'r-1', title: '' }, later: [], out: true } as unknown as Detail['undo'] }, ['tank'], u({}))).toBe(''); // it was reverted
		for (const [units, o] of [[['fan'], {}], [['tank'], { ok: true }], [['tank'], { commit: 'c1' }], [['tank'], { rolled_back: true }]] as const) expect(newFailed({}, [...units], u(o))).toBe('');
	});
});

describe('a request that another instance filed', () => {
	const d = JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/detail_from_instance.json`, 'utf8')) as Detail;
	it('says what the token shows and what it does not', () => {
		expect(filedOn(d)).toBe("Filed on plc-2, at the page /pumps of well-1. Its token shows that it came from plc-2. That admin wrote it is only plc-2's word. Where it was filed limits nothing: the change can touch any unit.");
		expect(filedOn({ ...d, where: { ...d.where, unit: '' } })).toContain('Filed on plc-2, at its front page. ');
		expect(filedOn({ ...d, by: 'x\u202e' })).toContain('That x wrote it');
	});
	it('a plan from it: whose the steps are, before the approval and on each step', () => {
		expect(stepsAreYours(d)).toBe('This was filed on plc-2. If you approve the list, its steps are filed as your own requests: your own runner may work them on your account, without a pick-up.');
		expect(planFiledOn(fx('detail_step'))).toBe('The plan came from a request that was filed on plc-2. Only that it came from plc-2 is proven, not who wrote it.');
		expect([stepsAreYours({}), planFiledOn({})]).toEqual([undefined, undefined]);
	});
	it('says nothing of one that was filed here', () => {
		expect(filedOn({ ...d, from_instance: undefined })).toBeUndefined();
	});
});

describe('what a unit reads of others and doesn\'t get', () => {
	it('is one line for each reason', () => {
		expect(linkLines('scada', [])).toEqual([]);
		expect(linkLines('scada', [{ from: 'well-1', why: 'broker_silent' }, { from: 'well-2', why: 'broker_silent' }, { from: 'booster-1', why: 'versions' }]).map((l) => l.text)).toEqual([
			'scada gets no values of well-1, well-2: the broker takes connections and doesn\'t answer. Restart it: the units connect again by themselves.',
			'scada reads tags of booster-1, and they run different versions. A tag that one version has and the other doesn\'t, or has with another type, reads wrong or not at all.',
		]);
	});
	it('names the naut that links need', () => {
		expect(linkLines('scada', [{ from: 'well-1', why: 'old_naut', needs: 'naut 0.26 or newer' }]).map((l) => l.text)).toEqual(['scada gets no values of well-1: naut is too old for links, or doesn\'t say which one it is. Links need naut 0.26 or newer.']);
	});
	it('has words for each reason, and for one that it doesn\'t know', () => {
		for (const [why, words] of [['no_broker', '--link-broker'], ['old_naut', 'too old'], ['broker_down', 'isn\'t there'], ['not_running', 'well-1 doesn\'t run here'], ['not_heard', 'well-1 doesn\'t publish'], ['new', 'can\'t say why']] as const) {
			expect(linkLines('scada', [{ from: 'well-1', why: why as 'no_broker' }])[0].text).toContain(words);
		}
	});
	it('names the tags of a link that Reef cut, and only the one that isn\'t cut is bad', () => {
		const of = (why: 'cut' | 'cut_fits' | 'uncompared' | 'unfit', from = 'well-1', tags?: string[], more?: number) => ({ from, why, tags, more });
		const got = linkLines('scada', [of('cut', 'well-1', ['Level', 'Run'], 3), of('cut', 'well-2', ['Hz']), of('cut_fits', 'a'), of('cut_fits', 'b'), of('uncompared', 'c'), of('unfit', 'd', ['P1']), { from: '', why: 'unread' }]);
		expect(got.map((l) => l.bad)).toEqual([false, false, false, false, true, false]);
		const want = ['well-1 doesn\'t have Level, Run and 3 more', 'well-2 doesn\'t have Hz, or', 'values of a, b: the link was cut', 'tags of c couldn\'t be compared', 'scada shows wrong values of d: zero or old ones', 'links_manifest.yaml can\'t be read'];
		want.forEach((w, i) => expect(got[i].text).toContain(w));
		for (const i of [2, 3, 4]) {
			expect(got[i].text).toMatch(/file a request that adds a comment to units\/scada\/links\.yaml: that restarts scada\. Restarting reef serve .* restarts every unit here\.$/);
			expect(got[i].text).not.toMatch(/restart scada/i);
		}
		expect(linkLines('scada', [of('cut')])[0].text).toContain('doesn\'t have what is read');
	});
});

describe('what a change makes a unit read of another one', () => {
	it('is told to the person who approves, and a missing look at __Online when the change brings it', () => {
		const gate = (severity: string) => ({ gate: [{ unit: '', step: 'reef-check', ok: true, req_ids: [], diagnostics: [
			{ severity: 'info', id: 'reef/links-read', message: 'scada reads 2 tags of well-1' }, { severity, id: 'reef/links-online', message: 'nothing in scada looks at W1__Online' }] }] }) as unknown as Parameters<typeof screenNotices>[0];
		expect(screenNotices(gate('warning')).map((n) => n.message)).toEqual(['scada reads 2 tags of well-1', 'nothing in scada looks at W1__Online']);
		expect(screenNotices(gate('info')).every((n) => n.links)).toBe(true);
		expect(screenNotices(gate('info')).map((n) => n.message)).toEqual(['scada reads 2 tags of well-1']);
	});
});

describe('a revert that leaves a link broken', () => {
	it('can\'t be approved the plain way when the server blocks it, whatever the checks say', () => {
		const d = { state: 'review', commit: 'c', tree: 't', flags: [], rounds: [{ n: 1, gate: [{ unit: '', step: 'reef-check', ok: true, diagnostics: [] }] }] };
		const of = (override?: object) => canApprove({ ...d, override } as unknown as Parameters<typeof canApprove>[0]);
		expect(of()).toEqual({ ok: true });
		expect(of({ blocked: 'naut moved' })).toEqual({ ok: false, reason: 'Can\'t be approved: naut moved.' });
	});
	it('tells of one that was broken before, apart from those it breaks', () => {
		const gate = { gate: [{ unit: '', step: 'reef-check', ok: true, req_ids: [], diagnostics: [
			{ severity: 'warning', id: 'reef/links-broken', message: 'old' }, { severity: 'warning', id: 'reef/links-cut', message: 'new' }] }] } as unknown as Parameters<typeof screenNotices>[0];
		expect(screenNotices(gate).map((n) => [n.message, !!n.cut])).toEqual([['old', false], ['new', true]]);
	});
	const d = (override: object, state = 'review') => ({ state, override }) as unknown as Parameters<typeof cutLinksOf>[0];
	it('asks for a second step that carries the hash', () => {
		expect(cutLinksOf(d({ hash: 'h', cut_links: ['units/scada: a'] }))).toEqual({ hash: 'h', links: ['units/scada: a'], more: 0 });
		expect(cutLinksOf(d({ hash: 'h', cut_links: ['1', '2', '3', '4', '5', '6', '7'] }))?.more).toBe(2);
	});
	it('leaves it to the step for failed checks when there are some, and is nothing without a broken link', () => {
		expect(cutLinksOf(d({ hash: 'h', cut_links: ['a'], failed: [{ unit: '', step: 'check', errors: 1 }] }))).toBeUndefined();
		expect(cutLinksOf(d({ hash: 'h' }))).toBeUndefined();
		expect(cutLinksOf(d({ hash: 'h', cut_links: ['a'] }, 'approved'))).toBeUndefined();
	});
});

describe('a machine that was made the builder', () => {
	it('says who named it, and what is to do', () => {
		const p = { by: 'ann', at: '2026-12-09T18:00:00Z' };
		expect(promotedLines(p).now).toMatch(/made the builder on .*, named by ann\. Its service file still says --follow/);
		expect(promotedLines(p).now).not.toMatch(/CI/);
		expect(promotedLines({ ...p, no_ci: true }, 1)).toEqual({ now: expect.stringContaining('waits for no CI'), todo: undefined });
		expect(promotedLines(p).todo).toMatch(/No runner.*requests wait.*runner-token add/);
	});
	it('says first that nobody builds, when it can\'t', () => {
		expect(followLines({ number: 2, cant_build: 'the key is gone', trouble: 'T' }).bad[0]).toBe('NOBODY BUILDS NOW. the key is gone');
	});
});
