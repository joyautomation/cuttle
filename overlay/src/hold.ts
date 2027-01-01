import { lostText, when } from './card';
import { clean } from './safe';
import type { Follows, UnitStatus } from './types';

// "Go back" on an instance that follows the builder, and its end: what a person reads before and after the click.

const names = (ns: string[]) => (ns.length < 2 ? ns.join('') : `${ns.slice(0, -1).join(', ')} and ${ns.at(-1)}`);
const short = (c: string) => clean(c).slice(0, 12);

export interface HoldView {
	what: 'go-back' | 'let-go';
	/** the version that the click names */
	commit: string;
	/** what is so now, above the button */
	now: string[];
	/** red: this machine doesn't follow what is approved */
	red: boolean;
	button: string;
	/** what the click does, read before the second one */
	sure: string[];
	yes: string;
}

const told = (f: Follows) => (!f.reports ? `The builder isn\'t told: this machine sends it no reports. ${unseen('So')}`
	: f.reports.trouble ? `The builder is told once it takes reports from this machine again. ${unseen('Until then')}` : 'The builder is told who did it.');
const unseen = (then: string) => `${then} nobody there is warned, and the next approved change that gives this machine other files also brings back what you leave.`;

/** What the units that went back didn't take over of their saved values. */
export function heldLost(f: Follows, units: UnitStatus[] = []) {
	return units.flatMap((u) => {
		const on = f.held?.units.find((h) => h.unit === u.unit), x = on && u.commit === on.to && u.last_apply ? lostText(u.last_apply) : undefined;
		// Its last sentence is of a change with a card.
		return x ? [{ ...x, unit: clean(u.unit), end: 'Letting go doesn\'t bring them back by itself. If they still matter, enter them again.' }] : [];
	});
}

/** Undefined while there is nothing to click. */
export function holdOf(f: Follows, units: UnitStatus[] = []): HoldView | undefined {
	if (f.hold_unread) return {
		what: 'let-go', commit: '', red: true,
		now: [`THIS MACHINE DOESN'T FOLLOW APPROVED VERSIONS. Cuttle can't read whether a person holds its units on an older version (${clean(f.hold_unread)}). Each unit runs what it ran last, and nothing new is applied until somebody lets go.`],
		button: 'Let go', sure: ['Every unit here is then brought to the newest approved version. If somebody had gone back from it, that ends.'], yes: 'Let go and follow',
	};
	const h = f.held;
	if (h) {
		const on = h.units.map((u) => `${clean(u.unit)} on ${short(u.to)}`);
		const now = [`THIS MACHINE DOESN'T FOLLOW APPROVED VERSIONS. ${clean(h.by)} went back from the version ${short(h.left)} on ${when(h.at)}, which holds ${names(on)}. That ends when somebody lets go here, or when an approved change gives this machine other files.`];
		if (h.down?.length) now.push(`${names(h.down.map(clean))} didn't run that version, so ${h.down.length > 1 ? 'they weren\'t' : 'it wasn\'t'} touched.`);
		return { what: 'let-go', commit: h.left, now, red: true, button: 'Let go', yes: 'Let go and follow',
			sure: [`${names(h.units.map((u) => clean(u.unit)))} then ${h.units.length > 1 ? 'get' : 'gets'} the newest approved version again, with what was left.`] };
	}
	const o = f.go_back;
	if (!o) return undefined;
	const runs = (u: { unit: string }) => !!units.find((x) => x.unit === u.unit)?.commit;
	const up = o.units.filter(runs), down = o.units.filter((u) => !runs(u)).map((u) => clean(u.unit));
	if (!up.length) return undefined;
	const us = up.map((u) => clean(u.unit)), many = us.length > 1;
	const sure = [
		o.changes?.length ? `It leaves${o.more ? ', among others' : ''}: ${o.changes.map((c) => `"${clean(c)}"`).join(', ')}.` : `It leaves the version ${short(o.leaves)}. Which changes that has isn't known here.`,
		`${names(up.map((u) => `${clean(u.unit)} goes back to ${short(u.to)}`))}, which ${many ? 'they' : 'it'} ran before, and ${many ? 'restart' : 'restarts'} for it. No other unit is touched.`,
		`${many ? 'They go' : 'It goes'} on with the values that are saved now. What the older version doesn't know isn't used: the page names it afterwards.`,
		`Nothing newer runs here until somebody lets go, or an approved change gives this machine other files. ${told(f)}`,
	];
	for (const u of units) {
		const from = (u.reads ?? []).filter((r) => up.some((x) => x.unit === r)).map(clean);
		if (u.commit && from.length && !up.some((x) => x.unit === u.unit)) sure.push(`${clean(u.unit)} stays as it is and reads tags of ${names(from)}. If the older version lacks one of them, or has it as another type, ${clean(u.unit)} goes on without a right value for it, and this page says so.`);
	}
	if (down.length) sure.push(`${names(down)} ${down.length > 1 ? 'are' : 'is'} down and isn't touched.`);
	return { what: 'go-back', commit: o.leaves, now: [], red: false, button: `Go back: leave the newest version of ${names(us)}`, sure, yes: 'Go back now' };
}
