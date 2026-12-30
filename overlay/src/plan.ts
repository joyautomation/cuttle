import type { Detail, PlanView } from './types';

export const MAX_STEPS = 12;
export const MAX_STEP = 2000;

/** The steps that wait for a person's approval, undefined when there are none. */
export const proposed = (d: Detail): string[] | undefined => {
	const r = d.rounds.at(-1);
	return d.state === 'questions' && r?.plan?.length ? r.plan : undefined;
};

/** The person changed the list, and Cuttle doesn't have it yet. */
export const stepsEdited = (d: { steps: string[]; stepsWere: string[] }) => JSON.stringify(d.steps) !== JSON.stringify(d.stepsWere);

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
/** A step is left to file or to finish. */
export const unfinished = (v: PlanView) => !!v.next || !!v.states?.some((s) => s !== 'applied' && !elsewhere.includes(s));

const count = (n: number) => (n === 1 ? '1 step' : `${n} steps`);
const dollars = (v: PlanView) => `$${v.budget_usd.toFixed(2).replace(/\.00$/, '')}`;
export const approveLabel = (n: number, v: PlanView) => `Approve this list: ${count(n)}, a budget of ${dollars(v)}${n === 1 ? '' : ' each'}`;
export const fileLabel = (v: PlanView) => `File step ${v.next}${v.again ? ' again' : ''}, with a budget of ${dollars(v)}`;

/** The list with the step at i moved by one place. */
export function moved(steps: string[], i: number, by: -1 | 1): string[] {
	const out = steps.slice(), j = i + by;
	if (j < 0 || j >= out.length) return out;
	[out[i], out[j]] = [out[j], out[i]];
	return out;
}
