import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { foldText, mayKeep, nameOf, openRows, setLines, sourceLine, standsHead } from './stands';
import type { Detail, StandsValue } from './types';

const units = (JSON.parse(readFileSync('../internal/api/testdata/detail_stands.json', 'utf8')) as Detail).stands_on!;
const lines = (v: StandsValue) => setLines(v).map((l) => (l.amber ? '! ' : '') + l.text);
const of = (is: StandsValue['is'], sets: StandsValue['sets'], unit?: string, kind = 'setpoint'): StandsValue => ({ kind, name: 'A', file: 'f', is, sets, unit });

test('a value is said with its unit, and with what it was', () => {
	expect(units[0].values!.map(lines)).toEqual([['starts at 4.2 bar, was 3.8 bar'], ['max: taken away, was 20 L/s']]);
	expect(units[1].values!.map(lines)).toEqual([['starts at 4.5 m', 'min 0 m', 'max 5 m'], ['! no start value given'], ['on tag TooHigh', 'priority high', 'on delay 5s'],
		['for {member: Fault, type: Pump}', 'priority low'], ['on delay 1s'], ['starts at 2.0 m'], ['starts at {Hz: 0.0, Run: false}', 'type Pump', '! and 2 more: see the change below'], ['starts at false']]);
	expect(lines(of('modified', [{ key: 'max', now: '5' }], 'm'))).toEqual(['max 5 m, was not set']);
	// The two numbers are in two units: neither gets the new one.
	expect(lines(of('modified', [{ key: 'init', now: '450', was: '4.5' }, { key: 'unit', now: 'cm', was: 'm' }], 'cm'))).toEqual(['starts at 450, was 4.5', 'unit cm, was m']);
	expect(lines(of('deleted', [{ key: 'init', was: '4.5' }], 'm'))).toEqual(['starts at 4.5 m']);
	expect(lines(of('added', [{ key: 'init', now: 'null' }], 'm'))).toEqual(['starts at null']);
	expect(lines(of('added', [], 'm', 'input'))).toEqual([]);
	// Neither a text nor what stands for a value that wasn't read has a unit.
	expect(lines(of('added', [{ key: 'init', now: '"4.5 m"' }, { key: 'max', now: '(too long to read: see the change)' }], 'm'))).toEqual(['starts at "4.5 m"', 'max (too long to read: see the change)']);
});

test('the line above a list counts what is cut too', () => {
	expect(units.map(standsHead)).toEqual(['2 tags and alarms set, changed or gone, 1 quote not found', 'new, with 11 tags and alarms, 2 with no source given, 1 quote too short to tell']);
	expect(standsHead({ unit: 'a', values: units[0].values!.slice(0, 1) })).toBe('1 tag or alarm set, changed or gone');
	expect(standsHead({ unit: 'a', unread: ['x'] })).toBe('no tag or alarm that Reef can read has changed');
	expect(standsHead({ unit: 'a', new: true, unread: ['x'] })).toBe('new, and no tag or alarm could be listed');
	expect([units, units.slice(1), [{ unit: 'a', values: [of('modified', [{ key: 'max', now: '1' }])] }]].map(mayKeep)).toEqual([true, false, false]);
	expect(units[1].values!.filter((v) => !v.name).map(nameOf)).toEqual(['Alarm rule', 'Alarm defaults']);
	const many = { unit: 'a', values: Array(9).fill(units[0].values![0]) };
	expect([1, 3, 4].map((n) => openRows(Array(n).fill(many)))).toEqual([[5], [5, 5, 5], [0, 0, 0, 0]]);
	expect([foldText(3, 0), foldText(3, 1), foldText(0, 1), foldText(0, 4)]).toEqual(['Show 3', 'Show 3, and a note on what the list lacks', 'Show a note on what the list lacks', 'Show 4 notes on what the list lacks']);
	// Long texts take the room of more values, and one that is too long by itself is folded too.
	const big = (n: number) => of('added', [{ key: 'init', now: 'x'.repeat(n) }]);
	expect(openRows([{ unit: 'a', values: [big(300), big(300), big(300)] }, { unit: 'b', values: [big(900), big(1)] }, { unit: 'c' }])).toEqual([2, 0, 0]);
});

test('where a value came from: the label is Reef\'s, the words are quoted', () => {
	const all = units.flatMap((u) => u.values!.flatMap((v) => (v.sources ?? []).map((s) => { const l = sourceLine(s); return (l.amber ? '! ' : '') + l.before + (l.plan ? ` <${l.plan}>` : '') + (l.said ? ` | ${l.said.before}[${l.said.words}]${l.said.after}` : '') + (l.asked ? ` | ${l.asked}` : ''); })));
	expect(all).toEqual(['A person commented | [make it 4.2 bar]', '! Assumed. The agent quotes a person, and Reef didn\'t find it | [5 L/s]', 'starts at: Assumed | [90 % of the height]', 'min, max: A person said <r-20261209-0003> | It is [5 m high] and 4 m wide',
		"Assumed: the agent's own proposal was taken", 'priority, on delay: A person answered | [high, after 5 s]', '! on tag: no source given', "! Assumed. The agent didn't say why", '! no source given', 'A person said | [starts half full]',
		'! Assumed. The agent quotes one word of a person, which is too short to tell | [half]', 'A person answered | [no] | Does it start \\"running\\"?']);
	expect(sourceLine({ keys: ['init'], from: 'set', by: 'admin', at: '2027-01-02T14:02:00Z', was: '50.0' }).before).toMatch(/^starts at: Set by admin, .+ \(before: 50\.0\)$/);
	expect(sourceLine({ from: 'assumed', why: 'not-found' }).before).toBe('Assumed. The agent says that a person said it, and gives no words');
	expect(openRows([{ unit: 'a', values: [{ ...of('added', []), sources: [{ from: 'assumed', words: 'x'.repeat(900) }] }] }])).toEqual([0]);
});
