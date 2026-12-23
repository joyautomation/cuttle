// What the viewer's diff does NOT mark, worked out here from the two models.
//
// The pinned viewer (diagram/NAUTILUS_PIN) marks only some changes (a known
// Nautilus limitation): LD rungs added/removed and a rung's comment,
// elements and coils; SFC steps (initial, actions), transitions (from, to,
// cond, kind, name), actions (body) and comments; FBD nodes (label, type,
// wire) and edges (negated, wire). It does not mark variables, function-block
// pins, the ORDER of rungs / transitions / nodes (scan and execution order),
// free comments of an LD file, or the body of a unit it does not draw.
//
// This file lists those, and FAILS CLOSED: any difference that is neither
// marked by the viewer nor named in a list gives `other`, and the card says
// "Other changes are not marked here. Read the text diff." So an unknown new
// field in a model can only make the card more cautious, never quieter.

type Rec = Record<string, unknown>;
const isRec = (v: unknown): v is Rec => typeof v === 'object' && v !== null && !Array.isArray(v);

/**
 * THE one list of fields that are position only: where something is on the
 * page or in the file, never what it does. A change in these alone is not a
 * change of the plant logic. Nothing else is ignored.
 */
const POSITION_ONLY = new Set([
	'line', 'endLine', 'col', 'endCol', // source line and column numbers
	'layer', 'x', 'y', // layout the viewer computes
	'layout', 'layoutRelative', // user-pinned diagram positions
]);

/** One thing the viewer marks: what it is called in the picture, and how it is marked. */
export interface Mark { kind: string; name: string; change: 'added' | 'removed' | 'changed' }

export interface Unmarked {
	/** What the viewer marks, in picture order (the head's, then what was removed), from the very comparison that decides it. */
	marks: Mark[];
	/** Plain-text lines for "Changed, but not marked in the diagram". */
	items: string[];
	/** Something else differs that the viewer does not mark and this file cannot name. */
	other: boolean;
}

/** A deep copy without the position-only fields and the given extra ones, keys sorted, nulls as absent. */
function strip(v: unknown, extra: ReadonlySet<string> = new Set()): unknown {
	if (Array.isArray(v)) return v.map((x) => strip(x, extra));
	if (!isRec(v)) return v;
	const out: Rec = {};
	for (const k of Object.keys(v).sort()) {
		if (POSITION_ONLY.has(k) || extra.has(k) || v[k] === null || v[k] === undefined) continue;
		out[k] = strip(v[k], extra);
	}
	return out;
}
const J = (v: unknown, extra?: ReadonlySet<string>) => JSON.stringify(strip(v, extra));
const arr = (v: unknown): Rec[] => (Array.isArray(v) ? v.filter(isRec) : []);
const none: ReadonlySet<string> = new Set();

/** The name of an edge contact's own instance, made from its rung's name: the viewer leaves it out too (ladder.ts sameText). */
const TRIG: ReadonlySet<string> = new Set(['trig']);

/** Items by key; a repeated key gets ~n so none is lost. */
function byKey(items: Rec[], key: (r: Rec) => string): Map<string, Rec> {
	const m = new Map<string, Rec>();
	for (const r of items) {
		let k = key(r), n = 1;
		while (m.has(k)) k = `${key(r)}~${++n}`;
		m.set(k, r);
	}
	return m;
}

/** True when the keys both sides have come in a different relative order. */
function reordered(a: Map<string, Rec>, b: Map<string, Rec>, rank?: (r: Rec) => number | undefined): boolean {
	// With a rank, only the items that have one count (an FBD chip or constant has no run order, and
	// an insert renumbers their ids): the relative order of what both sides have is compared.
	const seq = (m: Map<string, Rec>) => (rank
		? [...m.entries()].filter(([, r]) => rank(r) !== undefined).sort((x, y) => rank(x[1])! - rank(y[1])!).map(([k]) => k)
		: [...m.keys()]);
	const common = seq(a).filter((k) => b.has(k));
	const inB = seq(b).filter((k) => a.has(k));
	return common.some((k, i) => k !== inB[i]);
}

interface Coll {
	/** the model field */
	field: string;
	key: (r: Rec) => string;
	/** The parts of an item the viewer compares: a difference here is marked. */
	marked: (r: Rec) => unknown;
	/** What the viewer marks here, and how the person sees one in the picture. */
	kind: string;
	shown: (r: Rec) => string;
	/** Fields that only derive from the key or position (not the item's meaning). */
	derived?: ReadonlySet<string>;
	/** Say that the order changed (scan order, execution order). */
	order?: string;
	/** Where an item runs, when the array order is not it. */
	rank?: (r: Rec) => number | undefined;
}

