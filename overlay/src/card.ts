import { clean } from './safe';
import type { Twin, DrawingWarning, Moves, RemoteGate, Follows, ReportedInstance, ReportedUnit, UnitStatus, Elsewhere, AgentEvent, AlsoPut, AheadRevert, Apply, Detail, Diagnostic, FailedStep, Flag, GateResult, Round, InstanceEvent, KeptValues, LostResponse, LinkFault, NotCopied, RevertedUnit, SavedCheck, StartFailed, Undo, UndoneLine, UndoRef, UnitApply, Promoted } from './types';

export const latestRound = (d: Detail): Round | undefined => d.rounds.length ? d.rounds[d.rounds.length - 1] : undefined;

export interface Beside { round: number; background: string; questions: string[]; /** when it asked, and what came after */ say: string; left?: LeftOut }

/** What the agent asked beside a change, which nobody had to answer: the reviewer must see it. It is what the newest round
 * that asked any asked, whatever ran after it. The brief goes by the same rule (AskedBeside in internal/builder/text.go).
 * Whether a comment answered it, Reef can't know, and doesn't say. */
export function askedBeside(d: Detail): Beside | undefined {
	const r = d.rounds.findLast((x) => x.questions?.length);
	if (!r || d.state === 'questions' || !d.rounds.some((x) => x.commit) || d.answers.some((a) => a.round === r.n)) return undefined;
	const later = r !== latestRound(d);
	const t = (s?: string) => Date.parse(s ?? '');
	// A comment counts once a round that started after it has made its change.
	const since = d.comments.some((c) => t(c.at) >= t(r.ended_at ?? r.started_at) && d.rounds.some((x) => x.n > r.n && x.commit && t(x.started_at) >= t(c.at)));
	// A round that was cut short can ask and leave the change as it was.
	const before = d.rounds.findLast((x) => x.n < r.n && x.commit)?.commit ?? d.base;
	const say = !later && r.commit && r.commit !== before ? `Asked in round ${r.n}, together with the change.` : `Asked in round ${r.n}${since ? ', not asked again since your comment' : ''}.`;
	return { round: r.n, background: r.questions_background ?? '', questions: r.questions, say, left: leftOutOf(r) };
}

export interface LeftOut { say: string; /** the agent's words, each cut: they stand apart from Reef's */ names: string[] }

/** What became of the new files that held nothing, in a round that only asked. */
export function leftOutOf(r?: Round): LeftOut | undefined {
	const f = r?.left_out ?? [], n = f.length + (r?.left_out_more ?? 0);
	if (!f.length) return undefined;
	const names = f.map((x) => clip(clean(x), 120));
	return { say: n === 1 ? 'The agent also left a new file with nothing in it. Reef left it out:' : `The agent also left ${n} new files with nothing in them. Reef left them out${n > f.length ? `. The first ${f.length}` : ''}:`, names };
}

/** The line beside Approve. */
export const besideText = (b: Beside) => `The agent asked ${b.questions.length === 1 ? '1 question' : `${b.questions.length} questions`} in round ${b.round}: see above.`;

/** A clean rebase, or a person's values put into the change: what the agent said before it still is what there is to say. */
const reefsOwn = (x: Round) => x.agent === 'reef' && (x.kind === 'rebase' || x.kind === 'values');

/** Why the round for the drawing isn't shown (store.Drawing). */
const DRAWING_WHY: Record<string, string> = {
	failed: 'Its checks failed', more: 'It left more warnings than before', unseen: 'Its screens were not all looked at, so nobody can tell whether it is better',
	short: 'It ran out of time or budget', 'no-result': 'It gave no result', reef: 'Reef itself failed during that round', cut: 'It was cut off', nothing: 'It changed nothing',
	undone: 'It took the whole change back', deleted: 'It deleted a file that draws', asked: 'It changed nothing and asked something: see below',
};
/** The line about the round that Reef starts by itself when the checks pass and warn of a drawing, so nobody wonders where
 * a round comes from, or that there was one. */
export function drawingLine(d: Detail): string | undefined {
	// Reef's own rounds say nothing of the drawing.
	const rs = d.rounds.filter((x) => !reefsOwn(x));
	const l = rs.at(-1), p = rs.at(-2);
	const files = (x: NonNullable<Round['drawing']>) => (x.also ?? []).map(clean).join(', ') + (x.more ? ` and ${x.more} more` : '');
	if (l?.drawing?.state === 'dropped') {
		const why = l.drawing.why === 'deleted' && l.drawing.also?.length ? `It deleted ${files(l.drawing)}` : DRAWING_WHY[l.drawing.why ?? ''] ?? 'Its result is not shown';
		// The checks ran once more on this change, and that is the result below.
		// A clean rebase after it has checks of its own, once they ran.
		const last = latestRound(d)!, ok = gatePassed(last.gate.length ? last : l);
		return `${ok ? 'The checks passed' : 'At first the checks passed'} and warned of the drawing, so the agent got one more round for it. ${why}. This is the change from before that round${ok ? '' : ', and now its checks fail'}.`;
	}
	if (l?.drawing?.state === 'no-runner') return 'The checks warn of the drawing. The warnings were not sent back to the agent, because no runner was waiting.';
	if (!l || !p?.drawing || l.n !== p.n + 1) return undefined;
	const head = `The checks of round ${p.n} passed and warned of the drawing.`;
	if (p.drawing.state === 'sent') return `${head} Round ${l.n} is for that.`;
	if (p.drawing.state !== 'taken') return undefined;
	return `${head} Round ${l.n} was for that.${p.drawing.also?.length ? ` It also changed ${files(p.drawing)}.` : ''}`;
}

const LEFT_WHY: Record<string, (many: boolean) => string> = {
	old: (m) => `${m ? 'were' : 'was'} like this before this request, and ${m ? 'were' : 'was'} not sent back to the agent`,
	stock: (m) => `${m ? 'are' : 'is'} about a page that naut makes by itself. The agent doesn't draw it, so ${m ? 'they were' : 'it was'} not sent back`,
	many: (m) => `${m ? 'were' : 'was'} not sent back to the agent, because there were too many at once`,
	'no-runner': (m) => `${m ? 'were' : 'was'} not sent back to the agent, because no runner was waiting`,
	budget: (m) => `${m ? 'were' : 'was'} not sent back to the agent, because too little of the request's budget is left`,
	flagged: (m) => `${m ? 'were' : 'was'} not sent back to the agent, because its round ran out of time or budget, or its runner failed`,
	once: (m) => `${m ? 'were' : 'was'} not sent back to the agent, because it already had a round for the drawing`,
};
/** Tells the lists apart that can stand on one card. */
const LEFT_HEAD: Record<string, string> = { old: 'like this before', stock: "naut's own page", many: 'too many at once' };
export interface DrawingNotes { lines: string[]; lists: { head: string; items: string[] }[]; /** the agent's, of a round that isn't shown */ words: string }
/** What of the warnings about the drawing went back to the agent, what didn't and why, and what the agent said of a round
 * that isn't shown. Undefined when there is nothing to say. */
export function drawingNotes(d: Detail): DrawingNotes | undefined {
	const rs = d.rounds.filter((x) => !reefsOwn(x));
	const l = rs.at(-1), p = rs.at(-2);
	const of = l?.drawing ?? (l && p?.drawing && p.drawing.state !== 'unsent' && l.n === p.n + 1 && l.kind === 'gate' ? p.drawing : undefined);
	if (!l || !of) return undefined;
	const item = (w: DrawingWarning) => (w.file && w.message.startsWith(w.file) ? '' : `${clean(w.file || w.unit)}: `) + clean(w.message);
	const count = (n: number) => `${n} ${n === 1 ? 'warning' : 'warnings'} about the drawing`;
	const out: DrawingNotes = { lines: [], lists: [], words: of.state === 'dropped' ? of.words ?? '' : '' };
	// Those that went along: the checks of the round that is shown tell which are still there.
	// A step for all units has none of its own, and names each file by its place in the repo.
	const now = new Set(l.gate.flatMap((g) => g.diagnostics.map((x) => `${g.unit || /^units\/([^/]+)\/./.exec(x.file ?? '')?.[1] || ''}\n${x.id}\n${x.message}`)));
	const still = (of.state === 'sent' ? [] : of.sent ?? []).filter((w) => w.old && now.has(`${w.unit}\n${w.id}\n${w.message}`)).length;
	if (still) out.lines.push(`${count(still)} ${still === 1 ? 'was' : 'were'} like this before this request, and ${still === 1 ? 'is' : 'are'} still there.`);
	for (const x of of.left ?? []) {
		out.lines.push(`${count(x.n)} ${LEFT_WHY[x.why]?.(x.n !== 1) ?? `${x.n === 1 ? 'was' : 'were'} not sent back to the agent`}.`);
		out.lists.push({ head: `Not sent back${LEFT_HEAD[x.why] ? `: ${LEFT_HEAD[x.why]}` : ''}`, items: [...x.warnings.map(item), ...(x.n > x.warnings.length ? [`and ${x.n - x.warnings.length} more`] : [])] });
	}
	if (of.sent?.length) out.lists.unshift({ head: 'Sent back to the agent', items: of.sent.map((w) => item(w) + (w.old ? ' (there before this request)' : '')) });
	return out.lines.length || out.lists.length || out.words ? out : undefined;
}

/** Does the latest gate pass? A gate with no results is not a pass. */
export function gatePassed(r: Round | undefined): boolean {
	return !!r && r.gate.length > 0 && r.gate.every((g) => g.ok);
}

/** The server decides (409 wrong_state). This only keeps the UI from offering what it will refuse,
 * and says why. Comment and reject stay available whenever the request is in review. */
export function canApprove(d: Detail): { ok: boolean; reason?: string } {
	if (d.state !== 'review') return { ok: false, reason: 'Only a request in review can be approved.' };
	const r = latestRound(d);
	if (!d.commit || !d.tree || !r) return { ok: false, reason: 'This round has no commit to approve.' };
	if (d.flags.some((f) => f.kind === 'no-change')) return { ok: false, reason: 'This request changes nothing on main.' };
	if (r.gate.length === 0) return { ok: false, reason: 'No checks ran on this round.' };
	// Also with checks that passed: a revert that breaks links has to be accepted, and that can be refused.
	if (d.override?.blocked) return { ok: false, reason: `Can't be approved: ${clean(d.override.blocked)}.` };
	if (!gatePassed(r)) return { ok: false, reason: 'The latest checks did not pass.' };
	return { ok: true };
}

/** The links that a revert leaves broken, when nothing else stands against it: approving takes a second step then, and
 * carries hash. undefined when there is none, and with failed checks, whose own step has them too. */
export function cutLinksOf(d: Detail): { hash: string; links: string[]; more: number } | undefined {
	const o = d.override;
	if (d.state !== 'review' || !o?.hash || !o.cut_links?.length || o.failed?.length) return undefined;
	return { hash: o.hash, links: o.cut_links.slice(0, SHOWN), more: Math.max(0, o.cut_links.length - SHOWN) };
}

/** The first findings that the card repeats above "Approve although checks failed". */
const SHOWN = 5;
/** What a person takes upon themselves by approving a revert although its checks failed; undefined when they can't. The server
 * decides (Detail.override, and again at the approval); this is only what the card says of it. */
export function overrideOf(d: Detail): { hash: string; count: string; steps: string[]; findings: string[]; more: number } | undefined {
	const o = d.override, r = latestRound(d);
	if (d.state !== 'review' || !o?.hash || !o.failed?.length || !r) return undefined;
	const all = r.gate.filter((g) => !g.ok).flatMap((g) => g.diagnostics.filter((x) => x.severity !== 'warning' && x.severity !== 'info')
		.map((x) => `${g.unit ? g.unit + ': ' : ''}${x.message}${x.file ? ` (${x.file}${x.line ? ':' + x.line : ''})` : ''}`));
	return {
		hash: o.hash, count: o.failed.length === 1 ? '1 check failed' : `${o.failed.length} checks failed`,
		steps: o.failed.map(failedStep),
		findings: all.slice(0, SHOWN), more: Math.max(0, all.length - SHOWN),
	};
}
const failedStep = (f: FailedStep) => `${f.unit ? f.unit + ': ' : ''}${STEP[f.step] ?? f.step}, ${f.errors} ${f.errors === 1 ? 'error' : 'errors'}`;
/** Who took which failed checks upon themselves, once it is approved. A failed apply has words of its own. */
export function overrodeText(d: Detail): string | undefined {
	const o = d.decision?.overrode;
	if (!o || !['approved', 'applying', 'rolling-out', 'stopped', 'applied', 'applied-here', 'unconfirmed', 'merged'].includes(d.state)) return undefined;
	return clean(`Approved by ${d.decision!.by} although checks failed (${o.failed.map(failedStep).join('; ')}).`);
}
const STEP: Record<string, string> = { check: 'naut check', test: 'tests', 'reef-check': 'the check of the system' };

const RANK: Record<string, number> = { red: 0, amber: 1 };
/** Red flags first, then amber, then the rest, each group in the given order. */
export function sortFlags(flags: Flag[]): Flag[] {
	return flags.map((f, i) => [f, i] as const)
		.sort((a, b) => (RANK[a[0].severity] ?? 2) - (RANK[b[0].severity] ?? 2) || a[1] - b[1])
		.map(([f]) => f);
}

