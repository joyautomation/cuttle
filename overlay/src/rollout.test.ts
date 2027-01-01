import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { briefText, endedHolds, rolloutOf, rolloutPlanOf, stopText, unheardText } from './rollout';
import type { Detail } from './types';

const fx = (n: string) => JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/${n}.json`, 'utf8')) as Detail;
const card = (over: Partial<NonNullable<Detail['rollout']>>, offer?: Detail['rollout_offer']): Detail => ({
	...fx('detail_applied'), rollout_offer: offer,
	rollout: { tries: [{ commit: 'c', at: '2026-12-31T10:00:00Z', boxes: [{ name: 'a', runs: ['x'] }, { name: 'b', runs: ['y'] }, { name: 'c' }, { name: 'e', runs: ['z'] }] }], has: ['a'], ...over },
});

describe('a change on its way from one instance to the next', () => {
	it('says who has it and who is next', () => {
		const v = rolloutOf(card({}, { seen: '1-0', can: ['stop'] }))!;
		expect(v.head).toBe('Sent to 1 of 4 instances, on its way to the next.');
		expect(v.lines.map((l) => `${l.name} ${l.text}`)).toEqual(['a was sent the change.', 'b waits and is next.', 'c has nothing to change, and is brought along with the last one.', 'e waits.']);
		expect(v.can.stop).toContain('b may still get it');
		expect([v.can.again, v.can.without]).toEqual([undefined, undefined]);
	});
	it('names who may still get it after a stop by hand', () => {
		const v = rolloutOf(card({ stop: { why: 'by-hand', by: 'ana', at: '2026-12-31T10:05:00Z', next: 'b' } }, { seen: '1-5', can: ['again'] }))!;
		expect(v.head).toBe('Stopped. Sent to 1 of 4 instances.');
		expect(v.notes).toEqual(['ana stopped it.', 'If b was on its way just then, it may still get the change.', 'Nothing else lands until this is tried again or reverted.']);
		expect(v.can.again).toContain('and then to b, c and e');
	});
	it('says where and why it stopped, and offers to go on without a silent one', () => {
		const v = rolloutOf(card({ has: ['a', 'b'], stop: { box: 'b', why: 'silent', at: '2026-12-31T10:05:00Z' } }, { seen: '1-5', can: ['without', 'again'] }))!;
		expect(v.lines[1]).toEqual({ name: 'b', text: 'was sent the change; it stopped here.', tone: 'bad' });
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
		for (const why of ['by-hand', 'own-failed', 'no-token', 'silent', 'not-taken', 'refused', 'unwell', 'went-back', 'twice', 'disagrees', 'held', 'hold-unread', 'new-one'])
			expect(stopText({ why, box: 'b\u202e', at: '' }, 'a')).toMatch(/^[^\u202e]+\.$/);
	});
	it('fits a row', () => {
		expect(briefText({ has: 1, of: 3 })).toBe('sent to 1 of 3 instances');
		expect(briefText({ has: 2, of: 3, stopped: true, stopped_at: 'plc-2' })).toBe('stopped at plc-2, sent to 2 of 3 instances');
		expect(briefText({ has: 2, of: 3, stopped: true })).toBe('stopped, sent to 2 of 3 instances');
	});
});

describe('before the approval', () => {
	it('says the order, and where it would stop as things are', () => {
		const v = rolloutPlanOf(fx('detail_review'))!;
		expect(v.lines.map((l) => `${l.name} ${l.text}`)).toEqual(['dev-1 (the builder) changes lift-station.', 'plc-2 changes booster and intake and stops old-pump.', 'plc-3 changes tank.', 'plc-4 has nothing to change, and is brought along with the last one.']);
		expect(v.notes).toEqual(["Each gets it once the one before has run it well for 5 minutes. If one doesn't, it stops there, and nobody after it gets the change."]);
		expect(v.troubles).toHaveLength(2);
		expect(v.troubles[0].command).toBe("cuttle instance-token add --state <the builder's state folder> --name plc-2 --out plc-2.token");
		expect(v.troubles[1]).toEqual({ text: "plc-3 isn't heard from now. If that lasts, the change stops there." });
		expect(v.hand).toBeUndefined();
	});
	it('names on a revert who goes back first, what else goes out, and whom it changes besides', () => {
		const v = rolloutPlanOf(fx('detail_undo_several'))!;
		expect(v.lines[1].text).toBe('changes booster. It has what this takes out.');
		expect(v.notes[0]).toContain('go back first, each once the one before has been well for 1 minute.');
		expect(v.notes[1]).toMatch(/^Each of the others gets it once/);
		expect(v.notes[2]).toBe('It takes out more than r-20261212-0003, which is on its way now: Rename the booster pump (r-20261211-0001) and Trip P-2 on high discharge pressure (r-20261209-0007) too. So it also changes plc-3, which never got r-20261212-0003.');
		expect(v.hand!.head).toMatch(/^Somebody put 5 commits of their own on main after r-20261212-0003\./);
		expect(v.hand!.commits[0]).toEqual({ sha: '9a8b7c6d', text: 'Raise the high level limit, by Ana' });
		expect(v.hand!.end).toBe('They change lift-station, tank and files that every unit reads. After this revert, r-20261212-0003 can be filed again, and then goes out on top of them.');
	});
	it('says of a change that was everywhere that they get back what they ran well', () => {
		const d = fx('detail_undo_several'), { ends: _, by_hand: __, ...p } = d.rollout_plan!;
		const v = rolloutPlanOf({ ...d, rollout_plan: p })!;
		expect(v.lines[1].text).toBe('changes booster. It gets files again that it ran well before.');
		expect(v.notes[0]).toMatch(/^Those that get files again that they ran well before go first, each once/);
		expect(v.notes).toHaveLength(3);
	});
	it('says how long the last instance keeps what a slow revert takes out', () => {
		const d = fx('detail_undo_several'), { ends: _, by_hand: __, ...p } = d.rollout_plan!;
		const last = (boxes: typeof p.boxes, more = {}) => rolloutPlanOf({ ...d, ...more, rollout_plan: { ...p, boxes } })!.notes.find((n) => n.startsWith('Until its turn'));
		// the builder and plc-2 a minute each
		expect(last(p.boxes)).toBe('Until its turn, an instance keeps what this takes out. plc-3 is the last one: about 2 minutes if all goes well, and longer if the change stops on the way.');
		const slow = p.boxes.map((b) => ({ ...b, back: false }));
		expect(last(slow)).toContain('plc-3 is the last one: about 10 minutes if');
		// nobody waits for one with nothing to change, and it isn't the last
		expect(last([slow[0], { name: 'plc-0' }, slow[1], slow[2], { name: 'plc-4' }])).toContain('plc-3 is the last one: about 10 minutes if');
		expect(last(p.boxes.slice(0, 2))).toBeUndefined(); // all are quick
		expect(last([{ name: 'dev-1', own: true }, slow[2]])).toBeUndefined(); // it gets it at once
		expect(last(slow, { undo: undefined, revert_of: undefined })).toBeUndefined(); // no revert
		expect(rolloutPlanOf(d)!.notes.some((n) => n.startsWith('Until its turn'))).toBe(false); // plc-3 never got it
	});
	it('says of a revert of a revert that it brings something back, and that nobody is quick', () => {
		const v = rolloutPlanOf(fx('detail_undo_revert'))!;
		expect(v.lines.map((l) => l.text)).toEqual(['(the builder) changes lift-station.', 'changes booster.', 'has nothing to change, and is brought along with the last one.']);
		expect(v.notes).toEqual(['This takes out a revert, so it brings back what somebody took out. It goes as slowly as any change, also to those that ran it well before.',
			"Each gets it once the one before has run it well for 5 minutes. If one doesn't, it stops there, and nobody after it gets the change."]);
		// among others: plc-2 has the revert that it takes out, so nobody may say that it never got it
		const d = fx('detail_undo_several'), p = d.rollout_plan!;
		const two = rolloutPlanOf({ ...d, rollout_plan: { ...p, brings_back: true, boxes: p.boxes.map((b) => ({ ...b, back: false })) } })!;
		expect(two.notes[2]).toMatch(/^It takes out more than .* too\.$/);
	});
	it('names the commits when the order is not known, and says nothing when nobody follows', () => {
		const d = fx('detail_undo_several');
		expect(rolloutPlanOf({ ...d, rollout_plan: { ...d.rollout_plan!, boxes: [] } })!.hand!.commits).toHaveLength(2);
		expect(rolloutPlanOf({ ...d, rollout_plan: undefined })).toBeUndefined();
		expect(rolloutPlanOf({ ...d, state: 'approved' })).toBeUndefined();
	});
	it('says that the approval of a revert stopped it, and that this one has none any more', () => {
		const v = rolloutOf(fx('detail_stopped_revert'))!;
		expect(v.notes[0]).toBe('admin approved r-20261210-0009, which takes this out, so it stopped.');
		expect(v.notes).toContain("r-20261210-0009 isn't approved now. This stays stopped until somebody approves a revert of it or tries it again.");
		expect(rolloutOf({ ...fx('detail_stopped_revert'), rollout_offer: { seen: 'x' } })!.notes.join()).not.toContain('approved now');
	});
	it('gives the words of a refused go-ahead', () => {
		expect(rolloutOf(fx('detail_not_signed'))!.notes[0]).toBe('It stopped before plc-2, as its go-ahead was refused: another builder took over: the git server has its go-ahead.');
	});
	it('says of one that is left out that nothing waits for it', () => {
		expect(rolloutOf(fx('detail_not_signed'))!.lines.map((l) => `${l.name} ${l.text}`)).toEqual(['dev-1 was sent the change.', "plc-2 wasn't sent it; it stopped here.",
			'plc-3 was sent the change.', "plc-4 wasn't sent it yet. The change goes on without waiting for it."]);
	});
	it('says that a new try starts from the first instance, and one that goes on does not', () => {
		const stop = { box: 'b', why: 'silent', at: '2026-12-31T10:10:00Z' } as NonNullable<Detail['rollout']>['stop'];
		expect(rolloutOf(card({ stop }, { seen: 'x', can: ['again'], new_try: true }))!.can.again).toMatch(/new version and starts again from the first instance/);
		expect(rolloutOf(card({ stop }, { seen: 'x', can: ['again'] }))!.can.again).toMatch(/^It goes on from where it stopped, and then to b, c and e, one instance after the other\.$/);
	});
	it('says what ends a stop at one that loses a unit and is not heard', () => {
		const at = (why: string, stops?: string[]) => { const d = card({ stop: { box: 'b', why, at: '2026-12-31T10:10:00Z' } as NonNullable<Detail['rollout']>['stop'] }, { seen: 'x', can: ['again'] }); d.rollout!.tries[0].boxes![1].stops = stops; return rolloutOf(d)!.notes.join(' '); };
		expect(at('silent', ['old'])).toMatch(/takes old away from b, which may still run it, .* It goes on once b is heard again and you press Try again\. Until then nothing else lands\./);
		expect(at('no-token', ['old'])).toContain('cuttle instance-token add --state <state folder> --name b --out b.token. Until then nothing else lands.');
		expect(at('silent')).toContain('Nothing else lands until this is tried again or reverted.');
		expect(at('refused', ['old'])).not.toContain('may still run it');
	});
	it('says when this Cuttle can move nothing', () => {
		expect(rolloutOf(card({}))!.notes.join()).toContain('without its git server or its signing key');
		expect(rolloutOf(card({}, { seen: 'x', can: ['stop'] }))!.notes.join()).not.toContain('signing key');
	});
	it('names at the end those that nobody heard', () => {
		expect(unheardText(fx('detail_rolled_out'))).toMatch(/^It was sent to every instance, but when it ended plc-2 had not been heard since .+ and plc-3 was not heard at all\. So nobody knows whether it runs well there\. And plc-4 did not run it: fan ran the version 5d0f3c2a9e1b\. Nobody waited for it, .+ Look at its own page\.$/);
		const say = (...unwell: object[]) => unheardText({ rollout: { end: 'done', unwell } } as unknown as Detail);
		expect(say({ name: 'b', unit: 'u', what: 'down' })).toContain('when it ended b did not run it: u was down. Nobody waited for it');
		expect(say({ name: 'b', unit: 'u', what: 'unwell' })).toContain('b was not well with it: u ran it and was not healthy.');
		expect(say({ name: 'b', unit: 'u', what: 'still-runs' })).toContain('b still ran u, which this takes away.');
		expect(say({ name: 'b', what: 'trouble' }, { name: 'c', what: 'trouble' })).toContain('something was wrong there and c ran it and said that something was wrong there. Nobody waited for them');
		expect(unheardText(fx('detail_stopped'))).toBeUndefined();
	});
	it('says what became of the one that was on its way at a stop', () => {
		expect(rolloutOf(fx('detail_stopped'))!.notes[1]).toBe('plc-2 was on its way just then, and got the change.');
	});
});

describe('an instance that a person holds', () => {
	const at = '2026-12-10T09:40:00Z', left = '7e6d5c4b3a29180f7e6d5c4b3a29180f7e6d5c4b';
	it('is said before the approval, with what the change does to it', () => {
		const d = fx('detail_held_plan'), v = rolloutPlanOf(d)!, t = Object.fromEntries(v.lines.map((l) => [l.name, l.text]));
		expect(t['plc-2']).toMatch(/^changes booster\. It is held by Ana since .+ on the version before "Add a low level alarm"\. This ends that, and brings "Add a low level alarm" there too\.$/);
		expect(t['plc-3']).toMatch(/^changes tank\. It is held by Ana since .+ on an older version\. This is what it runs, so that ends by itself, and nothing restarts there for it\.$/);
		expect(t['plc-4']).toMatch(/^is held by Ana since .+, and stays so: this gives it nothing new, and nobody waits for it\.$/);
		expect(v.troubles).toHaveLength(1);
		expect(v.troubles[0].text).toMatch(/^The change will stop at plc-5: .+ Press Let go on plc-5's own front page\./);
		expect(v.troubles[0].command).toBe('cuttle instance let-go --state <its state folder> --by <your name>');
	});
	it('only those that the change ends go along with the click', () => {
		const boxes = fx('detail_held_plan').rollout_plan!.boxes.flatMap((b) => (b.held ? [{ name: b.name, ...b.held }] : []));
		expect(boxes).toHaveLength(3);
		expect(endedHolds(boxes)).toEqual([{ name: 'plc-2', by: 'Ana', at, left }]);
		expect(endedHolds(boxes.slice(1))).toBeUndefined();
		expect(endedHolds(undefined)).toBeUndefined();
	});
	it('stops the change, and trying again says what that ends', () => {
		const v = rolloutOf(fx('detail_held'))!;
		expect(v.notes[0]).toMatch(/^It stopped at plc-2: Ana went back there on .+, so its units are held on what they ran before\.$/);
		expect(v.can.again).toMatch(/^plc-2 is held by Ana since .+ This ends that, and brings "Add a low level alarm" there too\. It goes on from where it stopped/);
		expect(stopText({ why: 'hold-unread', box: 'plc-2', at }, 'dev-1')).toMatch(/Press Let go on plc-2's own front page\. .+cuttle instance let-go --state/);
	});
	it('is named at the end', () => {
		expect(unheardText(fx('detail_held_end'))).toMatch(/^It was sent to every instance, but when it ended plc-3 was held by Ana since .+ and plc-4 couldn't read whether somebody holds it\. So they don't run this\.$/);
	});
});