/** Compares a collection the viewer marks; returns whether it marked anything. */
function markedColl(c: Coll, base: Rec, head: Rec, out: Unmarked): boolean {
	const b = byKey(arr(base[c.field]), c.key), h = byKey(arr(head[c.field]), c.key);
	let any = false;
	const mark = (r: Rec, change: Mark['change']) => out.marks.push({ kind: c.kind, name: c.shown(r), change });
	// the picture's order: what the head has, then what only the base had
	for (const k of new Set([...h.keys(), ...b.keys()])) {
		const x = b.get(k), y = h.get(k);
		if (!x || !y) { any = true; mark((x ?? y)!, x ? 'removed' : 'added'); continue; }
		if (J(c.marked(x)) !== J(c.marked(y))) { any = true; mark(y, 'changed'); continue; }
		// not marked: is anything else different in the item?
		const skip = new Set([...(c.derived ?? [])]);
		if (J(x, skip) !== J(y, skip)) out.other = true;
	}
	if (c.order && reordered(b, h, c.rank)) out.items.push(c.order);
	return any;
}

const label = (r: Rec) => (typeof r.name === 'string' ? r.name : '?');
const pouOf = (r: Rec) => (typeof r.pou === 'string' && r.pou ? r.pou + '/' : '');
const show = (v: unknown) => (v === undefined || v === null || v === '' ? '(none)' : String(v));

/** Variables: added, removed, or a new type or initial value. */
function varNotes(base: Rec, head: Rec, out: Unmarked): void {
	const b = byKey(arr(base.vars), (r) => pouOf(r) + label(r)), h = byKey(arr(head.vars), (r) => pouOf(r) + label(r));
	for (const k of new Set([...b.keys(), ...h.keys()])) {
		const x = b.get(k), y = h.get(k);
		if (!x) { out.items.push(`Variable ${k} added (${show(y!.type)}${y!.init !== undefined ? ` := ${show(y!.init)}` : ''})`); continue; }
		if (!y) { out.items.push(`Variable ${k} removed`); continue; }
		if (J(x) === J(y)) continue;
		let said = false;
		if (show(x.type) !== show(y.type)) { out.items.push(`Variable ${k}: type ${show(x.type)} -> ${show(y.type)}`); said = true; }
		if (show(x.init) !== show(y.init)) { out.items.push(`Variable ${k}: initial value ${show(x.init)} -> ${show(y.init)}`); said = true; }
		if (J({ ...x, type: 0, init: 0 }) !== J({ ...y, type: 0, init: 0 }) || !said) out.other = true; // section, or a field we do not know
	}
}

/** Function blocks of an LD file (pins), and its free comments. */
function ldExtras(base: Rec, head: Rec, out: Unmarked): void {
	const b = byKey(arr(base.blocks), label), h = byKey(arr(head.blocks), label);
	for (const k of new Set([...b.keys(), ...h.keys()])) {
		const x = b.get(k), y = h.get(k);
		if (!x) out.items.push(`Function block ${k} added`);
		else if (!y) out.items.push(`Function block ${k} removed`);
		else if (J(x.pins) !== J(y.pins)) out.items.push(`Function block ${k}: pins changed`);
		else if (J(x) !== J(y)) out.other = true;
	}
	if (J(arr(base.comments)) !== J(arr(head.comments))) out.items.push('Comments outside the rungs changed');
}

