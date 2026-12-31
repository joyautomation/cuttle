import { clean } from './safe';
import type { Detail, Rollout, RolloutBox, RolloutBrief, RolloutStop } from './types';

// A change that goes from one instance to the next: how far it is, why it stands still, and what a person can do.

const names = (ns: string[]) => (ns.length < 2 ? ns.join('') : `${ns.slice(0, -1).join(', ')} and ${ns.at(-1)}`);
const touched = (b: RolloutBox) => !!(b.runs?.length || b.stops?.length);

/** A row of the list. */
export const briefText = (b: RolloutBrief): string =>
	b.stopped ? (b.stopped_at ? `stopped at ${clean(b.stopped_at)}, on ${b.has} of ${b.of} instances` : `stopped, on ${b.has} of ${b.of} instances`) : `on ${b.has} of ${b.of} instances`;

/** Why it stands still, as a sentence. */
export function stopText(s: RolloutStop, own: string): string {
	const on = clean(s.box ?? ''), unit = s.unit ? clean(s.unit) : 'a unit';
	switch (s.why) {
		case 'by-hand': return `${s.by ? clean(s.by) : 'Somebody'} stopped it.`;
		case 'own-failed': return on ? `It stopped at ${on}, the builder itself: its units didn't take the change, or the push to the git server ended.`
			: 'It stopped before it went to any other instance: what it does to each of them could not be worked out.';
		case 'no-token': return `It stopped at ${on}, which can't report: it has no token, so nobody would know how it does there.`;
		case 'silent': return `It stopped at ${on}, which wasn't heard from for too long.`;
		case 'not-taken': return `It stopped at ${on}, which didn't get to the change in time${s.unit ? ` (${unit})` : ''}.`;
		case 'refused': return `It stopped at ${on}: ${unit} didn't take the change and went back. The reason is on ${on}'s own page.`;
		case 'unwell': return `It stopped at ${on}: ${unit} ran the change well, and doesn't any more.`;
		case 'went-back': return `It stopped at ${on}, which had this change and now follows another go-ahead.`;
		case 'twice': return `It stopped at ${on}: two programs report under that name.`;
		case 'disagrees': return `It stopped at ${on}, which was named before its turn.`;
	}
	return on ? `It stopped at ${on === own ? `${on}, the builder itself` : on}.` : 'It stopped.';
}

export interface RolloutLine { name: string; text: string; tone: 'ok' | 'bad' | 'wait' }
export interface RolloutView { head: string; stopped: boolean; lines: RolloutLine[]; notes: string[]; can: { stop?: string; without?: string; again?: string } }

const last = (r: Rollout) => r.tries.at(-1);

/** The card's part about it, undefined once it has ended. */
export function rolloutOf(d: Detail): RolloutView | undefined {
	const r = d.rollout, t = r && last(r);
	if (!r || !t || r.end) return undefined;
	const boxes = t.boxes ?? [], has = new Set(r.has ?? []), own = boxes[0]?.name ?? '';
	const n = boxes.filter((b) => has.has(b.name)).length, s = r.stop;
	// The instances that get it at their turn, in order. One with nothing to do gets it with the last of them.
	const next = boxes.filter((b) => !has.has(b.name) && touched(b));
	const lines = boxes.map((b): RolloutLine => {
		const free = b.without ? ' Nobody waits for it.' : '';
		if (s?.box === b.name && s.why !== 'by-hand') return { name: clean(b.name), text: (has.has(b.name) ? 'has the change; it stopped here.' : 'it stopped here.') + free, tone: 'bad' };
		if (has.has(b.name)) return { name: clean(b.name), text: `has the change.${free}`, tone: 'ok' };
		if (!touched(b)) return { name: clean(b.name), text: 'has nothing to change, and is brought along with the last one.', tone: 'wait' };
		return { name: clean(b.name), text: `${b.back ? 'still runs what this takes out.' : `waits${next[0] === b && !s ? ' and is next' : ''}.`}${free}`, tone: 'wait' };
	});
	const count = boxes.length ? `On ${n} of ${boxes.length} instances` : 'On its way to the instances';
	const notes: string[] = [];
	if (s) {
		notes.push(stopText(s, own));
		const late = next.filter((b) => b.name !== s.box)[0];
		if (s.why === 'by-hand' && late) notes.push(`If ${clean(late.name)} was on its way just then, it may still get the change.`);
		notes.push('Nothing else lands until this is tried again or reverted.');
	} else if (next.length) notes.push('The next instance gets it once the one before has run it well for a while. Until the last one has it, nothing else lands but a revert of this.');
	const o = d.rollout_offer, can: RolloutView['can'] = {};
	if (o?.not_again) notes.push(`It can't be tried again: ${clean(o.not_again)}.`);
	if (o?.can?.includes('stop')) can.stop = next.length ? `No other instance gets it. ${clean(next[0].name)} may still get it if it is on its way there just now. Those that have it keep it.` : 'Those that have it keep it.';
	if (o?.can?.includes('without') && s?.box) can.without = `The others get the change without anybody knowing how ${clean(s.box)} does with it. ${clean(s.box)} gets it as soon as it is back.`;
	if (o?.can?.includes('again')) {
		const later = boxes.filter((b) => !has.has(b.name)).map((b) => clean(b.name));
		can.again = `It goes on from where it stopped${later.length ? `, and then to ${names(later)}` : ''}, one instance after the other. An instance that refused it is given the same files once more.`;
	}
	return { head: s ? `Stopped. ${count}.` : `${count}, on its way to the next.`, stopped: !!s, lines, notes, can };
}
