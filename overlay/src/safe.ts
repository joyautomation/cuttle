// Agent text is data. These helpers produce structures to render with
// Svelte's text bindings; they never produce HTML, links or images.

/** Strip control characters, ANSI escapes and bidi overrides from any server-supplied string
 * the UI shows (paths, titles, messages): a U+202E in a path can fake an extension. */
// eslint-disable-next-line no-control-regex
export const clean = (s: string | undefined | null): string =>
	(s ?? '').replace(/\u001b\[[0-9;?]*[ -\/]*[@-~]/g, '').replace(/[\u0000-\u0008\u000b-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g, '');

export type Block =
	| { t: 'p'; text: string }
	| { t: 'h'; text: string }
	| { t: 'li'; text: string }
	| { t: 'code'; text: string }
	| { t: 'table'; head: string[]; rows: string[][] };

/** The cells of a table's line. A "\\|" is a pipe in a cell, as in Markdown, also between backticks. */
function cells(line: string): string[] {
	const s = line.trim().replace(/^\|/, '').replace(/(?<!\\)\|$/, '');
	return s.split(/(?<!\\)\|/).map((c) => c.replace(/\\\|/g, '|').trim());
}

// A table draws more than its text holds: a short line gets all its cells, and on a phone each cell its column's
// name. So a few KB could make a page that no browser shows, or that nobody scrolls to the end of. What is above
// these bounds stays plain text, whole.
const MOST_COLUMNS = 12, LONGEST_HEAD = 200;
const MOST_CELLS = 600; // of all the tables in one text, their heads too

/** The table that starts at lines[i]: a line of cells, a line of dashes with as many, and the lines with a "|" under it.
 * A line with more cells than the head keeps them, in its last one: nothing that the agent wrote gets lost.
 * room is how many cells it may have. */
function tableAt(lines: string[], i: number, room: number): { head: string[]; rows: string[][] } | undefined {
	if (!lines[i].includes('|')) return undefined;
	const rule = clean(lines[i + 1]), head = cells(clean(lines[i])), names = head.join('').length;
	if (!rule.includes('|') || !/^[\s|:-]+$/.test(rule) || head.length > Math.min(MOST_COLUMNS, room) || names > LONGEST_HEAD) return undefined;
	const dashes = cells(rule);
	if (dashes.length !== head.length || !dashes.every((c) => /^:?-+:?$/.test(c))) return undefined;
	const rows: string[][] = [];
	let size = lines[i].length + rule.length;
	for (let k = i + 2; k < lines.length; k++) {
		const line = clean(lines[k]);
		if (!line.includes('|') || /^\s*(#{1,6}\s|[-*]\s|`{3})/.test(line)) break;
		const c = cells(line), n = head.length;
		if ((rows.length + 2) * n > room) return undefined;
		size += line.length;
		rows.push(c.length > n ? [...c.slice(0, n - 1), c.slice(n - 1).join(' | ')] : [...c, ...Array<string>(n - c.length).fill('')]);
	}
	// The bounds above are for one text, and a card has many questions. This one holds for their sum: a table draws
	// no more than in proportion to what is written in it. One with something in each cell and names of up to 20
	// characters is always within it.
	return rows.length * (20 * head.length + names) > 20 * size ? undefined : { head, rows };
}

/** Split agent markdown into plain blocks. Markup is kept as visible text:
 * no links, no images, no HTML. Only headings, list items, tables and code
 * fences get their own block so the card reads well. */
export function blocks(src: string): Block[] {
	const out: Block[] = [];
	const lines = src.replace(/\r\n?/g, '\n').split('\n');
	let fence: string[] | null = null;
	let mark = ''; // the backticks that opened it
	let room = MOST_CELLS;
	let para: string[] = [];
	let item: { t: 'li'; text: string } | null = null; // the list item that the next line may continue
	const flush = () => { if (para.length) out.push({ t: 'p', text: para.join(' ') }); para = []; item = null; };
	for (let i = 0; i < lines.length; i++) {
		const line = clean(lines[i]);
		// Backticks with more backticks behind them are text, not a fence.
		const ticks = (fence ? /^(`{3,})\s*$/ : /^(`{3,})[^`]*$/).exec(line)?.[1];
		if (ticks && (!fence || ticks.startsWith(mark))) {
			if (fence) { out.push({ t: 'code', text: fence.join('\n') }); fence = null; }
			else { flush(); fence = []; mark = ticks; }
			continue;
		}
		if (fence) { fence.push(line); continue; }
		const h = /^#{1,6}\s+(.*)$/.exec(line);
		const li = /^\s*[-*]\s+(.*)$/.exec(line);
		const table = h || li ? undefined : tableAt(lines, i, room);
		if (table) { flush(); out.push({ t: 'table', ...table }); i += 1 + table.rows.length; room -= (table.rows.length + 1) * table.head.length; continue; }
		if (h) { flush(); out.push({ t: 'h', text: h[1] }); }
		else if (li) { flush(); out.push(item = { t: 'li', text: li[1] }); }
		else if (line.trim() === '') flush();
		else {
			// A numbered line starts a line of its own: its number stays as written.
			if (/^\s*\d{1,9}[.)]\s/.test(line)) flush();
			// A table, a quote or a "+" item under an item is not the rest of it.
			if (item && /^\s*(\||>|\+\s)/.test(line)) flush();
			// As in Markdown, a line right under a list item is the rest of it.
			if (item) item.text += ' ' + line.trim();
			else para.push(line.trim());
		}
	}
	if (fence) out.push({ t: 'code', text: fence.join('\n') });
	flush();
	return out;
}

export type Span = { t: 'text' | 'b' | 'i' | 'code'; text: string };

/** The agent's workspace root and its questions file mean nothing to the reader. Only a path that STARTS with
 * /work/ (at the start of the text or after a space or bracket) loses it; "/etc/work/x" is shown as it is. */
export function friendly(s: string): string {
	return s.replace(/(^|[\s(\[])\/work\/QUESTIONS\.md(?![\w.\/-])/g, '$1the questions below')
		.replace(/(^|[\s(\[])QUESTIONS\.md(?![\w.\/-])/g, '$1the questions below')
		.replace(/(^|[\s(\[])\/work\/(?=\w)/g, '$1');
}

/** Inline markup of agent text (**bold**, *italic*, `code`) as spans of plain text: never HTML, links or images.
 * Code spans are left exactly as written. Emphasis needs a non-word character outside its marks, so "2*3*4" and
 * "tag*" globs stay as written. */
export function inline(src: string): Span[] {
	const out: Span[] = [];
	const re = /`([^`\n]+)`|(?<![\w*])\*\*([^*\s][^*\n]*?)\*\*(?![\w*])|(?<![\w*])\*([^*\s][^*\n]*?)\*(?![\w*])/g;
	// A span that follows a word character directly ("a`x`/work/b") is not the start of a path: leave it.
	const add = (t: Span['t'], text: string, from: number) => out.push({ t, text: t === 'code' || (from > 0 && /\S/.test(src[from - 1])) ? text : friendly(text) });
	let at = 0, m: RegExpExecArray | null;
	while ((m = re.exec(src))) {
		if (m.index > at) add('text', src.slice(at, m.index), at);
		if (m[1] !== undefined) add('code', m[1], m.index); else if (m[2] !== undefined) add('b', m[2], m.index); else add('i', m[3], m.index);
		at = m.index + m[0].length;
	}
	if (at < src.length) add('text', src.slice(at), at);
	return out;
}