const RUNG: Coll = {
	field: 'rungs', kind: 'rung', shown: (r) => pouOf(r) + label(r), key: (r) => String(r.key ?? ''), derived: new Set(['name', ...TRIG]), // name is in the key, or "rung<line>" for an unnamed rung
	marked: (r) => strip({ c: r.comment ?? '', e: r.elements ?? [], k: r.coils ?? [] }, TRIG),
	order: 'Order of rungs changed (rungs run in this order)',
};
const STEP: Coll = {
	field: 'steps', kind: 'step', shown: (r) => String(r.name ?? r.id ?? '?'), key: (r) => String(r.id ?? ''),
	marked: (r) => ({ i: r.initial, a: r.actions ?? [] }),
	order: 'Order of steps changed',
};
const TRANS: Coll = {
	field: 'trans', kind: 'transition', shown: (r) => (typeof r.name === 'string' && r.name ? r.name : `${[r.from].flat().join(',')} to ${[r.to].flat().join(',')}`), key: (r) => String(r.key ?? ''), derived: new Set(['id']), // id is rewritten from key by diagramKeys.ts
	marked: (r) => ({ from: r.from, to: r.to, cond: r.cond, kind: r.kind, name: r.name ?? '' }),
	order: 'Order of transitions changed (this can change which one fires first)',
};
const ACTION: Coll = { field: 'actions', kind: 'action', shown: (r) => String(r.name ?? r.id ?? '?'), key: (r) => String(r.id ?? ''), marked: (r) => ({ body: r.body }) };
const NODE: Coll = {
	field: 'nodes', kind: 'block', shown: (r) => String(r.label ?? r.id ?? '?'), key: (r) => String(r.id ?? ''), derived: new Set(['inputs', 'outputs', 'exec']), // pin lists and run order are listed apart
	rank: (r) => (typeof r.exec === 'number' ? r.exec : undefined),
	marked: (r) => ({ l: r.label, t: r.type ?? '', w: r.wire ?? '' }),
	order: 'Order of statements changed (this is the order they run in)',
};
const EDGE: Coll = {
	// arg is the source text of what feeds the wire: those blocks and wires are compared themselves
	field: 'edges', kind: 'wire', derived: new Set(['arg']), shown: (r) => `${r.from} to ${r.to}`, key: (r) => [r.from, r.fromPin ?? '', r.to, r.toPin ?? ''].join('>'),
	marked: (r) => ({ n: !!r.negated, w: r.wire ?? '' }),
};

/**
 * Block types (fbTypes, funcs): the file's catalog of the types it uses. A type
 * both sides have whose definition differs is listed. A type only one side has
 * is quiet when that side's own rungs, nodes or variables use it (using a
 * block for the first time adds its type, and that use is marked or listed
 * itself); a type nobody in the file uses, new or gone, is not quiet.
 */
function typeNotes(base: Rec, head: Rec, out: Unmarked): void {
	const text = (m: Rec) => JSON.stringify({ rungs: m.rungs, nodes: m.nodes, edges: m.edges, vars: m.vars, steps: m.steps, actions: m.actions }).toLowerCase();
	const used = (m: Rec, name: string) => text(m).includes(`"${name.toLowerCase()}"`) || new RegExp(`\\b${name.toLowerCase().replace(/[^a-z0-9_]/g, '')}\\b`).test(text(m));
	for (const field of ['fbTypes', 'funcs']) {
		const b = byKey(arr(base[field]), (r) => label(r).toLowerCase()), h = byKey(arr(head[field]), (r) => label(r).toLowerCase());
		for (const k of new Set([...b.keys(), ...h.keys()])) {
			const x = b.get(k), y = h.get(k);
			if (x && y) { if (J(x) !== J(y)) out.items.push(`Block type ${label(x)}: definition changed`); }
			else if (y ? !used(head, k) : !used(base, k)) out.other = true;
		}
	}
}

/**
 * Where an added (or renamed: the old one is removed, the new one is added)
 * statement or transition runs. The viewer marks it as added but not where it
 * stands in the run order, and that order is what a PLC does. Plain
 * information, not the catch-all. A removed one needs no line: the order of the
 * rest is checked apart.
 */
const MANY = 5;
function placeNotes(lang: 'fbd' | 'sfc', base: Rec, head: Rec, out: Unmarked): void {
	const fbd = lang === 'fbd';
	const pick = (m: Rec) => (fbd ? arr(m.nodes).filter((n) => typeof n.exec === 'number').sort((a, b) => (a.exec as number) - (b.exec as number)) : arr(m.trans));
	const key = (r: Rec) => String(fbd ? r.id : r.key);
	const name = (r: Rec) => (fbd ? String(r.label ?? r.id) : typeof r.name === 'string' && r.name ? r.name : String(r.key));
	const inBase = new Set(pick(base).map(key));
	const list = pick(head);
	const added = list.filter((r) => !inBase.has(key(r)));
	if (added.length > MANY) {
		out.items.push(fbd ? `${added.length} statements were added; their run order is in the text diff.` : `${added.length} transitions were added; their order is in the text diff.`);
		return;
	}
	for (const r of added) {
		const later = list.slice(list.indexOf(r) + 1).filter((x) => inBase.has(key(x)) && (fbd || J(x.from) === J(r.from)));
		if (later[0]) out.items.push(fbd ? `Statement ${name(r)} is new and runs before ${name(later[0])}` : `Transition ${name(r)} is new and is checked before ${name(later[0])}`);
		else if (fbd && inBase.size) {
			// Only new ones follow, if any: "last" is true for the very last one alone.
			const next = list[list.indexOf(r) + 1];
			out.items.push(next ? `Statement ${name(r)} is new and runs before ${name(next)}` : `Statement ${name(r)} is new and runs last`);
		}
	}
}

