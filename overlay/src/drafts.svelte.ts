// Unsent text of one request's card, kept above the card so going back to the list keeps it.
export type Draft = { comment: string; reason: string; mine: string; answers: string[]; qkey: string; round: number };
/** A reactive draft: the card's boxes bind to it. */
export const newDraft = (): Draft => {
	const d = $state<Draft>({ comment: '', reason: '', mine: '', answers: [], qkey: '', round: 0 });
	return d;
};
