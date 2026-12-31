import { readFileSync } from 'node:fs';
import { expect, test } from 'vitest';
import { rowNotes, stateLabel } from './panel';
import { approveLabel, fileLabel, moved, openStep, planProblem, planSays, proposed, stepRequests, stepsEdited, toSend, waitsElsewhere } from './plan';
import { olderThanSteps } from './plan';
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
	expect(approveLabel(7, { budget_usd: 10 })).toBe('Approve this list and file step 1: 7 steps, a budget of $10 each');
	expect(approveLabel(1, { budget_usd: 2.5 })).toBe('Approve this list and file step 1: 1 step, a budget of $2.50');
	expect(fileLabel({ budget_usd: 10, next: 2 })).toBe('File step 2 and go on, with a budget of $10');
	expect(fileLabel({ budget_usd: 10, next: 2, again: true })).toBe('File step 2 again and go on, with a budget of $10');
});

test('what an approved plan does, and which step is open', () => {
	expect(planSays(fx('detail_planned_open'))).toMatch(/^Cuttle files the next step by itself/);
	expect(planSays(fx('detail_planned'))).toBe('The plan is stopped: Cuttle files nothing. Step 2 was rejected.');
	const never = fx('detail_planned'); delete never.plan!.now; delete never.plan!.why;
	expect(planSays(never)).toMatch(/^No step is filed until you say so/);
	expect(['detail_planned_open', 'detail_planned_stopped', 'detail_planned', 'detail_planned_ended'].map((n) => openStep(fx(n)))).toEqual([2, 2, undefined, undefined]);
	const v = (s: string) => ({ budget_usd: 10, states: [s] });
	expect(['applied', 'applied-here', 'unconfirmed'].map((s) => waitsElsewhere(v(s)))).toEqual([false, true, true]);
	expect(openStep({ ...fx('detail_planned'), plan_view: v('merged') })).toBeUndefined();
	const done = { ...fx('detail_planned'), plan_view: v('merged') }; done.plan!.now = 'done';
	expect(planSays(done)).toBe('Every step was applied, merged or left out.');
	expect(planSays({ ...done, plan_view: v('applied') })).toBe('Every step was applied or left out.');
});

test('the requests that the steps are and were', () => {
	expect(stepRequests(null)).toEqual([]);
	expect(stepRequests(fx('detail_plan'))).toEqual([]);
	const d = fx('detail_planned_open');
	d.plan!.steps[1].earlier = ['r-1'];
	expect(stepRequests(d)).toEqual(['r-20261209-0011', 'r-20261209-0012', 'r-1']);
});

test('what the person wrote and Cuttle does not have', () => {
	const d = { steps: ['a'], stepsWere: ['a'], reword: {} as Record<number, string> };
	expect(stepsEdited(d)).toBe(false);
	expect(stepsEdited({ ...d, steps: ['b'] })).toBe(true);
	expect(stepsEdited({ ...d, reword: { 1: 'b' } })).toBe(true);
});

test('the list tells a plan from questions', () => {
	const row = { state: 'questions', plan: true } as Summary;
	expect(rowNotes(row)).toEqual(['a plan to approve']);
	expect(rowNotes({ ...row, plan: undefined })).toEqual([]);
	expect(['runs', 'stopped', 'done', 'ended'].map((plan_now) => rowNotes({ state: 'planned', plan_now } as Summary)[0])).toEqual(['its steps are being built', 'the plan is stopped', 'the plan is done', 'the plan was ended']);
	expect(stateLabel('planned')).toBe('Planned');
});

test('the assumptions are older than the steps that a person changed', () => {
	const d = fx('detail_planned_ended');
	const says = (...n: number[]) => { d.plan_view!.reworded = n; return olderThanSteps(d); };
	expect(olderThanSteps(d)).toMatch(/^The agent wrote these before step 2 was reworded\. /); // as the fixture has it
	expect(says(1, 3)).toContain('before steps 1 and 3 were reworded.');
	expect(says(1, 2, 3)).toContain('before steps 1, 2 and 3 were reworded.');
	expect(says()).toBeUndefined();
	expect(olderThanSteps(fx('detail_planned'))).toBeUndefined();
	expect(olderThanSteps(fx('detail_plan'))).toBeUndefined();
	expect(olderThanSteps(fx('detail_review'))).toBeUndefined();
});