/** The gate's notice on a check that passed although nobody looked at the screens (internal/gate/render.go). */
const SCREENS_NOT_CHECKED = 'reef/screens-not-checked';
const notices = (g: GateResult): Diagnostic[] => g.diagnostics.filter((x) => x.id === SCREENS_NOT_CHECKED);
/** The gate's line that it opened screens, on the step that does (internal/gate/render.go). Without it none was opened. */
const SCREENS_OPENED = 'reef/screens-opened';
const opened = (g: GateResult): boolean => g.diagnostics.some((x) => x.id === SCREENS_OPENED);
const blind = (g: GateResult): boolean => notices(g).length > 0 || (g.step === 'screens' && !opened(g));
/** The gate's only line on a step that couldn't run (internal/gate/gate.go). Such a step didn't pass. */
const SKIPPED = 'reef/skipped';
/** The gate's notice that a unit keeps naut from saying something about its screens (internal/gate/verdict.go). */
const RULE_OFF = 'reef/rule-off';
/** The gate's notice that a project in a folder of a unit was not checked (internal/gate/incomplete.go). */
const PROJECT_NOT_CHECKED = 'reef/project-not-checked';
/** The gate's notice that a revert takes away a tag that a screen uses (internal/gate/losttag.go). */
const SCREEN_LOST_TAG = 'reef/screen-lost-tag';
/** The check's note of what a change makes a unit read of another one, and its warning that nothing there looks whether the other one answers (internal/system/links.go). */
const LINKS_READ = 'reef/links-read', LINKS_ONLINE = 'reef/links-online', LINKS_CUT = 'reef/links-cut', LINKS_BROKEN = 'reef/links-broken';
const linkNotice = (x: Diagnostic): boolean => x.id === LINKS_READ || x.id === LINKS_CUT || x.id === LINKS_BROKEN || (x.id === LINKS_ONLINE && x.severity === 'warning');
/** What the person who approves must know of tag links, and of what was not looked at, per unit: screens, a project in a folder of the unit, and what the unit keeps naut from saying. */
export const screenNotices = (r: Round | undefined): { unit: string; message: string; links?: true; cut?: true }[] =>
	(r?.gate ?? []).flatMap((g) => [
		...g.diagnostics.filter((x) => x.id === SCREENS_NOT_CHECKED || x.id === RULE_OFF || x.id === PROJECT_NOT_CHECKED || x.id === SCREEN_LOST_TAG || linkNotice(x)).map((n) => ({ unit: g.unit, message: n.message, ...(linkNotice(n) ? { links: true as const } : {}), ...(n.id === LINKS_CUT ? { cut: true as const } : {}) })),
		// The gate always gives a reason. Should it not, the person still learns that nobody looked.
		...(g.ok && blind(g) && !notices(g).length ? [{ unit: g.unit, message: "The unit's own screens were NOT checked, and the gate gave no reason." }] : []),
	]);

/** blind: the step passed without a look at all of the unit's screens, so it gets no tick. seen: its screens were opened, which says nothing of whether they are right, so no tick either. text is the step and how it went, not cleaned. about is the unit that a line of the screens step is about. */
export interface ReqRow { req: string; results: { unit: string; step: string; ok: boolean; blind?: true; seen?: true; text: string }[]; diagnostics: (Diagnostic & { about?: string })[] }
/** The words for a step. Of a screen it never says "checked" or "passed": it was opened, and nobody knows whether it is right. */
function stepText(g: GateResult): string {
	const step = g.step === 'hmi-build' ? 'screens build' : g.step;
	if (!g.ok) return step + (g.diagnostics.length && g.diagnostics.every((x) => x.id === SKIPPED) ? ': NOT run' : ': FAILED');
	if (g.step === 'screens') return !blind(g) ? 'screens: opened in a browser' : opened(g) ? 'screens: only some opened' : 'screens: NOT opened';
	return step + (blind(g) ? ', but not the screens' : ': passed');
}
/** Gate results grouped by requirement ID. Steps that cite none go under "" (shown last). */
export function gateByReq(gate: GateResult[]): ReqRow[] {
	const rows = new Map<string, ReqRow>();
	const row = (req: string) => { let r = rows.get(req); if (!r) rows.set(req, (r = { req, results: [], diagnostics: [] })); return r; };
	for (const g of gate) {
		const reqs = new Set([...g.req_ids, ...g.diagnostics.map((x) => x.req_id).filter((x): x is string => !!x)]);
		if (reqs.size === 0) reqs.add('');
		for (const q of reqs) {
			const r = row(q);
			r.results.push({ unit: g.unit, step: g.step, ok: g.ok, text: stepText(g), ...(!g.ok ? {} : blind(g) ? { blind: true as const } : g.step === 'screens' ? { seen: true as const } : {}) });
			const its = g.diagnostics.filter((x) => (x.req_id ?? '') === q);
			r.diagnostics.push(...(g.step === 'screens' ? its.map((x) => ({ ...x, about: g.unit })) : its));
		}
	}
	return [...rows.values()].sort((a, b) => (a.req === '' ? 1 : 0) - (b.req === '' ? 1 : 0) || a.req.localeCompare(b.req));
}

export type DiffLine = { t: 'add' | 'del' | 'hunk' | 'ctx'; text: string };
export function diffLines(unified: string): DiffLine[] {
	if (!unified) return [];
	return unified.replace(/\n$/, '').split('\n').map((l) => {
		const text = l.replace(/[\u0000-\u0008\u000b-\u001f\u007f‪-‮⁦-⁩]/g, '');
		if (text.startsWith('@@')) return { t: 'hunk', text };
		if (text.startsWith('+')) return { t: 'add', text };
		if (text.startsWith('-')) return { t: 'del', text };
		return { t: 'ctx', text };
	});
}

export const KINDS = ['screens', 'logic', 'tests', 'config', 'system'] as const;

/** Only http(s) URLs become links. */
export const safeHref = (u: string): string | undefined => { try { return /^https?:$/.test(new URL(u).protocol) ? u : undefined; } catch { return undefined; } };

/** Merge fetched and live agent events: oldest first, no duplicates, the last `max` kept. */
export function mergeEvents(have: AgentEvent[], more: AgentEvent[], max = 200): AgentEvent[] {
	const seen = new Set<string>();
	const out: AgentEvent[] = [];
	for (const e of [...have, ...more]) {
		const k = `${e.at}|${e.kind}|${e.text}`;
		if (!seen.has(k)) { seen.add(k); out.push(e); }
	}
	out.sort((a, b) => a.at.localeCompare(b.at));
	return out.slice(-max);
}

/** Can the reviewer file a revert? After a merge, whatever the apply result. */
export const canRevert = (d: Detail): boolean => ['rolling-out', 'stopped', 'applied', 'applied-here', 'unconfirmed', 'merged', 'apply-failed'].includes(d.state) && !!d.merge;

/** As undoMost in the server: how many changes one revert takes at the most. */
const MOST_TOGETHER = 8;
/** A sentence with links to requests in it: words, then either plain words or a request. */
export type UndoPart = string | { id: string; title: string };
const refs = (rs: UndoRef[], more = 0): UndoPart[] => rs.flatMap((r, i): UndoPart[] =>
	[...(i ? [i === rs.length - 1 && !more ? ' and ' : ', '] : []), { id: r.id, title: clip(clean(r.title), 80) || clean(r.id) }]).concat(more ? [` and ${more} more`] : []);
/** What goes out with this change when it is reverted together with others: all but this change itself, which is last. */
const alsoOut = (u: Undo): UndoRef[] => (u.together ?? []).slice(0, -1);
/** The button that takes out several changes in one revert, and the ids that it sends, as the card shows them. undefined: no such offer. */
export function togetherOf(d: Detail): { label: string; ids: string[] } | undefined {
	const ids = canRevert(d) && !d.undo?.out ? (d.undo?.together ?? []).map((r) => r.id) : [];
	if (ids.length < 2) return undefined;
	// This change can go alone when nothing overlaps, so the button says that it takes more.
	if (!d.undo?.overlap) return { label: ids.length === 2 ? 'Revert with 1 later change too' : `Revert with ${ids.length - 1} later changes too`, ids };
	return { label: ids.length === 2 ? 'Revert both together' : `Revert all ${ids.length} together`, ids };
}
/** The older changes that are back once a revert among those that go out is gone. */
const comeBack = (u: Undo, first: string): UndoPart[] => (u.back?.length ? [first, ...refs(u.back), `, which ${u.back.length === 1 ? 'was' : 'were'} taken out earlier.`] : []);
export const NOT_RUN_BEFORE = 'This mix has not run before.';
/** What reverting takes out, what stays, and what is in the way: beside the button on a change, above Approve on its revert, and on a
 * revert that failed for an overlap. What isn't known isn't said. */
export function undoLines(d: Detail): { amber?: boolean; parts: UndoPart[] }[] {
	const u = d.undo;
	if (!u) return [];
	const its = !!d.revert_of && !canRevert(d), many = !!u.with?.length, one = refs([...(u.with ?? []), u.of]); // its: this is the card of the revert
	if (u.out) {
		if (!u.gone) return [{ parts: its ? ['Main no longer has ', ...one, '.'] : ['Main no longer has this change.'] }];
		if (u.gone_state === 'applied' || u.gone_state === 'merged') return [{ parts: [...(its ? [...one, many ? ' were' : ' was', ' already taken out by '] : ['Already taken out by ']), ...refs([u.gone]), '.'] }];
		return [{ amber: true, parts: [...(its ? [...one, many ? ' were' : ' was', ' taken out on main by '] : ['Taken out on main by ']), ...refs([u.gone]),
			u.gone_state === 'apply-failed' ? ", but the plant didn't take that revert" : ", but that revert isn't confirmed on the whole plant yet",
			`. The plant may still run ${its ? (many ? 'them' : 'it') : 'this change'}: see the card of that revert.`] }];
	}
	if (u.overlap) {
		const way = u.way ?? [], also = alsoOut(u);
		if (!its && also.length) return [{ amber: true, parts: ["Can't be taken out alone: what ", ...refs(also), ' changed since is in the way. ',
			`Revert ${also.length > 1 ? 'them all' : 'both'} together, or file a request that says what to take out and what to keep.`, ...comeBack(u, ` Reverting ${also.length > 1 ? 'them all' : 'both'} brings back `)] }];
		if (!its && u.first) return [{ amber: true, parts: [`Can't be taken out alone, and more than ${MOST_TOGETHER} changes would have to go out together, which is more than one revert takes. Take them out one at a time, the newest first: begin with `,
			...refs([u.first]), ', then look here again. Or file a request that says what to take out and what to keep.'] }];
		return [{ amber: true, parts: [...(its ? [...one, ` can't be taken out ${many ? 'together' : 'alone'}: `] : ['Can\'t be taken out alone: ']),
			...(way.length ? ['it overlaps with what changed later. ', ...refs(way), ' changed the same file since, and may be in the way. '] : ['main has changed since, and it overlaps. ']),
			'File a request that says what to take out and what to keep.',
			...(its && d.state === 'failed' ? [' Or look at the card of ', ...refs([u.of]), ': when they can go out together, it offers that.'] : [])] }];
	}
	if (d.state === 'failed') return u.clean ? [{ parts: many ? [...one, ' can be taken out now. Revert them again on the card of ', ...refs([u.of]), '.'] : [...one, ' can be taken out alone now. Revert it again on its card.'] }] : [];
	const n = u.later.length + (u.later_more ?? 0), stay = refs(u.later, u.later_more);
	if (!its) {
		if (!n) return u.mixed ? [{ parts: ['Takes out only this change. What changed on main since stays.'] }] : [];
		const also = alsoOut(u), same = u.same ?? [];
		return [{ parts: [`Takes out only this change. ${n === 1 ? 'A later change stays' : 'Later changes stay'}: `, ...stay, '.'] },
			...(also.length && same.length ? [{ amber: true, parts: ['A later change may need this one: ', ...refs(same, u.same_more), ' changed the same file since. ',
				`Reverting ${also.length > 1 ? 'them all' : 'both'} together takes out `, ...refs(also), ' too.'] }] : [])];
	}
	const same = u.same ?? [];
	return [
		{ parts: ['Takes out ', ...one, ...(n ? [n === 1 ? '. This stays: ' : '. These stay: ', ...stay] : u.mixed ? ['. What changed on main since stays'] : []), '.', ...(u.mixed ? [' ' + NOT_RUN_BEFORE] : [])] },
		...(u.back?.length ? [{ amber: true, parts: comeBack(u, 'This brings back ') }] : []),
		...(same.length ? [{ amber: true, parts: ['A later change may need what this takes out: ', ...refs(same, u.same_more), ' changed the same file since.'] }] : []),
		...(u.same_unknown ? [{ amber: true, parts: ["Whether a later change needs what this takes out couldn't be looked up."] }] : []),
	];
}

export const NEXT_ROUND: Record<string, string> = {
	answers: 'Waiting to run again with your answers.', comment: 'Waiting to run again with your comment.',
	gate: 'Waiting to re-run the checks.', rebase: 'Main moved, so this must be rebased onto it.',
	restart: 'The last round was cut off; it will run again.', values: 'Waiting to put the values that you set into the change.',
};

const CUT: Record<string, string> = {
	'lease-lost': 'went silent on', released: 'gave back', revoked: 'had its token revoked on', restart: 'was cut off by a restart on',
};

/** Reef's one line, ended as a sentence. */
const sentence = (s: string): string => { const t = clean(s).trim(); return /[.!?]$/.test(t) ? t : t + '.'; };

