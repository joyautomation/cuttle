// Readies naut's diagram models for Nautilus's viewer.
//
// The viewer is pinned (diagram/NAUTILUS_PIN, ed51cd7f6) and we neither fork
// nor patch it. Its diffs match LD rungs and SFC transitions by naut's `key`
// when every one on both sides has a key, and else, without a word, by names and
// ids that come from line numbers (ladder.ts diffLd, sfc.ts diffSfc). So a model
// without keys is refused here: the card shows the text then.
//
// LD models are passed on as they are: a rung keeps its name in the picture.
//
// SFC transitions get trans.id := "tr:" + key in BOTH models. The viewer draws
// them by id (SfcView.svelte) and throws on a repeat, and the id of an unnamed
// one is its line: two on one line have the same. sfc.ts keys pinned positions
// (layout) by st:/tr:/ac:, so the tr: entries of layout are renamed with it.
//
// FBD needs nothing (nodes are matched by id, from names).
//
// A key of an unnamed rung is its position (`#3`, `pou/#2`): an insert above
// still shifts every one below it. That is true, not a bug of ours, and the
// card says so (hasPositionKeys).

export type Lang = 'ld' | 'fbd' | 'sfc';
type Rec = Record<string, unknown>;

const isRec = (v: unknown): v is Rec => typeof v === 'object' && v !== null && !Array.isArray(v);

/** An unnamed rung's key is `#<n>` or `<pou>/#<n>`, optionally with a `~<n>` repeat. */
export const POSITION_KEY = /(^|\/)#\d+(~\d+)?$/;

/** An unnamed SFC transition's key is `<from>><to>`, with `~<n>` when it repeats. */
const SFC_REPEAT = /~\d+$/;

/** True when the model has an unnamed LD rung or SFC transition: it is matched by position. */
export function hasPositionKeys(lang: Lang | undefined, model: unknown): boolean {
	if (!isRec(model)) return false;
	if (lang === 'ld' && Array.isArray(model.rungs))
		return model.rungs.some((r) => isRec(r) && typeof r.key === 'string' && POSITION_KEY.test(r.key));
	if (lang === 'sfc' && Array.isArray(model.trans))
		return model.trans.some((t) => isRec(t) && typeof t.key === 'string' && t.key.includes('>') && (SFC_REPEAT.test(t.key) || !t.name));
	return false;
}

/** What the viewer is posted: its message type and the two models. */
export interface Posted { type: 'ldDiff' | 'sfcDiff' | 'diff'; base: unknown; head: unknown }

/**
 * Returns the message that makes the viewer diff base..head, or why it cannot
 * (a model that is not the shape naut documents). Never throws, never edits
 * its input.
 */
export function diffMessage(lang: Lang, base: unknown, head: unknown): Posted | { error: string } {
	if (lang === 'fbd') {
		return isRec(base) && isRec(head) ? { type: 'diff', base, head } : { error: 'the diagram model was not understood' };
	}
	if (lang === 'ld') {
		const r = keyLd(base, head);
		return r ? { type: 'ldDiff', base: r[0], head: r[1] } : { error: 'the ladder model has no rung keys' };
	}
	const r = keySfc(base, head);
	return r ? { type: 'sfcDiff', base: r[0], head: r[1] } : { error: 'the SFC model has no transition keys' };
}

const rungsOf = (m: unknown): Rec[] | undefined =>
	isRec(m) && Array.isArray(m.rungs) && m.rungs.every((r) => isRec(r) && typeof r.key === 'string' && r.key !== '') ? (m.rungs as Rec[]) : undefined;

function keyLd(base: unknown, head: unknown): [Rec, Rec] | undefined {
	// A blank file's model may carry null for no rungs.
	const norm = (m: unknown) => (isRec(m) && m.rungs == null ? { ...m, rungs: [] } : m);
	const b = norm(base), h = norm(head);
	return rungsOf(b) && rungsOf(h) ? [b as Rec, h as Rec] : undefined;
}

const transOf = (m: unknown): Rec[] | undefined =>
	isRec(m) && Array.isArray(m.trans) && m.trans.every((t) => isRec(t) && typeof t.key === 'string' && t.key !== '') ? (m.trans as Rec[]) : undefined;

function keySfc(base: unknown, head: unknown): [Rec, Rec] | undefined {
	// A chart with no transitions at all is fine: nothing to key. null counts as none.
	const norm = (m: unknown) => (isRec(m) && m.trans == null ? { ...m, trans: [] } : m);
	const nb = norm(base), nh = norm(head);
	const b = transOf(nb), h = transOf(nh);
	if (!b || !h) return;
	const apply = (m: unknown, trans: Rec[]): Rec => {
		const old = new Map(trans.map((t) => [t.id as unknown, 'tr:' + (t.key as string)]));
		const out: Rec = { ...(m as Rec), trans: trans.map((t) => ({ ...t, id: 'tr:' + (t.key as string) })) };
		if (isRec(out.layout)) {
			const lay: Rec = {};
			for (const [k, v] of Object.entries(out.layout)) lay[typeof old.get(k) === 'string' ? (old.get(k) as string) : k] = v;
			out.layout = lay;
		}
		return out;
	};
	return [apply(nb, b), apply(nh, h)];
}
