import { ACT_LIMIT } from './api';
import type { InstanceEvent } from './types';

const rooted = (n: string | null): n is string =>
	!!n && n.startsWith('/') && !n.startsWith('//') && !n.includes('\\') && !/[\u0000-\u001f]/.test(n);

/** Where to go after login: a rooted path on this origin only, never another site. */
export function safeNext(search: string, fallback = '/_cuttle/'): string {
	const n = new URLSearchParams(search).get('next');
	return rooted(n) ? n : fallback;
}

/** The unit whose port sent the person here to sign in, or ''. */
export const unitOf = (search: string) => new URLSearchParams(search).get('unit') ?? '';

/** The way back to that unit's page. Its address comes from Cuttle (GET /instance), never from
 * the link: the link only names the unit and a path on it. '' when there is no such unit. */
export function unitHref(search: string, units: Pick<InstanceEvent['units'][number], 'unit' | 'url'>[]): string {
	const name = unitOf(search);
	const url = name && units.find((u) => u.unit === name)?.url;
	if (!url) return '';
	const p = new URLSearchParams(search).get('path');
	try {
		const base = new URL(url);
		const to = new URL(rooted(p) ? p : '/', base);
		return to.origin === base.origin && /^https?:$/.test(to.protocol) ? to.href : '';
	} catch { return ''; }
}

export type LoginResult = { ok: true } | { ok: false; message: string; retryAfter?: number };

const clean1 = (s: string) => s.replace(/[\u0000-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g, '').slice(0, 200);

/** POST the token. The server sets the cookie; the token is never stored here. */
export async function login(token: string, fetchFn: typeof fetch = fetch): Promise<LoginResult> {
	let r: Response;
	try {
		r = await fetchFn('/_cuttle/login', {
			method: 'POST', credentials: 'same-origin',
			headers: { 'Content-Type': 'application/json', 'X-Cuttle-Req': '1' },
			body: JSON.stringify({ token }),
			signal: AbortSignal.timeout(ACT_LIMIT),
		});
	} catch { return { ok: false, message: 'Cannot reach Cuttle' }; }
	if (r.ok) return { ok: true };
	if (r.status === 401) return { ok: false, message: 'That token was not accepted.' };
	if (r.status === 403) {
		// Not a wrong token: a wrong origin or a missing header.
		let m = '';
		try { m = clean1(((await r.json()) as { error?: { message?: string } }).error?.message ?? ''); } catch { /* none */ }
		return { ok: false, message: m || 'Login blocked: open Cuttle from its own address.' };
	}
	if (r.status === 429) {
		const secs = Number(r.headers.get('Retry-After'));
		const retryAfter = Number.isFinite(secs) && secs > 0 ? Math.min(Math.ceil(secs), 300) : 5;
		return { ok: false, message: `Too many tries. Wait ${retryAfter} s.`, retryAfter };
	}
	return { ok: false, message: `Login failed (${r.status})` };
}
