import type { ApplyOffer, DiagramResponse, LogicDiagramResponse, Detail, EventsResponse, LostResponse, ErrorBody, InstanceEvent, KnownHold, ListResponse, Where, Steer } from './types';

/** The cuttle front's origin: where this module was loaded from. A module
 * script has no document.currentScript, so use import.meta.url. */
export const originOf = (moduleUrl: string, fallback: string) => {
	try { const o = new URL(moduleUrl).origin; return o === 'null' ? fallback : o; } catch { return fallback; }
};
export const FRONT = originOf(import.meta.url, location.origin);

export class ApiError extends Error {
	constructor(public status: number, public body: ErrorBody['error']) { super(body.message); }
}

// A call that changes something is given up after a while without an answer. With the browser's
// connections all in use it waits in the browser, and without a limit is sent whenever one is free,
// long after the click. Given up, it is never sent.
export const ACT_LIMIT = 15_000;
/** A request with files: the server reads an upload for up to 5 min. */
export const UPLOAD_LIMIT = 5 * 60_000;
// While Cuttle pushes to the git server, which git may take 2 min for, a withdrawal or a stop waits for it.
export const WITHDRAW_LIMIT = 150_000;
/** Ending a wait for CI or for the push then also deletes the branch on the git server, 2 min more, before it answers. */
export const STOP_WAIT_LIMIT = 270_000;

/** It waits for an apply that is under way. */
export const HOLD_LIMIT = 150_000;

/** The call was given up. It may or may not have reached Cuttle. */
export class NoAnswer extends Error {
	constructor() { super('no answer from Cuttle'); }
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
	/** The old values behind the names in Detail.apply's lost. */
	lost(id: string): Promise<LostResponse>;
	/** before: nothing was filed, id is the same request, sent a moment ago */
	create(f: { text: string; where: Where; files: File[]; crop?: Blob }): Promise<{ id: string; before?: boolean }>;
	answer(id: string, answers: { q: string; a: string }[]): Promise<Detail>;
	/** round: the one that the card showed, whose questions a number in the text means. */
	comment(id: string, text: string, round?: number): Promise<Detail>;
	/** override: the hash in Detail.override, to approve a revert although its checks failed. put_back: the ticks in LostResponse
	 * of the old and the new initial values that the units start with. */
	approve(id: string, v: { round: number; commit: string; tree: string; override?: string; put_back?: string[]; by_hand?: string; holds?: KnownHold[] }): Promise<Detail>;
	reject(id: string, reason: string): Promise<Detail>;
	/** Approves the list of steps that the round proposed, as the person left it. It approves no change, and files the first step. */
	approvePlan(id: string, round: number, steps: string[]): Promise<Detail>;
	/** Files a step of an approved list, and lets the plan run from there. last is the request that the card showed for it. */
	steerPlan(id: string, s: Steer): Promise<Detail>;
	fileStep(id: string, step: number, last: string): Promise<{ id: string }>;
	/** together: Detail.undo.together as the card showed it, to take all of them out in one revert. */
	revert(id: string, together?: string[]): Promise<{ id: string }>;
	/** Puts an approved revert on the plant before the git server has it: the offer that the card showed, unchanged. */
	applyNow(id: string, o: ApplyOffer): Promise<Detail>;
	/** Puts a change that some unit didn't take on the plant once more. result is the number of the result that the card showed. */
	applyAgain(id: string, result: number): Promise<Detail>;
	/** Stops a change on its way from one instance to the next, or has it go on. seen is the offer's. */
	rollout(id: string, what: 'stop' | 'without' | 'again', seen: string, holds?: KnownHold[]): Promise<Detail>;
	/** Takes on someone else's queued request; text is the picker's own words, all their runner gets. */
	pickup(id: string, text: string): Promise<Detail>;
	drop(id: string): Promise<Detail>;
	/** Ends a wait on the remote. phase is the wait the person saw. */
	stop(id: string, phase: 'ci' | 'push'): Promise<Detail>;
	/** Ends a request that is in its checks, or approved and not merged. round is the one the card showed: in its checks, or approved. */
	withdraw(id: string, phase: 'checks' | 'merge', round: number, reason: string): Promise<Detail>;
	instance(): Promise<InstanceEvent>;
	/** On an instance that follows the builder: leaves the newest change, or lets go again. commit: the one that the page showed. */
	hold(what: 'go-back' | 'let-go', commit: string): Promise<InstanceEvent>;
	/** The model of what the unit's task runs (Show logic). From a unit's page the unit is the page's own. */
	logicDiagram(task: string, signal?: AbortSignal): Promise<LogicDiagramResponse>;
	/** The models of one .ld/.fbd/.sfc file of the request, before and after (FileDiff.diagram marks them). */
	diagram(id: string, path: string, signal?: AbortSignal): Promise<DiagramResponse>;
}

