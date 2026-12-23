import { describe, expect, it } from 'vitest';
import cases from './testdata/models.json';
import large from './testdata/large.json';
import { markedLine, unmarkedChanges } from './diagramNotes';

// The models are real `naut diagram model` output (from 8c0bacf1c), made by the
// cases in this table; the expected lines are what the viewer's diff does
// not mark.
type C = { lang: 'ld' | 'fbd' | 'sfc'; base: any; head: any };
const c = cases as unknown as Record<string, C>;
const run = (name: string, text = true) => { const { marks: _m, ...r } = unmarkedChanges(c[name].lang, c[name].base, c[name].head, text); return r; };

describe('what the viewer does not mark', () => {
	it('a rung edit is marked, so nothing is listed', () => expect(run('ld rung edited')).toEqual({ items: [], other: false }));
	it('a moved line only (position) is not a change', () => expect(run('ld line shift only', false)).toEqual({ items: [], other: false }));
	it('rung order', () => expect(run('ld rung order').items).toEqual(['Order of rungs changed (rungs run in this order)']));
	it('a variable initial value, old -> new', () => expect(run('ld var init').items).toEqual(['Variable Cnt: initial value 5 -> 500']));
	it('a variable type, old -> new', () => expect(run('ld var type').items).toEqual(['Variable Cnt: type INT -> REAL']));
	it('a variable removed', () => expect(run('ld var removed').items).toEqual(['Variable Cnt removed']));
	it('a variable added', () => expect(run('ld var added').items[0]).toMatch(/^Variable Extra added \(INT/));
	it('a free comment of an LD file', () => expect(run('ld file comment').items).toEqual(['Comments outside the rungs changed']));
	it('a function block pin', () => expect(run('ld fb pin type').items).toEqual(['Variable Fb/I1: type BOOL -> INT', 'Function block Fb: pins changed']));
	it('the body of an undrawn unit shows nowhere in the models: the card falls back to the catch-all', () => {
		// the viewer marks nothing and nothing is listed, yet the text changed
		expect(run('ld undrawn body')).toEqual({ items: [], other: true });
	});
	it('SFC: a condition is marked; a variable init and a transition order are listed', () => {
		expect(run('sfc cond')).toEqual({ items: [], other: false });
		expect(run('sfc var init').items).toEqual(['Variable X: initial value 5 -> 500']);
		expect(run('sfc trans order').items).toEqual(['Order of transitions changed (this can change which one fires first)']);
	});
	it('SFC: an inserted unnamed transition is marked (the position note is shown apart)', () => expect(run('sfc unnamed insert').other).toBe(false));
	it('FBD: a threshold is marked; a variable init and an execution order are listed', () => {
		expect(run('fbd threshold')).toEqual({ items: [], other: false });
		expect(run('fbd var init').items).toEqual(['Variable k: initial value 5 -> 50']);
		const o = run('fbd order swap');
		expect(o.items).toEqual(['Order of statements changed (this is the order they run in)']);
		expect(o.other).toBe(false);
	});

	it('an unknown extra field that differs triggers the catch-all', () => {
		const ld = c['ld rung edited'];
		const head = structuredClone(ld.head); head.somethingNew = 'x';
		expect(unmarkedChanges('ld', ld.base, head, true).other).toBe(true);
		// textChanged=false: only the per-item check can raise it (this fails if that check is removed)
		const h2 = structuredClone(c['ld same'].head); h2.rungs[0].newField = 1;
		expect(unmarkedChanges('ld', c['ld same'].base, h2, false).other).toBe(true);
		const h3 = structuredClone(c['ld same'].head); h3.vars[0].newField = 1;
		expect(unmarkedChanges('ld', c['ld same'].base, h3, false).other).toBe(true);
		const f2 = structuredClone(c['fbd threshold'].head); f2.nodes[0].newField = 1;
		const f2b = structuredClone(c['fbd threshold'].base); f2b.nodes[0].label = 'x';
		expect(unmarkedChanges('fbd', c['fbd threshold'].base, { ...c['fbd threshold'].base, nodes: c['fbd threshold'].base.nodes.map((n: any, i: number) => (i ? n : { ...n, newField: 1 })) }, false).other).toBe(true);
	});
	it('S5: a statement inserted above is not a reorder; appended is not either; a real swap still is', () => {
		expect(run('fbd insert top').items.filter((i) => i.startsWith('Order'))).toEqual([]);
		expect(run('fbd insert bottom').items.filter((i) => i.startsWith('Order'))).toEqual([]);
		expect(run('fbd order swap').items.filter((i) => i.startsWith('Order'))).toHaveLength(1);
	});
	it('S6: using a block type for the first time is quiet; a changed type is still listed', () => {
		const q = run('ld add TON use');
		expect(q.other).toBe(false);
		const l = run('ld used fb pin type');
		expect(l.items).toContain('Block type Fb: definition changed');
		// a type nobody in the file uses, appearing only in the catalog: not quiet
		const ghost = structuredClone(c['ld same'].head); ghost.fbTypes = [{ name: 'Mystery', pins: [] }];
		expect(unmarkedChanges('ld', c['ld same'].base, ghost, false).other).toBe(true);
	});
	describe('where an added statement or transition runs (information, not the catch-all)', () => {
		const place = (n: string) => run(n).items.filter((i) => /is new|were added/.test(i));
		it('FBD: added before an existing one', () => expect(place('fbd pos before')).toEqual(['Statement Alert is new and runs before High']));
		it('FBD: added in the middle', () => expect(place('fbd pos middle')).toEqual(['Statement Alert is new and runs before Alarm']));
		it('FBD: appended at the end', () => expect(place('fbd pos end')).toEqual(['Statement Alert is new and runs last']));
		it('FBD: two appended: only the very last one runs last', () => {
			const { base, head } = structuredClone(c['fbd pos end']);
			const last = head.nodes.filter((n: any) => typeof n.exec === 'number').sort((a: any, b: any) => b.exec - a.exec)[0];
			head.nodes.push({ ...structuredClone(last), id: last.id + '2', label: 'Alert2', exec: last.exec + 1 });
			expect(unmarkedChanges('fbd', base, head, true).items.filter((i) => /is new/.test(i))).toEqual(['Statement Alert is new and runs before Alert2', 'Statement Alert2 is new and runs last']);
		});
		it('FBD: renamed in place is a new statement at the same place', () => expect(place('fbd pos rename')).toEqual(['Statement Alarm2 is new and runs last']));
		it('FBD: more than 5 added is one line', () => expect(place('fbd pos six')).toEqual(['6 statements were added; their run order is in the text diff.']));
		it('FBD: a removed statement needs no line', () => expect(place('fbd pos removed')).toEqual([]));
		it('none of these raise the catch-all', () => { for (const n of ['fbd pos before', 'fbd pos middle', 'fbd pos end', 'fbd pos rename', 'fbd pos six', 'sfc pos before']) expect(run(n).other, n).toBe(false); });
		it('SFC: a transition added before another from the same step (priority)', () => expect(place('sfc pos before')).toEqual(['Transition b is new and is checked before a']));
		it('SFC: added after, or from another step: nothing to say about priority', () => { expect(place('sfc pos after')).toEqual([]); expect(place('sfc pos other step')).toEqual([]); });
	});
	it('text changed but nothing marked or listed: other', () => expect(run('ld same').other).toBe(true));
	it('no text change and no model change: nothing to say', () => expect(run('ld same', false)).toEqual({ items: [], other: false }));
	it('a model that is not an object fails closed', () => expect(unmarkedChanges('ld', null, {}, true).other).toBe(true));
});


// The line above the card's diagram names what the viewer marks, from the same comparison that
// decides the marks, so the line and the picture cannot disagree.
const line = (lang: 'ld' | 'fbd' | 'sfc', base: unknown, head: unknown) => markedLine(unmarkedChanges(lang, base, head).marks);
describe('the line naming what the diagram marks', () => {
	it('LD: a changed rung', () => expect(line('ld', c['ld rung edited'].base, c['ld rung edited'].head)).toBe('Marked in the diagram: rung a (changed)'));
	it('LD: an added and a removed rung (a rung dropped from, or put into, a real model)', () => {
		const m = c['ld rung edited'].head, extra = { ...m.rungs[0], key: 'r12', name: 'r12' };
		expect(line('ld', m, { ...m, rungs: [...m.rungs, extra] })).toBe('Marked in the diagram: rung r12 (added)');
		expect(line('ld', { ...m, rungs: [...m.rungs, extra] }, m)).toBe('Marked in the diagram: rung r12 (removed)');
	});
	it('LD: a rung goes by the name that the picture has, not by its key', () => {
		const m = c['ld rung edited'].head, r = m.rungs[0];
		const head = { ...m, rungs: [...m.rungs, { ...r, key: '#7', name: 'rung40' }, { ...r, key: 'Fb/a', name: 'a', pou: 'Fb' }, { ...r, key: 'Fb/#7', name: 'rung40', pou: 'Fb' }] };
		expect(line('ld', m, head)).toBe('Marked in the diagram: rung40 (added), rung Fb/a (added), rung Fb/rung40 (added)');
	});
	it("LD: a rung that only moved to another line is not marked, also with an edge contact, which carries the rung's name", () => {
		const m = c['ld rung edited'].head;
		const at = (l: number, ref = 'A') => ({ ...m, rungs: [{ key: '#1', name: `rung${l}`, line: l, endLine: l + 1, elements: [{ kind: 'pcontact', ref, trig: `rt_rung${l}_${ref}` }], coils: [{ kind: 'coil', ref: 'M' }] }] });
		expect(unmarkedChanges('ld', at(4), at(9), false)).toEqual({ marks: [], items: [], other: false });
		expect(line('ld', at(4), at(9, 'B'))).toBe('Marked in the diagram: rung9 (changed)');
	});
	it('SFC: a changed transition, and an added one', () => {
		expect(line('sfc', c['sfc cond'].base, c['sfc cond'].head)).toBe('Marked in the diagram: transition a (changed)');
		expect(line('sfc', c['sfc pos other step'].base, c['sfc pos other step'].head)).toBe('Marked in the diagram: transition c (added)');
	});
	it('SFC: a removed step', () => {
		const m = c['sfc cond'].head;
		expect(line('sfc', m, { ...m, steps: m.steps.slice(1) })).toMatch(/^Marked in the diagram: step Idle \(removed\)/);
	});
	it('FBD: changed, added and removed blocks', () => {
		expect(line('fbd', c['fbd threshold'].base, c['fbd threshold'].head)).toBe('Marked in the diagram: block 90.0 (changed)');
		expect(line('fbd', c['fbd add function'].base, c['fbd add function'].head)).toBe('Marked in the diagram: block MAX (added), block 1.0 (added), wire LevelIn to GT (removed)');
		expect(line('fbd', c['fbd pos rename'].base, c['fbd pos rename'].head)).toBe('Marked in the diagram: block Alarm2 (added), block Alarm (removed)');
	});
	it('FBD: a rewired input is named next to a marked block, and a wire that came with its block is not', () => {
		const { base, head } = structuredClone(c['fbd threshold']) as any; // marks block 90.0
		const w = head.edges.find((e: any) => e.from === 'v:High' && e.to === 'c:Alarm');
		w.from = 'v:LevelIn';
		expect(line('fbd', base, head)).toBe('Marked in the diagram: block 90.0 (changed), wire LevelIn to Alarm (added), wire High to Alarm (removed)');
	});
	it('FBD: an unknown difference in a wire raises the catch-all, also when a block is marked', () => {
		const { base, head } = structuredClone(c['fbd threshold']) as any;
		head.edges[0].delay = 5;
		expect(unmarkedChanges('fbd', base, head).other).toBe(true);
	});
	it('more than 5: the first 5 and how many more', () => {
		expect(line('fbd', c['fbd pos six'].base, c['fbd pos six'].head)).toBe('Marked in the diagram: block X1 (added), block X2 (added), block X3 (added), block X4 (added), block X5 (added), and 19 more');
	});
	it('the 40-rung file names rung r40, which is out of sight at open', () => {
		const l = large as unknown as Record<string, { base: unknown; head: unknown }>;
		expect(line('ld', l.ld.base, l.ld.head)).toBe('Marked in the diagram: rung r40 (changed)');
		expect(line('fbd', l.fbd.base, l.fbd.head)).toBe('Marked in the diagram: block Z (added), block K (removed)');
		expect(line('sfc', l.sfc.base, l.sfc.head)).toBe('Marked in the diagram: transition t24 (changed)');
	});
	it('nothing marked: no line', () => {
		expect(line('ld', c['ld same'].base, c['ld same'].head)).toBe('');
		expect(line('ld', c['ld var init'].base, c['ld var init'].head)).toBe('');
		expect(line('fbd', c['fbd order swap'].base, c['fbd order swap'].head)).toBe('');
	});
});