/** The card's runner line: who is on the request, why a queued one isn't moving,
 * or why its last runner lost it. undefined: nothing to add. Why it waits is the server's
 * answer: it asks the rules that match a runner, so nothing is guessed here. */
export function runnerText(d: Detail): string | undefined {
	const r = latestRound(d);
	if (d.state === 'working' && d.lease) {
		if (r?.ended_at) return `${clean(d.lease.runner)} finished round ${d.lease.round}; ingesting.`;
		return `${clean(d.lease.runner)} is working on round ${d.lease.round}.`;
	}
	if (d.decision?.apply_now && (d.waiting?.why === 'local' || d.waiting?.why === 'held')) return undefined; // aheadLines
	if (d.state === 'gating' || d.state === 'approved' || (d.state === 'queued' && d.revert_of)) return d.waiting && sentence(d.waiting.text);
	if (d.state !== 'queued') return undefined;
	let lost = '';
	if (d.last_cut) {
		const c = d.last_cut;
		lost = !c.counted && c.cut === 'released'
			? `${clean(c.runner)} took round ${c.round} but never started it; `
			: `${clean(c.runner)} ${CUT[c.cut] ?? 'lost'} round ${c.round}; `;
	}
	if (d.waiting) return lost + sentence(d.waiting.text);
	return lost ? lost + 'it will run again.' : undefined;
}

/** Where an approved request is on its way through the remote, while it is. How it
 * ended is a flag, or the Result. */
export function remoteText(d: Detail): string | undefined {
	const g = d.remote;
	if (!g) return undefined;
	if (d.decision?.apply_now && !g.main_pushed) return undefined; // aheadLines
	const detail = clean(g.detail ?? '').trim();
	if (d.state === 'approved') {
		if (g.no_ci && (g.phase === 'staged' || g.phase === 'waiting') && !g.trouble) {
			return 'Approved. On its way through the remote, which has no checks of its own.' + (detail ? ' ' + sentence(detail) : '');
		}
		if (g.phase === 'staged' && !g.trouble) return 'Approved. On its way to the remote, for CI.';
		if (g.phase === 'waiting' && !g.trouble) return 'Approved, waiting for CI.' + (detail ? ' ' + sentence(detail) : '');
		return detail ? `Approved; ${sentence(detail)}` : undefined; // behind the request that holds main
	}
	// The server's detail says "merged, push pending: <reason>" once a push has failed.
	if (d.state === 'applying' && !g.main_pushed) return detail.startsWith('merged') ? 'M' + sentence(detail).slice(1) : 'Merged. Pushing main to the remote.';
	return undefined;
}

/** A moment as the reader's clock and calendar have it. */
export const when = (at: string): string => new Date(at).toLocaleString([], { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });

/** What keeps an approved revert waiting, from the last try at the git server. */
function whyWaits(d: Detail, why: string | undefined): string {
	if (why === 'down') return 'Reef can\'t reach the git server. It keeps trying.';
	if (why === 'diverged') return 'Somebody changed main on the git server by hand.';
	if (why === 'refused') return 'The git server refuses it.';
	if (why === 'ci-red') return 'The git server\'s own checks failed on it.';
	if (why === 'ci-none') return 'The git server\'s own checks never started.';
	if (why === 'ci-running') return 'The git server\'s own checks take longer than they may, and still run.';
	if (d.state === 'applying') return 'Reef is still pushing it to the git server.';
	if (d.remote?.no_ci) return d.remote.phase === 'waiting' ? 'The git server has no checks of its own. Reef hasn\'t pushed main there yet.' : 'Reef has no answer from the git server about it yet.';
	return d.remote?.phase === 'waiting' ? 'The git server\'s own checks are still running. If it takes only commits that its checks passed, it will refuse this one until somebody lets it in.' : 'Reef has no answer from the git server about it yet.';
}

/** What a person reads before they put an approved revert on the plant ahead of its push. key names what was offered: another
 * offer asks again. undefined: there is nothing to offer. The server decides, and compares all of it at the click. */
export function applyNowOf(d: Detail): { key: string; lines: string[]; dropped?: string; blocked?: string } | undefined {
	const o = d.apply_now;
	if (!o) return undefined;
	const dropped = o.dropped && `Not applied: ${sentence(o.dropped)} Look at it again.`;
	if (o.blocked) return { key: '', lines: [], dropped, blocked: `This can't go onto the plant before the git server has it: ${sentence(o.blocked)}` };
	const starts = (o.starts ?? []).map(clean), ids = starts.length ? o.named ?? [] : o.along;
	const others = ids.filter((x) => !d.reverts?.includes(x)), undone = ids.filter((x) => d.reverts?.includes(x)), one = others.length === 1, n = d.decision?.overrode?.failed.length ?? 0;
	return {
		key: JSON.stringify(o), dropped,
		lines: [
			whyWaits(d, o.why),
			...(n ? [`${n === 1 ? '1 check' : `${n} checks`} failed on this revert, and the screens were not looked at.`] : []),
			...(starts.length ? [`${starts.join(', ')} ${starts.length === 1 ? 'doesn\'t run. It starts' : 'don\'t run. They start'} with this revert and with everything on main.`] : []),
			...(others.length ? [`${others.length > SOME ? `${others.length} other changes go along. The newest ${SOME} are ${some(others, false)}.` : `${some(others)} ${one ? 'goes' : 'go'} along.`} Not every unit runs ${one ? 'it' : 'them'} now, and all of ${one ? 'its' : 'their'} units get ${one ? 'it' : 'them'} with this revert.`] : []),
			...(undone.length ? [undone.length === 1 ? `${clean(undone[0])}, which this undoes, doesn't run on every unit now. It doesn't come back.`
				: `${undone.slice(0, -1).map(clean).join(', ')} and ${clean(undone.at(-1)!)}, which this undoes, don't run on every unit now. They don't come back.`] : []),
			'Until the git server has this revert, Reef changes nothing else on the plant.',
		],
	};
}

/** The red lines on a revert that a person put on the plant before its push, until that is through; then one plain line. */
export function aheadLines(d: Detail): { red: boolean; lines: string[] } | undefined {
	const a = d.decision?.apply_now, g = d.remote;
	if (!a) return undefined;
	const by = clean(a.by);
	if (d.state === 'approved' || (d.state === 'applying' && !a.applied_at)) {
		if (g?.main_pushed) return undefined;
		if (d.waiting?.why === 'held') return { red: false, lines: [`${by} sent this revert to the plant on ${when(a.at)}, but it isn't on its way there: ${sentence(d.waiting.text)}`] };
		return { red: true, lines: [`${by} is putting this revert on the plant before the git server has it (since ${when(a.at)}).`, ...(d.waiting ? [sentence(d.waiting.text)] : [])] };
	}
	if (!a.applied_at) return undefined;
	const away = d.apply?.elsewhere?.length ? ` ${awayText(d.apply.elsewhere)}.` : d.apply?.none_here && d.apply.unassigned?.length ? ` ${idleText(d.apply.unassigned)}` : '';
	if (d.state !== 'applying') return { red: false, lines: [`${by} ${d.apply?.ok && !away ? 'put this on' : 'sent this to'} the plant on ${when(a.applied_at)}, ${g?.main_pushed ? 'before its push to the git server was through' : 'and the git server isn\'t known to have it'}.${d.apply?.ok ? '' : ' It did not go onto every unit: the result below says which.'}${away}`] };
	if (d.again) {
		return { red: true, lines: [`${clean(d.again.by)} is putting this revert on the plant once more (since ${when(d.again.at)}).`,
			...(d.waiting ? [sentence(d.waiting.text)] : []), ...(g?.main_pushed ? [] : ['Reef changes nothing else on the plant until the git server has it.'])] };
	}
	if (g?.main_pushed) return undefined;
	const next = g?.trouble === 'diverged' && !g.at_branch ? `Somebody changed main on the git server by hand. Reef goes on by itself once main there is at a commit that Reef made. The git server doesn't have the branch that the git commands for this need (reef/${clean(d.id)}); Reef keeps trying to put it there.`
		: g?.trouble === 'diverged' ? 'Somebody changed main on the git server by hand. Somebody who may change it there has to put it back to a commit that Reef made; then Reef pushes by itself.'
		: g?.trouble === 'refused' ? `The git server refuses the push${g.detail ? `: ${sentence(clean(g.detail).replace(/^(on the plant|sent to the plant; .*? not confirmed|not on every unit), push pending: /, ''))}` : '.'} Reef keeps trying: put its token right (no restart is needed), or let it push to main there. Or start Reef with another git server, or with none.`
		: g?.trouble ? 'Reef can\'t reach the git server and keeps trying. If it is gone for good, start Reef with another one, or with none.' : 'Its push comes next.';
	return { red: true, lines: [
		d.apply?.ok && away ? `${by} sent this revert to the plant on ${when(a.applied_at)}, before the git server had it.${away}`
			: d.apply?.ok ? `The plant runs this revert, and the git server isn't known to have it. ${by} put it there on ${when(a.applied_at)}.`
			: `This revert did not go onto every unit: the result below says which. ${by} sent it there on ${when(a.applied_at)}, before the git server had it.`,
		'Reef changes nothing else on the plant until the git server has it.', next,
	] };
}

/** The red lines on any other request that a person has put on the plant once more; aheadLines has them for a revert that went ahead. */
export function againLines(d: Detail): string[] | undefined {
	if (d.state !== 'applying' || !d.again || d.decision?.apply_now?.applied_at) return undefined;
	return [`${clean(d.again.by)} is putting this ${d.revert_of ? 'revert' : 'change'} on the plant once more (since ${when(d.again.at)}).`,
		...(d.waiting ? [sentence(d.waiting.text)] : []), 'The result below is from the try before.'];
}

/** What a unit that didn't take the change runs now, under its line of the result: nothing where Reef doesn't
 * say. told: what Reef's status and its last start say of the units. */
export function runsNow(d: Detail, unit: string, told?: InstanceEvent): string | undefined {
	const u = d.apply_runs?.find((x) => x.unit === unit);
	if (!u || u.has || !d.apply?.units.some((a) => a.unit === unit && !a.ok)) return undefined;
	if (told?.start_failed?.some((s) => s.unit === unit && s.request === d.id)) return undefined;
	const what = d.revert_of ? 'revert' : 'change';
	const unwell = told?.units.find((x) => x.unit === unit)?.healthy === false;
	return u.commit ? `${clean(unit)} runs ${clean(u.commit).slice(0, 12)}, without this ${what}${unwell ? ', but isn\'t healthy' : ''}.` : `${clean(unit)} is down now.`;
}

/** What a person reads before they try again. key names the result and what the units ran: another one asks again. */
export function againOf(d: Detail): { key: string; result: number; head: string; lines: string[] } | undefined {
	const o = d.apply_again, what = d.revert_of ? 'revert' : 'change';
	if (!o) return undefined;
	return {
		key: JSON.stringify(o), result: o.result, head: `Put this ${what} on the plant once more?`,
		lines: [
			...o.units.map((u) => `${clean(u.unit)} ${u.has ? `runs this ${what}.` : u.commit ? `runs ${clean(u.commit).slice(0, 12)}, without this ${what}.` : 'is down.'}`),
			'A unit that runs it already isn\'t touched while it is well. The others are changed over or restarted, and one that can\'t run it is put back again.',
			'It is the same commit that was approved, so it isn\'t checked again.',
			...(o.ticked ? ['Values that were ticked at the approval are not put in this time.'] : []),
		],
	};
}

/** The commands that let a revert through at the git server, and what is said above them. */
export function gitFixOf(d: Detail): { say: string; commands: string } | undefined {
	if (!d.git_fix) return undefined;
	return {
		say: d.remote?.trouble === 'diverged'
			? 'Somebody who may change main on the git server can put it back. They type this in a clone of it whose \'origin\' is this git server. What was put on main stays, on a branch of its own:'
			: 'If main is protected on the git server, somebody who may change it can let this commit in. They type this in a clone of it whose \'origin\' is this git server. Merging the branch there doesn\'t do it: that makes another commit, and Reef then sees a main that was changed by hand.',
		commands: clean(d.git_fix),
	};
}

/** The same for the whole plant, above the list. The request's own id is a link. */
export const aheadNotice = (a: AheadRevert): { before: string; after: string } =>
	!a.applied_at ? { before: `${clean(a.by)} is putting the revert `, after: ` on the plant before the git server has it (since ${when(a.at)}).` }
	: a.again ? { before: `${clean(a.again.by)} is putting the revert `, after: ` on the plant once more (since ${when(a.again.at)}). Reef changes nothing else until the git server has it.` }
	: a.ok && a.elsewhere?.length ? { before: 'The revert ', after: `, which the git server isn't known to have, is not on the whole plant: ${awayText(a.elsewhere)}. Reef changes nothing else until it is pushed.` }
	: a.ok ? { before: 'The plant runs the revert ', after: `, which the git server isn't known to have. ${clean(a.by)} put it there on ${when(a.applied_at)}. Reef changes nothing else until it is pushed.` }
	: { before: 'The revert ', after: ` did not go onto every unit of the plant (${when(a.applied_at)}). Reef changes nothing else until the git server has it.` };