export function makeClient(base: string, fetchFn: typeof fetch = fetch, onUnauth?: () => void): Client {
	const url = (p: string) => `${base}/_cuttle/api${p}`;
	// Every call that isn't a read has a limit.
	async function act<T>(p: string, init: RequestInit, limit = ACT_LIMIT): Promise<T> {
		const ac = new AbortController();
		const t = setTimeout(() => ac.abort(), limit);
		try { return await call<T>(p, { method: 'POST', ...init, signal: ac.signal }); }
		catch (e) { throw (e instanceof ApiError ? e.body.code === 'no_answer' : ac.signal.aborted) ? new NoAnswer() : e; }
		finally { clearTimeout(t); }
	}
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
	const json = (body: unknown): RequestInit => ({
		headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
	});
	const enc = encodeURIComponent;
	return {
		base,
		list: (cursor) => call(`/requests${cursor ? `?cursor=${enc(cursor)}` : ''}`),
		get: (id) => call(`/requests/${enc(id)}`),
		events: (id) => call(`/requests/${enc(id)}/events`),
		lost: (id) => call(`/requests/${enc(id)}/lost`),
		create({ text, where, files, crop }) {
			const fd = new FormData();
			fd.set('text', text);
			fd.set('where', JSON.stringify(where));
			for (const f of files) fd.append('attachments', f, f.name);
			if (crop) fd.set('crop', crop, 'crop.png');
			return act('/requests', { body: fd }, files.length || crop ? UPLOAD_LIMIT : ACT_LIMIT);
		},
		answer: (id, answers) => act(`/requests/${enc(id)}/answer`, json({ answers })),
		comment: (id, text, round) => act(`/requests/${enc(id)}/comment`, json({ text, round })),
		approve: (id, v) => act(`/requests/${enc(id)}/approve`, json(v)),
		reject: (id, reason) => act(`/requests/${enc(id)}/reject`, json({ reason })),
		approvePlan: (id, round, steps) => act(`/requests/${enc(id)}/plan`, json({ round, steps })),
		steerPlan: (id, s) => act(`/requests/${enc(id)}/plan-steer`, json(s)),
		fileStep: (id, step, last) => act(`/requests/${enc(id)}/plan-step`, json({ step, last })),
		applyNow: (id, o) => act(`/requests/${enc(id)}/apply-now`, json({ round: o.round, commit: o.commit, tree: o.tree, at: o.at, why: o.why ?? '', along: o.along, starts: o.starts, named: o.named })),
		applyAgain: (id, result) => act(`/requests/${enc(id)}/apply-again`, json({ result })),
		rollout: (id, what, seen, holds) => act(`/requests/${enc(id)}/rollout`, json({ do: what, seen, ...(holds ? { holds } : {}) })),
		revert: (id, together) => act(`/requests/${enc(id)}/revert`, together ? json({ together }) : {}),
		pickup: (id, text) => act(`/requests/${enc(id)}/pickup`, json({ text })),
		drop: (id) => act(`/requests/${enc(id)}/drop`, {}),
		stop: (id, phase) => act(`/requests/${enc(id)}/stop`, json({ phase }), STOP_WAIT_LIMIT),
		withdraw: (id, phase, round, reason) => act(`/requests/${enc(id)}/stop`, json({ phase, round, reason }), WITHDRAW_LIMIT),
		instance: () => call('/instance'),
		hold: (what, commit) => act(`/instance/${what}`, json({ commit }), HOLD_LIMIT),
		logicDiagram: (task, signal) => call(`/logic/diagram?task=${enc(task)}`, { signal }),
		diagram: (id, path, signal) => call(`/requests/${enc(id)}/diagram?path=${enc(path)}`, { signal }),
	};
}

/** The review card and its decisions exist only on the front origin. The server
 * refuses them elsewhere; this only keeps the UI honest. */
export const onFront = (front = FRONT) => location.origin === front;
