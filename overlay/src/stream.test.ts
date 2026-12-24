import { describe, expect, it } from 'vitest';
import { newStream, SHOWN_FOR, type StreamSub } from './stream';

class ES {
	static CLOSED = 2;
	static all: ES[] = [];
	readyState = 1;
	closed = false;
	h: Record<string, ((m?: unknown) => void)[]> = {};
	constructor(public url: string) { ES.all.push(this); }
	addEventListener(n: string, f: (m?: unknown) => void) { (this.h[n] ??= []).push(f); }
	fire(n: string, m?: unknown) { (this.h[n] ?? []).forEach((f) => f(m)); }
	close() { this.closed = true; }
}

function setup(start: DocumentVisibilityState = 'visible') {
	ES.all = [];
	let visibility = start;
	const listeners = new Set<() => void>();
	const doc = {
		get visibilityState() { return visibility; },
		addEventListener: (_: string, f: unknown) => { listeners.add(f as () => void); },
		removeEventListener: (_: string, f: unknown) => { listeners.delete(f as () => void); },
	};
	const show = (v: DocumentVisibilityState) => { visibility = v; listeners.forEach((f) => f()); };
	const timers: { fn: () => void; ms: number; off: boolean }[] = [];
	const schedule = (fn: () => void, ms: number) => { const t = { fn, ms, off: false }; timers.push(t); return () => { t.off = true; }; };
	const run = () => timers.splice(0).forEach((t) => { if (!t.off) t.fn(); });
	const stream = newStream({ base: 'http://front', ES: ES as never, schedule, doc });
	const log: string[] = [];
	const sub = (name: string, more: StreamSub = {}): StreamSub => ({
		down: (d) => log.push(`${name} down ${d}`), shown: () => log.push(`${name} shown`), caughtUp: () => log.push(`${name} caught up`), ...more,
	});
	const open = () => ES.all.filter((e) => !e.closed).length;
	return { stream, sub, log, show, timers, run, open, listeners, es: () => ES.all.at(-1)! };
}

describe('one stream for the page', () => {
	it('two subscribers share one stream, which ends with the last', () => {
		const f = setup();
		const got: string[] = [];
		const a = f.stream.subscribe(f.sub('a', { on: { 'request.state': () => got.push('a') } }));
		const b = f.stream.subscribe(f.sub('b', { on: { 'request.state': () => got.push('b'), reset: () => got.push('b reset') } }));
		expect(ES.all.length).toBe(1);
		f.es().fire('request.state', {});
		f.es().fire('reset', {});
		expect(got).toEqual(['a', 'b', 'b reset']);
		a();
		a();
		expect(f.open()).toBe(1);
		b();
		expect(f.open()).toBe(0);
		expect(f.listeners.size).toBe(0);
	});
	it('a hidden page closes its stream at once and says nothing is down', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.es().fire('open');
		f.show('hidden');
		expect(f.open()).toBe(0);
		expect(f.log).toEqual([]);
	});
	it('a hidden page drops its retry too', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.es().readyState = ES.CLOSED;
		f.es().fire('error');
		f.show('hidden');
		f.run();
		expect(ES.all.length).toBe(1);
	});
	it('a page that starts hidden opens none until it is shown', () => {
		const f = setup('hidden');
		f.stream.subscribe(f.sub('a'));
		f.stream.subscribe(f.sub('b'));
		expect(ES.all.length).toBe(0);
		f.show('visible');
		f.run();
		expect(ES.all.length).toBe(1);
	});
	it('a page flipped past opens nothing', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.show('hidden');
		f.show('visible');
		expect(f.timers.map((t) => t.ms)).toEqual([SHOWN_FOR]);
		expect(ES.all.length).toBe(1);
		f.show('hidden');
		f.run();
		expect(ES.all.length).toBe(1);
		for (let i = 0; i < 20; i++) { f.show('visible'); f.show('hidden'); }
		f.show('visible');
		f.run();
		expect(ES.all.length).toBe(2);
	});
	it('shown again: says so at once, and catches up only when the new stream is open', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.es().fire('open');
		f.show('hidden');
		f.show('visible');
		expect(f.log).toEqual(['a shown']);
		f.run();
		expect(f.log).toEqual(['a shown']);
		f.es().fire('open');
		expect(f.log).toEqual(['a shown', 'a caught up']);
		f.es().fire('open');
		expect(f.log.length).toBe(2);
	});
	it('a visibility event with nothing hidden before changes nothing', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.show('visible');
		expect(f.log).toEqual([]);
		expect(f.timers.length).toBe(0);
		expect(ES.all.length).toBe(1);
	});
	it('a second visibility event while the stream is about to open adds none', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.show('hidden');
		f.show('visible');
		f.show('visible');
		expect(f.timers.length).toBe(1);
		expect(f.log).toEqual(['a shown']);
	});
	it('a page shown again retries quickly, however long it had backed off', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		const refuse = () => { f.es().readyState = ES.CLOSED; f.es().fire('error'); };
		refuse(); f.run(); refuse(); f.run(); refuse();
		expect(f.timers[0].ms).toBe(4000);
		f.show('hidden');
		f.show('visible');
		f.run();
		refuse();
		expect(f.timers[0].ms).toBe(1000);
	});
	it('who joins while it is down is told', () => {
		const f = setup();
		f.stream.subscribe(f.sub('a'));
		f.es().fire('error');
		f.stream.subscribe(f.sub('b'));
		expect(f.log).toEqual(['a down true', 'b down true']);
		f.es().fire('open');
		expect(f.log.slice(2)).toEqual(['a down false', 'b down false', 'a caught up', 'b caught up']);
	});
});
