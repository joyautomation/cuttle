import { describe, expect, it } from 'vitest';
import { blocks, clean } from './safe';

describe('blocks', () => {
	it('keeps links, images and html as literal text', () => {
		const b = blocks('See [x](http://evil) ![i](http://evil/a.png) <img src=x onerror=1>');
		expect(b).toEqual([{ t: 'p', text: 'See [x](http://evil) ![i](http://evil/a.png) <img src=x onerror=1>' }]);
	});
	it('splits headings, items and fences', () => {
		const b = blocks('## Summary\nDid it.\n\n- one\n- two\n```\nIF a THEN\n```\n');
		expect(b.map((x) => x.t)).toEqual(['h', 'p', 'li', 'li', 'code']);
		expect(b[4]).toEqual({ t: 'code', text: 'IF a THEN' });
	});
	it('strips control characters', () => {
		expect(blocks('a\u001b[31mb')[0]).toEqual({ t: 'p', text: 'ab' });
	});
	it('strips bidi overrides', () => {
		expect(blocks('a\u202eb\u2066c')[0]).toEqual({ t: 'p', text: 'abc' });
	});
});

describe('clean', () => {
	it('strips ANSI, controls and bidi overrides, and tolerates null', () => {
		expect(clean('a\u001b[31mb\u202ec\u2066d\u0007e')).toBe('abcde');
		expect(clean('evil\u202Efdp.exe')).toBe('evilfdp.exe');
		expect(clean(undefined)).toBe('');
		expect(clean('plain\ttext\n')).toBe('plain\ttext\n');
	});
});

import { inline, friendly } from './safe';
const text = (s: string) => inline(s).map((x) => x.text).join('');
describe('inline', () => {
	it('splits bold, italic and code, never HTML', () => {
		expect(inline('a **b** `c` *d* <b>x</b>')).toEqual([
			{ t: 'text', text: 'a ' }, { t: 'b', text: 'b' }, { t: 'text', text: ' ' }, { t: 'code', text: 'c' }, { t: 'text', text: ' ' }, { t: 'i', text: 'd' }, { t: 'text', text: ' <b>x</b>' }]);
	});
	it('hides a leading workspace root, nothing mid-path', () => {
		expect(friendly('see /work/QUESTIONS.md and /work/units/a.ld')).toBe('see the questions below and units/a.ld');
		expect(friendly('/etc/work/passwd')).toBe('/etc/work/passwd');
		expect(friendly('a/work/b and docs/QUESTIONS.md and /work/../etc')).toBe('a/work/b and docs/QUESTIONS.md and /work/../etc');
		expect(text('x`a`/work/b')).toBe('xa/work/b');
	});
	it('leaves code spans exactly as written', () => {
		expect(inline('`/work/units/a.ld` and `*x*`')).toEqual([{ t: 'code', text: '/work/units/a.ld' }, { t: 'text', text: ' and ' }, { t: 'code', text: '*x*' }]);
	});
	it('leaves arithmetic and globs alone', () => {
		expect(inline('2*3*4 and tag*foo*bar')).toEqual([{ t: 'text', text: '2*3*4 and tag*foo*bar' }]);
		expect(inline('*x* and **y**').map((x) => x.t)).toEqual(['i', 'text', 'b']);
	});
	it('keeps scripts and links as plain text', () => {
		expect(text('<script>alert(1)</script> [go](javascript:alert(1)) ![i](x)')).toBe('<script>alert(1)</script> [go](javascript:alert(1)) ![i](x)');
	});
});

describe('blocks: lines that go on', () => {
	it('keeps a wrapped line with its list item, and a numbered line on its own', () => {
		expect(blocks('- a\n  b\n\nc\n1. d\n2. e')).toEqual([{ t: 'li', text: 'a b' }, { t: 'p', text: 'c' }, { t: 'p', text: '1. d' }, { t: 'p', text: '2. e' }]);
	});
});

describe('blocks: what stands under an item', () => {
	it('does not glue a table, a quote or a plus item into the item above', () => {
		expect(blocks('- a\n| x | y |\n|---|---|').map((b) => b.t)).toEqual(['li', 'p']);
		expect(blocks('- a\n> said')).toEqual([{ t: 'li', text: 'a' }, { t: 'p', text: '> said' }]);
		expect(blocks('- a\n+ b')).toEqual([{ t: 'li', text: 'a' }, { t: 'p', text: '+ b' }]);
	});
	it('leaves the label of a question from the top file as it is', () => {
		expect(inline('From the top folder:').map((s) => s.text).join('')).toBe('From the top folder:');
		expect(inline('From units/a/QUESTIONS.md:').map((s) => s.text).join('')).toBe('From units/a/QUESTIONS.md:');
	});
	it('takes a longer fence as code, which a shorter one inside does not end', () => {
		expect(blocks('````\ncode\n- x\n````\nafter')).toEqual([{ t: 'code', text: 'code\n- x' }, { t: 'p', text: 'after' }]);
		expect(blocks('````md\n```\nx\n```\n````\nafter')).toEqual([{ t: 'code', text: '```\nx\n```' }, { t: 'p', text: 'after' }]);
	});
	it('shows a line of backticks that opens no code block', () => {
		expect(blocks('```x``` is the tag. Latch?\n\nmore')).toEqual([{ t: 'p', text: '```x``` is the tag. Latch?' }, { t: 'p', text: 'more' }]);
	});
});
