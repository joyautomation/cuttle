import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ACT_LIMIT, ApiError, makeClient, NoAnswer, STOP_WAIT_LIMIT, UPLOAD_LIMIT, WITHDRAW_LIMIT, type Client } from './api';
import { login } from './login';

// A fetch that answers only when it is given up, as a call does that waits for a connection.
function waiting() {
	const calls: RequestInit[] = [];
	const fetchFn = ((_: string, init: RequestInit = {}) => {
		calls.push(init);
		return new Promise<Response>((_, rej) => init.signal?.addEventListener('abort', () => rej(new DOMException('aborted', 'AbortError'))));
	}) as typeof fetch;
	return { calls, client: makeClient('http://front', fetchFn) };
}
const where = { page: '/' };
const file = () => new File(['x'], 'a.txt');

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

const changes: [string, number, (c: Client) => Promise<unknown>][] = [
	['approve', ACT_LIMIT, (c) => c.approve('r', { round: 1, commit: 'c', tree: 't' })],
	['reject', ACT_LIMIT, (c) => c.reject('r', '')],
	['comment', ACT_LIMIT, (c) => c.comment('r', 'x')],
	['answer', ACT_LIMIT, (c) => c.answer('r', [])],
	['revert', ACT_LIMIT, (c) => c.revert('r')],
	['applyNow', ACT_LIMIT, (c) => c.applyNow('r', { round: 1, commit: 'c', tree: 't', at: '', along: [], starts: [], named: [] } as never)],
	['applyAgain', ACT_LIMIT, (c) => c.applyAgain('r', '')],
	['pickup', ACT_LIMIT, (c) => c.pickup('r', 'x')],
	['drop', ACT_LIMIT, (c) => c.drop('r')],
	['withdraw', WITHDRAW_LIMIT, (c) => c.withdraw('r', 'checks', 1, '')],
	['stop', STOP_WAIT_LIMIT, (c) => c.stop('r', 'push')],
	['create', ACT_LIMIT, (c) => c.create({ text: 'x', where, files: [] })],
	['create with a file', UPLOAD_LIMIT, (c) => c.create({ text: 'x', where, files: [file()] })],
	['create with a crop', UPLOAD_LIMIT, (c) => c.create({ text: 'x', where, files: [], crop: new Blob(['x']) })],
];

describe('a call that changes something is given up, once', () => {
	it.each(changes)('%s after its limit', async (_, limit, call) => {
		const f = waiting();
		let got: unknown;
		void call(f.client).catch((e) => (got = e));
		await vi.advanceTimersByTimeAsync(limit - 1);
		expect(got).toBeUndefined();
		await vi.advanceTimersByTimeAsync(1);
		expect(got).toBeInstanceOf(NoAnswer);
		await vi.advanceTimersByTimeAsync(10 * limit);
		expect(f.calls.length).toBe(1);
		expect(f.calls[0].method).toBe('POST');
	});
	it('the limits are what the server may rightly take', () => {
		expect(ACT_LIMIT).toBe(15_000);
		expect(WITHDRAW_LIMIT).toBeGreaterThan(2 * 60_000); // git's limit for a push that holds it up
		expect(STOP_WAIT_LIMIT).toBeGreaterThan(4 * 60_000); // that, and git's limit for the branch's deletion
		expect(UPLOAD_LIMIT).toBe(5 * 60_000); // the server's read timeout
	});
	it('a refusal stays a refusal, and nothing is left running', async () => {
		const c = makeClient('http://front', (async () => new Response('{"error":{"code":"wrong_state","message":"no"}}', { status: 409 })) as typeof fetch);
		await expect(c.drop('r')).rejects.toBeInstanceOf(ApiError);
		expect(vi.getTimerCount()).toBe(0);
	});
	it('a failed connection is not "no answer"', async () => {
		const c = makeClient('http://front', (async () => { throw new TypeError('down'); }) as typeof fetch);
		await expect(c.drop('r')).rejects.toBeInstanceOf(TypeError);
	});
	it('a read has no limit', async () => {
		const f = waiting();
		void f.client.get('r');
		void f.client.list();
		expect(f.calls.map((c) => c.signal)).toEqual([undefined, undefined]);
	});
});

describe('login', () => {
	it('is given up too', async () => {
		const limit = new AbortController();
		const made = vi.spyOn(AbortSignal, 'timeout').mockReturnValue(limit.signal);
		// Answers only when it is given up.
		const waits = ((_: string, init: RequestInit) => new Promise<Response>((_, no) => init.signal?.addEventListener('abort', () => no(new DOMException('', 'TimeoutError'))))) as typeof fetch;
		const got = login('t', waits);
		expect(made).toHaveBeenCalledWith(ACT_LIMIT);
		limit.abort();
		expect(await got).toEqual({ ok: false, message: 'Cannot reach Cuttle' });
		made.mockRestore();
	});
});
