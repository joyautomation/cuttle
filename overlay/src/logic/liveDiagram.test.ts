import { describe, expect, it } from 'vitest';
import type { LogicDiagramResponse } from '../types';
import { decide } from './liveDiagram';
import { sha256, utf8 } from './sha256';

// What the controller runs is the libraries, then the file. The server hashes that text at the
// commit; the page hashes what /api/program sent.
const lib = 'FUNCTION_BLOCK A\nEND_FUNCTION_BLOCK\n';
const file = 'RUNG a\n';
const commitText = lib + file;
const info = (src: string, language = 'ld') => ({ task: 'main', pou: 'Seal', language, sourceSha256: sha256(utf8(src)), sourceBytes: utf8(src).length });
const resp = (over: Partial<LogicDiagramResponse> = {}): LogicDiagramResponse => ({
	unit: 'lift', task: 'main', commit: 'abcdef0123456789', path: 'units/lift/seal.ld', lang: 'ld',
	source_sha256: sha256(utf8(commitText)), source_bytes: utf8(commitText).length, diagram: { model: { name: 'Seal', rungs: [] } }, ...over,
});

describe('decide', () => {
	it('draws the model of the very text the controller runs', () => {
		const d = decide(info(commitText), resp());
		expect(d.kind).toBe('draw');
		if (d.kind === 'draw') {
			expect(d.post).toEqual({ type: 'ldModel', model: { name: 'Seal', rungs: [] }, title: 'Seal', readOnly: true });
			expect(d.commit).toBe('abcdef012');
		}
	});
	it.each([['fbd', 'model'], ['ld', 'ldModel'], ['sfc', 'sfcDiff']] as const)('%s is posted as %s', (lang, type) => {
		const d = decide(info(commitText, lang), resp({ lang }));
		expect(d.kind === 'draw' && d.post.type).toBe(type);
	});
	// A plain model is editable on screen. The viewer's diff mode is read-only everywhere, so SFC is
	// posted as a diff of the model with itself.
	it('posts SFC as a diff of itself, so the viewer is read-only', () => {
		const m = { name: 'S', steps: [], trans: [{ key: 'A>B', id: 'tr:3', from: 'A', to: 'B' }] };
		const d = decide(info(commitText, 'sfc'), resp({ lang: 'sfc', diagram: { model: m } }));
		const k = { ...m, trans: [{ key: 'A>B', id: 'tr:A>B', from: 'A', to: 'B' }] };
		expect(d.kind === 'draw' && d.post).toEqual({ type: 'sfcDiff', base: k, head: k, title: 'Seal' });
	});
	// An edit made on the controller, wherever it is, makes the hash differ: the line says so and
	// no diagram is drawn. It reads the same for a library, since libraries are part of the text.
	it.each([
		['an edit at the top of the file', lib + '(* edited *)\n' + file],
		['an edit at the end of the file', commitText + '(* edited *)\n'],
		['an edit in a library', lib.replace('A', 'B') + file],
		['a library added', 'FUNCTION_BLOCK C\nEND_FUNCTION_BLOCK\n' + commitText],
		['the same length, one character changed', commitText.replace('a', 'b')],
	])('hides the diagram for %s', (_n, running) => {
		const d = decide(info(running), resp());
		expect(d.kind).toBe('text');
		if (d.kind === 'text') {
			expect(d.why).toContain("isn't the one in commit abcdef012");
			expect(d.why).toContain('library');
			expect(d.why).toContain('Read the text');
		}
	});
	it('hides the diagram when the server gave only a length or hash, or for another task or language', () => {
		expect(decide(info(commitText), resp({ source_sha256: undefined })).kind).toBe('text');
		expect(decide(info(commitText), resp({ source_bytes: 3 })).kind).toBe('text');
		expect(decide(info(commitText), resp({ task: 'level' })).kind).toBe('text');
		expect(decide(info(commitText, 'fbd'), resp()).kind).toBe('text');
		expect(decide(info(commitText), resp({ lang: undefined })).kind).toBe('text');
		expect(decide(info(commitText), resp({ diagram: { model: [1] } })).kind).toBe('text');
		expect(decide(info(commitText), resp({ diagram: {} })).kind).toBe('text');
	});
	it("gives the server's reason, cleaned, for a fallback", () => {
		const d = decide(info(commitText), resp({ diagram: { fallback: 'naut took too long‮' } }));
		expect(d).toEqual({ kind: 'text', why: 'No diagram: naut took too long.' });
	});
	it('carries what the viewer does not draw', () => {
		const d = decide(info(commitText), resp({ diagram: { model: { name: 'S' }, notDrawn: [{ name: 'Helper', kind: 'FUNCTION_BLOCK', line: 9 }] } }));
		expect(d.kind === 'draw' && d.notDrawn).toEqual([{ name: 'Helper', kind: 'FUNCTION_BLOCK', line: 9 }]);
	});

	// The viewer tells rungs apart by diffId and transitions by id and throws on a repeat: the keys of
	// naut make each one its own, so the picture is drawn and never empty.
	it('tells rungs with one name apart by their keys, and leaves the name', () => {
		const rung = (key: string) => ({ key, name: 'r1', line: 1, endLine: 2, elements: [], coils: [] });
		const d = decide(info(commitText), resp({ diagram: { model: { name: 'Seal', rungs: [rung('r1'), rung('r1~2')] } } }));
		expect(d.kind === 'draw' && d.post.type === 'ldModel' && (d.post.model as { rungs: { name: string; diffId: string }[] }).rungs.map((r) => [r.name, r.diffId])).toEqual([['r1', 'r1'], ['r1', 'r1~2']]);
	});
	it('gives two transitions on one line their own ids', () => {
		const tr = (key: string) => ({ key, id: 'tr:14', from: 'A', to: 'B' });
		const d = decide(info(commitText, 'sfc'), resp({ lang: 'sfc', diagram: { model: { name: 'S', steps: [], trans: [tr('A>B'), tr('A>B~2')] } } }));
		expect(d.kind === 'draw' && d.post.type === 'sfcDiff' && (d.post.head as { trans: { id: string }[] }).trans.map((t) => t.id)).toEqual(['tr:A>B', 'tr:A>B~2']);
	});
	it('a model that cannot be keyed is text with a reason, never a blank canvas', () => {
		const d = decide(info(commitText), resp({ diagram: { model: { name: 'Seal', rungs: [{ name: 'x' }] } } }));
		expect(d).toEqual({ kind: 'text', why: expect.stringContaining('No diagram:') });
	});
	it('an empty program text is never drawn, even when both hashes are of nothing', () => {
		const d = decide(info(''), resp({ source_sha256: sha256(utf8('')), source_bytes: 0 }));
		expect(d.kind).toBe('text');
	});
	it('a malformed answer is text with a plain line, not a script error', () => {
		for (const bad of [{ diagram: undefined }, { diagram: null }, { commit: 5 }] as unknown[]) {
			const d = decide(info(commitText), resp(bad as Partial<LogicDiagramResponse>));
			expect(d).toEqual({ kind: 'text', why: 'No diagram: the server sent an answer that was not understood.' });
		}
		const d = decide(info(commitText), resp({ diagram: { model: { name: 'Seal', rungs: [] }, notDrawn: [{ name: 1 }, { name: 'H', kind: 'FUNCTION', line: 3 }] as never } }));
		expect(d.kind === 'draw' && d.notDrawn).toEqual([{ name: 'H', kind: 'FUNCTION', line: 3 }]);
	});
});
