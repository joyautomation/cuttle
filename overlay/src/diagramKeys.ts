// Makes Nautilus's viewer diff by naut's `key`, not by what it matches on.
//
// The viewer is pinned (diagram/NAUTILUS_PIN, 4a864f6eb) and we neither fork
// nor patch it. Its own diffs match:
//   - LD rungs by rung.name.toLowerCase()   (ladder.ts diffLd)
//   - SFC transitions by trans.id           (sfc.ts diffSfc)
// but both are line-derived when a rung or transition is unnamed (rung<line>,
// tr:<line>) and rung names repeat across POUs. naut's models carry a stable
// `key` for each (docs: naut diagram model). So before a model is posted we
// set rung.name := key and trans.id := "tr:" + key in BOTH models, and the
// viewer's own diff then matches by key. sfc.ts:61 keys pinned positions
// (layout) by st:/tr:/ac:, so the tr: entries of layout are renamed with it.
//
// The viewer lowercases rung names when it matches, so two keys that differ
// only in case would merge; those get a visible suffix instead, the same on
// both sides. FBD needs nothing (nodes are matched by id, from names).
//
// A key of an unnamed rung is its position (`#3`, `pou/#2`): an insert above
// still shifts every one below it. That is true, not a bug of ours, and the
// card says so (hasPositionKeys). Remove this file when the viewer matches by
// key itself.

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

/** Rung keys to the names the viewer sees: the key, apart where two keys differ only in case. */
function ldNames(...sides: Rec[][]): Map<string, string> {
	const byLower = new Map<string, Set<string>>();
	for (const rungs of sides) for (const r of rungs) {
		const k = r.key as string, l = k.toLowerCase();
		(byLower.get(l) ?? byLower.set(l, new Set()).get(l)!).add(k);
	}
	const names = new Map<string, string>();
	const taken = new Set(byLower.keys());
	for (const keys of byLower.values()) {
		const sorted = [...keys].sort(); // the same order on both sides, whatever the file order
		sorted.forEach((k, i) => {
			if (i === 0) return names.set(k, k);
			let n = `${k} [case ${i}]`;
			while (taken.has(n.toLowerCase())) n += '+';
			taken.add(n.toLowerCase());
			names.set(k, n);
		});
	}
	return names;
}

function keyLd(base0: unknown, head0: unknown): [Rec, Rec] | undefined {
	// A blank file's model may carry null for no rungs.
	const norm = (m: unknown) => (isRec(m) && m.rungs == null ? { ...m, rungs: [] } : m);
	const base = norm(base0), head = norm(head0);
	const b = rungsOf(base), h = rungsOf(head);
	if (!b || !h) return;
	const names = ldNames(b, h);
	const apply = (m: unknown, rungs: Rec[]): Rec => ({ ...(m as Rec), rungs: rungs.map((r) => ({ ...r, name: names.get(r.key as string) })) });
	return [apply(base, b), apply(head, h)];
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
