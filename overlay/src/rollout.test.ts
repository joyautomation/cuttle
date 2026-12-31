import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { briefText, rolloutOf, stopText } from './rollout';
import type { Detail } from './types';

const fx = (n: string) => JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/${n}.json`, 'utf8')) as Detail;
const card = (over: Partial<NonNullable<Detail['rollout']>>, offer?: Detail['rollout_offer']): Detail => ({
	...fx('detail_applied'), rollout_offer: offer,
	rollout: { tries: [{ commit: 'c', at: '2026-12-31T10:00:00Z', boxes: [{ name: 'a', runs: ['x'] }, { name: 'b', runs: ['y'] }, { name: 'c' }, { name: 'e', runs: ['z'] }] }], has: ['a'], ...over },
});

describe('a change on its way from one instance to the next', () => {
	it('says who has it and who is next', () => {
		const v = rolloutOf(card({}, { seen: '1-0', can: ['stop'] }))!;
		expect(v.head).toBe('On 1 of 4 instances, on its way to the next.');
		expect(v.lines.map((l) => `${l.name} ${l.text}`)).toEqual(['a has the change.', 'b waits and is next.', 'c has nothing to change, and is brought along with the last one.', 'e waits.']);
		expect(v.can.stop).toContain('b may still get it');
		expect([v.can.again, v.can.without]).toEqual([undefined, undefined]);
	});
	it('names who may still get it after a stop by hand', () => {
		const v = rolloutOf(card({ stop: { why: 'by-hand', by: 'ana', at: '2026-12-31T10:05:00Z' } }, { seen: '1-5', can: ['again'] }))!;
		expect(v.head).toBe('Stopped. On 1 of 4 instances.');
		expect(v.notes).toEqual(['ana stopped it.', 'If b was on its way just then, it may still get the change.', 'Nothing else lands until this is tried again or reverted.']);
		expect(v.can.again).toContain('and then to b, c and e');
	});
	it('says where and why it stopped, and offers to go on without a silent one', () => {
		const v = rolloutOf(card({ has: ['a', 'b'], stop: { box: 'b', why: 'silent', at: '2026-12-31T10:05:00Z' } }, { seen: '1-5', can: ['without', 'again'] }))!;
		expect(v.lines[1]).toEqual({ name: 'b', text: 'has the change; it stopped here.', tone: 'bad' });
		expect(v.notes[0]).toBe("It stopped at b, which wasn't heard from for too long.");
		expect(v.can.without).toContain('how b does with it');
	});
	it('says why it can\'t be tried again', () => {
		expect(rolloutOf(fx('detail_stopped_commit_above'))!.notes.at(-1)).toMatch(/^It can't be tried again: somebody put a commit.*\.$/);
	});
	it('is silent before and after', () => {
		expect(rolloutOf(fx('detail_rolled_out'))).toBeUndefined();
		expect(rolloutOf(fx('detail_applied'))).toBeUndefined();
	});
	it('does without a list of instances', () => {
		const v = rolloutOf(card({ tries: [{ commit: 'c', at: '', boxes: null }], has: [], stop: { why: 'own-failed', at: '' } }))!;
		expect([v.head, v.lines]).toEqual(['Stopped. On its way to the instances.', []]);
		expect(v.notes[0]).toContain('could not be worked out');
	});
	it('has words for each reason, and shows nothing of a name as markup or control characters', () => {
		for (const why of ['by-hand', 'own-failed', 'no-token', 'silent', 'not-taken', 'refused', 'unwell', 'went-back', 'twice', 'disagrees', 'new-one'])
			expect(stopText({ why, box: 'b\u202e', at: '' }, 'a')).toMatch(/^[^\u202e]+\.$/);
	});
	it('fits a row', () => {
		expect(briefText({ has: 1, of: 3 })).toBe('on 1 of 3 instances');
		expect(briefText({ has: 2, of: 3, stopped: true, stopped_at: 'plc-2' })).toBe('stopped at plc-2, on 2 of 3 instances');
		expect(briefText({ has: 2, of: 3, stopped: true })).toBe('stopped, on 2 of 3 instances');
	});
});
