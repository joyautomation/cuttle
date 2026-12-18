import { describe, expect, it } from 'vitest';
import { viewInfo, whereFor } from './point';

const el = (attrs: Record<string, string>) => {
	const e = document.createElement('div');
	for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
	return e;
};

const view = { page: '/pumps', vw: 1280, vh: 720, sx: 0, sy: 40, dpr: 2 };

describe('viewInfo', () => {
	it('reports viewport, scroll and pixel ratio', () => {
		const v = viewInfo({ location: { pathname: '/p', search: '?a=1' }, innerWidth: 800, innerHeight: 600, scrollX: 0, scrollY: 12.4, devicePixelRatio: 1.5 } as unknown as Window);
		expect(v).toEqual({ page: '/p', query: '?a=1', vw: 800, vh: 600, sx: 0, sy: 12, dpr: 1.5 });
	});
});

describe('whereFor', () => {
	it('records the position only when the page has no element ids', () => {
		expect(whereFor([el({})], view, 412.4, 188.6)).toEqual({ ...view, x: 412, y: 189 });
	});
	it('picks up equipment id and screen file when present', () => {
		const w = whereFor([el({}), el({ 'data-eq-id': 'pump-2' }), el({ 'data-mimic-file': 'lift.mimic.json' })], view, 1, 2);
		expect(w.element).toBe('pump-2');
		expect(w.file).toBe('lift.mimic.json');
	});
	it('falls back to a pipe id', () => {
		expect(whereFor([el({ 'data-pipe': 'p7' })], view, 0, 0).element).toBe('pipe:p7');
	});
});
