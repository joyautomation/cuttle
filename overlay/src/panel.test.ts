import { describe, expect, it } from 'vitest';
import { ApiError } from './api';
import { readFileSync } from 'node:fs';
import { applyState, FAR_RELOAD, farCard, farHost, farState, farTrouble, needsYou, noRight, RETRY, rowNotes, startFeed } from './panel';
import type { ListResponse, Summary } from './types';

const row = (id: string, state: Summary['state'] = 'working'): Summary => ({
	id, title: id, state, round: 1, cost_usd: 0, by: 'a', created_at: '', updated_at: '', unit: 'u', flags_count: 0,
});

describe('applyState', () => {
	it('updates state and round of a known request', () => {
		const out = applyState([row('a'), row('b')], { id: 'b', state: 'review', round: 2 })!;
		expect(out[1]).toMatchObject({ state: 'review', round: 2 });
		expect(out[0].state).toBe('working');
	});
	it('what a row waited for goes with its state, whose it is stays', () => {
		const was: Summary = { ...row('a', 'queued'), waiting: 'labels', remote_wait: 'ci', picked_by: 'bob' };
		expect(rowNotes(applyState([was], { id: 'a', state: 'working', round: 1 })![0])).toEqual(['picked up by bob']);
		expect(applyState([was], { id: 'a', state: 'queued', round: 1 })![0].waiting).toBe('labels');
	});
	it('asks for a refetch on an unknown id', () => {
		expect(applyState([row('a')], { id: 'zzz', state: 'queued', round: 0 })).toBeNull();
	});
});

class FakeES {
	static CLOSED = 2;
	static all: FakeES[] = [];
	readyState = 1;
	h: Record<string, ((m?: unknown) => void)[]> = {};
	closed = false;
	constructor(public url: string, public opts: unknown) { FakeES.all.push(this); }
	addEventListener(n: string, f: (m?: unknown) => void) { (this.h[n] ??= []).push(f); }
	fire(n: string, m?: unknown) { (this.h[n] ?? []).forEach((f) => f(m)); }
	close() { this.closed = true; }
}

function setup(rowsOf: () => Summary[] = () => [row('a')]) {
	FakeES.all = [];
	const lists: { resolve: () => void }[] = [];
	const timers: { fn: () => void; ms: number }[] = [];
	const seen: Summary[][] = [];
	const down: boolean[] = [];
	const told: string[] = [];
	let fetches = 0;
	const stop = startFeed({
		base: 'http://front',
		list: () => { fetches++; return new Promise((res) => lists.push({ resolve: () => res({ requests: rowsOf() }) })); },
		onRows: (r) => seen.push(r),
		onDown: (d) => down.push(d),
		onState: (e) => told.push(`${seen.at(-1)![0].state}/${e.round}`),
		ES: FakeES as never,
		schedule: (fn, ms) => { timers.push({ fn, ms }); return () => {}; },
	});
	const flush = () => new Promise((r) => setTimeout(r, 0));
	return { stop, lists, timers, seen, down, told, es: () => FakeES.all.at(-1)!, fetches: () => fetches, flush };
}

describe('startFeed', () => {
	it('reloads the list on a reset event', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		expect(f.fetches()).toBe(1);
		f.es().fire('reset', { data: '{}' });
		expect(f.fetches()).toBe(2);
		f.stop();
	});
	it('opens the stream with credentials and applies request.state frames', async () => {
		const f = setup();
		expect(f.es().url).toBe('http://front/_cuttle/api/stream');
		expect(f.es().opts).toEqual({ withCredentials: true });
		f.lists[0].resolve(); await f.flush();
		f.es().fire('request.state', { data: '{"id":"a","state":"gating","round":2}' });
		f.es().fire('request.state', { data: 'not json' });
		expect(f.seen.at(-1)![0]).toMatchObject({ state: 'gating', round: 2 });
		f.stop();
		expect(f.es().closed).toBe(true);
	});
	it('two unknown-id events cause one fetch plus one trailing reload, not two overlapping', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		expect(f.fetches()).toBe(1);
		f.es().fire('request.state', { data: '{"id":"zz","state":"queued","round":0}' });
		f.es().fire('request.state', { data: '{"id":"yy","state":"queued","round":0}' });
		expect(f.fetches()).toBe(2); // one in flight, the second ask is held
		f.lists[1].resolve(); await f.flush();
		expect(f.fetches()).toBe(3); // one trailing reload
	});
	it('reloads when an event landed while the list was in flight', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		f.es().fire('request.state', { data: '{"id":"zz","state":"queued","round":0}' }); // load #2 in flight
		f.es().fire('request.state', { data: '{"id":"a","state":"review","round":2}' }); // known id applied meanwhile
		f.lists[1].resolve(); await f.flush();
		expect(f.fetches()).toBe(3);
	});
	it('does not subscribe to request.event unless asked (unit pages never do)', () => {
		const f = setup();
		expect(Object.keys(f.es().h).sort()).toEqual(['error', 'open', 'request.state', 'reset']);
	});
	it('reloads after the stream comes back from an error', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		f.es().fire('error');
		expect(f.down).toEqual([true]);
		f.es().fire('open');
		expect(f.down).toEqual([true, false]);
		expect(f.fetches()).toBe(2);
	});
	it('reopens a CLOSED stream with growing backoff', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		const first = f.es();
		first.readyState = 2;
		first.fire('error');
		expect(first.closed).toBe(true);
		expect(f.timers.map((t) => t.ms)).toEqual([1000]);
		f.timers[0].fn();
		expect(FakeES.all.length).toBe(2);
		f.es().readyState = 2;
		f.es().fire('error');
		expect(f.timers.map((t) => t.ms)).toEqual([1000, 2000]);
	});
});

