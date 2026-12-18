import { describe, expect, it } from 'vitest';
import { accept, MAX_BYTES, MAX_FILES } from './attach';

const f = (name: string, type = '', size = 1) => Object.defineProperty(new File(['x'], name, { type }), 'size', { value: size });

describe('accept', () => {
	it('takes allowed types, by mime or extension', () => {
		const r = accept([], [f('a.png', 'image/png'), f('b.csv'), f('c.pdf', 'application/pdf')]);
		expect(r.files.length).toBe(3);
		expect(r.errors).toEqual([]);
	});
	it('refuses other types and big files', () => {
		const r = accept([], [f('a.exe', 'application/x-msdownload'), f('big.png', 'image/png', MAX_BYTES + 1)]);
		expect(r.files).toEqual([]);
		expect(r.errors.length).toBe(2);
	});
	it('caps the count at 10', () => {
		const have = Array.from({ length: MAX_FILES }, (_, i) => f(`${i}.txt`));
		const r = accept(have, [f('x.txt')]);
		expect(r.files.length).toBe(MAX_FILES);
		expect(r.errors[0]).toMatch(/at most 10/);
	});
});
