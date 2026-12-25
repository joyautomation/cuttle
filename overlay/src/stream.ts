/** The live stream, one per page however many parts listen. A browser holds six HTTP/1.1
 * connections to a host for all its tabs together, and a stream takes one for as long as it
 * is open: with six open, everything else waits, an Approve too. So a hidden page holds none.
 * Shown again it opens a new one, and what it showed meanwhile is read again. */

export type StreamEvent = 'request.state' | 'request.event' | 'reset' | 'instance';

/** A tab flipped past stays closed: the stream opens once the page has been shown this long. */
export const SHOWN_FOR = 250;

export interface StreamSub {
	on?: Partial<Record<StreamEvent, (m: MessageEvent) => void>>;
	down?: (down: boolean) => void;
	/** the page is shown again: what it shows may be old until caughtUp's reads answer */
	shown?: () => void;
	/** the stream is open after a time without one: read again what it keeps current */
	caughtUp?: () => void;
}

export interface StreamOpts {
	base: string;
	ES?: typeof EventSource;
	/** schedule(fn, ms) returns a cancel function */
	schedule?: (fn: () => void, ms: number) => () => void;
	doc?: Pick<Document, 'visibilityState' | 'addEventListener' | 'removeEventListener'>;
}

export interface Stream { subscribe(sub: StreamSub): () => void }

export const defaultSchedule = (fn: () => void, ms: number) => { const t = setTimeout(fn, ms); return () => clearTimeout(t); };

/** EventSource stops retrying after a 401/403 or a bad content type, so a CLOSED stream is
 * reopened here with backoff. */
export function newStream(o: StreamOpts, ended: () => void = () => {}): Stream {
	const ES = o.ES ?? EventSource;
	const schedule = o.schedule ?? defaultSchedule;
	const doc = o.doc ?? (typeof document === 'undefined' ? undefined : document);
	const subs = new Set<StreamSub>();
	const hidden = () => doc?.visibilityState === 'hidden';
	let es: EventSource | null = null, cancel: (() => void) | null = null, delay = 1000;
	let listening = new Set<StreamEvent>(); // the events `es` passes on: only ones somebody asked for
	let down = false;
	let away = false; // no stream because the page is, or was, hidden

	const setDown = (d: boolean) => { down = d; subs.forEach((s) => s.down?.(d)); };
	function drop() {
		cancel?.(); cancel = null;
		es?.close(); es = null;
	}
	function listen(sub: StreamSub) {
		for (const name of Object.keys(sub.on ?? {}) as StreamEvent[]) {
			if (!es || listening.has(name)) continue;
			listening.add(name);
			es.addEventListener(name, (m) => subs.forEach((x) => x.on?.[name]?.(m as MessageEvent)));
		}
	}
	function connect() {
		cancel = null;
		const s = new ES(`${o.base}/_cuttle/api/stream`, { withCredentials: true });
		es = s;
		listening = new Set();
		s.addEventListener('open', () => {
			delay = 1000;
			const missed = down || away;
			away = false;
			if (down) setDown(false);
			if (missed) subs.forEach((x) => x.caughtUp?.());
		});
		s.addEventListener('error', () => {
			setDown(true);
			if (s.readyState === ES.CLOSED) {
				s.close();
				cancel = schedule(connect, delay);
				delay = Math.min(delay * 2, 30000);
			}
		});
		subs.forEach(listen);
	}
	function visibility() {
		// Closed here and now, not on a timer: a hidden page's timers are slowed.
		if (hidden()) { drop(); away = true; return; }
		if (!away || es || cancel) return;
		delay = 1000;
		subs.forEach((s) => s.shown?.());
		cancel = schedule(connect, SHOWN_FOR);
	}

	return {
		subscribe(sub) {
			subs.add(sub);
			if (subs.size === 1) {
				doc?.addEventListener('visibilitychange', visibility);
				if (hidden()) away = true; else connect();
			} else {
				listen(sub);
				if (down) sub.down?.(true);
			}
			return () => {
				if (!subs.delete(sub) || subs.size) return;
				doc?.removeEventListener('visibilitychange', visibility);
				drop(); down = false; away = false; delay = 1000;
				ended();
			};
		},
	};
}

const shared = new Map<string, Stream>();
/** The page's one stream to `base`. */
export function sharedStream(base: string): Stream {
	let s = shared.get(base);
	if (!s) shared.set(base, (s = newStream({ base }, () => shared.delete(base))));
	return s;
}
