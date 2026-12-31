import { describe, expect, it, vi } from 'vitest';
import { ApiError, isUnauth, loginUrl, makeClient, NoAnswer, originOf } from './api';

const ok = (b: unknown) => new Response(JSON.stringify(b), { status: 200 });

describe('client', () => {
	it('sends credentials and the approve body', async () => {
		const f = vi.fn(async () => ok({}));
		await makeClient('http://front', f as never).approve('r1', { round: 2, commit: 'c', tree: 't' });
		const [u, init] = f.mock.calls[0] as unknown as [string, RequestInit];
		expect(u).toBe('http://front/_cuttle/api/requests/r1/approve');
		expect(init.credentials).toBe('include');
		expect(init.body).toBe('{"round":2,"commit":"c","tree":"t"}');
	});
	it('approves failed checks by the result that was shown', async () => {
		const f = vi.fn(async () => ok({}));
		await makeClient('http://front', f as never).approve('r1', { round: 1, commit: 'c', tree: 't', override: 'h' });
		expect((f.mock.calls[0] as unknown as [string, RequestInit])[1].body).toBe('{"round":1,"commit":"c","tree":"t","override":"h"}');
	});
	it('pickup carries the text, stop the wait it means, drop nothing', async () => {
		const f = vi.fn(async () => ok({}));
		const c = makeClient('http://front', f as never);
		await c.pickup('r/1', 'mine'); await c.stop('r1', 'push'); await c.withdraw('r1', 'merge', 2, 'no'); await c.drop('r1');
		const calls = (f.mock.calls as unknown as [string, RequestInit][]).map(([u, i]) => [u.replace('http://front/_cuttle/api/requests/', ''), i.method, i.body]);
		expect(calls).toEqual([['r%2F1/pickup', 'POST', '{"text":"mine"}'], ['r1/stop', 'POST', '{"phase":"push"}'], ['r1/stop', 'POST', '{"phase":"merge","round":2,"reason":"no"}'], ['r1/drop', 'POST', undefined]]);
	});
	it('puts the crop in its own part', async () => {
		const f = vi.fn(async () => ok({ id: 'r1' }));
		await makeClient('', f as never).create({ text: 't', where: { page: '/' }, files: [new File(['x'], 'a.txt')], crop: new Blob(['x']) });
		const fd = (f.mock.calls[0] as unknown as [string, RequestInit])[1].body as FormData;
		expect([...fd.keys()].sort()).toEqual(['attachments', 'crop', 'text', 'where']);
	});
	it('turns an error body into ApiError with the current round', async () => {
		const body = { error: { code: 'stale_round', message: 'round 2 is current', current: { round: 2, commit: 'c', tree: 't' } } };
		const f = vi.fn(async () => new Response(JSON.stringify(body), { status: 409 }));
		const e = await makeClient('', f as never).get('r1').catch((x) => x);
		expect(e).toBeInstanceOf(ApiError);
		expect(e.body.current.round).toBe(2);
	});
});

describe('no answer', () => {
	it('is said when the builder behind this instance gave none, and only then', async () => {
		const answer = (status: number, code: string) => makeClient('', (async () => new Response(JSON.stringify({ error: { code, message: 'm' } }), { status })) as never)
			.create({ text: 't', where: { page: '/' }, files: [] }).catch((x) => x);
		expect(await answer(504, 'no_answer')).toBeInstanceOf(NoAnswer);
		expect(await answer(503, 'no_builder')).toBeInstanceOf(ApiError);
	});
});

describe('client headers', () => {
	it('adds X-Cuttle-Req to every call and keeps Content-Type', async () => {
		const f = vi.fn(async () => ok({}));
		const c = makeClient('http://front', f as never);
		await c.list();
		await c.comment('r1', 'x');
		const h = (i: number) => (f.mock.calls[i] as unknown as [string, RequestInit])[1].headers as Record<string, string>;
		expect(h(0)['X-Cuttle-Req']).toBe('1');
		expect(h(1)).toEqual({ 'Content-Type': 'application/json', 'X-Cuttle-Req': '1' });
	});
});

describe('originOf', () => {
	it('uses the module url, not the page', () => {
		expect(originOf('http://127.0.0.1:8080/_cuttle/overlay.js', 'http://127.0.0.1:18100')).toBe('http://127.0.0.1:8080');
		expect(originOf('file:///x/overlay.js', 'http://page')).toBe('http://page');
	});
});

describe('signed out', () => {
	it('calls onUnauth on a 401 and still throws', async () => {
		const f = vi.fn(async () => new Response('{"error":{"code":"unauthenticated","message":"no session"}}', { status: 401 }));
		let n = 0;
		const e = await makeClient('', f as never, () => n++).list().catch((x) => x);
		expect(n).toBe(1);
		expect(isUnauth(e)).toBe(true);
	});
	it('builds an encoded login url back to the current place', () => {
		expect(loginUrl('http://front', { pathname: '/_cuttle/', search: '', hash: '#/requests/r 1' })).toBe('http://front/_cuttle/login?next=%2F_cuttle%2F%23%2Frequests%2Fr%201');
	});
});