/** What a following instance runs, and then what is wrong, a line each. */
export function followLines(f: Follows, units: UnitStatus[] = []): { now: string; bad: string[] } {
	const heard = f.heard_at ? `The git server was last heard on ${when(f.heard_at)}.` : 'The git server hasn\'t been heard since Reef started.';
	const now = f.number ? `Obeys go-ahead number ${f.number}, which ${clean(f.builder)} signed on ${when(f.made ?? '')}: version ${clean(f.commit).slice(0, 12)}. ${heard}` : `Has no go-ahead yet. ${heard}`;
	const bad: string[] = [];
	const held = new Map((f.held?.units ?? []).map((u) => [u.unit, u.to]));
	if (f.cant_build) bad.push(`NOBODY BUILDS NOW. ${clean(f.cant_build)}`);
	if (f.waiting) bad.push(`No unit is started. ${clean(f.waiting)}`);
	if (f.not_named) bad.push('The system doesn\'t name this instance any more, so its units are stopped.');
	if (f.without_server) bad.push('Started without the git server, on the saved version. A newer one may be approved.');
	if (f.refused) bad.push(`The newest go-ahead is not obeyed, and the units run on. ${clean(f.refused)}`);
	for (const u of units) if (u.last_apply && !u.last_apply.ok && held.has(u.unit)) bad.push(`${clean(u.unit)} could not go back to ${clean(held.get(u.unit)!).slice(0, 12)}. ${u.commit ? `It runs ${clean(u.commit).slice(0, 12)}${u.healthy ? '' : ' and isn\'t healthy'}.` : 'It is down.'} ${clean(u.last_apply.error)}`.trim() + ' It is tried again when Reef starts here; or let go, and go back again.');
	else if (u.last_apply && !u.last_apply.ok) bad.push(`${clean(u.unit)} didn't take the version that is obeyed. ${!u.commit ? 'It is down, and is started again with the next go-ahead.'
		: `It runs ${clean(u.commit).slice(0, 12)}${u.healthy ? '' : ' and isn\'t healthy'}. ${u.last_apply.untouched ? 'It wasn\'t stopped, and is tried again with the next go-ahead.'
			: u.last_apply.not_tried ? 'That version wasn\'t tried this time.' : 'It isn\'t tried again before a go-ahead that names another version.'}`}`);
	if (f.trouble) bad.push(`Nothing newer can be fetched or applied now. ${clean(f.trouble)}`);
	if (f.next_try) bad.push(`Reef tries again on ${when(f.next_try)}. Until then it may not fetch what the git server has, even a newer go-ahead.`);
	if (f.reports?.trouble) bad.push(`The builder hasn't taken a report of this instance since ${f.reports.taken_at ? when(f.reports.taken_at) : 'Reef started'}. The units run on. ${clean(f.reports.trouble)}`);
	return { now, bad };
}

/** What a person has to know of a machine that was made the builder, for as long as its service starts it as one that follows. todo: nothing is built before it is done. */
export function promotedLines(p: Promoted, runners = 0): { now: string; todo?: string } {
	return {
		now: `This machine was made the builder on ${when(p.at)}, named by ${clean(p.by)}. Its service file still says --follow, and that is no fault.${p.no_ci ? ' It waits for no CI: --remote-no-ci was given.' : ''}`,
		todo: runners ? undefined : 'No runner is connected, so requests wait. The old builder\'s runner tokens don\'t work here: make new ones on this machine, with reef runner-token add.',
	};
}

const short = (c?: string): string => clean(c ?? '').slice(0, 12);
/** then: the instance is silent, so each line is of what was, also when it is read alone. */
const reportedUnit = (u: ReportedUnit, then: boolean): { text: string; bad: boolean } => {
	const n = clean(u.unit), runs = then ? 'ran' : 'runs', is = then ? 'was' : 'is';
	switch (u.state) {
		case 'runs': return { text: `${n} ${runs} the approved version`, bad: false };
		case 'unhealthy': return { text: `${n} ${runs} the approved version and ${is} not healthy`, bad: true };
		case 'other': return { text: `${n} ${runs} another version, ${short(u.commit)}${u.unknown ? ', which this builder doesn\'t have' : ''}`, bad: !!u.unknown };
		case 'refused': return { text: `${n} didn't take the approved version and ${u.commit ? `${runs} ${short(u.commit)}` : `${is} down`}`, bad: true };
		case 'extra': return { text: `It ${then ? 'said that it ran' : 'says that it runs'} ${n}, which ${u.on ? `belongs to ${clean(u.on)}` : 'isn\'t one of its units'}`, bad: true };
		case 'alone': return { text: `${n} ${runs} ${short(u.commit)}`, bad: false };
		case 'alone-unhealthy': return { text: `${n} ${runs} ${short(u.commit)} and ${is} not healthy`, bad: true };
		case 'down': return { text: `${n} ${is} down`, bad: true };
	}
	return { text: `${n}: unknown`, bad: true };
};
const REPORTED: Record<string, [now: string, then: string]> = {
	refused: ['It doesn\'t obey the newest go-ahead that it saw: its own page says why.', 'It didn\'t obey the newest go-ahead that it saw: its own page says why.'],
	waiting: ['It starts no unit and waits for a person: see its own page.', 'It started no unit and waited for a person: see its own page.'],
	trouble: ['It can\'t get or apply anything newer now: its own page says why.', 'It couldn\'t get or apply anything newer: its own page says why.'],
};
/** Minutes, in the unit that says enough. */
const span = (m: number): string => {
	const [n, what] = m < 120 ? [m, 'minute'] : m < 2880 ? [Math.round(m / 60), 'hour'] : [Math.round(m / 1440), 'day'];
	return `${n} ${what}${n === 1 ? '' : 's'}`;
};
/** What another instance reports, a line each. It is that instance's word: Reef checks none of it. bad: something for a person to look at. */
export function reportedLines(r: ReportedInstance): { text: string; bad: boolean }[] {
	const out: { text: string; bad: boolean }[] = [];
	const never = r.heard === 'never', then = r.heard !== 'now';
	if (never) out.push({ text: 'Never heard. Nothing says what it runs.', bad: false });
	else if (then) out.push({ text: `NOT HEARD SINCE ${r.at ? when(r.at) : 'REEF STARTED'}. What it reported then:`, bad: true });
	if (r.twice) out.push({ text: `Two programs ${then ? 'reported' : 'report'} as ${clean(r.name)}, so this may be of either: is there a second machine with its token?`, bad: true });
	if (r.newer) out.push({ text: 'Its reports are in a newer form than this Reef can read: update the builder.', bad: true });
	if (r.out) out.push({ text: 'The system doesn\'t name it any more, so its units should stop.', bad: false });
	if (r.unread) out.push({ text: `What was approved for it can't be read now${never ? '' : ', so what it reports is compared with nothing'}. Reef's log says why.`, bad: true });
	if (never) return out;
	if (!r.number) out.push({ text: then ? 'It had no go-ahead yet.' : 'It has no go-ahead yet.', bad: false });
	else if (r.unread) out.push({ text: `It ${then ? 'was' : 'is'} on go-ahead number ${r.number}.`, bad: false });
	else if (r.number !== r.newest) out.push({ text: `It ${then ? 'was' : 'is'} on go-ahead number ${r.number}, and the newest is ${r.newest}.`, bad: false });
	if (r.back) out.push({ text: 'It went back to an older go-ahead than it had: was the machine put back from a copy?', bad: true });
	if (r.held) out.push({ text: `${clean(r.held.by)} went back from the version ${short(r.held.left)} there on ${when(r.held.at)}. It ${then ? 'didn\'t' : 'doesn\'t'} follow approved versions until somebody lets go on its own page, or a change gives it other files.`, bad: true });
	if (r.hold_unread) out.push({ text: `It can't read whether a person holds its units, so it ${then ? 'ran' : 'runs'} nothing new until somebody lets go on its own page.`, bad: true });
	if (r.clock_off) out.push({ text: `Its clock ${then ? 'was' : 'is'} ${span(Math.abs(r.clock_off))} ${r.clock_off > 0 ? 'ahead of' : 'behind'} the builder's.`, bad: true });
	const held = REPORTED[r.state ?? ''];
	if (held) out.push({ text: held[then ? 1 : 0], bad: true });
	for (const u of r.units) { const l = reportedUnit(u, then); out.push({ text: `${l.text}.`, bad: l.bad }); }
	if (!r.units.length) out.push({ text: then ? 'It reported no unit.' : 'It reports no unit.', bad: false });
	return out;
}

const SERVER: Record<string, string> = {
	behind: 'The git server doesn\'t have it: its main is behind.',
	empty: 'The git server doesn\'t have it: it is empty.',
	diverged: 'The git server isn\'t known to have it: its main was changed by hand.',
	refused: 'The git server isn\'t known to have it: it refused Reef when Reef started.',
	down: 'The git server isn\'t known to have it: it gave no answer when Reef started.',
};
/** What has to be put right at the git server before any push of main can go through. */
const FIRST: Record<string, string> = {
	diverged: 'First its main has to be put back to a commit that Reef made. Then the',
	refused: 'First Reef\'s access to it has to be put right: its token, or what that may do. Then the',
};
const SOME = 5;
const some = (ids: string[], more = true): string => ids.slice(0, SOME).map(clean).join(', ') + (more && ids.length > SOME ? ` and ${ids.length - SOME} more` : '');