/** The fields of a model that no collection above looks at. */
function restDiffers(base: Rec, head: Rec, handled: string[]): boolean {
	const skip = new Set(handled);
	return J(base, skip) !== J(head, skip);
}

/** True when the card should say nothing about a side: one side is a blank or missing file. */
const empty = (m: unknown) => !isRec(m) || m.blank === true;

/** "Marked in the diagram: rung r40 (changed), rung r12 (added), and 3 more", or '' when nothing is marked. */
export function markedLine(marks: readonly Mark[], max = MANY): string {
	if (!marks.length) return '';
	// an unnamed rung's name in the picture is rung<line>: not "rung rung12"
	const one = (m: Mark) => `${m.kind === 'rung' && /^rung\d+$/.test(m.name) ? m.name : m.kind + (m.name ? ' ' + m.name : '')} (${m.change})`;
	const first = marks.slice(0, max).map(one).join(', ');
	return `Marked in the diagram: ${first}${marks.length > max ? `, and ${marks.length - max} more` : ''}`;
}

/**
 * What changed between the two models that the viewer does not mark.
 * `textChanged` is true when the text diff of the file is not empty: if so and
 * the viewer would mark nothing and nothing is listed, that is `other` too.
 * Never throws.
 */
export function unmarkedChanges(lang: 'ld' | 'fbd' | 'sfc', baseM: unknown, headM: unknown, textChanged = true): Unmarked {
	const out: Unmarked = { marks: [], items: [], other: false };
	if (!isRec(baseM) || !isRec(headM)) { out.other = true; return out; }
	// A new or deleted file: the viewer marks all of it as added or removed.
	if (empty(baseM) || empty(headM)) return out;
	let marked = false;
	let handled: string[];
	if (lang === 'ld') {
		marked = markedColl(RUNG, baseM, headM, out);
		varNotes(baseM, headM, out);
		ldExtras(baseM, headM, out);
		typeNotes(baseM, headM, out);
		handled = ['rungs', 'vars', 'blocks', 'comments', 'fbTypes', 'funcs'];
	} else if (lang === 'sfc') {
		const m = [markedColl(STEP, baseM, headM, out), markedColl(TRANS, baseM, headM, out), markedColl(ACTION, baseM, headM, out)];
		// the viewer marks comments by their text
		const bc = arr(baseM.comments).map((c) => c.text).sort(), hc = arr(headM.comments).map((c) => c.text).sort();
		const cm = JSON.stringify(bc) !== JSON.stringify(hc);
		if (cm) out.marks.push({ kind: 'comments', name: '', change: 'changed' });
		marked = m.some(Boolean) || cm;
		varNotes(baseM, headM, out);
		typeNotes(baseM, headM, out);
		placeNotes('sfc', baseM, headM, out);
		handled = ['steps', 'trans', 'actions', 'comments', 'vars', 'fbTypes', 'funcs'];
	} else {
		const n = markedColl(NODE, baseM, headM, out);
		// Always compare the wires too: a marked block must not hide a changed wire.
		// Named are the wires between blocks on both sides; the others come or go with their block.
		const bn = byKey(arr(baseM.nodes), NODE.key), hn = byKey(arr(headM.nodes), NODE.key);
		const stays = (id: unknown) => bn.has(String(id)) && hn.has(String(id));
		const end = (id: unknown) => NODE.shown(hn.get(String(id)) ?? { id });
		const wires: Unmarked = { marks: [], items: out.items, other: false };
		const e = markedColl({ ...EDGE, shown: (r) => (stays(r.from) && stays(r.to) ? `${end(r.from)} to ${end(r.to)}` : '') }, baseM, headM, wires);
		out.marks.push(...wires.marks.filter((w) => w.name));
		if (wires.other) out.other = true;
		marked = n || e;
		varNotes(baseM, headM, out);
		typeNotes(baseM, headM, out);
		placeNotes('fbd', baseM, headM, out);
		// a node's pin lists are merged by the viewer, never marked
		for (const [k, x] of bn) {
			const y = hn.get(k);
			if (y && J([x.inputs, x.outputs]) !== J([y.inputs, y.outputs])) out.items.push(`Pins of ${k} changed`);
		}
		handled = ['nodes', 'edges', 'vars', 'fbTypes', 'funcs'];
	}
	if (restDiffers(baseM, headM, handled)) out.other = true;
	// nothing marked, nothing listed, yet the text changed: say so rather than nothing
	if (textChanged && !marked && out.items.length === 0) out.other = true;
	return out;
}
