import { when } from './card';
import { clean } from './safe';
import type { Detail, KnownHold, PlanHold, Rollout, RolloutBox, RolloutBrief, RolloutPlanBox, RolloutStop } from './types';

// A change that goes from one instance to the next: how far it is, why it stands still, and what a person can do.

const names = (ns: string[]) => (ns.length < 2 ? ns.join('') : `${ns.slice(0, -1).join(', ')} and ${ns.at(-1)}`);
const touched = (b: RolloutBox) => !!(b.runs?.length || b.stops?.length);

const LET_GO = 'cuttle instance let-go --state <its state folder> --by <your name>';
const UNREAD = (n: string) => `${n} can't read whether somebody holds its units on an older version, so it runs nothing new. Press Let go on ${n}'s own front page. If nobody can reach that page, run ${LET_GO} on that machine.`;

/** What a click that ends holds sends along: those that the card said it ends. */
export function endedHolds(hs?: (PlanHold & { name: string })[]): KnownHold[] | undefined {
	const out = (hs ?? []).filter((h) => h.does === 'ends').map(({ name, by, at, left }) => ({ name, by, at, left }));
	return out.length ? out : undefined;
}

/** Who holds an instance, and what a change does to that. */
function holdText(h: PlanHold): string {
	const what = h.title ? `"${clean(h.title)}"` : '';
	const held = `is held by ${clean(h.by)} since ${when(h.at)} on ${what ? `the version before ${what}` : 'an older version'}`;
	if (h.does === 'stays') return `${held}, and stays so: this gives it nothing new, and nobody waits for it.`;
	if (h.does === 'itself') return `${held}. This is what it runs, so that ends by itself, and nothing restarts there for it.`;
	return `${held}. This ends that, and brings ${what || 'what was left'} there too.`;
}

/** A row of the list. */
export const briefText = (b: RolloutBrief): string =>
	b.stopped ? (b.stopped_at ? `stopped at ${clean(b.stopped_at)}, sent to ${b.has} of ${b.of} instances` : `stopped, sent to ${b.has} of ${b.of} instances`) : `sent to ${b.has} of ${b.of} instances`;

/** Why it stands still, as a sentence. */
export function stopText(s: RolloutStop, own: string): string {
	const on = clean(s.box ?? ''), unit = s.unit ? clean(s.unit) : 'a unit';
	switch (s.why) {
		case 'by-hand': return s.revert ? `${s.by ? clean(s.by) : 'Somebody'} approved ${clean(s.revert)}, which takes this out, so it stopped.` : `${s.by ? clean(s.by) : 'Somebody'} stopped it.`;
		case 'own-failed': return on ? `It stopped at ${on}, the builder itself: its units didn't take the change, or the push to the git server ended.`
			: 'It stopped before it went to any other instance: what it does to each of them could not be worked out.';
		case 'no-token': return `It stopped at ${on}, which can't report: it has no token, so nobody would know how it does there.`;
		case 'silent': return `It stopped at ${on}, which wasn't heard from for too long.`;
		case 'not-taken': return `It stopped at ${on}, which didn't get to the change in time${s.unit ? ` (${unit})` : ''}.`;
		case 'refused': return `It stopped at ${on}: ${unit} didn't take the change and went back. The reason is on ${on}'s own page.`;
		case 'unwell': return `It stopped at ${on}: ${unit} ran the change well, and doesn't any more.`;
		case 'went-back': return `It stopped at ${on}, which had this change and now follows another go-ahead.`;
		case 'twice': return `It stopped at ${on}: two programs report under that name.`;
		case 'not-signed': return `It stopped before ${on}, as its go-ahead was refused${s.said ? `: ${clean(s.said)}` : ''}`.trim().replace(/([^.!?])$/, '$1.');
		case 'held': return `It stopped at ${on}: ${s.hold ? `${clean(s.hold.by)} went back there on ${when(s.hold.at)}` : 'somebody went back there'}, so its units are held on what they ran before.`;
		case 'hold-unread': return `It stopped at ${on}. ${UNREAD(on)}`;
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
		const free = b.without ? ' The change goes on without waiting for it.' : '';
		if (s?.box === b.name && s.why !== 'by-hand') return { name: clean(b.name), text: (has.has(b.name) ? 'was sent the change; it stopped here.' : 'wasn\'t sent it; it stopped here.') + free, tone: 'bad' };
		if (has.has(b.name)) return { name: clean(b.name), text: `was sent the change.${free}`, tone: 'ok' };
		if (!touched(b)) return { name: clean(b.name), text: 'has nothing to change, and is brought along with the last one.', tone: 'wait' };
		return { name: clean(b.name), text: `${b.back ? 'still runs what this takes out.' : `${b.without ? 'wasn\'t sent it yet' : `waits${next[0] === b && !s ? ' and is next' : ''}`}.`}${free}`, tone: 'wait' };
	});
	const count = boxes.length ? `Sent to ${n} of ${boxes.length} instances` : 'On its way to the instances';
	const notes: string[] = [];
	if (s) {
		notes.push(stopText(s, own));
		if (s.why === 'by-hand' && s.next) notes.push(has.has(s.next) ? `${clean(s.next)} was on its way just then, and got the change.` : `If ${clean(s.next)} was on its way just then, it may still get the change.`);
		if (d.rollout_offer?.revert_lost && s.revert) notes.push(`${clean(s.revert)} isn't approved now. This stays stopped until somebody approves a revert of it or tries it again.`);
		const at = boxes.find((b) => b.name === s.box), on = clean(s.box ?? '');
		const stays = (s.why === 'silent' || s.why === 'no-token') && at?.stops?.length ? names(at.stops.map(clean)) : '';
		if (stays) notes.push(`This takes ${stays} away from ${on}, which may still run it, so the change can't go on without ${on}. ${s.why === 'silent' ? `It goes on once ${on} is heard again and you press Try again.`
			: `Give ${on} a token, put it on that machine, and press Try again. On the builder: cuttle instance-token add --state <state folder> --name ${on} --out ${on}.token.`} Until then nothing else lands.`);
		else notes.push('Nothing else lands until this is tried again or reverted.');
	} else if (next.length) notes.push('The next instance gets it once the one before has run it well for a while. Until the last one has it, nothing else lands but a revert of this.');
	const o = d.rollout_offer, can: RolloutView['can'] = {};
	if (!o) notes.push('Cuttle can\'t move it now: it runs without its git server or its signing key. Start it with both, and this goes on.');
	if (o?.not_again) notes.push(`It can't be tried again: ${clean(o.not_again)}.`);
	if (o?.can?.includes('stop')) can.stop = next.length ? `No other instance gets it. ${clean(next[0].name)} may still get it if it is on its way there just now. Those that have it keep it.` : 'Those that have it keep it.';
	if (o?.can?.includes('without') && s?.box) can.without = `The others get the change without anybody knowing how ${clean(s.box)} does with it. ${clean(s.box)} gets it as soon as it is back.`;
	if (o?.can?.includes('again')) {
		const later = boxes.filter((b) => !has.has(b.name)).map((b) => clean(b.name));
		const ends = (o.holds ?? []).filter((h) => h.does === 'ends').map((h) => `${clean(h.name)} ${holdText(h)} `).join('');
		can.again = ends + (o.new_try ? 'It goes out as a new version and starts again from the first instance: each has its whole waiting time once more. Units that run the same files already don\'t restart. An instance that refused it is given the same files once more.'
			: `It goes on from where it stopped${later.length ? `, and then to ${names(later)}` : ''}, one instance after the other.`);
	}
	return { head: s ? `Stopped. ${count}.` : `${count}, on its way to the next.`, stopped: !!s, lines, notes, can };
}

