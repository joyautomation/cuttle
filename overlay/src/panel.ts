import { awayText, reportedText, safeHref } from './card';
import { ApiError, isUnauth } from './api';
import { briefText } from './rollout';
import { clean } from './safe';
import { defaultSchedule, newStream, sharedStream, type StreamOpts, type StreamSub } from './stream';
import type { AgentEvent, BuilderPage, ListResponse, StateEvent, Summary, InstanceEvent } from './types';

/** Apply a request.state event to the panel's list. An unknown id means a new
 * request: the caller refetches the list (returns null). What a row waited for
 * belongs to the state it was in. */
export function applyState(list: Summary[], ev: StateEvent): Summary[] | null {
	const i = list.findIndex((r) => r.id === ev.id);
	if (i < 0) return null;
	const next = list.slice();
	next[i] = { ...list[i], state: ev.state, round: ev.round };
	if (list[i].state !== ev.state) { delete next[i].waiting; delete next[i].remote_wait; delete next[i].plan; delete next[i].plan_now; delete next[i].rollout; }
	return next;
}

export const needsYou = (s: string) => s === 'review' || s === 'questions';

const LABELS: Record<string, string> = {
	queued: 'Queued', working: 'Working', questions: 'Has questions', gating: 'Checking', review: 'Ready for review',
	approved: 'Approved', applying: 'Applying', 'rolling-out': 'On its way', stopped: 'Stopped on its way', applied: 'Applied', 'applied-here': 'Applied here', unconfirmed: 'Not confirmed', merged: 'Merged', rejected: 'Rejected', 'apply-failed': 'Apply failed', failed: 'Failed', planned: 'Planned',
};
export const stateLabel = (s: string) => LABELS[s] ?? s;
/** The same for a list that may be the builder's: its own words are never shown. */
export const farLabel = (s: string) => (Object.hasOwn(LABELS, s) ? LABELS[s] : 'Unknown state');

const WAITS: Record<string, string> = {
	labels_file: 'the labels file is broken', labels: 'no runner with its labels', your_runner: 'waiting for its own runner',
	blocked: 'its runner is blocked', runner: 'no runner for it',
};
/** Why a queued request has no runner, in a few words. */
export const waitsFor = (why: string) => (Object.hasOwn(WAITS, why) ? WAITS[why] : 'waiting for a runner');
const REMOTE: Record<string, string> = { ci: 'waiting for CI', push: 'waiting to push' };
/** What a row of the list adds to its state: whose it is, and what it waits for. */
const PLAN_NOW = { runs: 'its steps are being built', stopped: 'the plan is stopped', done: 'the plan is done', ended: 'the plan was ended' };
export function rowNotes(r: Summary): string[] {
	const out: string[] = [];
	if (r.picked_by) out.push(`picked up by ${clean(r.picked_by)}`);
	if (r.state === 'queued' && r.waiting) out.push(waitsFor(r.waiting));
	if (r.state === 'questions' && r.plan) out.push('a plan to approve');
	if (r.plan_now) out.push(PLAN_NOW[r.plan_now]);
	if (r.remote_wait) out.push(r.remote_no_ci && r.remote_wait === 'ci' ? 'waiting for the remote' : REMOTE[r.remote_wait] ?? 'waiting for the remote');
	if (r.rollout) out.push(briefText(r.rollout));
	else if (r.elsewhere?.length && !(r.state === 'unconfirmed' && r.reported_on?.length)) out.push(r.reported_on?.length ? reportedText(r.reported_on) : awayText(r.elsewhere));
	return out;
}

/** A read that failed after the page was shown again is asked again after this long. */
export const RETRY = 3000;
/** The server answered, and said no. */
export const refused = (e: unknown) => e instanceof ApiError && e.status < 500;

/** Why an instance has no list to show from the builder that it passes requests on to, in the server's words. */
export const farTrouble = (e: unknown): string =>
	e instanceof ApiError && ['no_builder', 'no_answer', 'not_taken', 'busy'].includes(e.body.code) ? clean(e.message) : '';
/** Nobody let this instance pass requests on: they are made on the builder, and that is no trouble. */
export const noRight = (e: unknown): boolean => e instanceof ApiError && e.body.code === 'no_right';
/** Where the builder's card of a request is, and on which host: the address comes from another machine. */
export function farCard(b: BuilderPage | undefined, id: string): string | undefined {
	return b?.front && safeHref(b.front) ? `${new URL(b.front).origin}/_cuttle/#/requests/${encodeURIComponent(id)}` : undefined;
}
export const farHost = (b?: BuilderPage): string => (b?.front && safeHref(b.front) ? new URL(b.front).host : '');
/** What a request that this instance filed is, in a row of its list. */
export const farState = (r: Summary): string =>
	[farLabel(r.state), ...(r.state === 'queued' && r.waiting ? [r.waiting === 'runner' ? 'waits for a pool runner, or for a person on the builder to pick it up' : waitsFor(r.waiting)] : [])].join(' · ');
/** The builder sends an instance's pages no events. */
export const FAR_RELOAD = 15_000;

/** A runner that comes or goes sends no event of its own: while a row is queued, the list is read again. */
const QUEUED_RELOAD = 30_000;

