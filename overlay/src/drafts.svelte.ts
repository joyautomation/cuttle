// Unsent text of one request's card, kept above the card so going back to the list keeps it. So is what an
// action that got no answer left: `noAnswer` is the line to show until the next action or a dismiss, `lost`
// counts those actions, and the card reads the request again for each. `back` are the old and new initial values that were ticked for
// the units to start with, by backKey, `on` is the round that the card showed when the comment was begun (0: none is), and `unticked` those that Cuttle had to untick.
// `steps` is the plan as the person has it now, begun from the one of round `stepsOf`, `stepsWere`: the two are the same once Cuttle has the person's. `reword` are the
// steps of an approved plan that are being reworded, from 0.
import type { Unticked } from './card';
export type Draft = { comment: string; on: number; reason: string; withdraw: string; mine: string; answers: string[]; qkey: string; steps: string[]; stepsWere: string[]; stepsOf: number; reword: Record<number, string>; round: number; noAnswer: string; lost: number; back: Record<string, string>; unticked: Record<string, Unticked> };
/** A reactive draft: the card's boxes bind to it. */
export const newDraft = (): Draft => {
	const d = $state<Draft>({ comment: '', on: 0, reason: '', withdraw: '', mine: '', answers: [], qkey: '', steps: [], stepsWere: [], stepsOf: 0, reword: {}, round: 0, noAnswer: '', lost: 0, back: {}, unticked: {} });
	return d;
};
