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
		expect(blocks('- a\n| x | y |\n|---|---|').map((b) => b.t)).toEqual(['li', 'table']);
		expect(blocks('- a\n| x | y |').map((b) => b.t)).toEqual(['li', 'p']);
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

describe('blocks: tables', () => {
	const of = (s: string) => blocks(s);
	const table = (head: string[], ...rows: string[][]) => ({ t: 'table', head, rows });
	it('takes a line of cells with a line of dashes under it, wherever it stands', () => {
		expect(of('Alarms:\n| Alarm | When |\n|:---|---:|\n| `High` | LT-301 is **good** |\n| Lost | |\nThe end.')).toEqual([
			{ t: 'p', text: 'Alarms:' }, table(['Alarm', 'When'], ['`High`', 'LT-301 is **good**'], ['Lost', '']), { t: 'p', text: 'The end.' }]);
		expect(of('a | b\n--|--\n1. x | y')).toEqual([table(['a', 'b'], ['1. x', 'y'])]);
		expect(of('  | a |\r\n  |---|\r\n  | x |\r\n\r\n| y |')).toEqual([table(['a'], ['x']), { t: 'p', text: '| y |' }]);
	});
	it('ends at a heading, an item, a fence and a line without cells', () => {
		for (const [end, t] of [['# x | y', 'h'], ['- x | y', 'li'], ['* x | y', 'li'], ['x', 'p'], ['```\n|', 'code']]) expect(of(`|a|b|\n|-|-|\n|1|2|\n${end}`).map((b) => b.t)).toEqual(['table', t]);
	});
	it('loses no word: too many cells, too few, and a pipe in a cell', () => {
		expect(of('|a|b|\n|-|-|\n|1|2|3|4|\n|1|\n|x \\| y|`p\\|q`|\n|1|2\\|')).toEqual([table(['a', 'b'], ['1', '2 | 3 | 4'], ['1', ''], ['x | y', '`p|q`'], ['1', '2|'])]);
	});
	it('is text without the dashes, with another count of them, or in a fence', () => {
		for (const s of ['| a | b |\n| c | d |', '|a|b|\n|-|', '|a|b|\n|-|x|', 'a\n---', 'a\n|-|', '|a|\n---', '|a|b|\n|-| |']) expect(of(s).map((b) => b.t)).not.toContain('table');
		expect(of('```\n|a|b|\n|-|-|\n```')).toEqual([{ t: 'code', text: '|a|b|\n|-|-|' }]);
	});
	it('is no table in a heading or an item', () => {
		expect(of('- Level | alarm\n---|---').map((b) => b.t)).toEqual(['li']);
		expect(of('## Level | alarm\n---|---').map((b) => b.t)).toEqual(['h', 'p']);
	});
	const words = (s: string) => s.match(/\w+/g) ?? [];
	const drawn = (bs: ReturnType<typeof blocks>) => bs.flatMap((b) => (b.t === 'table' ? [...b.head, ...b.rows.flat()] : [b.text])).flatMap(words);
	const cellsOf = (bs: ReturnType<typeof blocks>) => bs.reduce((n, b) => n + (b.t === 'table' ? (b.rows.length + 1) * b.head.length : 0), 0);
	const row = (n: number, c = 'x') => '|' + `${c}|`.repeat(n);
	const made = (cols: number, rows: number, c = 'x') => [row(cols, 'h'), row(cols, '-'), ...Array<string>(rows).fill(row(cols, c))].join('\n');
	it('stays text, whole, above a bound, and is a table up to it', () => {
		for (const s of [made(12, 49), made(3, 199), `|${'n'.repeat(197)}|b|c|\n|-|-|-|\n` + Array<string>(20).fill('|1|2|3|').join('\n'), made(4, 0)]) expect(of(s).map((b) => b.t)).toEqual(['table']);
		for (const s of [made(13, 1), made(12, 50), made(3, 200), `|${'n'.repeat(201)}|b|\n|-|-|\n|1|2|`]) {
			expect(of(s).map((b) => b.t)).not.toContain('table');
			expect(drawn(of(s))).toEqual(words(s));
		}
	});
	it('counts all the tables of a text together', () => {
		const s = Array<string>(40).fill(made(4, 9)).join('\n\nand\n\n'), bs = of(s);
		expect(bs.filter((b) => b.t === 'table')).toHaveLength(15);
		expect(cellsOf(bs)).toBe(600);
		expect(drawn(bs)).toEqual(words(s));
	});
	it('draws no more than in proportion to what is written, in however many texts', () => {
		const short = `|${'n'.repeat(60)}|b|c|d|\n|-|-|-|-|\n`;
		expect(of(short + '|\n'.repeat(3)).map((b) => b.t)).toEqual(['table']);
		expect(of(short + '|\n'.repeat(40)).map((b) => b.t)).not.toContain('table');
		const named = `|${'n'.repeat(180)}|b|c|d|\n|-|-|-|-|\n`; // each name is there once more in each row
		expect(of(named + '|1|2|3|4|\n'.repeat(5)).map((b) => b.t)).toEqual(['table']);
		expect(of(named + '|1|2|3|4|\n'.repeat(100)).map((b) => b.t)).not.toContain('table');
		expect(of(made(12, 0) + '\n|'.repeat(20)).map((b) => b.t)).not.toContain('table');
	});
	it('takes a long text at once', () => {
		for (const s of ['a|'.repeat(1000) + '\n' + '-|'.repeat(1000) + '\n' + '|\n'.repeat(1900), 'a|b\n-|-\n'.repeat(2000), '-|-\n'.repeat(4000)]) {
			const t = performance.now();
			expect(cellsOf(of(s))).toBeLessThanOrEqual(600);
			expect(performance.now() - t).toBeLessThan(4000); // a CI machine is slower
		}
	});
	it('has no hidden characters', () => {
		expect(of('|a\u202eb|\n|-|\n|c\u001b[31md\u2066|')).toEqual([table(['ab'], ['cd'])]);
	});
});