describe('the list is read again for what no event carries', () => {
	const fire = (f: ReturnType<typeof setup>, state: string, round: number) => f.es().fire('request.state', { data: JSON.stringify({ id: 'a', state, round }) });
	it('the same state and round again, or queued: yes. Any other: no', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		fire(f, 'gating', 1);
		expect(f.fetches()).toBe(1);
		fire(f, 'gating', 1);
		expect(f.fetches()).toBe(2);
		f.lists[1].resolve(); await f.flush();
		fire(f, 'queued', 1);
		expect(f.fetches()).toBe(3);
	});
	it('every state event is passed on, after its row', async () => {
		const f = setup();
		f.lists[0].resolve(); await f.flush();
		fire(f, 'review', 2); fire(f, 'review', 2);
		expect(f.told).toEqual(['review/2', 'review/2']);
	});
	it('every 30 s while a row is queued, waiting for a runner or not, one timer at a time, and not after the stop', async () => {
		let state: Summary['state'] = 'queued';
		const f = setup(() => [row('a', state)]);
		f.lists[0].resolve(); await f.flush();
		expect(f.timers.map((t) => t.ms)).toEqual([30000]);
		f.timers[0].fn();
		expect(f.fetches()).toBe(2);
		state = 'working';
		f.lists[1].resolve(); await f.flush();
		expect(f.timers).toHaveLength(1);
		const g = setup(() => [{ ...row('a', 'queued'), waiting: 'runner' }]);
		g.stop();
		g.lists[0].resolve(); await g.flush();
		expect(g.timers).toHaveLength(0);
	});
});

it('a row says whose it is and what it waits for', () => {
	expect(rowNotes(row('a'))).toEqual([]);
	expect(rowNotes({ ...row('a', 'queued'), picked_by: 'bob\u202e', waiting: 'your_runner' })).toEqual(['picked up by bob', 'waiting for its own runner']);
	expect(rowNotes({ ...row('a', 'queued'), waiting: 'a new one' })).toEqual(['waiting for a runner']);
	expect(rowNotes({ ...row('a', 'working'), waiting: 'runner' })).toEqual([]);
	expect(rowNotes({ ...row('a', 'approved'), remote_wait: 'ci' })).toEqual(['waiting for CI']);
	expect(rowNotes({ ...row('a', 'applying'), remote_wait: 'push' })).toEqual(['waiting to push']);
	expect(rowNotes({ ...row('a', 'approved'), remote_wait: 'ci', remote_no_ci: true })).toEqual(['waiting for the remote']);
	expect(rowNotes({ ...row('a', 'applying'), remote_wait: 'push', remote_no_ci: true })).toEqual(['waiting to push']);
});

it('flags what needs the person', () => {
	expect(needsYou('review') && needsYou('questions') && !needsYou('working')).toBe(true);
});

