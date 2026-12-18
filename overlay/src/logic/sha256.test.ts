import { createHash } from 'node:crypto';
import { describe, expect, it } from 'vitest';
import { sha256, utf8 } from './sha256';

describe('sha256', () => {
	it('matches known vectors', () => {
		expect(sha256(utf8(''))).toBe('e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
		expect(sha256(utf8('abc'))).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
	});
	it('matches node for lengths around the block edges and for non-ASCII text', () => {
		for (const n of [1, 54, 55, 56, 57, 63, 64, 65, 119, 120, 1000, 70000]) {
			const s = 'x'.repeat(n) + (n % 3 ? 'é' : '—');
			expect(sha256(utf8(s))).toBe(createHash('sha256').update(s, 'utf8').digest('hex'));
		}
	});
});
