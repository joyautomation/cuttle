import { clean } from '../safe';
import { sha256, utf8 } from './sha256';

export interface ProgramInfo {
	task: string; pou: string; source: string; language: string; hash?: string; dirty?: boolean;
	/** sha256 (hex) and byte length of the source exactly as the controller sent it, before any cut for display. */
	sourceSha256: string; sourceBytes: number;
	programs: { task: string; pou: string; language: string }[];
}
export const MAX_SOURCE = 1 << 20; // show at most 1 MiB
const MAX_BODY = MAX_SOURCE + (64 << 10); // the JSON around the source

const LANG: Record<string, string> = { st: 'ST', fbd: 'FBD', ld: 'LD', sfc: 'SFC', il: 'IL' };
export const langName = (l: string) => LANG[l.toLowerCase()] ?? clean(l).toUpperCase().slice(0, 12);
export const isText = (l: string) => l.toLowerCase() === 'st';

/** GET the running unit's program (the unit's own origin, through the proxy). Read-only: no other
 * method is ever used here. */
/** Read a body, giving up (and cancelling the stream) once it passes `max` bytes, so a huge
 * response never fills memory. */
export async function readLimited(r: Response, max = MAX_BODY): Promise<string> {
	const tooBig = () => new Error('The program is too large to show.');
	const len = Number(r.headers.get('Content-Length'));
	if (Number.isFinite(len) && len > max) { await r.body?.cancel(); throw tooBig(); }
	if (!r.body) return '';
	const reader = r.body.getReader();
	const chunks: Uint8Array[] = [];
	let n = 0;
	for (;;) {
		const { done, value } = await reader.read();
		if (done) break;
		n += value.length;
		if (n > max) { await reader.cancel(); throw tooBig(); }
		chunks.push(value);
	}
	const all = new Uint8Array(n);
	let o = 0;
	for (const c of chunks) { all.set(c, o); o += c.length; }
	return new TextDecoder().decode(all);
}

export async function fetchProgram(task = '', fetchFn: typeof fetch = fetch): Promise<ProgramInfo> {
	// With Cuttle's session, for a unit served with --unit-sign-in all. It stops at Cuttle: naut never gets it.
	const r = await fetchFn(`/api/program${task ? `?task=${encodeURIComponent(task)}` : ''}`, { credentials: 'same-origin', headers: { Accept: 'application/json' } });
	if (r.status === 401) throw new Error('You are signed out. Reload the page to sign in.');
	if (!r.ok) throw new Error(r.status === 404 ? 'This unit has no program to show.' : `Could not read the program (${r.status}).`);
	const j = JSON.parse(await readLimited(r)) as Partial<ProgramInfo>;
	if (typeof j.source !== 'string') throw new Error('The controller sent a program without text.');
	const src = j.source;
	const bytes = utf8(src);
	return {
		sourceSha256: sha256(bytes), sourceBytes: bytes.length,
		task: clean(j.task), pou: clean(j.pou), language: clean(j.language), hash: clean(j.hash), dirty: !!j.dirty,
		source: src.length > MAX_SOURCE ? src.slice(0, MAX_SOURCE) + '\n(cut at 1 MiB)' : src,
		programs: (j.programs ?? []).map((p) => ({ task: clean(p.task), pou: clean(p.pou), language: clean(p.language) })),
	};
}

/** The 1-based line of `PROGRAM <pou>` in the source (any language: ST, LD, FBD and SFC files all open with
 * that keyword), so the text can open at the chosen program instead of the shared library above it.
 * 1 (the top, as before) when there is no pou or no such program. One left-to-right scan that knows 'strings',
 * "strings", // to the end of the line and (* block comments *), so a "PROGRAM Lift" inside one never counts and
 * a "(*" inside a string or a // comment opens nothing. */
export function programLine(source: string, pou: string): number {
	const name = pou.trim();
	if (!name) return 1;
	const esc = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
	const re = new RegExp(`^\\s*PROGRAM\\s+${esc}(?![A-Za-z0-9_])`, 'i');
	let line = 1, code = '', quote = '', block = false;
	const test = () => re.test(code);
	for (let i = 0; i < source.length; i++) {
		const c = source[i], d = source[i + 1];
		if (c === '\n') { if (test()) return line; line++; code = ''; if (quote) quote = ''; continue; } // a string ends with its line
		if (block) { if (c === '*' && d === ')') { block = false; i++; } continue; }
		if (quote) { if (c === '$') i++; else if (c === quote) quote = ''; continue; }
		if (c === '(' && d === '*') { block = true; i++; continue; }
		if (c === '/' && d === '/') { while (i + 1 < source.length && source[i + 1] !== '\n') i++; continue; }
		if (c === "'" || c === '"') { quote = c; continue; }
		code += c;
	}
	return test() ? line : 1;
}
