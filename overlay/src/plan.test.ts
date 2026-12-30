import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { rowNotes, stateLabel } from './panel';
import { approveLabel, fileLabel, moved, planProblem, proposed, toSend, unfinished, waitsElsewhere } from './plan';
import type { Detail, Summary } from './types';

const fx = (n: string): Detail => JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/${n}.json`, 'utf8'));

test('only a request that waits for it proposes a list', () => {
	expect(proposed(fx('detail_plan'))).toHaveLength(3);
	for (const n of ['detail_planned', 'detail_questions', 'detail_step', 'detail_review']) expect(proposed(fx(n))).toBeUndefined();
});

test('a list that Cuttle would refuse is not sent', () => {
	expect(planProblem(['a'])).toBeUndefined();
	expect(planProblem([])).toBe('No step is left.');
	expect(planProblem(['a', ' \n'])).toBe('Step 2 has no text.');
	expect(planProblem(Array(12).fill('a'))).toBeUndefined();
	expect(planProblem(Array(13).fill('a'))).toMatch(/at most 12/);
	expect(planProblem(['😀'.repeat(2000) + ' '])).toBeUndefined();
	expect(planProblem(['a', 'x'.repeat(2001)])).toMatch(/^Step 2 is over/);
	expect(toSend([' a\nb ', 'c\n'])).toEqual(['a\nb', 'c']);
});

test('moving a step', () => {
	const l = ['a', 'b', 'c'];
	expect(moved(l, 1, -1)).toEqual(['b', 'a', 'c']);
	expect(moved(l, 1, 1)).toEqual(['a', 'c', 'b']);
	expect(moved(l, 0, -1)).toEqual(l);
	expect(moved(l, 2, 1)).toEqual(l);
	expect(l).toEqual(['a', 'b', 'c']);
});

test('the buttons say how many steps and what each may cost', () => {
	expect(approveLabel(7, { budget_usd: 10 })).toBe('Approve this list: 7 steps, a budget of $10 each');
	expect(approveLabel(1, { budget_usd: 2.5 })).toBe('Approve this list: 1 step, a budget of $2.50');
	expect(fileLabel({ budget_usd: 10, next: 2 })).toBe('File step 2, with a budget of $10');
	expect(fileLabel({ budget_usd: 10, next: 2, again: true })).toBe('File step 2 again, with a budget of $10');
});

test('a plan is finished when every step counts as applied', () => {
	const v = (...states: string[]) => ({ budget_usd: 10, states });
	expect(unfinished(v('applied', 'applied-here', 'unconfirmed'))).toBe(false);
	for (const s of ['', 'review', 'rejected', 'apply-failed']) expect(unfinished(v('applied', s))).toBe(true);
	expect(unfinished({ ...v('applied'), next: 1 })).toBe(true); // it was taken out by a revert
	expect([v('applied'), v('applied-here'), v('unconfirmed')].map(waitsElsewhere)).toEqual([false, true, true]);
});

test('the list tells a plan from questions', () => {
	const row = { state: 'questions', plan: true } as Summary;
	expect(rowNotes(row)).toEqual(['a plan to approve']);
	expect(rowNotes({ ...row, plan: undefined })).toEqual([]);
	expect(stateLabel('planned')).toBe('Planned');
});