/** What the copy of a unit that started from its initial values has in it. */
const HAD: Record<string, string> = {
	'substitute-ended': 'Active substitute values',
	unshelved: 'Shelved alarms',
	'in-service': 'Alarms out of service',
	'phone-removed': 'Phones that got alarm messages',
	'io-back': 'I/O settings made on the running unit',
	'program-back': 'Program edits made on the running unit',
	either: 'Values that a person or the program had set',
	other: 'Other saved state',
	unknown: 'What is in it can\'t be listed: it can\'t be read',
};
/** What a kind of difference means once the copy is back, and when nothing was put back. */
const UNDONE: Record<string, [back: string, left: string]> = {
	'substitute-ended': ['Substitute values that were ended are active again', 'Substitute values that were ended'],
	'substitute-started': ['Substitute values set since are gone', 'Substitute values set since'],
	unshelved: ['Alarms that were unshelved are shelved again', 'Alarms that were unshelved'],
	shelved: ['Alarms shelved since are not shelved any more', 'Alarms shelved since'],
	'in-service': ['Alarms put back in service are out of service again', 'Alarms put back in service'],
	'out-of-service': ['Alarms taken out of service since are in service again', 'Alarms taken out of service since'],
	acked: ['Alarms acknowledged since are not acknowledged any more', 'Alarms acknowledged since'],
	'phone-removed': ['Phones that were removed get alarm messages again', 'Phones that were removed'],
	'phone-added': ['Phones added since get no alarm messages any more', 'Phones added since'],
	typed: ['Values that a person entered since are gone', 'Values that a person entered since'],
	'io-back': ['I/O settings made on the running unit before are active again', 'I/O settings made on the running unit before are gone'],
	io: ['I/O settings made on the running unit since are gone', 'I/O settings were made on the running unit since'],
	'program-back': ['Program edits made on the running unit before are active again', 'Program edits made on the running unit before are gone'],
	program: ['Program edits made on the running unit since are gone', 'Programs edited on the running unit since'],
	either: ['Changed since by a person or by the program, now as before', 'Changed since by a person or by the program'],
	other: ['Other saved state changed too', 'Other saved state differs too'],
	unknown: ['What this undid can\'t be listed: the saved values can\'t be read', 'What differs can\'t be listed: the saved values can\'t be read'],
};
/** What a roll-back did to what the unit had saved: a line for each thing people have to know, and the rest to fold away. */
export function undoneText(u: UnitApply): { head: string; lines: string[]; rest: string } | undefined {
	const x = u.undone;
	if (!x?.lines.length) return undefined;
	const names = (l: { names?: string[]; more?: number }) => !l.names?.length ? (l.more ? `${l.more}` : '')
		: l.names.map(clean).join(', ') + (l.more ? ` and ${l.more} more` : '');
	const rest = x.lines.find((l) => l.kind === 'rest'), initial = x.lines.some((l) => l.kind === 'from-initial');
	const others = x.lines.find((l) => l.kind === 'others-values'), own = x.lines.find((l) => l.kind === 'own-differs');
	const which = others?.names?.length ? `version ${clean(others.names[0]).slice(0, 8)}` : 'another version';
	const first = !others ? [] : [`${clean(u.unit)} runs with the values that ${which} saved, which ran after the one it went back to. They can be that version's initial values.`
		+ (own?.names?.length ? ` Different from what it had saved itself: ${names(own)}.` : own ? ' How they differ from what it had saved itself can\'t be told.' : '')
		+ ' Check its setpoints.'];
	const listed = x.lines.filter((l) => !['rest', 'from-initial', 'others-values', 'own-differs'].includes(l.kind));
	return {
		head: x.back ? `${others ? `What was saved for ${clean(u.unit)}` : `Everything that ${clean(u.unit)} had saved`} is back as it was on ${when(x.at)}, before this version started.`
			: initial ? `Nothing was put back: ${clean(u.unit)} started from its initial values. Reef keeps a copy of what it had saved on ${when(x.at)}${listed.length || rest ? '. In it:' : '.'}`
			: others && !listed.length && !rest ? `Nothing was put back for ${clean(u.unit)}.`
			: `Nothing was put back: ${clean(u.unit)} goes on with what the failed version left. What differs from the copy of ${when(x.at)}:`,
		lines: [...first, ...listed.map((l) => {
			const t = (initial ? HAD[l.kind] : UNDONE[l.kind]?.[x.back ? 0 : 1]) ?? (initial ? 'Other saved state' : 'Other changes'), n = names(l);
			return n ? `${t}: ${n}` : `${t}.`;
		})],
		rest: rest ? names(rest) : '',
	};
}
const LONG = 200;
/** What a version didn't take over of what the unit had saved, and the old values where the server gave them (by). */
export function lostText(u: UnitApply, by?: LostResponse['units'][string]): { head: string; at?: string; lines: { text: string; whole?: string }[]; end?: string } | undefined {
	const x = u.lost;
	if (!x?.lines.length) return undefined;
	const unit = clean(u.unit), has = (k: string) => x.lines.find((l) => l.kind === k);
	const count = (k: string) => (has(k)?.names?.length ?? 0) + (has(k)?.more ?? 0);
	const n = count('lost-type') + count('lost-gone');
	const anew = has('lost-aside') || has('lost-remade');
	const lines: { text: string; whole?: string }[] = [];
	for (const l of x.lines) {
		if (l.kind === 'lost-type' || l.kind === 'lost-gone') {
			const why = l.kind === 'lost-type' ? 'Its type changed.' : anew ? 'It started at its initial value.' : 'This version no longer has it, or no longer saves it.';
			for (const name of l.names ?? []) {
				const v = by?.values.find((y) => y.kind === l.kind && y.name === name);
				const was = v?.was ? clean(v.was) : '', started = v?.started ? clean(v.started) : '';
				const long = was.length > LONG || started.length > LONG;
				lines.push({ text: `${clean(name)}${was ? `: was ${clip(was, LONG)}${started ? `, started at ${clip(started, LONG)}` : ''}` : ''}. ${why}`,
					...(long ? { whole: `was ${was}${started ? `\nstarted at ${started}` : ''}` } : {}) });
			}
			if (l.more) lines.push({ text: anew ? `And ${l.more} more. They started at their initial values.` : `And ${l.more} more. ${why.replace('Its type', 'Their type').replaceAll(' it', ' them')}` });
		} else if (l.kind === 'lost-aside') lines.push({ text: 'A version that saves nothing had run before this one, and no result said so. What was saved until then was set aside.' });
		else if (l.kind === 'lost-remade') lines.push({ text: `These are the values of an earlier ${unit}, which was deleted. This one was made again with other files, so it starts from its own initial values.` });
		else if (l.kind === 'lost-substitute') {
			for (const name of l.names ?? []) lines.push({ text: `The substitute on ${clean(name)} was ended; ${clean(name)} shows its live value again.` });
			if (l.more) lines.push({ text: `${l.more} more substitutes were ended.` });
		} else if (l.kind === 'lost-some') lines.push({ text: `Some ${n ? 'other ' : ''}values were not taken over. Reef can't say which.` });
		else if (l.kind === 'lost-no-store' || l.kind === 'lost-no-store-unsure') lines.push({ text: 'This version saves nothing that Reef keeps: its nautilus.yaml has no retain: section, or one that names another file than retain.json.' });
		else if (l.kind === 'lost-not-compared') lines.push({ text: 'Reef couldn\'t check whether this version still has every value that was saved.' });
		else if (l.kind === 'lost-before') {
			const names = [...(l.names ?? []).map(clean), ...(l.more ? [`${l.more} more`] : [])].join(', ');
			lines.push({ text: `The version before this one hadn't taken over everything that was saved${names ? `: ${names}` : ''}. Its result said so, and Reef was started again since.` });
		} else if (l.kind === 'lost-not-back') lines.push({ text: `Reef was stopped while it put back what ${unit} had saved before a version that failed. It could not finish that: the copy is damaged or can't be read, or the values could not be written. Check the setpoints of ${unit}.` });
		else if (l.kind === 'lost-untold') lines.push({ text: `Reef couldn't tell whether what was saved is from an earlier ${unit} that was deleted, or couldn't set it aside. So ${unit} runs with what was saved before, which can be that earlier unit's. The card may have said that it starts from its initial values. Check its setpoints.` });
	}
	if (n && by?.why === 'sign-in') lines.push({ text: `The old values aren't shown here, because ${unit} asks for a sign-in of its own.` });
	if (n && by?.why === 'no-word') lines.push({ text: `The old values aren't shown while ${unit} doesn't answer.` });
	return {
		head: has('lost-all') ? `Nothing that ${unit} had saved was taken over: the file can't be read.`
			: n ? `${n} saved ${n === 1 ? 'value was' : 'values were'} not taken over by ${unit}.`
			: has('lost-some') ? `Not every saved value was taken over by ${unit}.`
			: has('lost-substitute') ? `Not everything that ${unit} had saved was taken over.` : has('lost-untold') ? `${unit} may run with the values of an earlier ${unit}.` : has('lost-before') ? `Not everything that ${unit} had saved before is there.` : has('lost-not-back') ? `What ${unit} had saved before a version that failed could not be put back.` : `Saved values of ${unit}`,
		at: n && x.at && !x.at.startsWith('0001') ? `${n === 1 ? 'It was' : 'They were'} saved before this version started, ${when(x.at)}.` : undefined,
		lines,
		end: has('lost-no-store') ? 'Reef keeps what was saved. Reverting this change may not bring it back by itself: the card of the revert says whether the unit then starts from its initial values, and offers the old ones to tick.'
			: has('lost-no-store-unsure') ? undefined
			: has('lost-remade') ? 'Reef keeps them in a copy. If this unit needs one of them after all, enter it.'
			: n || has('lost-some') || has('lost-all') ? n ? 'Reverting the change does not bring them back by itself: its card says which ones can be ticked to be put back. Or enter them again.' : 'Reverting the change does not bring them back. If they still matter, enter them again.' : undefined,
	};
}

/** What approving a request also puts on a unit that didn't take it: the words around the links to the requests, at most SOME of them, and how many more there are. */
export function alsoText(a: AlsoPut): { pre: string; items: { word: string; id: string }[]; more: number; post: string } {
	const items = a.requests.slice(0, SOME).map((r) => ({ word: r.revert ? 'the revert ' : 'the change ', id: r.id }));
	return { pre: 'Approving this also puts ', items, more: a.requests.length - items.length,
		post: ` on ${clean(a.unit)}, which didn't take ${a.requests.length === 1 ? 'it' : 'them'}.` };
}

/** Why Reef has no answer, after "Reef couldn't check what this does to the saved values of lift". */
const NOT_CHECKED: Record<string, string> = {
	moved: ': this change was made on another version of the unit than the one that runs now, or main has a change to it that isn\'t running. Reef can check once the unit runs what main has and this change was made on that',
	along: ': approving this also applies another change to it, which main has and the unit doesn\'t run. That can be one that failed and was put back',
	unread: ': the file that they are saved in can\'t be read',
	ended: ': naut ended before it had loaded them',
	'no-save': ': naut took too long',
	'not-loaded': ': with this change naut doesn\'t start from the unit\'s saved values',
};
/** What approving a change would do to what a unit has saved. mild: nothing is lost. */
export function savedText(c: SavedCheck, by?: LostResponse['units'][string], named = false): { head: string; at?: string; lines: { text: string; whole?: string }[]; end?: string; mild: boolean; left: boolean } {
	const unit = clean(c.unit), of = unit ? `the saved values of ${unit}` : 'the saved values';
	const at = c.at && !c.at.startsWith('0001') ? when(c.at) : '';
	if (c.why === 'over-cap') return { head: `${cap(of)} are over 16 MiB, so no copy of them can be made: Reef won't restart ${unit || 'the unit'} for this change, unless it already fails its health check.`, lines: [], end: 'If you approve it, restarting Reef applies it, and the unit then starts from the copy that the front page names, or from its initial values if there is none. Write down the values that matter first.', mild: false, left: true };
	if (c.why === 'checking') return { head: `Reef hasn't checked yet what this does to ${of}.`, lines: [], mild: true, left: false };
	const written = c.written && !c.written.startsWith('0001') ? when(c.written) : '';
	if (c.why === 'remade' && c.runs) return { head: `${unit} starts from its initial values if you approve this.`, lines: [{ text: `The ${unit} that runs here was deleted on main, and made again there with other files. So this is another unit, and Reef sets aside what the one that runs has saved, in a copy.` }], mild: false, left: false };
	if (c.why === 'remade') return { head: `${unit} starts from its initial values if you approve this.`, lines: [{ text: `What is saved under that name${written ? `, last written ${written},` : ''} is from an earlier ${unit}, which was deleted. This one has other files, so Reef sets those values aside, in a copy.` }], mild: false, left: false };
	if (c.why === 'down') return { head: `Reef couldn't check what this does to ${of}: it isn't running. What it has saved${written ? `, last written ${written},` : ''} is loaded when it starts.`, lines: [], end: 'Write down the values that matter before you approve.', mild: false, left: true };
	if (c.why) return { head: `Reef couldn't check what this does to ${of}${c.why === 'along' && named ? NOT_CHECKED.along.split('. ')[0] : NOT_CHECKED[c.why] ?? ''}.`, lines: [], end: 'Write down the values that matter before you approve.', mild: false, left: true };
	if (c.fresh) return { head: `${unit} starts from its initial values if you approve this.`, lines: [{ text: 'What it runs with now is saved nowhere: the version that runs has no place for it. This change gives it one.' }], end: 'Write down the values that matter before you approve, and enter them again after it.', mild: false, left: false };
	const all = c.lines ?? [], has = (k: string) => all.some((l) => l.kind === k);
	if (!all.length) return { head: `The saved values of ${unit} fit this change${at ? ` (checked ${at})` : ''}.`, lines: [], mild: true, left: true };
	const lines: { text: string; whole?: string }[] = [];
	let n = 0;
	for (const l of all) {
		if (l.kind === 'lost-type' || l.kind === 'lost-gone') {
			const type = l.kind === 'lost-type';
			n += (l.names?.length ?? 0) + (l.more ?? 0);
			for (const name of l.names ?? []) {
				const v = by?.values.find((y) => y.kind === l.kind && y.name === name);
				const was = v?.was ? clean(v.was) : '', started = v?.started ? clean(v.started) : '';
				const long = was.length > LONG || started.length > LONG;
				lines.push({ text: `${clean(name)}${was ? `: ${clip(was, LONG)} now${started ? `, would start at ${clip(started, LONG)}` : ''}` : ''}. ${type ? 'Its type changes.' : 'The change removes it, or no longer saves it.'}`,
					...(long ? { whole: `now ${was}${started ? `\nwould start at ${started}` : ''}` } : {}) });
			}
			if (l.more) lines.push({ text: `And ${l.more} more. ${type ? 'Their type changes.' : 'The change removes them, or no longer saves them.'}` });
		}
	}
	if (has('lost-some')) lines.push({ text: `Some ${n ? 'other ' : ''}values would be lost. Reef can't say which.` });
	if (has('lost-no-store') || has('lost-no-store-unsure')) lines.push({ text: 'With this change the unit saves nothing that Reef keeps: its nautilus.yaml has no retain: section, or one that names another file than retain.json.' });
	if (n && by?.why === 'sign-in') lines.push({ text: `The values aren't shown here, because ${unit} asks for a sign-in of its own.` });
	if (n && by?.why === 'no-word') lines.push({ text: `The values aren't shown while ${unit} doesn't answer.` });
	return {
		head: n ? `Approving this loses ${n} saved ${n === 1 ? 'value' : 'values'} of ${unit}.` : `Approving this loses saved values of ${unit}.`,
		at: at ? `Checked with what ${unit} had saved, ${at}.` : undefined,
		lines,
		end: has('lost-no-store') ? 'Reef keeps what was saved. Reverting this change may not bring it back by itself: the card of the revert says whether the unit then starts from its initial values, and offers the old ones to tick.'
			: has('lost-no-store-unsure') ? undefined
			: 'A revert does not bring them back by itself: its card offers the old values to tick where it can. Write them down if they still matter.',
		mild: false, left: true,
	};
}
/** A line of the card that can have a box: tick is what an approval sends for it, key the name that it is about, put and label the box's words. */
export interface TickLine { text: string; whole?: string; cut?: boolean; key?: string; tick?: string; put?: string; label?: string }
/** Saved values that win over the initial values of a change: before the approval, in the result, or as it was said at the
 * approval. by has the values where the server gave them. The result is from the start: a value may have moved since. */
