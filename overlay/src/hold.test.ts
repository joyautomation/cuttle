import { describe, expect, it } from 'vitest';
import { followLines, reportedLines } from './card';
import { holdOf } from './hold';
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
		expect(holdOf(offer({ go_back: { leaves: B, units: [{ unit: 'tank', to: A }] } }), [unit('tank')])!.sure[0]).toContain('isn\'t known here');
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
		expect(followLines(held, [u]).bad).toEqual([`tank could not go back to ${'a'.repeat(12)}. It runs ${'b'.repeat(12)}. E`]);
	});
	it('shows on the builder who holds it', () => {
		const r = { name: 'plc-2', heard: 'now', number: 7, newest: 7, units: [] } as ReportedInstance;
		const say = (more: object) => reportedLines({ ...r, ...more }).filter((l) => l.bad).map((l) => l.text).join();
		expect(say({})).toBe('');
		expect(say({ held: { by: 'ann', at: '2026-12-31T18:00:00Z', left: B } })).toMatch(/^ann went back from the version b{12} there on .* It doesn't follow approved versions until/);
		expect(say({ heard: 'once', hold_unread: true })).toContain('ran nothing new');
	});
});
