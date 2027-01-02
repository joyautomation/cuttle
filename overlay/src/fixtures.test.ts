import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import type { LostResponse, Detail, ListResponse, ErrorBody, EventsResponse } from './types';

const fx = <T>(n: string) => JSON.parse(readFileSync(`${__dirname}/../../internal/api/testdata/${n}.json`, 'utf8')) as T;

// The Go side round-trips these files; here we pin the keys the overlay reads.
describe('fixtures match the overlay types', () => {
	it('detail_review has what the card renders', () => {
		const d = fx<Detail>('detail_review');
		expect(d.state).toBe('review');
		for (const k of ['rounds', 'flags', 'diff', 'twins', 'commit', 'tree', 'round'] as const) expect(d).toHaveProperty(k);
		expect(Object.keys(d.diff).sort()).toEqual(['config', 'logic', 'screens', 'system', 'tests']);
		expect(d.twins.length).toBe(2);
		expect(d.saved!.map((c) => [c.unit, c.why, c.lines?.[0].names])).toEqual([['lift-station', undefined, ['LevelSP']], ['overview', 'moved', undefined], ['booster', 'down', undefined], ['intake', 'remade', undefined]]);
		expect(d.saved![2].written).toBe('2026-12-08T06:40:00Z');
		expect(d.saved![3].runs).toBe(true);
		expect(d.rounds.at(-1)!.gate[0]).toHaveProperty('req_ids');
	});
	it('every detail carries refs; a service\'s names them and itself', () => {
		for (const n of ['detail_review', 'detail_working', 'detail_queued', 'detail_applied', 'detail_rejected']) expect(Array.isArray(fx<Detail>(n).refs)).toBe(true);
		const d = fx<Detail>('detail_review');
		expect(d.refs[0]).toEqual({ kind: 'reef-gap', id: 'lift-station/req-7.2/trip-latency' });
		expect(d.service).toBe('reef');
		expect(d.by).toBe('service:reef');
	});
	it('what an agent did for a person carries its token', () => {
		const d = fx<Detail>('detail_applied');
		expect([d.by, d.via, d.agent_rounds]).toEqual(['admin', 'laptop', 3]);
		expect([d.answers[0].via, d.comments[0].via]).toEqual(['laptop', 'desk']);
		expect(d.answers[1]).not.toHaveProperty('via');
		expect(fx<ListResponse>('list').requests.map((r) => r.via)).toEqual([undefined, 'laptop', undefined, undefined, undefined, undefined, undefined]);
	});
	it('the list says who picked a request up and what waits for the remote; the detail what its reader may do', () => {
		const l = fx<ListResponse>('list').requests;
		expect(l.map((r) => r.picked_by)).toEqual([undefined, undefined, 'admin', undefined, undefined, undefined, undefined]);
		expect(l.map((r) => r.remote_wait)).toEqual([undefined, undefined, undefined, 'ci', undefined, undefined, undefined]);
		expect(fx<Detail>('detail_waiting').can).toEqual(['drop']);
		expect(fx<Detail>('detail_remote').can).toEqual(['stop-ci']);
		expect(fx<Detail>('detail_gating').can).toEqual(['stop-checks']);
		expect(fx<Detail>('detail_withdrawn').decision!.withdrawn).toBe('before it was merged; approved by admin (round 1)');
		expect(fx<Detail>('detail_remote').remote!.phase).toBe('waiting');
	});
	it('a working round has no ended_at or final', () => {
		const r = fx<Detail>('detail_working').rounds[0] as unknown as Record<string, unknown>;
		expect(r).not.toHaveProperty('ended_at');
		expect(r).not.toHaveProperty('final');
	});
	it('a person\'s values: what the change lacks, what was taken back, and what was approved', () => {
		const d = fx<Detail>('detail_values'), a = fx<Detail>('detail_values_approved');
		expect([d.values_state!.open, d.values_state!.aside!.map((x) => x.id)]).toEqual([2, ['alarm/lag-fails/on-delay']]);
		expect(d.values!.map((v) => [v.over, v.back])).toEqual([['4.4', undefined], ['35', true], [undefined, undefined], [undefined, undefined]]);
		expect(a.values_state!.open).toBe(0);
		expect(a.decision!.values!.map((v) => v.value)).toEqual(['4.4', '12s']);
		expect(a.stands_on![0].values![0].sources![0]).toMatchObject({ from: 'set', by: 'admin', was: '4.2' });
	});
	it('a queued request says why it will run again', () => {
		const d = fx<Detail>('detail_queued');
		expect(d.state).toBe('queued');
		expect(['answers', 'comment', 'gate', 'rebase', 'restart']).toContain(d.next_round);
		expect(d).toHaveProperty('conflict');
		expect(d).toHaveProperty('interrupted');
	});
	it('applied and failed apply carry apply units', () => {
		expect(fx<Detail>('detail_applied').apply!.units.length).toBeGreaterThan(0);
		for (const n of ['detail_applied', 'detail_apply_failed', 'detail_rejected']) expect(fx<Detail>(n)).toHaveProperty('record');
		expect(fx<Detail>('detail_apply_failed').apply!.ok).toBe(false);
	});
	it('list, error and events shapes', () => {
		expect(fx<ListResponse>('list').requests[0]).toHaveProperty('flags_count');
		expect(fx<ErrorBody>('error_stale_round').error.current!.round).toBeTypeOf('number');
		expect(fx<LostResponse>('lost').units['lift-station'].values[1]).toHaveProperty('started');
		expect(fx<EventsResponse>('events').events[0]).toHaveProperty('kind');
	});
});
