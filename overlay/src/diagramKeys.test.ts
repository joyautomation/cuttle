import { describe, expect, it } from 'vitest';
import { existsSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { diffMessage, hasPositionKeys } from './diagramKeys';

// The tests run the viewer's OWN diff functions at the pinned commit
// (overlay/diagram/NAUTILUS_PIN): what is checked is what the person sees.
// They need the built cache (`npm run build:diagram`); CI sets
// CUTTLE_REQUIRE_VIEWER so a missing cache fails there instead of skipping.
const pin = /commit=([0-9a-f]{40})/.exec(readFileSync(join(process.cwd(), 'diagram/NAUTILUS_PIN'), 'utf8'))![1];
// vitest runs in overlay/
const ui = join(process.cwd(), '.diagram-cache', pin, 'tree/tools/vscode-iec/webview-ui/src');
const have = existsSync(join(ui, 'ladder.ts'));
if (!have && process.env.CUTTLE_REQUIRE_VIEWER) throw new Error('the pinned viewer source is missing: run npm run build:diagram');

if (!have) console.warn('diagramKeys tests SKIPPED: the pinned viewer source is missing. Run `npm run build && npm run build:diagram` in overlay/ first.');
describe.skipIf(!have)('viewer diff by key (pinned viewer)', async () => {
	const { diffLd, normalizeLd } = await import(/* @vite-ignore */ join(ui, 'ladder.ts'));
	const { diffSfc, normalizeSfc } = await import(/* @vite-ignore */ join(ui, 'sfc.ts'));

	const rung = (key: string, line: number, ref = 'A', pou?: string) => ({
		key, name: `rung${line}`, line, endLine: line + 1, ...(pou ? { pou } : {}),
		elements: [{ kind: 'contact', ref }], coils: [{ kind: 'coil', ref: 'M' }],
	});
	const ld = (...rungs: unknown[]) => ({ name: 'P', rungs });
	const ldStatus = (base: unknown, head: unknown) => {
		const m = diffMessage('ld', base, head) as { base: unknown; head: unknown };
		const d = diffLd(normalizeLd(m.base), normalizeLd(m.head));
		return d.status as Record<string, string>;
	};

	it('a rung inserted above named rungs leaves them unchanged', () => {
		const base = ld(rung('seal', 10), rung('run', 20, 'B'));
		const head = ld(rung('new', 10, 'C'), rung('seal', 20), rung('run', 30, 'B'));
		expect(ldStatus(base, head)).toEqual({ new: 'added' });
	});
	it('a moved but unchanged rung is not changed because of its line', () => {
		const base = ld(rung('seal', 10), rung('run', 20, 'B'));
		const head = ld(rung('run', 3, 'B'), rung('seal', 40));
		expect(ldStatus(base, head)).toEqual({});
	});
	it('a changed rung, a removed rung', () => {
		const base = ld(rung('seal', 10), rung('run', 20, 'B'));
		const head = ld(rung('seal', 10, 'Z'));
		expect(ldStatus(base, head)).toEqual({ seal: 'changed', run: 'removed' });
	});
	it('repeated names and two POUs in one file do not collide', () => {
		const base = ld(rung('seal', 10), rung('seal~2', 20, 'B'), rung('fb/seal', 30, 'C', 'fb'));
		const head = ld(rung('seal', 10), rung('seal~2', 20, 'B2'), rung('fb/seal', 30, 'C', 'fb'));
		expect(ldStatus(base, head)).toEqual({ 'seal~2': 'changed' });
	});
	it('keys that differ only in case stay two rungs', () => {
		const base = ld(rung('Seal', 10), rung('seal', 20, 'B'));
		const head = ld(rung('seal', 20, 'B'), rung('Seal', 10, 'X'));
		const st = ldStatus(base, head);
		expect(Object.values(st)).toEqual(['changed']);
		const m = diffMessage('ld', base, head) as { base: { rungs: { name: string }[] }; head: { rungs: { name: string }[] } };
		const lower = (x: { rungs: { name: string }[] }) => x.rungs.map((r) => r.name.toLowerCase());
		expect(new Set(lower(m.base)).size).toBe(2);
		expect(lower(m.base).sort()).toEqual(lower(m.head).sort());
		// the case-sorted first key keeps its own name on both sides
		expect(m.base.rungs.find((r) => r.name === 'Seal')).toBeTruthy();
	});
	it('a blank base (file added) shows every rung as added; a null rung list is none', () => {
		const head = ld(rung('a', 1), rung('#2', 5));
		expect(ldStatus({ name: '', blank: true, rungs: null }, head)).toEqual({ a: 'added', '#2': 'added' });
		expect(ldStatus(head, { name: '', blank: true, rungs: null })).toEqual({ a: 'removed', '#2': 'removed' });
	});
	it('unnamed rungs are positions: an insert above shifts them (stated on the card)', () => {
		const base = ld(rung('#1', 10), rung('#2', 20, 'B'));
		const head = ld(rung('#1', 10, 'N'), rung('#2', 20), rung('#3', 30, 'B'));
		expect(ldStatus(base, head)).toEqual({ '#1': 'changed', '#2': 'changed', '#3': 'added' });
		expect(hasPositionKeys('ld', base)).toBe(true);
		expect(hasPositionKeys('ld', ld(rung('seal', 1), rung('fb/run', 2)))).toBe(false);
		expect(hasPositionKeys('ld', ld(rung('fb/#2~2', 1)))).toBe(true);
		expect(hasPositionKeys('sfc', base)).toBe(false);
		// unnamed SFC transitions are keyed from>to, ~n when they repeat
		expect(hasPositionKeys('sfc', { trans: [{ key: 'Idle>Run' }, { key: 'Idle>Run~2' }] })).toBe(true);
		expect(hasPositionKeys('sfc', { trans: [{ key: 'go', name: 'go' }] })).toBe(false);
	});
	it('does not edit its input and refuses a model without keys', () => {
		const base = ld(rung('seal', 10));
		const copy = JSON.stringify(base);
		diffMessage('ld', base, base);
		expect(JSON.stringify(base)).toBe(copy);
		expect(diffMessage('ld', { rungs: [{ name: 'x' }] }, base)).toHaveProperty('error');
		expect(diffMessage('ld', 5, base)).toHaveProperty('error');
	});

	const tr = (key: string, line: number, from: string[], to: string[], cond = 'C') => ({
		id: `tr:${key.includes('>') ? line : key}`, key, from, to, cond, kind: 'normal', line, endLine: line,
	});
	const step = (n: string, initial = false) => ({ id: 'st:' + n, name: n, initial, line: 1, endLine: 1 });
	const sfc = (...trans: unknown[]) => ({ name: 'S', steps: [step('A', true), step('B'), step('C')], trans, layout: {} });
	const sfcOut = (base: unknown, head: unknown) => {
		const m = diffMessage('sfc', base, head) as { base: unknown; head: unknown };
		const d = diffSfc(normalizeSfc(m.base), normalizeSfc(m.head));
		return Object.fromEntries(d.trans.filter((t: { status?: string }) => t.status).map((t: { id: string; status: string }) => [t.id, t.status]));
	};
	it('SFC: a moved unchanged transition is not changed because of its line; an unnamed one is matched by its steps', () => {
		const base = sfc(tr('go', 10, ['A'], ['B']), tr('A>B~2', 20, ['A'], ['B'], 'D'), tr('B>C', 30, ['B'], ['C']));
		const head = sfc(tr('B>C', 5, ['B'], ['C']), tr('go', 50, ['A'], ['B']), tr('A>B~2', 60, ['A'], ['B'], 'D'));
		expect(sfcOut(base, head)).toEqual({});
		const head2 = sfc(tr('go', 10, ['A'], ['B'], 'NEW'), tr('B>C', 30, ['B'], ['C']), tr('A>B~2', 20, ['A'], ['B'], 'D'));
		expect(sfcOut(base, head2)).toEqual({ 'tr:go': 'changed' });
	});
	it('SFC: layout pins of transitions follow their new id, and two charts do not collide', () => {
		const base = { ...sfc(tr('go', 10, ['A'], ['B'])), layout: { 'tr:10': { x: 1, y: 2 }, 'st:A': { x: 3, y: 4 } } };
		(base.trans[0] as { id: string }).id = 'tr:10';
		const m = diffMessage('sfc', base, sfc()) as { base: { layout: Record<string, unknown> } };
		expect(Object.keys(m.base.layout).sort()).toEqual(['st:A', 'tr:go']);
		const other = { ...sfc(tr('go', 10, ['A'], ['B'])), name: 'Other' };
		expect(sfcOut(other, other)).toEqual({});
	});
	it('SFC: null transitions and missing keys', () => {
		expect(sfcOut({ name: '', blank: true, steps: null, trans: null }, sfc(tr('go', 1, ['A'], ['B'])))).toEqual({ 'tr:go': 'added' });
		expect(diffMessage('sfc', { trans: [{ id: 'tr:1' }] }, sfc())).toHaveProperty('error');
	});
	it('FBD is passed as it is', () => {
		const m = { nodes: [], edges: [] };
		expect(diffMessage('fbd', m, m)).toEqual({ type: 'diff', base: m, head: m });
		expect(diffMessage('fbd', null, m)).toHaveProperty('error');
	});
});
