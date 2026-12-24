// Unsent text of one request's card, kept above the card so going back to the list keeps it. So is what an
// action that got no answer left: `noAnswer` is the line to show until the next action or a dismiss, `lost`
// counts those actions, and the card reads the request again for each.
export type Draft = { comment: string; reason: string; withdraw: string; mine: string; answers: string[]; qkey: string; round: number; noAnswer: string; lost: number };
/** A reactive draft: the card's boxes bind to it. */
export const newDraft = (): Draft => {
	const d = $state<Draft>({ comment: '', reason: '', withdraw: '', mine: '', answers: [], qkey: '', round: 0, noAnswer: '', lost: 0 });
	return d;
};