type Ill = NonNullable<Rollout['unwell']>[number];
const illText = (x: Ill): string => {
	const unit = x.unit ? clean(x.unit) : 'a unit';
	switch (x.what) {
		case 'other-version': return `did not run it: ${unit} ran ${x.runs ? `the version ${clean(x.runs).slice(0, 12)}` : 'another version'}`;
		case 'down': return `did not run it: ${unit} was down`;
		case 'unwell': return `was not well with it: ${unit} ran it and was not healthy`;
		case 'still-runs': return `still ran ${unit}, which this takes away`;
	}
	return 'ran it and said that something was wrong there';
};

/** What a change that went to every instance leaves open, undefined for nothing. */
export function unheardText(d: Detail): string | undefined {
	const r = d.rollout?.end === 'done' ? d.rollout : undefined, u = r?.unheard ?? [], ill = r?.unwell ?? [], held = r?.held ?? [];
	const out: string[] = [];
	if (u.length) out.push(`${names(u.map((x) => `${clean(x.name)} ${x.since ? `had not been heard since ${when(x.since)}` : 'was not heard at all'}`))}. So nobody knows whether it runs well there.`);
	if (ill.length) out.push(`${names(ill.map((x) => `${clean(x.name)} ${illText(x)}`))}. Nobody waited for ${ill.length > 1 ? 'them' : 'it'}, as it was not heard then. Look at ${ill.length > 1 ? 'their own pages' : 'its own page'}.`);
	if (held.length) out.push(`${names(held.map((h) => (h.by ? `${clean(h.name)} was held by ${clean(h.by)}${h.at ? ` since ${when(h.at)}` : ''}` : `${clean(h.name)} couldn't read whether somebody holds it`)))}. So ${held.length > 1 ? 'they don\'t run' : 'it doesn\'t run'} this.`);
	return out.length ? `It was sent to every instance, but when it ended ${out.join(' And ')}` : undefined;
}

const span = (s: number): string => { const [n, unit] = s >= 3600 && s % 3600 === 0 ? [s / 3600, 'hour'] : s >= 60 && s % 60 === 0 ? [s / 60, 'minute'] : [s, 'second']; return `${n} ${unit}${n === 1 ? '' : 's'}`; };

export interface RolloutPlanView {
	lines: { name: string; text: string }[];
	notes: string[];
	/** where it would stop as things are, with what to type on the builder */
	troubles: { text: string; command?: string }[];
	hand?: { head: string; commits: { sha: string; text: string }[]; more: number; end: string };
}

/** What the card says before the approval, undefined when no instance follows this one. */
export function rolloutPlanOf(d: Detail): RolloutPlanView | undefined {
	const p = d.rollout_plan;
	if (d.state !== 'review' || !p || (!p.boxes.length && !p.ends)) return undefined;
	const work = (b: RolloutPlanBox) => !!(b.runs?.length || b.stops?.length), list = (ns?: string[]) => names((ns ?? []).map(clean));
	const does = (b: RolloutPlanBox) => [b.runs?.length ? `changes ${list(b.runs)}` : '', b.stops?.length ? `stops ${list(b.stops)}` : ''].filter(Boolean).join(' and ');
	const lines = p.boxes.map((b) => ({ name: clean(b.name), text: (b.own ? '(the builder) ' : '')
		+ (b.held?.does === 'stays' ? holdText(b.held) : !work(b) ? (b.own ? 'has nothing to change.' : 'has nothing to change, and is brought along with the last one.') : `${does(b)}.${b.back ? (p.ends ? ' It has what this takes out.' : ' It gets files again that it ran well before.') : ''}${b.held ? ` It ${holdText(b.held)}` : ''}`) }));
	const notes: string[] = [];
	const others = p.boxes.filter((b) => !b.own && work(b)), back = others.filter((b) => b.back), later = others.filter((b) => !b.back);
	if (back.length) notes.push(`Those that ${p.ends ? 'have what this takes out go back' : 'get files again that they ran well before go'} first, each once the one before has been well for ${span(p.back_s)}. One of them that isn't well doesn't hold up the rest of them.`);
	if (p.brings_back && later.length) notes.push('This takes out a revert, so it brings back what somebody took out. It goes as slowly as any change, also to those that ran it well before.');
	if (later.length) notes.push(`${back.length ? 'Each of the others' : 'Each'} gets it once the one before has run it well for ${span(p.window_s)}. If one doesn't, it stops there, and nobody after it gets the change.`);
	if (!p.ends && later.length && (d.revert_of || d.undo)) { // everybody has what it takes out, and keeps it until its turn
		const before = p.boxes.filter((b) => work(b) && b.name !== later.at(-1)!.name).reduce((n, b) => n + (b.back ? p.back_s : p.window_s), 0);
		if (before) notes.push(`Until its turn, an instance keeps what this takes out. ${clean(later.at(-1)!.name)} is the last one: about ${span(before)} if all goes well, and longer if the change stops on the way.`);
	}
	if (p.ends) {
		const older = [...(d.undo?.with ?? []), ...(d.undo ? [d.undo.of] : [])].filter((r) => r.id !== p.ends);
		if (older.length) notes.push(`It takes out more than ${clean(p.ends)}, which is on its way now: ${names(older.map((r) => `${clean(r.title)} (${clean(r.id)})`))} too.`
			+ (later.length && !p.brings_back ? ` So it also changes ${list(later.map((b) => b.name))}, which never got ${clean(p.ends)}.` : ''));
	}
	const troubles = others.filter((b) => b.trouble).map((b) => {
		const n = clean(b.name);
		if (b.trouble === 'no-token') return { text: `The change will stop at ${n}: it has no token to report with, so nobody would know how it does there. Make one on the builder with this command, take the file to ${n}, and start Cuttle there with --report and --report-token-file.`,
			command: `cuttle instance-token add --state <the builder's state folder> --name ${n} --out ${n}.token` };
		if (b.trouble === 'hold-unread') return { text: `The change will stop at ${n}: it can't read whether somebody holds its units on an older version, so it runs nothing new. Press Let go on ${n}'s own front page. If nobody can reach that page, run this on that machine:`, command: LET_GO };
		if (b.trouble === 'twice') return { text: `The change will stop at ${n} as things are: two programs report under that name.` };
		return { text: `${n} isn't heard from now. If that lasts, the change stops there.` };
	});
	let hand: RolloutPlanView['hand'];
	if (p.by_hand?.length) {
		const n = p.by_hand.length + (p.by_hand_more ?? 0), what = [...(p.by_hand_units ?? []).map(clean), ...(p.by_hand_shared ? ['files that every unit reads'] : [])];
		hand = {
			head: n === 1 ? `Somebody put a commit of their own on main after ${clean(p.ends ?? '')}. No instance has it yet, and it goes out with this revert:` : `Somebody put ${n} commits of their own on main after ${clean(p.ends ?? '')}. No instance has them yet, and they go out with this revert:`,
			commits: p.by_hand.map((c) => ({ sha: clean(c.commit).slice(0, 8), text: `${clean(c.subject ?? '') || 'without a message'}${c.author ? `, by ${clean(c.author)}` : ''}` })),
			more: p.by_hand_more ?? 0,
			end: `${what.length ? `${n === 1 ? 'It changes' : 'They change'} ${names(what)}. ` : ''}After this revert, ${clean(p.ends ?? '')} can be filed again, and then goes out on top of ${n === 1 ? 'it' : 'them'}.`,
		};
	}
	return { lines, notes, troubles, hand };
}
