import { describe, expect, it } from 'vitest';
import { followLines, reportedLines } from './card';
import { heldLost, holdOf } from './hold';
import type { Follows, ReportedInstance, UnitStatus } from './types';

const A = 'a'.repeat(40), B = 'b'.repeat(40);
const unit = (unit: string, commit = B, more: object = {}) => ({ unit, commit, healthy: !!commit, ...more }) as unknown as UnitStatus;
const offer = (more: Partial<Follows> = {}): Follows => ({ number: 7, commit: B, go_back: { leaves: B, units: [{ unit: 'tank', to: A }, { unit: 'pump', to: A }], changes: ['Raise the limit'] }, ...more });
const held: Follows = { number: 7, commit: B, held: { by: 'ann', at: '2026-12-31T18:00:00Z', left: B, units: [{ unit: 'tank', to: A }], down: ['pump'] } };

describe('going back at the machine', () => {
	it('has nothing to click when there is nothing to leave', () => {
		expect(holdOf({ number: 7 })).toBeUndefined();
		expect(holdOf(offer(), [unit('tank', ''), unit('pump', '')])).toBeUndefined();
	});
	it('says before the click what it leaves, what moves, and who hears of it', () => {
		const v = holdOf(offer(), [unit('tank'), unit('pump', '')])!;
		expect([v.what, v.commit, v.red, v.now]).toEqual(['go-back', B, false, []]);
		const s = v.sure.join('\n');
		expect(s).toContain('It leaves: "Raise the limit".');
		expect(s).toContain(`tank goes back to ${A.slice(0, 12)}, which it ran before, and restarts for it. No other unit is touched.`);
		expect(s).toContain('values that are saved now');
		expect(s).toContain('pump is down and isn\'t touched.');
		expect(s).toContain('The builder isn\'t told');
		expect(holdOf(offer({ reports: {} }), [unit('tank')])!.sure.join()).toContain('The builder is told who did it.');
		expect(holdOf(offer({ reports: { trouble: 'x' } }), [unit('tank')])!.sure.join()).toContain('once it takes reports');
		const unseen = 'the next approved change that gives this machine other files also brings back what you leave';
		for (const [reports, warns] of [[undefined, true], [{ trouble: 'x' }, true], [{}, false]] as const) expect(holdOf(offer({ reports }), [unit('tank')])!.sure.join().includes(unseen)).toBe(warns);
		expect(holdOf(offer({ go_back: { ...offer().go_back!, more: true } }), [unit('tank')])!.sure[0]).toBe('It leaves, among others: "Raise the limit".');
		expect(holdOf(offer({ go_back: { leaves: B, units: [{ unit: 'tank', to: A }] } }), [unit('tank')])!.sure[0]).toContain('isn\'t known here');
	});
	it('names a unit that stays and reads from one that goes back', () => {
		const say = (...us: UnitStatus[]) => holdOf(offer(), us)!.sure.filter((l) => l.includes('reads tags of'));
		expect(say(unit('tank'), unit('pump'), unit('lift', B, { reads: ['well', 'tank', 'pump'] }))).toEqual(['lift stays as it is and reads tags of tank and pump. If the older version lacks one of them, or has it as another type, lift goes on without a right value for it, and this page says so.']);
		expect(say(unit('tank', B, { reads: ['pump'] }), unit('pump'), unit('lift', B, { reads: ['well'] }), unit('fan', '', { reads: ['tank'] }))).toEqual([]);
	});
	it('lists what the older version did not take over, for the units that run it', () => {
		const apply = { unit: 'tank', ok: true, lost: { n: 1, at: '2026-12-31T18:00:00Z', lines: [{ kind: 'lost-gone', names: ['LevelSP'] }] } };
		const [x, ...more] = heldLost(held, [unit('tank', A, { last_apply: apply }), unit('pump', A, { last_apply: { ...apply, unit: 'pump' } })]);
		expect([more.length, x.unit, x.head]).toEqual([0, 'tank', '1 saved value was not taken over by tank.']);
		expect(x.lines[0].text).toContain('LevelSP');
		expect(x.end).toContain('Letting go doesn\'t bring them back');
		expect(heldLost(held, [unit('tank', B, { last_apply: apply })])).toEqual([]);
		expect(heldLost(offer(), [unit('tank', A, { last_apply: apply })])).toEqual([]);
	});
	it('says after it that the machine doesn\'t follow, until somebody lets go', () => {
		const v = holdOf(held)!;
		expect([v.what, v.commit, v.red]).toEqual(['let-go', B, true]);
		expect(v.now[0]).toMatch(/^THIS MACHINE DOESN'T FOLLOW APPROVED VERSIONS\. ann went back from the version b{12} on .*holds tank on a{12}\./);
		expect(v.now[1]).toBe('pump didn\'t run that version, so it wasn\'t touched.');
	});
	it('says so too when the hold can\'t be read', () => {
		const v = holdOf({ ...held, held: undefined, hold_unread: 'it is damaged' })!;
		expect([v.what, v.commit, v.red]).toEqual(['let-go', '', true]);
		expect(v.now[0]).toContain('(it is damaged)');
	});
	it('says when a unit could not go back', () => {
		const u = unit('tank', B, { last_apply: { ok: false, error: 'E' } });
		expect(followLines(held, [u]).bad).toEqual([`tank could not go back to ${'a'.repeat(12)}. It runs ${'b'.repeat(12)}. E It is tried again when Cuttle starts here; or let go, and go back again.`]);
	});
	it('shows on the builder who holds it', () => {
		const r = { name: 'plc-2', heard: 'now', number: 7, newest: 7, units: [] } as ReportedInstance;
		const say = (more: object) => reportedLines({ ...r, ...more }).filter((l) => l.bad).map((l) => l.text).join();
		expect(say({})).toBe('');
		expect(say({ held: { by: 'ann', at: '2026-12-31T18:00:00Z', left: B } })).toMatch(/^ann went back from the version b{12} there on .* It doesn't follow approved versions until/);
		expect(say({ heard: 'once', hold_unread: true })).toContain('ran nothing new');
	});
});
