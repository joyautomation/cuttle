import { describe, expect, it, vi } from 'vitest';
import { login, safeNext, unitHref } from './login';

describe('safeNext', () => {
	it('keeps rooted same-origin paths', () => {
		expect(safeNext('?next=/_cuttle/%23/requests/r1')).toBe('/_cuttle/#/requests/r1');
	});
	it('refuses anything that could leave the site', () => {
		for (const n of ['//evil.test', 'https://evil.test', '/\\evil.test', 'javascript:1', '/a\nb', ''])
			expect(safeNext('?next=' + encodeURIComponent(n))).toBe('/_cuttle/');
		expect(safeNext('')).toBe('/_cuttle/');
	});
});

describe('unitHref', () => {
	const units = [{ unit: 'lift', url: 'http://127.0.0.1:18101' }, { unit: 'down', url: '' }, { unit: 'odd', url: 'javascript:alert(1)' }];
	const q = (unit: string, path?: string) => unitHref('?' + new URLSearchParams(path === undefined ? { unit } : { unit, path }), units);
	it('goes back to the page on the unit, at the address Cuttle gives', () => {
		expect(q('lift', '/pumps?a=1#x')).toBe('http://127.0.0.1:18101/pumps?a=1#x');
		expect(q('lift')).toBe('http://127.0.0.1:18101/');
	});
	it('never leaves the unit, whatever the path says', () => {
		for (const p of ['//evil.test', 'https://evil.test/', '/\\evil.test', '/a\nb', '@evil.test', ''])
			expect(q('lift', p)).toBe('http://127.0.0.1:18101/');
	});
	it('knows no unit it was not told of', () => {
		for (const u of ['evil', '', 'down', 'odd', 'http://evil.test']) expect(q(u, '/x')).toBe('');
	});
});

describe('login', () => {
	it('posts the token as JSON with the request header, same-origin', async () => {
		const f = vi.fn(async () => new Response(null, { status: 204 }));
		expect(await login('s3cret', f as never)).toEqual({ ok: true });
		const [u, init] = f.mock.calls[0] as unknown as [string, RequestInit];
		expect(u).toBe('/_cuttle/login');
		expect(init.credentials).toBe('same-origin');
		expect(init.body).toBe('{"token":"s3cret"}');
		expect((init.headers as Record<string, string>)['X-Cuttle-Req']).toBe('1');
	});
	it('says so for a refused token, a rate limit and a network failure, without echoing the token', async () => {
		const r = (s: number) => login('tok', (async () => new Response(null, { status: s })) as never);
		expect(await r(401)).toEqual({ ok: false, message: 'That token was not accepted.' });
		expect(await r(429)).toEqual({ ok: false, message: 'Too many tries. Wait 5 s.', retryAfter: 5 });
		const net = await login('tok', (async () => { throw new TypeError('x'); }) as never);
		expect(net).toEqual({ ok: false, message: 'Cannot reach Cuttle' });
	});
	it('a 403 is not "wrong token": it says the origin is wrong, or shows the server message', async () => {
		const blocked = await login('tok', (async () => new Response(null, { status: 403 })) as never);
		expect(blocked).toEqual({ ok: false, message: 'Login blocked: open Cuttle from its own address.' });
		const withMsg = await login('tok', (async () => new Response('{"error":{"message":"wrong origin\\u202e"}}', { status: 403 })) as never);
		expect(withMsg).toEqual({ ok: false, message: 'wrong origin' });
	});
	it('honours Retry-After on 429, capped at 5 minutes', async () => {
		const r = (h: string) => login('t', (async () => new Response(null, { status: 429, headers: { 'Retry-After': h } })) as never);
		expect(await r('2')).toMatchObject({ retryAfter: 2 });
		expect(await r('99999')).toMatchObject({ retryAfter: 300 });
		expect(await r('soon')).toMatchObject({ retryAfter: 5 });
	});
});