describe('startFeed on a page that was hidden', () => {
	it('reads the list again when the stream is back, tells the caller, and says nothing is down', async () => {
		FakeES.all = [];
		let visibility = 'visible', change = () => {};
		const doc = { get visibilityState() { return visibility as DocumentVisibilityState; }, addEventListener: (_: string, f: unknown) => { change = f as () => void; }, removeEventListener: () => {} };
		const log: string[] = [];
		let fetches = 0;
		const timers: (() => void)[] = [];
		const stop = startFeed({
			base: 'http://front', ES: FakeES as never, doc,
			list: () => { fetches++; return Promise.resolve({ requests: [] }); },
			onRows: () => {}, onDown: (d) => log.push(`down ${d}`), onShown: () => log.push('shown'), onCaughtUp: () => log.push('caught up'),
			schedule: (fn) => { timers.push(fn); return () => {}; },
		});
		await new Promise((r) => setTimeout(r, 0));
		visibility = 'hidden'; change();
		visibility = 'visible'; change();
		// Read at once, before any stream is open: a session that is gone is found by a read.
		expect(fetches).toBe(2);
		await new Promise((r) => setTimeout(r, 0));
		timers.forEach((f) => f());
		FakeES.all.at(-1)!.fire('open');
		expect(fetches).toBe(3);
		expect(log).toEqual(['shown', 'caught up']);
		stop();
	});
});

describe('a list read that fails after the page was shown again', () => {
	async function hidden(fail: () => Error) {
		FakeES.all = [];
		let visibility = 'visible', change = () => {};
		const doc = { get visibilityState() { return visibility as DocumentVisibilityState; }, addEventListener: (_: string, f: unknown) => { change = f as () => void; }, removeEventListener: () => {} };
		const timers: { fn: () => void; ms: number }[] = [];
		const c = { fetches: 0, broken: false };
		const stop = startFeed({
			base: 'http://front', ES: FakeES as never, doc,
			list: () => { c.fetches++; return c.broken ? Promise.reject(fail()) : Promise.resolve({ requests: [] }); },
			onRows: () => {}, onDown: () => {}, schedule: (fn, ms) => { timers.push({ fn, ms }); return () => {}; },
		});
		const flush = () => new Promise((r) => setTimeout(r, 0));
		const show = async () => { visibility = 'hidden'; change(); visibility = 'visible'; change(); await flush(); };
		const retries = () => timers.filter((t) => t.ms === RETRY);
		await flush();
		return { c, stop, show, flush, retries };
	}
	it('is asked again until one answers', async () => {
		const f = await hidden(() => new TypeError('down'));
		f.c.broken = true;
		await f.show();
		expect(f.retries().length).toBe(1);
		f.c.broken = false;
		f.retries()[0].fn(); await f.flush();
		expect(f.c.fetches).toBe(3);
		expect(f.retries().length).toBe(1);
		f.stop();
	});
	it('is not asked again when the server said no', async () => {
		const f = await hidden(() => new ApiError(401, { code: 'unauthenticated', message: 'no session' }));
		f.c.broken = true;
		await f.show();
		expect(f.retries()).toEqual([]);
		f.stop();
	});
});

describe('a change on other instances', () => {
	const away: Summary = { ...row('a', 'unconfirmed'), elsewhere: [{ unit: 'well', on: 'plc-2' }] };
	it('the row says what is not confirmed, or what is reported', () => {
		expect(rowNotes(away)).toEqual(['well on plc-2 not confirmed']);
		expect(rowNotes({ ...away, reported_on: ['plc-2'] })).toEqual([]); // the state says it
		expect(rowNotes({ ...away, state: 'applied-here', reported_on: ['plc-2'] })).toEqual(['reported running on plc-2']);
	});
	it('the list is read again when an instance has news, and only for such a row', async () => {
		for (const [r, reads] of [[away, 2], [row('a'), 1]] as const) {
			let n = 0;
			FakeES.all = [];
			const stop = startFeed({ base: 'http://front', list: async () => { n++; return { requests: [r] }; }, onRows: () => {}, onDown: () => {}, onInstance: () => {}, ES: FakeES as never, schedule: () => () => {} });
			await new Promise((f) => setTimeout(f, 0));
			FakeES.all.at(-1)!.fire('instance', { data: '{"instance":"a"}' });
			await new Promise((f) => setTimeout(f, 0));
			expect(n).toBe(reads);
			stop();
		}
	});
});

