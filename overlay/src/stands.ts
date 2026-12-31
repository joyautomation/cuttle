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

/** Where a value came from: the label is Cuttle's, and the agent's words stand behind it in quotes. */
export function sourceLine(s: StandsSource): { before: string; plan?: string; after: string; amber?: boolean } {
	const keys = s.keys?.length ? `${s.keys.map((k) => KEY[k] ?? k).join(', ')}: ` : '', words = s.words ?? '';
	if (s.from === 'person') {
		const said = `A person ${s.place === 'answer' ? 'answered' : s.place === 'comment' ? 'commented' : 'said'}`;
		return s.plan ? { before: `${keys}${said}, on `, plan: s.plan, after: `: ${words}` } : { before: `${keys}${said}: ${words}`, after: '' };
	}
	if (s.from !== 'assumed') return { before: `${keys}no source given`, after: '', amber: true };
	const why = {
		'not-found': words ? `. The agent quotes a person, and Cuttle didn't find it: ${words}` : '. The agent says that a person said it, and gives no words',
		proposal: ": the agent's own proposal was taken",
		'no-why': ". The agent didn't say why",
	}[s.why as string];
	return { before: `${keys}Assumed${why ?? `: ${words}`}`, after: '', amber: s.why === 'not-found' || s.why === 'no-why' };
}
const bare = (v: StandsValue) => !!v.sources?.some((s) => !s.from);

/** A start value is for a unit that has none saved. */
export const mayKeep = (all: StandsOn[]) => all.some((u) => !u.new && u.values?.some((v) => ['setpoint', 'state', 'tag'].includes(v.kind) && v.is === 'modified' && v.sets.some((s) => s.key === 'init')));

const count = (u: StandsOn) => (u.values?.length ?? 0) + (u.more ?? 0);
const things = (n: number) => (n === 1 ? '1 tag or alarm' : `${n} tags and alarms`);

/** The line above a unit's list. */
export function standsHead(u: StandsOn): string {
	const n = count(u), none = u.values?.filter(bare).length ?? 0, no = none ? `, ${none} with no source given` : '';
	if (!n) return u.new ? 'new, and no tag or alarm could be listed' : 'no tag or alarm that Cuttle can read has changed';
	return u.new ? `new, with ${things(n)}${no}` : `${things(n)} set, changed or gone${no}`;
}

const long = (v: StandsValue) => (v.name ?? '').length + (v.desc ?? '').length + setLines(v).reduce((n, l) => n + l.text.length, 0) + (v.sources ?? []).reduce((n, s) => n + (s.words ?? '').length, 0);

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
