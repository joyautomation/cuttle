import type { ApplyOffer, DiagramResponse, LogicDiagramResponse, Detail, EventsResponse, ErrorBody, InstanceEvent, ListResponse, Where } from './types';

/** The cuttle front's origin: where this module was loaded from. A module
 * script has no document.currentScript, so use import.meta.url. */
export const originOf = (moduleUrl: string, fallback: string) => {
	try { const o = new URL(moduleUrl).origin; return o === 'null' ? fallback : o; } catch { return fallback; }
};
export const FRONT = originOf(import.meta.url, location.origin);

export class ApiError extends Error {
	constructor(public status: number, public body: ErrorBody['error']) { super(body.message); }
}

/** Where to sign in again. On the front: the login page, back to where we were. */
export const loginUrl = (base: string, here: { pathname: string; search: string; hash: string } = location) =>
	`${base}/_cuttle/login?next=${encodeURIComponent(here.pathname + here.search + here.hash)}`;
export const isUnauth = (e: unknown) => e instanceof ApiError && (e.status === 401 || e.body.code === 'unauthenticated');

export interface Client {
	base: string;
	list(cursor?: string): Promise<ListResponse>;
	get(id: string): Promise<Detail>;
	events(id: string): Promise<EventsResponse>;
	create(f: { text: string; where: Where; files: File[]; crop?: Blob }): Promise<{ id: string }>;
	answer(id: string, answers: { q: string; a: string }[]): Promise<Detail>;
	comment(id: string, text: string): Promise<Detail>;
	/** override: the hash in Detail.override, to approve a revert although its checks failed. */
	approve(id: string, v: { round: number; commit: string; tree: string; override?: string }): Promise<Detail>;
	reject(id: string, reason: string): Promise<Detail>;
	revert(id: string): Promise<{ id: string }>;
	/** Puts an approved revert on the plant before the git server has it: the offer that the card showed, unchanged. */
	applyNow(id: string, o: ApplyOffer): Promise<Detail>;
	/** Puts a revert that is ahead of the git server on the plant once more. appliedAt names the result that the card showed. */
	applyAgain(id: string, appliedAt: string): Promise<Detail>;
	/** Takes on someone else's queued request; text is the picker's own words, all their runner gets. */
	pickup(id: string, text: string): Promise<Detail>;
	drop(id: string): Promise<Detail>;
	/** Ends a wait on the remote. phase is the wait the person saw. */
	stop(id: string, phase: 'ci' | 'push'): Promise<Detail>;
	/** Ends a request that is in its checks, or approved and not merged. round is the one the card showed: in its checks, or approved. */
	withdraw(id: string, phase: 'checks' | 'merge', round: number, reason: string): Promise<Detail>;
	instance(): Promise<InstanceEvent>;
	/** The model of what the unit's task runs (Show logic). From a unit's page the unit is the page's own. */
	logicDiagram(task: string, signal?: AbortSignal): Promise<LogicDiagramResponse>;
	/** The models of one .ld/.fbd/.sfc file of the request, before and after (FileDiff.diagram marks them). */
	diagram(id: string, path: string, signal?: AbortSignal): Promise<DiagramResponse>;
}

export function makeClient(base: string, fetchFn: typeof fetch = fetch, onUnauth?: () => void): Client {
	const url = (p: string) => `${base}/_cuttle/api${p}`;
	async function call<T>(p: string, init: RequestInit = {}): Promise<T> {
		// A custom header makes the request non-simple, so a cross-site form or image can't forge it.
		const headers = { ...(init.headers as Record<string, string> | undefined), 'X-Cuttle-Req': '1' };
		const r = await fetchFn(url(p), { credentials: 'include', ...init, headers });
		if (!r.ok) {
			let body: ErrorBody['error'] = { code: 'internal', message: `HTTP ${r.status}` };
			try { body = ((await r.json()) as ErrorBody).error; } catch { /* keep the default */ }
			if (r.status === 401) onUnauth?.();
			throw new ApiError(r.status, body);
		}
		return (await r.json()) as T;
	}
	const json = (method: string, body: unknown): RequestInit => ({
		method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
	});
	const enc = encodeURIComponent;
	return {
		base,
		list: (cursor) => call(`/requests${cursor ? `?cursor=${enc(cursor)}` : ''}`),
		get: (id) => call(`/requests/${enc(id)}`),
		events: (id) => call(`/requests/${enc(id)}/events`),
		create({ text, where, files, crop }) {
			const fd = new FormData();
			fd.set('text', text);
			fd.set('where', JSON.stringify(where));
			for (const f of files) fd.append('attachments', f, f.name);
			if (crop) fd.set('crop', crop, 'crop.png');
			return call('/requests', { method: 'POST', body: fd });
		},
		answer: (id, answers) => call(`/requests/${enc(id)}/answer`, json('POST', { answers })),
		comment: (id, text) => call(`/requests/${enc(id)}/comment`, json('POST', { text })),
		approve: (id, v) => call(`/requests/${enc(id)}/approve`, json('POST', v)),
		reject: (id, reason) => call(`/requests/${enc(id)}/reject`, json('POST', { reason })),
		applyNow: (id, o) => call(`/requests/${enc(id)}/apply-now`, json('POST', { round: o.round, commit: o.commit, tree: o.tree, at: o.at, why: o.why ?? '', along: o.along, starts: o.starts, named: o.named })),
		applyAgain: (id, appliedAt) => call(`/requests/${enc(id)}/apply-again`, json('POST', { applied_at: appliedAt })),
		revert: (id) => call(`/requests/${enc(id)}/revert`, { method: 'POST' }),
		pickup: (id, text) => call(`/requests/${enc(id)}/pickup`, json('POST', { text })),
		drop: (id) => call(`/requests/${enc(id)}/drop`, { method: 'POST' }),
		stop: (id, phase) => call(`/requests/${enc(id)}/stop`, json('POST', { phase })),
		withdraw: (id, phase, round, reason) => call(`/requests/${enc(id)}/stop`, json('POST', { phase, round, reason })),
		instance: () => call('/instance'),
		logicDiagram: (task, signal) => call(`/logic/diagram?task=${enc(task)}`, { signal }),
		diagram: (id, path, signal) => call(`/requests/${enc(id)}/diagram?path=${enc(path)}`, { signal }),
	};
}

/** The review card and its decisions exist only on the front origin. The server
 * refuses them elsewhere; this only keeps the UI honest. */
export const onFront = (front = FRONT) => location.origin === front;