describe('an instance that passes its requests on', () => {
	const l = JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/list_builder.json`, 'utf8')) as ListResponse;
	it('links to the card on the builder, by http(s) only, and names the host', () => {
		expect([farCard(l.builder, l.requests[0].id), farHost(l.builder)]).toEqual(['https://cuttle.example/_cuttle/#/requests/r-20261231-0004', 'cuttle.example']);
		for (const b of [undefined, {}, { front: 'javascript:alert(1)' }, { front: 'x' }]) expect([farCard(b, 'r-1'), farHost(b)]).toEqual([undefined, '']);
	});
	it('says which runner a request waits for', () => {
		expect(l.requests.map(farState)).toEqual(['Queued · waits for a pool runner, or for a person on the builder to pick it up', 'Ready for review']);
		expect(farState({ ...l.requests[0], waiting: 'labels' })).toBe('Queued · no runner with its labels');
	});
	it.each(['approved-by-the-owner', 'constructor', '__proto__'])('never shows the builder\'s own word %s', (w) => {
		expect(farState({ ...l.requests[1], state: w as never })).toBe('Unknown state');
		expect(farState({ ...l.requests[0], waiting: w })).toBe('Queued · waiting for a runner');
	});
	it('knows the builder\'s troubles from its own', () => {
		const e = (code: string) => new ApiError(503, { code: code as never, message: 'why' });
		expect(['no_builder', 'not_taken', 'busy', 'internal', 'wrong_state'].map((c) => farTrouble(e(c)))).toEqual(['why', 'why', 'why', '', '']);
		expect(farTrouble(new Error('x'))).toBe('');
		expect(['no_right', 'not_taken'].map((c) => [farTrouble(e(c)), noRight(e(c))])).toEqual([['', true], ['why', false]]);
	});
	it.each(['not_taken', 'no_right'])('reads the list again and again, also after %s', async (first) => {
		const answers = [() => Promise.reject(new ApiError(409, { code: first as never, message: 'why' })), () => Promise.resolve(l), () => Promise.reject(new TypeError('network')), () => Promise.resolve({ requests: [] })];
		const timers: { fn: () => void; ms: number }[] = [];
		let n = 0;
		const stop = startFeed({ base: '', list: () => answers[n++]() as Promise<ListResponse>, onRows: () => {}, onDown: () => {}, ES: FakeES as never, schedule: (fn, ms) => { timers.push({ fn, ms }); return () => {}; } });
		const flush = () => new Promise((r) => setTimeout(r, 0));
		for (let i = 1; i <= 3; i++) {
			await flush();
			const mine = timers.filter((t) => t.ms === FAR_RELOAD);
			expect([n, mine.length]).toEqual([i, i]);
			mine.at(-1)!.fn();
		}
		await flush();
		expect(timers.filter((t) => t.ms === FAR_RELOAD)).toHaveLength(3); // a list of its own is not read again
		stop();
	});
	it('is not read on a timer while hidden or signed out, and is again when shown or signed in', async () => {
		let visibility = 'visible', change = () => {}, focus = () => {}, n = 0, out = false;
		const doc = { get visibilityState() { return visibility as DocumentVisibilityState; }, addEventListener: (_: string, f: unknown) => { change = f as () => void; }, removeEventListener: () => {} };
		const win = { addEventListener: (_: string, f: unknown) => { focus = f as () => void; }, removeEventListener: () => { focus = () => {}; } };
		let timers: { fn: () => void; ms: number }[] = [];
		const stop = startFeed({ base: '', ES: FakeES as never, doc, win, onRows: () => {}, onDown: () => {},
			list: () => { n++; return out ? Promise.reject(new ApiError(401, { code: 'unauthenticated', message: '' })) : Promise.resolve(l); },
			schedule: (fn, ms) => { const t = { fn, ms }; timers.push(t); return () => { timers = timers.filter((x) => x !== t); }; } });
		// what waits, apart from the stream's own, runs out
		const later = async () => { await new Promise((r) => setTimeout(r, 0)); const mine = timers.filter((t) => t.ms > 1000); timers = []; mine.forEach((t) => t.fn()); await new Promise((r) => setTimeout(r, 0)); return n; };
		expect(await later()).toBe(2);
		focus(); // nothing to find out
		expect(n).toBe(2);
		visibility = 'hidden'; change();
		expect([await later(), await later()]).toEqual([2, 2]);
		visibility = 'visible'; change();
		expect(n).toBe(3);
		expect(await later()).toBe(4);
		out = true;
		expect([await later(), await later()]).toEqual([5, 5]);
		focus(); // still signed out
		expect([await later(), await later()]).toEqual([6, 6]);
		out = false;
		focus();
		expect(n).toBe(7);
		expect(await later()).toBe(8);
		out = true;
		expect([await later(), await later()]).toEqual([9, 9]);
		out = false;
		visibility = 'hidden'; change(); visibility = 'visible'; change();
		expect(n).toBe(10);
		expect(await later()).toBe(11);
		out = true;
		expect(await later()).toBe(12);
		stop();
		focus(); // nobody listens any more
		expect(n).toBe(12);
	});
});
