import { clean } from './safe';
import type { AgentEvent, ListResponse, StateEvent, Summary } from './types';

/** Apply a request.state event to the panel's list. An unknown id means a new
 * request: the caller refetches the list (returns null). What a row waited for
 * belongs to the state it was in. */
export function applyState(list: Summary[], ev: StateEvent): Summary[] | null {
	const i = list.findIndex((r) => r.id === ev.id);
	if (i < 0) return null;
	const next = list.slice();
	next[i] = { ...list[i], state: ev.state, round: ev.round };
	if (list[i].state !== ev.state) { delete next[i].waiting; delete next[i].remote_wait; }
	return next;
}

export const needsYou = (s: string) => s === 'review' || s === 'questions';

const LABELS: Record<string, string> = {
	queued: 'Queued', working: 'Working', questions: 'Has questions', gating: 'Checking', review: 'Ready for review',
	approved: 'Approved', applying: 'Applying', applied: 'Applied', rejected: 'Rejected', 'apply-failed': 'Apply failed', failed: 'Failed',
};
export const stateLabel = (s: string) => LABELS[s] ?? s;

const WAITS: Record<string, string> = {
	labels_file: 'the labels file is broken', labels: 'no runner with its labels', your_runner: 'waiting for its own runner',
	blocked: 'its runner is blocked', runner: 'no runner for it',
};
const REMOTE: Record<string, string> = { ci: 'waiting for CI', push: 'waiting to push' };
/** What a row of the list adds to its state: whose it is, and what it waits for. */
export function rowNotes(r: Summary): string[] {
	const out: string[] = [];
	if (r.picked_by) out.push(`picked up by ${clean(r.picked_by)}`);
	if (r.state === 'queued' && r.waiting) out.push(WAITS[r.waiting] ?? 'waiting for a runner');
	if (r.remote_wait) out.push(REMOTE[r.remote_wait] ?? 'waiting for the remote');
	return out;
}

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
	ES?: typeof EventSource;
	/** schedule(fn, ms) returns a cancel function */
	schedule?: (fn: () => void, ms: number) => () => void;
}

const defaultSchedule = (fn: () => void, ms: number) => { const t = setTimeout(fn, ms); return () => clearTimeout(t); };

/** The panel's data: one list load at a time (a second ask becomes one trailing
 * reload), state events applied in place, and a stream that reopens itself.
 * EventSource stops retrying after a 401/403 or a bad content type, so a CLOSED
 * stream is reopened here with backoff; after any outage the list is reloaded. */
export function startFeed(o: FeedOpts): () => void {
	const ES = o.ES ?? EventSource;
	const schedule = o.schedule ?? defaultSchedule;
	let rows: Summary[] = [];
	let inflight = false, again = false, touched = false, stopped = false;
	let es: EventSource | null = null, wasDown = false, delay = 1000, cancel: (() => void) | null = null;
	let recheck: (() => void) | null = null;

	async function load() {
		if (inflight) { again = true; return; }
		recheck?.(); recheck = null;
		inflight = true; touched = false;
		try {
			const r = await o.list();
			if (stopped) return;
			rows = r.requests;
			o.onRows(rows, !!r.next_cursor);
			// An event landed while the list was in flight: the list may predate it.
			if (touched) again = true;
		} catch { /* the stream's state shows the outage */ }
		finally { inflight = false; }
		if (stopped) return;
		if (again) { again = false; void load(); }
		else if (rows.some((r) => r.state === 'queued')) recheck = schedule(() => { recheck = null; void load(); }, QUEUED_RELOAD);
	}

	function connect() {
		if (stopped) return;
		const s = new ES(`${o.base}/_cuttle/api/stream`, { withCredentials: true });
		es = s;
		s.addEventListener('open', () => {
			delay = 1000;
			if (wasDown) { wasDown = false; o.onDown(false); void load(); }
		});
		s.addEventListener('error', () => {
			wasDown = true; o.onDown(true);
			if (s.readyState === ES.CLOSED) {
				s.close();
				cancel = schedule(() => { cancel = null; connect(); }, delay);
				delay = Math.min(delay * 2, 30000);
			}
		});
		if (o.onEvent) s.addEventListener('request.event', (m) => {
			try { o.onEvent!(JSON.parse((m as MessageEvent).data) as AgentEvent); } catch { /* ignore a bad frame */ }
		});
		// reset: the stream could not resume from our Last-Event-ID; what we show may be stale.
		s.addEventListener('reset', () => { void load(); });
		s.addEventListener('request.state', (m) => {
			let ev: StateEvent;
			try { ev = JSON.parse((m as MessageEvent).data) as StateEvent; } catch { return; }
			const next = applyState(rows, ev), old = rows.find((r) => r.id === ev.id);
			if (next) { rows = next; touched = true; o.onRows(rows); }
			o.onState?.(ev);
			// What the event doesn't carry: who picked it up or a wait on the remote (the same state
			// and round again), and why a request that was just queued waits.
			if (!next || ev.state === 'queued' || (old?.state === ev.state && old.round === ev.round)) void load();
		});
	}

	void load();
	connect();
	return () => { stopped = true; cancel?.(); recheck?.(); es?.close(); };
}
