import { when } from './card';
import type { StandsOn, StandsSource, StandsValue } from './types';

/** What a change stands on, in the card's words. A name or a value is the agent's text: cleaned where it is shown. */

const KIND: Record<string, string> = { alarm: 'alarm', rule: 'alarm rule', defaults: 'for every alarm that says nothing else' };
const KEY: Record<string, string> = { init: 'starts at', 'on-delay': 'on delay', 'off-delay': 'off delay', match: 'for', tag: 'on tag', 'ack-required': 'must be acknowledged', 'auto-clear': 'clears by itself', 'suppress-when': 'suppressed when', retain: 'kept over a restart' };
const measured = ['init', 'min', 'max'];

/** What stands for the name of one that has none. */
export const nameOf = (v: StandsValue) => ({ defaults: 'Alarm defaults', rule: 'Alarm rule' })[v.kind] ?? '(no name)';
export const kindOf = (v: StandsValue) => KIND[v.kind] ?? v.kind;

/** One line for each value that the tag or alarm sets. */
export function setLines(v: StandsValue): { text: string; amber?: boolean }[] {
	const of = (k: string, s: string) => (v.unit && measured.includes(k) && s !== 'null' && !/^[{[("]/.test(s) ? `${s} ${v.unit}` : s);
	const unitMoved = v.sets.some((s) => s.key === 'unit');
	const out: { text: string; amber?: boolean }[] = v.sets.map((s) => {
		const word = KEY[s.key] ?? s.key, one = (x: string) => (unitMoved ? x : of(s.key, x));
		if (v.is === 'deleted') return { text: `${word} ${one(s.was ?? '')}` };
		if (!s.now) return { text: `${word}: taken away, was ${one(s.was ?? '')}` };
		return { text: `${word} ${one(s.now)}${v.is === 'modified' ? (s.was ? `, was ${one(s.was)}` : ', was not set') : ''}` };
	});
	// naut takes zero, or what the type says.
	if (v.is === 'added' && ['setpoint', 'state'].includes(v.kind) && !v.sets.some((s) => s.key === 'init')) out.unshift({ text: 'no start value given', amber: true });
	if (v.more) out.push({ text: `and ${v.more} more: see the change below`, amber: true });
	return out;
}

export interface SourceLine { before: string; plan?: string; /** whose words these are is said before them: they have an element of their own on the card */ said?: { before: string; words: string; after: string }; asked?: string; amber?: boolean }

/** Where a value came from. The label is Reef's and has no character of the agent's, but for the names of keys. */
export function sourceLine(s: StandsSource): SourceLine {
	const keys = s.keys?.length ? `${s.keys.map((k) => KEY[k] ?? k).join(', ')}: ` : '';
	const said = s.words ? { before: s.before ?? '', words: s.words, after: s.after ?? '' } : undefined;
	if (s.from === 'person') return { before: `${keys}A person ${s.place === 'answer' ? 'answered' : s.place === 'comment' ? 'commented' : 'said'}`, plan: s.plan, said, asked: s.asked };
	if (s.from === 'set') return { before: `${keys}Set by ${s.by}, ${when(s.at ?? '')}${s.was ? ` (before: ${s.was})` : ''}` };
	if (s.from !== 'assumed') return { before: `${keys}no source given`, amber: true };
	const why = {
		'not-found': said ? ". The agent quotes a person, and Reef didn't find it" : '. The agent says that a person said it, and gives no words',
		short: '. The agent quotes one word of a person, which is too short to tell',
		proposal: ": the agent's own proposal was taken",
		'no-why': ". The agent didn't say why",
	}[s.why as string];
	return { before: `${keys}Assumed${why ?? ''}`, said: s.why === 'proposal' ? undefined : said, amber: s.why === 'not-found' || s.why === 'short' || s.why === 'no-why' };
}
const bare = (v: StandsValue) => !!v.sources?.some((s) => !s.from);

/** A start value is for a unit that has none saved. */
export const mayKeep = (all: StandsOn[]) => all.some((u) => !u.new && u.values?.some((v) => ['setpoint', 'state', 'tag'].includes(v.kind) && v.is === 'modified' && v.sets.some((s) => s.key === 'init')));

const count = (u: StandsOn) => (u.values?.length ?? 0) + (u.more ?? 0);
const things = (n: number) => (n === 1 ? '1 tag or alarm' : `${n} tags and alarms`);

/** The line above a unit's list. */
export function standsHead(u: StandsOn): string {
	const n = count(u), none = u.values?.filter(bare).length ?? 0;
	const quotes = (why: string, say: string) => { const q = u.values?.flatMap((v) => v.sources ?? []).filter((s) => s.why === why).length ?? 0; return q ? `, ${q === 1 ? '1 quote' : `${q} quotes`} ${say}` : ''; };
	const no = (none ? `, ${none} with no source given` : '') + quotes('not-found', 'not found') + quotes('short', 'too short to tell');
	if (!n) return u.new ? 'new, and no tag or alarm could be listed' : 'no tag or alarm that Reef can read has changed';
	return u.new ? `new, with ${things(n)}${no}` : `${things(n)} set, changed or gone${no}`;
}

const long = (v: StandsValue) => (v.name ?? '').length + (v.desc ?? '').length + setLines(v).reduce((n, l) => n + l.text.length, 0) + (v.sources ?? []).reduce((n, s) => n + (s.before ?? '').length + (s.words ?? '').length + (s.after ?? '').length + (s.asked ?? '').length, 0);

/** With many units each one's sentences are folded too, and the units after the first ones as a whole: those that the change adds come last. */
export const few = 3, unitsOpen = 8;
/** What a unit's fold holds. */
export function foldText(values: number, unread: number): string {
	const v = values ? `Show ${values}` : '', n = unread ? `${unread === 1 ? 'a note' : `${unread} notes`} on what the list lacks` : '';
	return v && n ? `${v}, and ${n}` : v || `Show ${n}`;
}

/** How many values of each unit stand open: a long list, or one with long texts, must not push the change away. */
export function openRows(all: StandsOn[]): number[] {
	return all.map((u) => {
		let left = 800, n = 0;
		if (all.length <= few) for (const v of (u.values ?? []).slice(0, 5)) if ((left -= long(v)) >= 0) n++; else break;
		return n;
	});
}
