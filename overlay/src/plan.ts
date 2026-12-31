import type { Detail, PlanView } from './types';

export const MAX_STEPS = 12;
export const MAX_STEP = 2000;

/** The steps that wait for a person's approval, undefined when there are none. */
export const proposed = (d: Detail): string[] | undefined => {
	const r = d.rounds.at(-1);
	return d.state === 'questions' && r?.plan?.length ? r.plan : undefined;
};

/** The person changed the list, and Cuttle doesn't have it yet. */
export const stepsEdited = (d: { steps: string[]; stepsWere: string[]; reword: Record<number, string> }) => JSON.stringify(d.steps) !== JSON.stringify(d.stepsWere) || Object.keys(d.reword).length > 0;

/** The steps as they are sent: Cuttle takes no space at an end, and a text box shows none. */
export const toSend = (steps: string[]) => steps.map((s) => s.trim());

/** Why the list can't be approved as it is now. */
export function planProblem(steps: string[]): string | undefined {
	if (!steps.length) return 'No step is left.';
	if (steps.length > MAX_STEPS) return `A plan has at most ${MAX_STEPS} steps.`;
	const sent = toSend(steps), empty = sent.findIndex((s) => !s), long = sent.findIndex((s) => [...s].length > MAX_STEP);
	if (empty >= 0) return `Step ${empty + 1} has no text.`;
	return long >= 0 ? `Step ${long + 1} is over ${MAX_STEP} characters.` : undefined;
}

const elsewhere = ['applied-here', 'unconfirmed'];
/** Some step counts as applied while other instances haven't confirmed it. */
export const waitsElsewhere = (v: PlanView) => !!v.states?.some((s) => elsewhere.includes(s));
/** Some step changed only units that no instance ran when it was merged. */
export const onlyMerged = (v?: PlanView) => !!v?.states?.includes('merged');

const count = (n: number) => (n === 1 ? '1 step' : `${n} steps`);
const dollars = (v: PlanView) => `$${v.budget_usd.toFixed(2).replace(/\.00$/, '')}`;
export const approveLabel = (n: number, v: PlanView) => `Approve this list and file step 1: ${count(n)}, a budget of ${dollars(v)}${n === 1 ? '' : ' each'}`;
export const fileLabel = (v: PlanView) => `File step ${v.next}${v.again ? ' again' : ''} and go on, with a budget of ${dollars(v)}`;

/** The list with the step at i moved by one place. */
export function moved(steps: string[], i: number, by: -1 | 1): string[] {
	const out = steps.slice(), j = i + by;
	if (j < 0 || j >= out.length) return out;
	[out[i], out[j]] = [out[j], out[i]];
	return out;
}

/** What Cuttle does with an approved plan, for the card. */
export function planSays(d: Detail): string {
	const p = d.plan!;
	switch (p.now) {
		case 'runs': return 'Cuttle files the next step by itself when the one before it is applied or merged.';
		case 'stopped': return `The plan is stopped: Cuttle files nothing. ${p.why ?? ''}`.trim();
		case 'done': return onlyMerged(d.plan_view) ? 'Every step was applied, merged or left out.' : 'Every step was applied or left out.';
		case 'ended': return 'The plan was ended: nothing that is left is filed.';
		default: return 'No step is filed until you say so. From then on Cuttle files the next ones by itself.';
	}
}

/** The step whose request is open, from 1. It goes on when the plan is stopped. */
export function openStep(d: Detail): number | undefined {
	const ended = ['', 'applied', 'applied-here', 'unconfirmed', 'merged', 'rejected', 'failed', 'apply-failed'];
	const i = d.plan_view?.states?.findIndex((s) => !ended.includes(s)) ?? -1;
	return i < 0 ? undefined : i + 1;
}

/** The requests that an approved plan's steps are and were: what becomes of them changes the plan's card. */
export const stepRequests = (d: Detail | null): string[] => d?.plan?.steps.flatMap((s) => [...(s.request ? [s.request] : []), ...(s.earlier ?? [])]) ?? [];

/** Stands with the agent's assumptions once a person changed a step: which of them still hold, Cuttle can't know. */
export function olderThanSteps(d: Detail): string | undefined {
	const n = (d.plan && d.plan_view?.reworded) || [];
	if (!n.length) return undefined;
	const which = n.length === 1 ? `step ${n[0]} was` : `steps ${n.slice(0, -1).join(', ')} and ${n.at(-1)} were`;
	return `The agent wrote these before ${which} reworded. Some may not hold any more: what counts is the text of each step.`;
}
