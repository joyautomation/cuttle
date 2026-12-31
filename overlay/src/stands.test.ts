import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { mayKeep, nameOf, openRows, setLines, standsHead } from './stands';
import type { Detail, StandsValue } from './types';

const units = (JSON.parse(readFileSync('../internal/api/testdata/detail_stands.json', 'utf8')) as Detail).stands_on!;
const lines = (v: StandsValue) => setLines(v).map((l) => (l.amber ? '! ' : '') + l.text);
const of = (is: StandsValue['is'], sets: StandsValue['sets'], unit?: string, kind = 'setpoint'): StandsValue => ({ kind, name: 'A', file: 'f', is, sets, unit });

test('a value is said with its unit, and with what it was', () => {
	expect(units[0].values!.map(lines)).toEqual([['starts at 4.2 bar, was 3.8 bar'], ['max: taken away, was 20 L/s']]);
	expect(units[1].values!.map(lines)).toEqual([['starts at 4.5 m', 'min 0 m', 'max 5 m'], ['! no start value given'], ['on tag TooHigh', 'priority high', 'on delay 5s'],
		['for {member: Fault, type: Pump}', 'priority low'], ['on delay 1s'], ['starts at 2.0 m'], ['starts at {Hz: 0.0, Run: false}', 'type Pump'], ['starts at false']]);
	expect(lines(of('modified', [{ key: 'max', now: '5' }], 'm'))).toEqual(['max 5 m, was not set']);
	// The two numbers are in two units: neither gets the new one.
	expect(lines(of('modified', [{ key: 'init', now: '450', was: '4.5' }, { key: 'unit', now: 'cm', was: 'm' }], 'cm'))).toEqual(['starts at 450, was 4.5', 'unit cm, was m']);
	expect(lines(of('deleted', [{ key: 'init', was: '4.5' }], 'm'))).toEqual(['starts at 4.5 m']);
	expect(lines(of('added', [{ key: 'init', now: 'null' }], 'm'))).toEqual(['starts at null']);
	expect(lines(of('added', [], 'm', 'input'))).toEqual([]);
});

test('the line above a list counts what is cut too', () => {
	expect(units.map(standsHead)).toEqual(['2 tags and alarms set, changed or gone', 'new, with 11 tags and alarms']);
	expect(standsHead({ unit: 'a', values: units[0].values!.slice(1) })).toBe('1 tag or alarm set, changed or gone');
	expect(standsHead({ unit: 'a', unread: ['x'] })).toBe('no tag or alarm that Cuttle can read has changed');
	expect(standsHead({ unit: 'a', new: true, unread: ['x'] })).toBe('new, and no tag or alarm could be listed');
	expect([units, units.slice(1), [{ unit: 'a', values: [of('modified', [{ key: 'max', now: '1' }])] }]].map(mayKeep)).toEqual([true, false, false]);
	expect(units[1].values!.filter((v) => !v.name).map(nameOf)).toEqual(['Alarm rule', 'Alarm defaults']);
	expect([1, 3, 4].map((n) => openRows(Array(n).fill(units[0])))).toEqual([5, 5, 0]);
});