export function staysText(name: string, all: UndoneLine[] | undefined, said: 'before' | 'after' | 'then', by?: LostResponse['units'][string], at?: string): { head: string; lines: TickLine[]; end?: string } | undefined {
	const count = (ls: UndoneLine[]) => ls.reduce((k, l) => k + (l.names?.length ?? 0) + (l.more ?? 0), 0);
	const n = count(all ?? []), one = n === 1, after = said === 'after', unsure = count((all ?? []).filter((l) => l.kind === 'stays-unsure'));
	if (!all || !n) return undefined;
	const unit = clean(name), stays = after ? 'stayed' : 'stays';
	const lines: TickLine[] = [];
	let boxes = 0;
	for (const l of all) {
		const open = l.kind === 'stays-unsure', other = l.kind === 'stays-other';
		for (const x of l.names ?? []) {
			// The values are from another moment than the names: one that a person has written since isn't the old initial one any more.
			const v = by?.values.find((y) => (y.kind === l.kind || !open && !other && (y.kind === 'stays' || y.kind === 'stays-init')) && y.name === x);
			const was = v?.was ? clean(v.was) : '', init = v?.started ? clean(v.started) : '', old = (v?.kind ?? l.kind) === 'stays-init';
			const tick = said === 'before' ? v?.tick : undefined;
			if (tick) boxes++;
			lines.push({ ...(v?.what ? { key: backKey(name, { what: v.what, name: x }) } : {}), ...(tick ? { tick, put: init.length > 40 ? 'Start with the new initial value' : `Start with ${init}`, label: `Start ${clean(x)} with its new initial value` } : {}),
				text: other ? `${clean(x)} ${after ? "didn't" : "doesn't"} take its new initial value.`
				: open ? (was && init ? `${clean(x)} starts at ${clip(was, LONG)}. The initial value is ${clip(init, LONG)}.` : `${clean(x)} starts at its saved value.`)
				: was && init ? `${clean(x)} ${stays} at ${clip(was, LONG)}${old ? ', still the old initial value' : ''}. The new initial value is ${clip(init, LONG)}.`
				: `${clean(x)} ${stays} at ${old ? 'the old initial value' : 'its saved value'}.`,
				...(!other && (was.length > LONG || init.length > LONG) ? { whole: `saved ${was}\n${open ? '' : 'new '}initial value ${init}` } : {}) });
		}
		const sole = l.more === 1, old = l.kind === 'stays-init';
		if (l.more) lines.push({ text: `And ${l.more} more ${other ? `${after ? "didn't" : sole ? "doesn't" : "don't"} take ${sole ? 'its new initial value' : 'their new initial values'}`
			: `${open ? (sole ? 'starts' : 'start') : after ? 'stayed' : sole ? 'stays' : 'stay'} at ${old ? 'the old initial value' : sole ? 'its saved value' : 'their saved values'}`}.` });
	}
	if (unsure) lines.push({ text: `Reef couldn't find out ${unsure === 1 ? `whether ${n > unsure ? 'the last' : 'this'} initial value is` : `which of ${n > unsure ? 'the last' : 'these'} ${unsure} initial values are`} new.` });
	if (said !== 'then' && by?.why === 'sign-in') lines.push({ text: `The values aren't shown here, because ${unit} asks for a sign-in of its own.` });
	if (said !== 'then' && by?.why === 'no-word') lines.push({ text: `The values aren't shown while ${unit} doesn't answer.` });
	const what = `${n} new initial ${one ? 'value' : 'values'}`, saved = one ? 'the saved value' : 'the saved values';
	const wins = `${unit} starts with ${n} saved ${one ? 'value' : 'values'} and not with the initial ${one ? 'value' : 'values'} of the new version.`;
	const then = `Said before the approval${at && !at.startsWith('0001') ? `, ${when(at)}` : ''}: `;
	return {
		head: unsure ? (said === 'then' ? then : '') + wins
			: said === 'before' ? `With this change, ${what} won't take effect on ${unit}: it starts with ${saved}${!boxes ? '' : one ? ', unless you tick it' : ', except what you tick'}.`
			: after ? `With this change, ${what} did not take effect on ${unit}: it started with ${saved}.`
			: `${then}with this change, ${what} won't take effect on ${unit}, which starts with ${saved}.`,
		lines,
		end: said === 'then' || boxes && boxes === n ? undefined : boxes ? `If ${unit} should run with a new value that has no box, enter it at the unit after the change is applied.` : `If ${unit} should run with ${one ? `the ${unsure ? 'initial' : 'new'} value` : `${unsure ? 'an initial' : 'a new'} value`}, enter it at the unit${after ? '' : ' after the change is applied'}.`,
	};
}
/** What the card said at the approval, for the units whose result doesn't say it, without the names that the approval was to put
 * another value in for: those don't stay, and the result says what became of them. */
export function staysSaid(d: Pick<Detail, 'stays' | 'apply'>, toPut: Record<string, string[]>, toSet: Record<string, string[]> = {}): NonNullable<Detail['stays']> {
	return (d.stays ?? []).flatMap((x) => {
		const u = d.apply?.units.find((y) => y.unit === x.unit);
		if (u?.stays) return [];
		const put = new Set([...(toPut[x.unit] ?? []), ...(toSet[x.unit] ?? []), ...[...(u?.put_back ?? []), ...(u?.set_init ?? [])].flatMap((l) => l.names ?? [])]);
		return [{ ...x, lines: x.lines.map((l) => ({ ...l, names: (l.names ?? []).filter((n) => !put.has(n)) })).filter((l) => l.names.length || l.more) }];
	});
}
/** One lost name, however its unit's list changes. It can have several old values, and at most one of them is ticked. */
export const backKey = (unit: string, v: { what: string; name: string }): string => JSON.stringify([unit, v.what, v.name]);
export interface Unticked { unit: string; name: string }
/** All that the card has listed by name, of what a unit lost and of new initial values. */
type Listed = Record<string, { values: { what?: string; name: string; tick?: string }[] }>;
const listed = (...from: Listed[]) => from.flatMap((x) => Object.entries(x).flatMap(([u, y]) => y.values.filter((v) => v.what).map((v) => ({ key: backKey(u, { what: v.what!, name: v.name }), tick: v.tick }))));
/** What stays ticked once the server's lists are these: a tick stands for the values as they were shown. */
export function keepTicks(back: Record<string, string>, ...from: Listed[]): { back: Record<string, string>; gone: Record<string, Unticked> } {
	const now = new Set(listed(...from).filter((v) => v.tick).map((v) => v.key + v.tick)); // a name can have several
	const kept: Record<string, string> = {}, gone: Record<string, Unticked> = {};
	for (const [k, t] of Object.entries(back)) {
		if (now.has(k + t)) kept[k] = t;
		else { const [unit, , name] = JSON.parse(k) as string[]; gone[k] = { unit, name }; }
	}
	return { back: kept, gone };
}
/** Why a box that was ticked isn't any more. */
export const untickedText = (l: { tick?: string }): string => l.tick ? 'This changed since you ticked it, so it isn\'t ticked any more. Look at it again.' : 'This can\'t be ticked now, so it isn\'t ticked any more.';
/** Those that were unticked and that no list shows any more. */
export const untickedElsewhere = (gone: Record<string, Unticked>, ...from: Listed[]): string[] => {
	const shown = new Set(listed(...from).map((v) => v.key));
	return Object.entries(gone).filter(([k]) => !shown.has(k)).map(([, g]) => `${clean(g.name)} of ${clean(g.unit)} isn't listed here now, so it isn't ticked any more.`);
};
const PUT_BACK: Record<string, string> = {
	'put-back': 'Put back, as ticked at the approval',
	'put-changed': 'Not put back, because the value changed after the approval',
	'put-range': 'Not put back, because the old value is outside the range that this version gives it',
	'put-unread': 'Not put back, because Reef couldn\'t read which range this version gives it',
	'put-no-copy': 'Not put back, because no copy of the saved values could be made first',
	'put-failed': 'Not put back, because the saved values couldn\'t be written',
	'put-no-start': 'Not put back, because the unit wasn\'t started with this revert',
	'put-undone': 'Put back, and undone again when the unit went back to what it ran before',
	'put-left': 'Put back for this revert, which failed. The unit goes on with what that left, and its version may not take over',
	'put-refused': 'Put back, but this version didn\'t take it over',
};
const SET_INIT: Record<string, string> = {
	'put-init': 'Started with the new initial value, as ticked at the approval',
	'put-changed': 'Not started with the new initial value, because the saved one changed after the approval. The saved value stays',
	'put-moved': 'Not started with the new initial value, because another change to the unit\'s files came first. The saved value stays',
	'put-range': 'Not started with the new initial value, because it is outside the range that this version gives it. The saved value stays',
	'put-unread': 'Not started with the new initial value, because Reef couldn\'t read which range this version gives it. The saved value stays',
	'put-no-copy': 'Not started with the new initial value, because no copy of the saved values could be made first. The saved value stays',
	'put-failed': 'Not started with the new initial value, because the saved values couldn\'t be changed',
	'put-no-start': 'Not started with the new initial value, because the unit wasn\'t started with this change',
	'put-undone': 'Started with the new initial value. The saved one is back since the unit went back to what it ran before',
	'put-left': 'Started with the new initial value for this change, which failed. The unit goes on with what that left',
	'put-refused': 'To start with the new initial value, but this version didn\'t take it over',
};
const becameLines = (ls: UndoneLine[] | undefined, words: Record<string, string>, unknown: string): string[] => (ls ?? []).map((l) =>
	`${words[l.kind] ?? unknown}: ${(l.names ?? []).map(clean).join(', ')}${l.more ? ` and ${l.more} more` : ''}.`);
/** What became of the new initial values that an approval had a unit start with, a line for each kind. */
export const setInitLines = (u: UnitApply): string[] => becameLines(u.set_init, SET_INIT, 'To start with the new initial value, and Reef can\'t say what became of it');
/** What became of the old values that a revert's approval was to put back, a line for each kind. */
export const putBackLines = (u: UnitApply): string[] => becameLines(u.put_back, PUT_BACK, 'To be put back, and Reef can\'t say what became of it');