export interface FeedOpts {
	base: string;
	list: () => Promise<ListResponse>;
	onRows: (rows: Summary[], more?: boolean) => void;
	onDown: (down: boolean) => void;
	/** each request.state event, after the rows have it: also one with the same state and round, for a
	 * change the row may not show (the card reads the request again) */
	onState?: (e: StateEvent) => void;
	/** request.event frames (agent activity). Front origin only: unit pages are not sent them. */
	onEvent?: (e: AgentEvent) => void;
	/** the units' status changed */
	onInstance?: (i: InstanceEvent) => void;
	/** the page is shown again after being hidden: what it shows may be old. The list is read here, the rest
	 * by the caller, at once: no stream may open, and a read is also what finds a session that is gone. */
	onShown?: () => void;
	/** the stream is back after a time without one: the list is read again here, the rest by the caller */
	onCaughtUp?: () => void;
	ES?: typeof EventSource;
	/** schedule(fn, ms) returns a cancel function */
	schedule?: StreamOpts['schedule'];
	doc?: StreamOpts['doc'];
	win?: Pick<Window, 'addEventListener' | 'removeEventListener'>;
}

/** The panel's data: one list load at a time (a second ask becomes one trailing
 * reload), and state events applied in place. The stream is the page's one
 * (stream.ts); after any time without it the list is reloaded. */
export function startFeed(o: FeedOpts): () => void {
	const stream = o.ES || o.doc ? newStream(o) : sharedStream(o.base);
	const schedule = o.schedule ?? defaultSchedule;
	const doc = o.doc ?? (typeof document === 'undefined' ? undefined : document);
	const win = o.win ?? (typeof window === 'undefined' ? undefined : window);
	let rows: Summary[] = [];
	let inflight = false, again = false, touched = false, stopped = false;
	let recheck: (() => void) | null = null;

	// Since the page was shown again the list has not been read: a read that fails is asked again, as no
	// event may come to ask it.
	let stale = false;
	let far = false; // the list is the builder's: it is read again and again, also when it had no answer
	let signedOut = false; // nothing is read on a timer until a read answers again
	// A hidden page reads nothing on a timer: shown again, it reads at once.
	const later = (ms: number) => { recheck = schedule(() => { recheck = null; if (doc?.visibilityState !== 'hidden') void load(); }, ms); };
	async function load() {
		if (inflight) { again = true; return; }
		recheck?.(); recheck = null;
		inflight = true; touched = false;
		try {
			const r = await o.list();
			if (stopped) return;
			far = !!r.builder; signedOut = false;
			rows = r.requests;
			stale = false;
			o.onRows(rows, !!r.next_cursor);
			// An event landed while the list was in flight: the list may predate it.
			if (touched) again = true;
		} catch (e) {
			far ||= !!farTrouble(e) || noRight(e); signedOut = isUnauth(e);
			// The stream's state shows an outage. An answer that says no is not asked for again.
			if (stale && !stopped && !refused(e)) later(RETRY);
		} finally { inflight = false; }
		if (stopped) return;
		if (again) { again = false; void load(); }
		else if (recheck || signedOut) return;
		else if (far) later(FAR_RELOAD);
		else if (rows.some((r) => r.state === 'queued')) later(QUEUED_RELOAD);
	}

	const reread = () => { stale = true; void load(); };
	// Signed in again in another window, this page was never hidden, and its stream may have stayed open.
	const focus = () => { if (signedOut) reread(); };
	win?.addEventListener('focus', focus);
	const sub: StreamSub = {
		down: o.onDown,
		shown: () => { reread(); o.onShown?.(); },
		caughtUp: () => { reread(); o.onCaughtUp?.(); },
		on: {
			...(o.onInstance && { instance: (m: MessageEvent) => {
				try { o.onInstance!(JSON.parse(m.data) as InstanceEvent); } catch { /* ignore a bad frame */ }
				// What another instance runs, or that it fell silent, changes what the row of its change says.
				if (rows.some((r) => r.elsewhere?.length)) void load();
			} }),
			...(o.onEvent && { 'request.event': (m: MessageEvent) => {
				try { o.onEvent!(JSON.parse(m.data) as AgentEvent); } catch { /* ignore a bad frame */ }
			} }),
			// reset: the stream could not resume from our Last-Event-ID; what we show may be stale.
			reset: () => { void load(); },
			'request.state': (m) => {
				let ev: StateEvent;
				try { ev = JSON.parse(m.data) as StateEvent; } catch { return; }
				const next = applyState(rows, ev), old = rows.find((r) => r.id === ev.id);
				if (next) { rows = next; touched = true; o.onRows(rows); }
				o.onState?.(ev);
				// What the event doesn't carry: who picked it up or a wait on the remote (the same state
				// and round again), why a request that was just queued waits, whether it has questions or a plan, and how a plan is.
				if (!next || ev.state === 'queued' || ev.state === 'questions' || ev.state === 'planned' || ev.state === 'rolling-out' || ev.state === 'stopped' || ev.state === 'applied-here' || ev.state === 'unconfirmed' || (old?.state === ev.state && old.round === ev.round)) void load();
			},
		},
	};

	void load();
	const unsubscribe = stream.subscribe(sub);
	return () => { stopped = true; recheck?.(); win?.removeEventListener('focus', focus); unsubscribe(); };
}
