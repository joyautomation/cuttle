import { describe, expect, it, vi } from 'vitest';
import { fetchProgram, isText, langName, MAX_SOURCE, programLine, readLimited } from './program';

const ok = (b: unknown) => new Response(JSON.stringify(b), { status: 200 });

describe('fetchProgram', () => {
	it('GETs /api/program without credentials and cleans the labels', async () => {
		const f = vi.fn(async () => ok({ task: 'main', pou: 'Lift‮', source: 'x := 1;', language: 'st', programs: [{ task: 'main', pou: 'Lift', language: 'st' }] }));
		const p = await fetchProgram('', f as never);
		const [u, init] = f.mock.calls[0] as unknown as [string, RequestInit];
		expect(u).toBe('/api/program');
		expect(init.credentials).toBe('same-origin');
		expect(init.method).toBeUndefined(); // GET only
		expect(p.pou).toBe('Lift');
		expect(p.programs).toHaveLength(1);
	});
	it('selects a task and cuts a source just over the cap', async () => {
		const f = vi.fn(async () => ok({ source: 'a'.repeat(MAX_SOURCE + 10), language: 'st' }));
		const p = await fetchProgram('fast task', f as never);
		expect((f.mock.calls[0] as unknown as [string])[0]).toBe('/api/program?task=fast%20task');
		expect(p.source.endsWith('(cut at 1 MiB)')).toBe(true);
	});
	it('says so for a 404 and other failures', async () => {
		await expect(fetchProgram('', (async () => new Response(null, { status: 404 })) as never)).rejects.toThrow('no program');
		await expect(fetchProgram('', (async () => new Response(null, { status: 401 })) as never)).rejects.toThrow('Reload the page to sign in');
		await expect(fetchProgram('', (async () => new Response(null, { status: 500 })) as never)).rejects.toThrow('(500)');
	});
});

describe('language', () => {
	it('names languages and knows which are text', () => {
		expect(langName('fbd')).toBe('FBD');
		expect(isText('ST') && !isText('fbd')).toBe(true);
	});
});

describe('readLimited', () => {
	it('stops and cancels a streamed oversize body', async () => {
		let cancelled = false, pulled = 0;
		const body = new ReadableStream<Uint8Array>({
			pull(c) { pulled++; c.enqueue(new Uint8Array(1024)); },
			cancel() { cancelled = true; },
		});
		await expect(readLimited(new Response(body), 4096)).rejects.toThrow('too large');
		expect(cancelled).toBe(true);
		expect(pulled).toBeLessThan(20); // it did not keep reading
	});
	it('fails early on a large Content-Length', async () => {
		const r = new Response('x', { headers: { 'Content-Length': '999999999' } });
		await expect(readLimited(r, 1000)).rejects.toThrow('too large');
	});
	it('reads a normal body', async () => {
		expect(await readLimited(new Response('{"a":1}'))).toBe('{"a":1}');
	});
});

describe('a program without text', () => {
	it('is refused, not shown as "[object Object]" or as empty text', async () => {
		for (const source of [undefined, null, { a: 1 }, 5]) {
			const f = vi.fn(async () => new Response(JSON.stringify({ task: 'main', language: 'st', source }), { status: 200 }));
			await expect(fetchProgram('', f as unknown as typeof fetch)).rejects.toThrow('without text');
		}
	});
});

describe('programLine', () => {
	const lib = '(* library\nPROGRAM Lift\n*)\nFUNCTION_BLOCK Pump\nEND_FUNCTION_BLOCK\n// PROGRAM Lift\nPROGRAM LiftStation\nEND_PROGRAM\n  program Lift\nEND_PROGRAM';
	it('finds the chosen program, not a comment or a longer name', () => {
		expect(programLine(lib, 'Lift')).toBe(9);
		expect(programLine(lib, 'LiftStation')).toBe(7);
	});
	it('works for FBD, LD and SFC sources alike', () => {
		for (const body of ['FBD_BODY', 'LD_RUNG', 'SFC_STEP']) expect(programLine(`TYPE x : INT; END_TYPE\n\nPROGRAM Over\n${body}\nEND_PROGRAM`, 'Over')).toBe(3);
	});
	it('is not fooled by a "(*" inside a // comment or a string', () => {
		expect(programLine('// see (* note\nPROGRAM Lift\nEND_PROGRAM', 'Lift')).toBe(2);
		expect(programLine("VAR s : STRING := '(*'; END_VAR\nPROGRAM Lift\nEND_PROGRAM", 'Lift')).toBe(2);
		expect(programLine('VAR s : STRING := "(*"; END_VAR\nPROGRAM Lift\nEND_PROGRAM', 'Lift')).toBe(2);
		expect(programLine("x := '$'(*';\nPROGRAM Lift", 'Lift')).toBe(2);
		expect(programLine("(* a *) PROGRAM Lift\n", 'Lift')).toBe(1);
		expect(programLine("'PROGRAM Lift'\n// PROGRAM Lift\n(* PROGRAM Lift *)", 'Lift')).toBe(1);
	});
	it('is the top when the program is not found or has no name', () => {
		expect(programLine(lib, 'Nope')).toBe(1);
		expect(programLine(lib, '')).toBe(1);
		expect(programLine('PROGRAM A\nEND_PROGRAM', 'a.b(')).toBe(1);
	});
});