const rangeText = (r: { min?: number; max?: number; none?: boolean }): string => r.none ? 'no number is in it' : r.min === undefined ? `at most ${r.max}` : r.max === undefined ? `at least ${r.min}` : `${r.min} to ${r.max}`;
/** On a revert: what the change that it reverts lost of what a unit had saved. It only comes back if a person ticks it. */
export function revertedText(name: string, x: RevertedUnit, many = false): { head: string; at?: string; lines: TickLine[]; end?: string } {
	const unit = clean(name), of = unit ? `saved values of ${unit}` : 'saved values';
	const change = many ? 'the changes that this reverts' : 'the change that this reverts', Change = 'T' + change.slice(1), n = x.values.length + (x.more ?? 0);
	if (x.why === 'trouble') return { head: `Reef couldn't look up which ${of} ${change} lost.`, lines: [] };
	if (x.why === 'unread') return { head: `Reef can't say which ${of} ${change} lost and are still missing: what is saved now can't be read.`, lines: [] };
	if (x.why === 'gone') return { head: `${Change} lost ${of}. Reef doesn't have them any more, and the revert doesn't bring them back.`, lines: [] };
	if (!n) return { head: `${Change} may have lost ${of}. Reef can't say which.`, lines: [] };
	const boxes = x.values.filter((v) => v.tick).length;
	const lines: TickLine[] = x.values.map((v) => {
		const was = v.was ? clean(v.was) : '', now = v.now ? clean(v.now) : '';
		if (!was) return { text: `${clean(v.name)}.` };
		const unsaid = v.now_why === 'old-list' ? 'Reef can\'t tell what is saved now, because an older Reef made this list.'
			: v.now_why ? `What is saved now isn't shown while ${unit} doesn't answer.` : '';
		const before = v.before ? ` before “${clip(clean(v.before), 80)}”` : '';
		return { text: unsaid ? `${clean(v.name)}: was ${clip(was, LONG)}${before}. ${unsaid}` : `${clean(v.name)}: ${now ? `${clip(now, LONG)} saved now` : 'nothing saved now'}, was ${clip(was, LONG)}${before}.${v.range ? ` The old value is outside the range that this revert gives it (${rangeText(v.range)}), so it can't be put back, or entered again after the revert.` : v.unfit ? ' This revert doesn\'t take the old value.' : ''}`,
			key: backKey(name, v), ...(v.tick ? { tick: v.tick, put: was.length > 40 ? 'Put the old value back' : `Put ${was} back`, label: `Put the old value of ${clean(v.name)}${before} back` } : {}),
			...(was.length > LONG || now.length > LONG ? { whole: `was ${was}${unsaid ? '' : `\n${now ? `now ${now}` : 'nothing saved now'}`}`, ...(v.cut ? { cut: true } : {}) } : {}) };
	});
	const unsaved = x.fresh || !x.why && x.values.every((v) => !v.now && !v.now_why); // nothing stays as it is then
	const boxed = x.values.filter((v) => v.tick).map((v) => backKey(name, v));
	if (new Set(boxed).size < boxed.length) lines.push({ text: 'Of a name with several old values only one can be put back: ticking one unticks the other.' });
	if (x.more) lines.push({ text: `And ${x.more} more, not shown here.` });
	if (x.some) lines.push({ text: 'It may have lost others. Reef can\'t say which.' });
	if (x.why === 'sign-in') lines.push({ text: `The values aren't shown here, because ${unit} asks for a sign-in of its own.` });
	if (x.why === 'no-word') lines.push({ text: `The values aren't shown while ${unit} doesn't answer.` });
	if (x.put_why === 'checking') lines.push({ text: 'Reef is still checking which old values this revert takes. Those can then be ticked here to be put back.' });
	if (x.put_why === 'unchecked') lines.push({ text: 'Reef couldn\'t check which old values this revert takes, so none can be ticked here to be put back.' });
	// What can be entered again: not what is outside its range. shown is what the card gives of that.
	const barred = x.values.filter((v) => v.range).length, rest = n - boxes - barred, shown = rest - (x.more ?? 0), them = shown === 1 ? 'it' : 'them', matter = shown === 1 ? 'it still matters' : 'they still matter';
	const others = `the other old ${shown === 1 ? 'value' : 'values'}`, part = !!x.more || x.values.some((v) => v.cut);
	return {
		head: boxes ? `${Change} lost ${n} saved ${n === 1 ? 'value' : 'values'} of ${unit}. ${unsaved ? `Without a tick ${unit} starts from its initial ${n === 1 ? 'value' : 'values'}, not from ${n === 1 ? 'the old one' : 'these old ones'}.` : n === 1 ? 'It stays as it is now unless you tick it.' : 'They stay as they are now unless you tick them.'}`
			: `${Change} lost ${n} saved ${n === 1 ? 'value' : 'values'} of ${unit}, and the revert doesn't bring ${n === 1 ? 'it' : 'them'} back.`,
		at: x.at && !x.at.startsWith('0001') ? `The old ${n === 1 ? 'value is' : 'values are'} from ${when(x.at)}, before ${many ? 'one of those changes' : 'that change'} started.` : undefined,
		lines,
		end: x.why || !rest ? undefined
			: boxes ? [part ? 'Not every old value can be ticked or shown in full.' : '', !barred ? 'Write down what has no box before you approve if it still matters, and enter it again after the revert.'
				: shown ? `Write down ${others} without a box before you approve if ${matter}, and enter ${them} again after the revert.` : ''].filter(Boolean).join(' ')
			: part ? (!barred ? 'Write down what is shown here before you approve if it still matters, and enter it again after the revert. '
				: shown ? `Write down ${others} shown here before you approve if ${matter}, and enter ${them} again after the revert. ` : '') + 'The rest isn\'t shown.'
			: `Write ${barred ? others : them} down before you approve if ${matter}, and enter ${them} again after the revert.`,
	};
}
export const SAVED_LEFT_OUT = 'Substitutes, shelved and acknowledged alarms, edits made on the running unit, and I/O settings are not checked. A value can still change before you approve, and one that fits can mean something else in the new version. A new initial value of a program\'s own variable is not checked either: a saved value wins over it.';
export const NO_COPY = 'It was started although no copy of its saved values could be made. A value that didn\'t fit is lost. Is the disk full?';

/** A running unit whose saved values aren't copied: said while what was set can still be written down. */
export function notCopied(n: NotCopied): string {
	if (n.why === 'damaged') {
		const kept = n.copy ? `the last good copy, written ${new Date(n.copy).toLocaleString()},` : 'the last good copy';
		return `The file with its saved values is damaged, so it isn't copied. Reef keeps ${kept} and uses it at the next start. Setting any value at the unit makes naut write a whole file again.`;
	}
	const why = n.why === 'too_big' ? 'Its saved values are over 16 MiB, so no copy of them is made.' : 'Its saved values could not be copied. Is the disk full? The log says why.';
	const from = n.copy ? `the copy written ${new Date(n.copy).toLocaleString()}` : 'its initial values, as there is no copy';
	const start = n.unread ? 'The copy made before can\'t be read now, so what it would start from after a stop or a restart of Reef isn\'t known.' : `If it stops or Reef restarts, it starts from ${from}.`;
	return `${why} ${start} Write down what matters of what was set since.`;
}

/** What a running unit reads of others and doesn't get, one line for each reason, and for each owner whose tags are named.
 * bad: what it shows of them is wrong, and nothing in the unit tells. Its own logic goes on all the same. */
export function linkLines(unit: string, faults: LinkFault[]): { text: string; bad: boolean }[] {
	const by = new Map<string, LinkFault[]>();
	for (const f of faults) {
		const k = f.tags?.length ? `${f.why} ${f.from}` : f.why;
		by.set(k, [...(by.get(k) ?? []), f]);
	}
	return [...by.values()].map((fs) => ({ text: linkLine(unit, fs), bad: fs[0].why === 'unfit' }));
}
/** How a person has one unit started again: Reef has no button for it. */
const startAgain = (unit: string): string => `file a request that adds a comment to units/${unit}/links.yaml: that restarts ${unit}. Restarting reef serve does it too, and restarts every unit here.`;
function linkLine(unit: string, faults: LinkFault[]): string {
	const why = faults[0].why, from = faults.map((f) => clean(f.from)), of = from.join(', ');
	const tags = (faults[0].tags ?? []).map(clean).join(', ') + (faults[0].more ? ` and ${faults[0].more} more` : '');
	const it = from.length > 1 ? 'them' : 'it';
	if (why === 'unfit') return `${clean(unit)} shows wrong values of ${of}: zero or old ones, and nothing marks them as wrong. ${of} changed while ${clean(unit)} ran, and doesn't have ${tags || 'what is read'} any more, or has another type there. File a request that mends one of the two. To have the link cut until then, ${startAgain(clean(unit))}`;
	if (why === 'cut') return `${clean(unit)} gets no values of ${of}: Reef cut the link, because ${of} doesn't have ${tags || 'what is read'}, or has another type there. A request has to mend it.`;
	if (why === 'cut_fits') return `${clean(unit)} gets no values of ${of}: the link was cut when ${clean(unit)} started. What runs now fits again. To link ${it}, ${startAgain(clean(unit))}`;
	if (why === 'uncompared') return `${clean(unit)} gets no values of ${of}: Reef cut the link, because the tags of ${of} couldn't be compared when ${clean(unit)} started. Look at the log of ${of}. Once ${from.length > 1 ? 'they run' : 'it runs'} well, ${startAgain(clean(unit))}`;
	if (why === 'unread') return `${clean(unit)} gets no values of other units: its links_manifest.yaml can't be read. Run reef links in its tree and commit what it makes.`;
	if (why === 'versions') return `${clean(unit)} reads tags of ${of}, and they run different versions. A tag that one version has and the other doesn't, or has with another type, reads wrong or not at all.`;
	const reason = {
		no_broker: 'no broker is set. Start Reef with --link-broker',
		old_naut: `naut is too old for links, or doesn't say which one it is. Links need ${clean(faults.find((f) => f.needs)?.needs ?? 'a newer naut')}`,
		broker_down: 'the broker isn\'t there. Start it: the units connect again by themselves',
		broker_silent: 'the broker takes connections and doesn\'t answer. Restart it: the units connect again by themselves',
		not_running: `${of} ${from.length > 1 ? 'don\'t' : 'doesn\'t'} run here`,
		not_heard: `the broker answers, and ${of} ${from.length > 1 ? 'don\'t' : 'doesn\'t'} publish. If this stays, look at the log of ${of}`,
	}[why] ?? 'Reef can\'t say why here';
	return `${clean(unit)} gets no values of ${of}: ${reason}.`;
}

const cap = (t: string): string => t.charAt(0).toUpperCase() + t.slice(1);

/** A run that ended with its saved values not copied: what the unit went on with, and where the rest is.
 * Before the unit has started again there is nothing to say of what it went on with. */
export function keptValues(k: KeptValues): string {
	const from = k.copy ? `the copy written ${new Date(k.copy).toLocaleString()}` : k.unread ? 'a copy that Reef could not look at' : 'its initial values';
	const file = clean(k.file);
	const size = k.size < 1e6 ? `${Math.ceil(k.size / 1e3)} kB` : `${(k.size / 1e6).toFixed(1)} MB`;
	const stays = k.replaceable
		? 'If this happens again, Reef may put the newer file in its place: copy it elsewhere if you need it.'
		: 'It stays until somebody deletes it.';
	const then = k.started ? `, and its next start was on ${from}` : '';
	return `Reef could not copy its saved values at the end of a run (noted ${new Date(k.at).toLocaleString()})${then}. What it had saved is in ${file} in the state folder (${size}). ${stays} Delete the folder ${file.split('/').slice(0, 2).join('/')} once you have what you need.`;
}

/** What a unit's part of an apply came to. */
export const unitOutcome = (u: UnitApply): string => (u.ok ? 'ok' : 'failed')
	+ (u.untouched ? ', it was not stopped and runs the previous commit' : u.not_tried && u.rolled_back ? ', it was not started on this and runs the previous commit' : u.rolled_back ? ', rolled back to the previous commit' : '');

/** A unit's line under its name: one the apply did nothing to says so; a failure keeps its action and outcome. */
export const unitSaid = (u: UnitApply): string => (u.action === 'none' && u.ok ? 'unchanged' : `${u.action}: ${unitOutcome(u)}`);

/** Names the units that another instance runs: nothing here says what they run. */
export const awayText = (e: Elsewhere[]): string =>
	`${e.map((x) => (x.removed ? `${clean(x.unit)} (removed from ${clean(x.on)})` : `${clean(x.unit)} on ${clean(x.on)}`)).join(', ')} not confirmed`;

/** Names the units of a change that nothing runs. */
const idleText = (units: string[]): string => `No instance ran ${units.map(clean).join(', ')} when this was merged.`;

/** In place of "not confirmed", while each instance says now that it runs the change and is well. Its word: never "applied". */
export const reportedText = (on: string[]): string => `reported running on ${on.length < 3 ? on.map(clean).join(' and ') : `${on.length} instances`}`;
/** A request's state in the list and on its card, given the words for it. */
export const reportedState = (r: { state: string; reported_on?: string[] }, words: string): string =>
	r.state === 'unconfirmed' && r.reported_on?.length ? reportedText(r.reported_on).replace(/^r/, 'R') : words;

const HELD: Record<string, string> = {
	refused: 'It doesn\'t obey the newest go-ahead that it saw', waiting: 'It waits for a person', trouble: 'It can\'t get or apply anything newer now',
};
/** What each instance says of the change to its units, a line each. "Or a newer version": what came later may have changed it again. */
export function changeLines(d: Detail): { text: string; bad: boolean }[] {
	const what = d.revert_of ? 'revert' : 'change';
	return (d.reported ?? []).map((r) => {
		const u = clean(r.unit), on = clean(r.on), c = clean(r.commit ?? '').slice(0, 12);
		if (r.newer) return { text: `${on}'s last report is in a form that this Reef can't read, so nothing says what ${u} runs: update the builder.`, bad: true };
		if (r.heard === 'never') return { text: `${on} has never reported, so nothing says what ${u} runs.`, bad: false };
		const then = r.heard !== 'now', runs = then ? 'ran' : 'runs', is = then ? 'was' : 'is';
		const [say, bad] = ((): [string, boolean] => {
			switch (r.state) {
				case 'runs': return [`${u} ${runs} this ${what} or a newer version`, false];
				case 'unhealthy': return [`${u} ${runs} this ${what} or a newer version and ${is} not healthy`, true];
				case 'refused': return [`${u} didn't take this ${what}, or a newer version with it, and ${c ? `${runs} ${c}` : `${is} down`}. The reason is on ${on}'s own page`, true];
				case 'without': return [c ? `${u} ${runs} ${c}, without this ${what}` : `${u} ${then ? 'didn\'t' : 'doesn\'t'} run, and ${on} ${then ? 'wasn\'t' : 'isn\'t'} on the newest go-ahead`, false];
				case 'unknown': return [`${u} ${runs} ${c}, and this builder can't tell whether that has this ${what}`, true];
				case 'down': return [`${u} ${is} down`, true];
				case 'still': return [`${u} still ${runs}, which this ${what} takes off ${on}`, false];
				case 'gone': return [`${u} ${then ? 'wasn\'t' : 'isn\'t'} there any more`, false];
			}
			return [`nothing that this page can read of ${u}`, true];
		})();
		const more = (HELD[r.held ?? ''] && !then ? ` ${HELD[r.held!]}: see ${on}'s own page.` : '') + (r.twice ? ` Two programs report as ${on}, so this may be of either.` : '');
		return then ? { text: `Not heard from ${on} since ${r.at ? when(r.at) : 'Reef started'}. It reported then: ${say}.${more}`, bad: true }
			: { text: `${on} reports${r.at ? ` (${when(r.at)})` : ''}: ${say}.${more}`, bad: bad || !!r.twice || r.held === 'refused' || r.held === 'waiting' };
	});
}

/** The first line of the result. "Applied" is said only of what runs here, and "every unit" only if the change has none that nothing runs.
 * With shown "unconfirmed" and nothing tried here, the push ended after other instances were told of the change: until main is there too,
 * the server's words are the first line. */
export function resultHead(a: Apply, shown?: string, g?: RemoteGate, on?: string[]): { tone: 'ok' | 'bad' | 'notice'; text: string; whole?: boolean } {
	const idle = a.unassigned?.length ? idleText(a.unassigned) : '';
	const and = (t: string) => (idle ? `${t} ${idle}` : t);
	const away = a.elsewhere?.length ? (on?.length ? reportedText(on) : awayText(a.elsewhere)) : '';
	if (shown === 'unconfirmed' && !a.ok && a.elsewhere?.length) {
		return g?.detail && !g.main_pushed ? { tone: 'notice', text: and(sentence(g.detail)), whole: true } : { tone: 'notice', text: and(`Merged; ${away}.`) };
	}
	const failed = a.units.length ? 'Applying failed on at least one unit' : 'Not applied to any unit';
	if (a.elsewhere?.length) {
		// A good report isn't part of what failed: its own line says it.
		if (!a.ok) return { tone: 'bad', text: and(on?.length ? `${failed}.` : `${failed}; ${away}.`) };
		return { tone: 'notice', text: and(a.none_here ? `Merged; ${away}.` : `Applied here; ${away}.`) };
	}
	if (!a.ok) return { tone: 'bad', text: and(`${failed}.`) };
	if (idle) {
		// None of the units here has anything of it: all that the change can be said to be is merged.
		if (a.none_here || !a.units.length) return { tone: 'notice', text: and('Merged.') };
		// Nothing was done now, or Reef ended in the middle and its next start did it: only what runs is known. So
		// it is with a result from before none_here was given here.
		return { tone: 'notice', text: and(a.at_start || a.units.every((u) => u.action === 'none') ? 'Every unit that is to run here is on this version now.' : 'Applied to every assigned unit.') };
	}
	return !a.units.length ? { tone: 'notice', text: 'There was no unit to apply it to.' } : { tone: 'ok', text: 'Applied to every unit.' };
}

/** The units that a change adds. A revert that brings one back is no such change: it ran before. */
export function newUnits(d: Pick<Detail, 'diff' | 'revert_of'>): string[] {
	if (d.revert_of) return [];
	const units = KINDS.flatMap((k) => d.diff[k]).flatMap((f) => (f.change === 'added' && /^units\/([^/]+)\/nautilus\.yaml$/.exec(f.path)?.[1]) || []);
	return [...new Set(units)].sort();
}
const isNew = (units: string[]) => `${some(units.map((u) => `"${clean(u)}"`))} ${units.length === 1 ? 'is' : 'are'} new`;
/** Beside the checks of a change that adds units. */
export const newChecks = (units: string[]): string => `${isNew(units)}. The same agent wrote the logic and the tests, so green means that the change agrees with itself, not that it is your plant.`;
/** Beside the twins, for those of the new units that have one. */
export function newTwin(units: string[], twins: Twin[]): string {
	const its = units.filter((u) => twins.some((t) => t.unit === u && t.url));
	return its.length ? `${isNew(its)}: no unit of ${its.length === 1 ? 'that name runs to compare its twin' : 'those names runs to compare their twins'} with. Judge ${its.length === 1 ? 'it' : 'them'} by ${its.length === 1 ? 'itself' : 'themselves'}.` : '';
}
/** Below the result of a unit whose first start failed, for as long as it doesn't run and main has the change. */
export const newFailed = (d: Pick<Detail, 'undo' | 'apply_runs'>, units: string[], u: UnitApply): string => (units.includes(u.unit) && !u.ok && !u.commit && !u.rolled_back
	&& !d.undo?.out && !d.apply_runs?.some((r) => r.unit === u.unit && r.commit)
	? `"${clean(u.unit)}" is new, so there is no version to go back to.` : '');

/** Whose result it is when Reef ended in the middle of the apply. */
export const atStartText = (a: Apply): string => 'Reef stopped in the middle of applying this. The result is from its next start, which ran the same commit.'
	+ (a.ok ? '' : ' It was not tried again after that. If the machine was still starting up then, that can be why it failed.');

/** Said while naut isn't the one Reef started with. */
export const NAUT_MOVED = {
	repointed: 'The naut setting now leads to another naut. Units and checks go on with the old one until Reef is restarted, which restarts the units too.',
	changed: "The naut that Reef's checks looked at is gone, changed or couldn't be started. A unit may run one that they didn't look at, or may not start. Make sure the naut setting leads to one that can be run, then restart Reef, which restarts the units too.",
} as const;

/** For the whole plant, above the list: a unit that doesn't run what Reef started on. The request's own id is a link; without one there is none, and the line is about the commit. */
export const startNotice = (u: StartFailed): { before: string; after: string } => !u.request
	? { before: `${clean(u.unit)} ${u.commit ? `runs an older version, ${clean(u.commit).slice(0, 12)}` : 'is down'}. `,
		after: u.not_tried ? `It was not started on the commit that Reef started on${u.commit ? '' : ', and what it ran before didn\'t start'}.` : 'It couldn\'t run the commit that Reef started on.' }
	: u.commit
	? { before: `${clean(u.unit)} runs an older version, ${clean(u.commit).slice(0, 12)}, without the change `,
		after: u.not_tried ? '. It didn\'t take that change, and Reef didn\'t try it again at its start.' : '. It couldn\'t run that change when Reef started.' }
	: { before: `${clean(u.unit)} is down. It couldn't run the change `, after: u.not_tried ? ', and what it ran before didn\'t start.' : ' when Reef started.' };

/** What Reef's last start did with this request, a line each: a revert that the git server lacks, and units that couldn't run it. */
export function startLines(id: string, i: InstanceEvent | undefined): string[] {
	const out: string[] = [];
	const v = i?.unpushed_revert;
	if (v?.request === id) {
		out.push(`${v.elsewhere?.length ? `Sent to the plant; ${awayText(v.elsewhere)}.` : 'On the plant.'} ${SERVER[v.why] ?? SERVER.down} ${FIRST[v.why] ?? 'The'} next approved change takes it to the git server${v.along.length ? `, together with ${some(v.along)}` : ''}.`);
		if (v.went_back.length) out.push(`Not on the plant, because the git server isn't known to have them: ${some(v.went_back)}.`);
	}
	for (const u of i?.start_failed ?? []) {
		if (u.request !== id) continue;
		const well = i?.units.find((x) => x.unit === u.unit)?.healthy !== false;
		const old = `${clean(u.commit).slice(0, 12)}, as before${well ? '' : ', but isn\'t healthy'}`
			+ (u.still_has ? `, and still has the change ${clean(u.still_has)}, which was undone.` : '.');
		if (u.not_tried) out.push(`${clean(u.unit)} ${u.commit ? `runs ${old}` : 'is down: what it ran before didn\'t start either.'} It didn't take this change, and Reef didn't try it again at its start.`);
		else out.push(!u.commit ? `${clean(u.unit)} is down: it couldn't run this when Reef started.`
			: `${clean(u.unit)} couldn't run this when Reef started. It runs ${old}`);
		const t = undoneText(i!.units.find((x) => x.unit === u.unit)?.last_apply ?? ({} as UnitApply));
		if (t) out.push(t.head, ...t.lines, ...(t.rest ? [`Other values that changed: ${t.rest}`] : []));
	}
	return out;
}

/** What Stop does, per wait: said next to the button, because the second one ends the request. */
export const STOPS = [
	{ can: 'stop-ci', phase: 'ci', label: 'Stop waiting for CI', what: 'It goes back to review. Nothing has changed on main.' },
	{ can: 'stop-push', phase: 'push', label: 'Stop the push', what: 'The request ends without being applied. The change stays on Reef\'s main and goes out with the next approval, unless you revert it.' },
] as const;

/** What Stop does. A go-ahead that the git server has already isn't taken back by it. */
export const stopWhat = (d: Detail, s: (typeof STOPS)[number]): string => s.phase === 'push' && d.remote?.announced
	? 'The git server has the go-ahead already, so other instances can run this version, and a stop doesn\'t take it back. Reef stops pushing. '
		+ (d.rollout && !d.rollout.end ? 'Nothing else lands then until you try this again or revert it.' : 'The change goes to the server\'s main with the next approval, unless you revert it.') : s.what;

/** Stop's button, where the git server has no CI to wait for. */
export const stopLabel = (d: Detail, s: (typeof STOPS)[number]): string => d.remote?.no_ci && s.phase === 'ci' ? 'Stop waiting for the git server' : s.label;

/** The withdrawal the card offers, with the round it is about: the one in its checks, or the one that was approved. */
export function withdrawal(d: Detail): { phase: 'checks' | 'merge'; round: number; what: string } | undefined {
	if (d.can?.includes('stop-checks')) return { phase: 'checks', round: d.round, what: 'The checks stop and the request ends. Nothing has changed on main.' };
	if (d.can?.includes('stop-merge') && d.decision) return { phase: 'merge', round: d.decision.round, what: 'It isn\'t merged, and the request ends. Nothing has changed on main.' };
	return undefined;
}

/** Who ended a request, and at which point. */
export function endedText(d: Detail): string | undefined {
	const x = d.decision;
	if (d.state !== 'rejected' || !x) return undefined;
	return x.withdrawn ? `Withdrawn by ${clean(x.by)} ${sentence(x.withdrawn)}` : `Rejected by ${clean(x.by)}.`;
}

/** Before the approval of a plan that another instance asked for: whose its steps are then. */
export const stepsAreYours = (d: Pick<Detail, 'from_instance'>): string | undefined =>
	d.from_instance ? `This was filed on ${clean(d.from_instance)}. If you approve the list, its steps are filed as your own requests: your own runner may work them on your account, without a pick-up.` : undefined;
/** On a step of such a plan. */
export const planFiledOn = (d: Pick<Detail, 'plan_from'>): string | undefined =>
	d.plan_from ? `The plan came from a request that was filed on ${clean(d.plan_from)}. Only that it came from ${clean(d.plan_from)} is proven, not who wrote it.` : undefined;
/** Where a request came from that another instance filed. Its token shows which instance it was, and nothing shows who. */
export const filedOn = (d: Pick<Detail, 'from_instance' | 'by' | 'where'>): string | undefined => {
	if (!d.from_instance) return undefined;
	const on = clean(d.from_instance), end = ` on ${on}`, by = clean(d.by);
	const who = by.endsWith(end) ? by.slice(0, -end.length) : by;
	return `Filed on ${on}, ${d.where.unit ? `at the page ${clean(d.where.page)} of ${clean(d.where.unit)}` : 'at its front page'}. `
		+ `Its token shows that it came from ${on}. That ${who} wrote it is only ${on}'s word. Where it was filed limits nothing: the change can touch any unit.`;
};

/** Who did something: "admin", or "admin, via agent (laptop)" for what their agent did. */
export const byVia = (by: string, via?: string): string => (via ? `${clean(by)}, via agent (${clean(via)})` : clean(by));

/** An attachment link must stay on the cookieless download path. */
export const safeFileUrl = (u: string): string | undefined =>
	/^\/_reef\/files\/[A-Za-z0-9._\-\/]+$/.test(u) && !u.includes('..') && !u.includes('//') ? u : undefined;

export const clip = (s: string, n = 400): string => (s.length > n ? s.slice(0, n) + '…' : s);

const FOLD_CHARS = 600, FOLD_LINES = 8;
/** The start of a long text, for a fold, and how many characters it leaves out (0: the text is
 * short, and head is all of it). Characters are counted as the server counts them, by code point. */
export function foldText(text: string): { head: string; hidden: number; total: number } {
	const all = [...text];
	let end = Math.min(all.length, FOLD_CHARS);
	for (let i = 0, lines = 0; i < end; i++) if (all[i] === '\n' && ++lines === FOLD_LINES) end = i;
	return { head: all.slice(0, end).join(''), hidden: all.length - end, total: all.length };
}

const NOUN: Record<string, string> = { screens: 'screen', logic: 'logic program', tests: 'test', config: 'configuration file', system: 'system file' };
const VERB: Record<string, string> = { added: 'New', modified: 'Changed', deleted: 'Removed' };
/** One plain line for a changed file: what kind of file, what changed, and how much. A diff the server cut says so. */
export function fileLine(kind: string, f: { path: string; change: string; unified: string; binary?: boolean }): string {
	const cut = f.unified.includes('(diff cut)');
	const n = diffLines(f.unified);
	// Count the body of each hunk only: lines before the first "@@" are the file header ("--- a/x", "+++ b/x").
	let inHunk = false, add = 0, del = 0;
	for (const l of n) {
		if (l.t === 'hunk') { inHunk = true; continue; }
		if (!inHunk) continue;
		if (l.t === 'add') add++; else if (l.t === 'del') del++;
	}
	const how = f.binary ? 'a binary file' : !f.unified.trim() ? 'no text change' : `${add} line${add === 1 ? '' : 's'} added, ${del} removed${cut ? ', diff cut: more is not shown' : ''}`;
	return `${VERB[f.change] ?? 'Changed'} ${NOUN[kind] ?? 'file'} ${clean(f.path)} (${how})`;
}

/** Did the server cut the title (at 80 characters) short of the first line of what was asked? */
export function titleCut(title: string, text: string): boolean {
	const t = clean(title), first = clean(text).split('\n').map((l) => l.trim()).find((l) => l) ?? '';
	return first.length > t.length && first.startsWith(t);
}

const MOVE_CASE: Record<string, string> = {
	'signal lost': 'When a signal is lost', 'power back': 'When power or the controller comes back', 'limit by hand': 'At a high or low limit, run by hand',
	'more demand': 'When more is needed than one machine can give', 'two at once': 'When two run at once',
};
const MOVE_HOW: Record<string, string> = { asked: 'asked, the agent says', said: 'said by the person, the agent says', assumed: 'assumed by the agent' };

export interface MoveLine { name: string; how: string; answer: string }
/** What the card shows about what moves. It never says that an answer is right, or how many there are. */
export function movesOf(m: Moves): { lines: MoveLine[]; amber?: string; nothing?: string; other: string[]; note: string } {
	const lines = m.lines.map((l) => ({ name: MOVE_CASE[l.case] ?? l.case, how: l.how ? MOVE_HOW[l.how] ?? l.how : '', answer: l.how ? l.answer ?? '' : '' }));
	const other = m.other ?? [], unknown = "Reef can't tell whether something moves here.";
	const amber = m.no_reason ? 'The agent says that nothing moves, and gave no reason.' + (m.unknown ? ' ' + unknown : '')
		: !m.unknown || m.nothing ? undefined
		: other.length ? 'Nothing that the agent wrote here is a line that Reef can read. ' + unknown
		: "The agent didn't say whether something moves here, and Reef can't tell.";
	return {
		lines, nothing: m.nothing, other, amber,
		note: m.unknown ? (amber ? '' : unknown) : 'Reef checks only that each line is there, not whether an answer is right.',
	};
}
