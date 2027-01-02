// Mirrors internal/api (Go) and its fixtures in internal/api/testdata/*.json.
// Every string an agent wrote is plain text: never render it as HTML.

export type State =
	| 'queued' | 'working' | 'questions' | 'gating' | 'review' | 'approved'
	| 'applying' | 'rolling-out' | 'stopped' | 'applied' | 'applied-here' | 'unconfirmed' | 'merged' | 'rejected' | 'apply-failed' | 'failed' | 'planned';

export interface Where {
	instance?: string; unit?: string; page: string; element?: string; file?: string;
	/** click position in page (document) coordinates; viewport position = x - sx, y - sy */
	x?: number; y?: number;
	/** what the server needs to render the page itself and crop around the click */
	query?: string; vw?: number; vh?: number; sx?: number; sy?: number; dpr?: number;
}
export interface Attachment {
	id: string; name: string; mime: string; size: number; kind: 'upload' | 'crop'; url: string;
}
export interface Diagnostic {
	severity: 'error' | 'warning' | 'info'; id?: string; file?: string; line?: number; message: string; req_id?: string;
	/** about a page that naut makes by itself */
	stock?: boolean;
	/** about a link whose owner doesn't have what is read */
	link?: { reader: string; owner: string };
}
export interface GateResult {
	unit: string; step: string; ok: boolean; req_ids: string[]; diagnostics: Diagnostic[];
	finished?: boolean; // of a failed step: it ran to its end, and every error is listed
}
/** What the agent says happens in one case; without how, it didn't say. */
export interface MoveAnswer { case: string; how?: string; answer?: string }
/** What the agent says about what moves. Reef knows only whether a case has an answer. */
export interface Moves { lines: MoveAnswer[]; /** nobody can tell whether something moves */ unknown?: boolean; /** why the agent says that nothing does */ nothing?: string; /** it says that nothing does, and not why */ no_reason?: boolean; other?: string[] }
export interface Final {
	summary: string; assumptions: string[]; overrides: string[]; units_changed: string[];
	/** as the agent wrote it; the card shows Detail.moves */
	moves?: MoveAnswer[]; nothing_moves?: string; nothing_moves_no_reason?: boolean; moves_other?: string[];
	/** as the agent wrote them; the card shows StandsValue.sources */ sources?: string[]; sources_cut?: boolean;
}
export interface Round {
	n: number; kind: 'first' | 'answers' | 'gate' | 'comment' | 'rebase' | 'revert' | 'restart' | 'values' | string; agent: string; model: string; started_at: string; ended_at?: string;
	cost_usd: number; turns: number; minutes: number; exit_code: number; timed_out: boolean; over_budget?: boolean;
	/** the steps that the round proposes instead of a change, what stands above them, and why a list that came wasn't taken */
	plan?: string[]; plan_note?: string; plan_refused?: string;
	questions: string[]; questions_background?: string; questions_contained?: boolean; left_out?: string[]; left_out_more?: number; final?: Final; moves?: string; commit: string; tree: string; gate: GateResult[];
	/** the runner token's name (Reef's); agent and model are runner says */
	runner?: string;
	/** why a runner lost this round: lease-lost, released, revoked, restart */
	cut?: string;
	/** who said it timed out: reef (its own clock) or runner */
	timed_out_by?: 'reef' | 'runner';
	upload_sha256?: string;
	/** the round ended without a tree: why (plain text) */
	runner_failed?: string;
	/** its checks passed and warned of a drawing: what became of the round of its own for that (internal/builder/drawing.go) */
	drawing?: { state: 'sent' | 'taken' | 'dropped' | 'no-runner' | string; why?: string; also?: string[]; more?: number;
		/** what went back to the agent, and what didn't, by reason; warnings lists the first of n */
		sent?: DrawingWarning[]; left?: { why: string; n: number; warnings: DrawingWarning[] }[];
		/** the agent's last message of a round that isn't shown */
		words?: string };
}
/** old: main has it too, so the request didn't bring it */
export interface DrawingWarning { unit: string; step: string; id: string; file?: string; message: string; old?: boolean }
/** source "runner": the runner says so, Reef can't check it */
export interface Flag { kind: string; severity: string; detail: string; paths?: string[]; source?: string }
/** A request's lease as the card sees it: never its ids. */
export interface LeaseView {
	runner: string; round: number; taken_at: string; expires_at: string; deadline?: string; context_fetched?: string;
}
/** The latest lease a runner lost. */
export interface LastCut { runner: string; round: number; cut: string; counted: boolean; started: boolean; at: string }
export interface FileDiff {
	path: string; change: 'added' | 'modified' | 'deleted'; unified: string; binary?: boolean;
	/** True for an .ld, .fbd or .sfc file: its models are GET /requests/{id}/diagram?path=. */
	diagram?: boolean;
}
/** A unit of a diagram file that naut does not draw (the diagram is not the whole file). */
export interface NotDrawnUnit { name: string; kind: string; line: number }
/** One commit's side of a diagram diff: naut's model as parsed data, or why there is none. */
export interface DiagramSide { model?: unknown; missing?: boolean; notDrawn?: NotDrawnUnit[]; fallback?: string }
/** round and commit: the tip the head model was made from; the card draws it only when they are the ones it shows. */
export interface DiagramResponse { path: string; round: number; commit: string; lang?: 'ld' | 'fbd' | 'sfc'; base: DiagramSide; head: DiagramSide }
/** GET /logic/diagram: the model of the program a unit's task runs, from the commit the unit runs.
 * source_sha256 and source_bytes are of the text the controller runs (what /api/program shows as source). */
export interface LogicDiagramResponse {
	unit: string; task: string; commit: string; path?: string; lang?: 'ld' | 'fbd' | 'sfc';
	source_sha256?: string; source_bytes?: number; diagram: DiagramSide;
}
export interface Diff { screens: FileDiff[]; logic: FileDiff[]; tests: FileDiff[]; config: FileDiff[]; system: FileDiff[] }
/** text is Reef's words; naut is what naut said, which quotes the change */
export interface TwinNote { text: string; naut?: string }
export interface Twin { unit: string; url: string; notes?: TwinNote[] }
/** what putting an approved revert on the plant before its push takes upon the person: it goes back unchanged, so at stays the
 * server's text (a Date would drop its last digits). blocked: why nobody can now, and dropped: why the last word on it wasn't
 * followed; sentences without a full stop. starts: the units that are down and start with everything on main, which is what along
 * is then; named: what of it another unit lacks */
export interface ApplyOffer { round: number; commit: string; tree: string; at: string; why?: string; along: string[]; starts?: string[]; named?: string[]; blocked?: string; dropped?: string }
export interface AgainOffer { result: number; units: { unit: string; commit?: string; has?: boolean }[]; ticked?: boolean }
export interface Decision { kind: string; by: string; at: string; round: number; commit?: string; tree?: string; reason?: string;
	/** the values that a person set and that the approved change has, for a person */ values?: SetValue[];
	/** on a rejection that ended a request on its way to main: where it was, and who had approved it. Reef's words */
	withdrawn?: string;
	/** on the approval of a revert whose checks failed: what the person took upon themselves */
	overrode?: { hash: string; failed: FailedStep[] };
	/** on the approval of a revert that a person put on the plant before its push; applied_at once the units had their result */
	apply_now?: { by: string; at: string; why?: string; along?: string[]; starts?: string[]; main?: string; applied_at?: string };
}
/** unit is "" for the check of the system */
export interface FailedStep { unit: string; step: string; errors: number }

export interface UnitApply {
	unit: string; action: string; ok: boolean; error: string; commit: string; rolled_back: boolean; at: string;
	/** with rolled_back: the unit was never stopped */
	untouched?: boolean;
	/** Reef started and didn't start the unit on this commit */
	not_tried?: boolean;
	/** it was started, and no copy of its saved values could be made before */
	no_copy?: boolean;
	/** what the unit had saved before a version that failed is not back in its place; undone, lost or error say more */
	not_back?: boolean;
	undone?: Undone;
	lost?: Lost;
	/** what it goes on with although the change gave it a new initial value; nothing is lost */
	stays?: Lost;
	/** on a revert: what became of each old value that its approval was to put back */
	put_back?: UndoneLine[];
	/** the same of each new initial value that the unit was to start with */
	set_init?: UndoneLine[];
}
/** A unit that approving a request also puts changes on, which it didn't take. */
export interface AlsoPut { unit: string; requests: { id: string; revert?: boolean }[] }
/** A request by its title, '' when the request isn't kept any more. */
export interface UndoRef { id: string; title: string }
/** with: the others that a revert of several takes out. together: on a change, all that one revert can take out instead, newest first and
 * this change last. What reverting `of` takes out and leaves, on main as it is at the look. out: main no longer has it, and nothing else is
 * said but gone, the revert that took it out, and its state: only 'applied' and 'merged' say that the plant doesn't run `of` any more. later: what stays. mixed: what the revert gives has not run before. Neither clean nor overlap: whether it can be taken out
 * alone isn't known. way: who changed the files where it overlaps, newest first; not each has to be in the way. same: who changed the same files without an overlap; same_unknown: that couldn't be found out. */
export interface Undo { of: UndoRef; with?: UndoRef[]; together?: UndoRef[]; out?: boolean; gone?: UndoRef; gone_state?: string; later: UndoRef[]; later_more?: number; mixed?: boolean; clean?: boolean; overlap?: boolean; way?: UndoRef[]; same?: UndoRef[]; same_more?: number; same_unknown?: boolean;
	/** back: older changes that come back with that, because a revert that goes out had taken them out. first: more changes than one revert takes would have to go; it is the newest of them, and can go alone. */
	back?: UndoRef[]; first?: UndoRef }
/** What the version that runs now didn't take over of what the unit had saved; names only. client.lost has the values. */
export interface Lost { n: number; at: string; lines: UndoneLine[] }
/** Without why and lines, every saved value fits. unit is empty while it isn't known which units it is about. */
export interface SavedCheck { unit: string; at?: string; why?: string; lines?: UndoneLine[];
	/** of a unit that isn't running: when what it has saved was written last */
	written?: string;
	/** the unit that was deleted still runs here; only with why 'remade' */
	runs?: boolean;
	/** what the unit runs with now is saved nowhere, and the change gives it a place: it starts from its initial values, but for old ones that are ticked */
	fresh?: boolean;
	/** saved values that the unit goes on with although the change gives them a new initial value */
	stays?: UndoneLine[] }
/** started: what the new version started with instead; of a value that stays, the new initial value. tick, sent with the approval, has the unit start with that one and not with was; it is another one when either changes */
export interface LostValue { kind: string; what?: string; name: string; was?: string; started?: string; tick?: string }
/** why there are no values: 'sign-in', the unit asks for one of its own; 'no-word', it can't be asked. */
export interface LostResponse { units: Record<string, { values: LostValue[]; why?: string }>; reverted?: Record<string, RevertedUnit>; chosen?: Record<string, string[]>; chosen_init?: Record<string, string[]> }
/** On a revert in review: what the change it reverts made a unit lose, and the unit hasn't got back. now is absent when nothing is saved under the name, or when now_why says why it isn't given: 'old-list' or 'no-word'. tick, sent with the approval,
 * has the revert start with was; it is another one when was or now changes. unfit: the revert doesn't take was. range: the one that the revert gives the tag, when was is outside it. before: the change that lost it, when the list has several old values of the name. put_why: 'checking' or 'unchecked', why no value has a tick. */
export interface RevertedUnit { at?: string; values: { kind: string; what: string; name: string; was?: string; now?: string; now_why?: string; cut?: boolean; tick?: string; unfit?: boolean; range?: { min?: number; max?: number; none?: boolean }; before?: string }[]; more?: number; some?: boolean; why?: string; put_why?: string; /** as SavedCheck.fresh */ fresh?: boolean }
/** Where a unit's saved state differs between the copy from before a version that failed and what that version left; names
 * only. back: the unit runs on the copy again; else nothing was put back. */
export interface Undone { back: boolean; at: string; lines: UndoneLine[] }
export interface UndoneLine { kind: string; names?: string[]; more?: number }
/** A unit of a change that another instance runs. removed: the change takes it off that one. */
export interface Elsewhere { unit: string; on: string; removed?: boolean }
export interface Apply { commit: string; ok: boolean; units: UnitApply[];
	/** not confirmed here, so ok is of this instance's units only; none_here: the change reaches none of them, only units elsewhere or that no instance runs (then the apply also did nothing to a unit here) */
	elsewhere?: Elsewhere[]; none_here?: boolean;
	/** units that the change touches and no instance ran when it was merged */
	unassigned?: string[];
	/** why no unit was tried at all; units is then what an earlier result said */
	error?: string;
	/** Reef ended in the middle of the apply, and this is what its next start did */
	at_start?: boolean }

/** An approved list of steps. A step's request is saved before it is made: PlanView.states says whether it is there. */
export interface Plan {
	/** what Reef does with it; absent for one that waits for its first click. why: of a stopped one */
	now?: 'runs' | 'stopped' | 'done' | 'ended'; why?: string;
	by: string; at: string; round: number; steps: { text: string; request?: string; earlier?: string[]; skipped?: boolean }[];
}
/** A change of an approved plan. All but stop need one that isn't running. */
export type Steer = { do: 'stop' | 'end' } | { do: 'skip'; step: number; last: string } | { do: 'reword'; step: number; last: string; text: string };
/** What the change sets in one unit, read by Reef from its manifest; unread: what the list lacks. */
export interface StandsOn { unit: string; new?: boolean; values?: StandsValue[]; more?: number; unread?: string[] }
/** Where a value came from: words are the agent's, in quotes. keys: none for all. from: none when it gave no source. */
export interface StandsSource { keys?: string[]; from?: 'person' | 'assumed' | 'set'; /** who set the value itself, when, and what the files said before: for set */ by?: string; at?: string; was?: string; /** a person's own with what stands around them, else the agent's: escaped as inside quotes */ words?: string; before?: string; after?: string; /** the agent's question, when the words are one word and the whole answer */ asked?: string; place?: 'request' | 'answer' | 'comment'; /** the request with the plan that they stand on */ plan?: string; why?: 'not-found' | 'short' | 'proposal' | 'no-why' }
export interface StandsValue {
	sources?: StandsSource[];
	kind: string; name?: string; desc?: string; unit?: string; file: string; is: 'added' | 'modified' | 'deleted';
	/** its keys as the manifest calls them, each value as YAML in one line; for a modified one those that changed */
	sets: { key: string; now?: string; was?: string }[];
	/** how many keys are left out */
	more?: number;
}
export interface PlanView {
	/** what one step's request may cost with all its rounds, as the runner counts it */
	budget_usd: number;
	/** of the steps' requests, '' for one that isn't filed */
	states?: string[];
	/** when each was filed */
	filed?: string[];
	/** why the queued step waiting_step, from 1, has no runner to take it: a Summary's waiting */
	waiting?: string; waiting_step?: number;
	/** the open step of a stopped plan: filing that lets the plan run again */
	resume?: number;
	/** the steps, from 1, that don't have the agent's words: whoever approved the plan changed them */
	reworded?: number[];
	/** the steps that can be skipped or reworded now, from 1 */
	edit?: number[];
	/** the reader can end the plan now */
	end?: boolean;
	/** the steps, from 1, whose saved request may be another's: states has '' for them */
	unsure?: number[];
	/** the step that can be filed now, from 1; again: once more, as it ended without it on main */
	next?: number; again?: boolean; why?: string;
}
/** a value that a person set, and what the unit's files said of it then */
export interface SetValue { unit: string; id: string; value: string; by: string; at: string; was: { value: string; type: string; unit?: string; min?: number; max?: number; tag?: string }; /** another one of theirs that the change had when they set this */ over?: string; /** they took it back, and value is what goes in its place */ back?: boolean }
export interface Detail {
	/** those that a person set on the change, also the ones that don't fit it any more: only GET value-list tells them apart */
	values?: SetValue[]; values_version?: number;
	/** how they stand to the change, for a person: it can't be approved while open isn't 0, and leaves those aside out */
	values_state?: { open: number; aside?: { unit: string; id: string; why: string }[] };
	plan?: Plan; of_plan?: { wish: string; step: number; of: number; skipped?: number[] }; plan_view?: PlanView;
	/** on a plan's step: the instance at whose page the plan's request was filed */
	plan_from?: string;
	id: string; title: string; text: string; by: string; created_at: string; updated_at: string;
	/** the personal access token whose agent filed it for by; absent when filed by hand */
	via?: string;
	/** rounds in a row agents started; at 3 the next answer or comment must come from a person */
	agent_rounds?: number;
	state: State; where: Where; attachments: Attachment[]; base: string; branch: string;
	rounds: Round[]; answers: { round: number; q: string; a: string; by?: string; via?: string; contained?: boolean }[];
	comments: { round: number; by: string; via?: string; at: string; text: string }[];
	flags: Flag[]; decision?: Decision; revert_of?: string; /** what a revert takes out, newest first; revert_of is the text that is kept, never one id to compare with */ reverts?: string[]; failed_reason?: string;
	/** the outside records a service filed the request for; [] for a person's */
	refs: Ref[];
	/** the service token's name, for a request a service filed; by is then "service:<name>" */
	service?: string;
	/** the instance that follows this one and whose page it was filed at; by is then "admin on <instance>" */
	from_instance?: string;
	/** who picked up this shared request: it is theirs now, worked from pickup_text */
	picked_by?: string; picked_at?: string; pickup_text?: string;
	/** its requester's "only my runner": only they answer and comment until they share it */
	personal?: boolean;
	round: number; commit?: string; tree?: string; timed_out: boolean; cost_usd: number;
	diff: Diff; twins: Twin[];
	/** set when the change touches what controls a unit */
	moves?: Moves;
	/** in review: what approving it would do to the saved values of each unit that it restarts; client.lost has the values */
	saved?: SavedCheck[];
	/** what the card said at the approval of saved values that win over new initial ones; names only */
	stays?: { unit: string; at: string; lines: UndoneLine[] }[];
	/** in review: the units that didn't take changes that main has, which approving this puts on them, newest first. client reads it live; empty when nothing is known. */
	also_puts?: AlsoPut[];
	/** on a change that can be reverted, and on a revert in review or one that failed for an overlap */
	undo?: Undo;
	stands_on?: StandsOn[]; /** units that weren't read */ stands_more?: number;
	/** lines of the agent on where values came from that fit none of the list, in quotes, and whether there were more than Reef keeps */ sources_other?: string[]; sources_cut?: boolean;
	/** main's HEAD after the merge */
	merge?: string; apply?: Apply;
	/** why a queued request will run again */
	next_round?: 'answers' | 'comment' | 'gate' | 'rebase' | 'restart' | 'values';
	/** rebase conflict text, when next_round is rebase (plain text) */
	conflict?: string;
	/** rounds cut off after the agent may have started; the request fails at 3 */
	interrupted?: number;
	/** main commit holding .reef/requests/<id>.md (equals merge on approval) */
	record?: string;
	lease?: LeaseView;
	last_cut?: LastCut;
	/** rounds a runner took and lost before starting; the request fails at 5 */
	uncounted_cuts?: number;
	/** takes whose answer the runner never got; from the fourth on they are uncounted cuts */
	undone_takes?: number;
	conflict_base?: string;
	/** why a queued request has no runner to take it; absent when one is connected */
	waiting?: Waiting;
	/** the wait on the remote's CI, and how it ended; absent without a remote */
	remote?: RemoteGate;
	/** what the person reading may do now; the server checks again. The card has no other way to know who reads it. */
	can?: ('pickup' | 'drop' | 'stop-ci' | 'stop-push' | 'stop-checks' | 'stop-merge' | 'apply-now' | 'apply-again' | string)[];
	/** on an approved revert whose push isn't through */
	apply_now?: ApplyOffer;
	/** a person has it put on the plant once more: who, until the new result is there */
	again?: Again;
	/** some unit didn't take it, and it can go onto the plant once more: result goes back with the click. commit is absent for a
	 * unit that is down; has: that commit has it. No units: nobody can say what they run. ticked: its first apply was to put
	 * old values back */
	apply_again?: AgainOffer; apply_runs?: AgainOffer['units'];
	rollout?: Rollout;
	/** what a person can do about it now: seen goes back with the click; not_again: why it can't be tried again */
	rollout_offer?: { seen: string; revert_lost?: boolean; new_try?: boolean; can?: ('stop' | 'without' | 'again' | string)[]; not_again?: string; holds?: (PlanHold & { name: string })[] };
	/** in review: how it would go from one instance to the next */
	rollout_plan?: RolloutPlan;
	/** what the instances of apply.elsewhere say of the change, for a person at the front; reported_on: as in Summary */
	reported?: ReportedChange[]; reported_on?: string[];
	/** on a revert that waits for the git server: what somebody who may change main there types in their clone, one line */
	git_fix?: string;
	/** on a revert in review whose checks failed: what approving it anyway takes upon the person (hash goes back with the
	 * approval), or, in blocked, why nobody can: a sentence without its full stop */
	override?: { hash?: string; failed?: FailedStep[]; blocked?: string; /** the links between units that this revert leaves broken; without failed the checks passed, and the approval carries hash all the same */ cut_links?: string[] };
}
/** failed: CI failed, the remote refused, or (while approved) it waits behind another request. detail and url are
 * the remote's words, capped. */
export interface RemoteGate {
	phase: 'staged' | 'waiting' | 'failed' | string; branch: string; onto?: string; staged?: string;
	url?: string; detail?: string; pushed_at?: string; checked_at?: string; main_pushed?: boolean;
	/** the git server took the go-ahead and not main: other instances can run the change */
	announced?: boolean;
	/** the push ended while the git server couldn't be asked what it has: it, and other instances, can have the change */
	not_known?: boolean;
	/** why a revert waits for the remote; detail has the words */
	trouble?: 'down' | 'diverged' | 'refused' | 'ci-red' | 'ci-none' | 'ci-running' | string;
	/** the commit that Reef put on branch there; absent when none got through */
	at_branch?: string;
	/** the git server has no CI */
	no_ci?: boolean;
	/** this wait is for no check, and the activity says so where that was new */
	without_ci?: boolean;
}
/** text is Reef's, one line, for the person reading. */
export interface Waiting {
	why: 'labels_file' | 'labels' | 'your_runner' | 'blocked' | 'runner' | string; text: string;
	needs?: string[]; missing?: string[]; owner?: string;
	/** the request that text names, with why 'rollout' */
	request?: string;
}
/** An instance that a change goes to: the units that it starts or alters there, and those that it takes away. new: it wasn't in the system before; back: it
 * has what this revert takes out; without: a person said not to wait for it. */
export interface RolloutBox { name: string; new?: boolean; runs?: string[]; stops?: string[]; ran?: Record<string, string>; back?: boolean; without?: boolean; knows?: Hold }
/** a person's "Go back" at an instance, by the clock there */
export interface Hold { by: string; at: string; left: string }
export type KnownHold = Hold & { name: string };
/** title: of the change that was left; does: this gives it no other files than that one, is just what it runs, or ends the hold with other files */
export type PlanHold = Hold & { title?: string; does: 'stays' | 'itself' | 'ends' | string };
export interface RolloutStop { box?: string; unit?: string; why: string; by?: string; at: string; next?: string; revert?: string; said?: string; hold?: Hold }
/** How a merged change goes from one instance to the next. Only the last try counts; its first box is the builder. end is absent until it is over. */
export interface Rollout { tries: { commit: string; boxes: RolloutBox[] | null; by?: string; at: string }[]; stop?: RolloutStop; end?: 'done' | 'reverted' | 'never'; has?: string[]; unheard?: { name: string; since?: string }[];
	/** at the end: left out by a person, heard again, and not well with the change */
	unwell?: { name: string; unit?: string; what: 'other-version' | 'down' | 'unwell' | 'still-runs' | 'trouble' | string; runs?: string }[];
	/** at the end: on what it ran before, as a person holds it; without by it can't read whether anybody does */
	held?: { name: string; by?: string; at?: string }[] }
export interface RolloutPlanBox { name: string; own?: boolean; back?: boolean; runs?: string[]; stops?: string[]; trouble?: 'no-token' | 'twice' | 'silent' | 'hold-unread' | string; held?: PlanHold }
export interface HandCommit { commit: string; author?: string; subject?: string }
export interface RolloutPlan { boxes: RolloutPlanBox[]; window_s: number; back_s: number; ends?: string; /** it takes out a revert, so nobody goes first */ brings_back?: boolean; by_hand?: HandCommit[]; by_hand_more?: number; by_hand_units?: string[]; by_hand_shared?: boolean }
export interface RolloutBrief { has: number; of: number; stopped?: boolean; stopped_at?: string }
export interface Summary {
	id: string; title: string; state: State; round: number; cost_usd: number; by: string; elsewhere?: Elsewhere[];
	/** the instances of elsewhere, when each says now that it runs all of the change and is well, and no merged revert names it */
	reported_on?: string[];
	/** while it is on its way from one instance to the next, or stopped there */
	rollout?: RolloutBrief;
	created_at: string; updated_at: string; unit: string; flags_count: number;
	/** the personal access token whose agent filed it for by */
	via?: string;
	/** Detail.from_instance */
	from_instance?: string;
	/** waiting.why */
	waiting?: string;
	picked_by?: string;
	/** the wait on the remote that holds main */
	remote_wait?: 'ci' | 'push' | string;
	remote_no_ci?: boolean;
	/** it waits for the approval of a list of steps, not for answers */
	plan?: boolean;
	/** of a request that became a plan */
	plan_now?: Plan['now'];
}
/** builder: there on an instance that passes its requests on. The rows are then those that it filed, with no round, cost or name. */
export interface ListResponse { requests: Summary[]; next_cursor?: string; builder?: BuilderPage }
/** front: the origin of the builder's own page, absent when only the builder's machine can open it */
export interface BuilderPage { front?: string }

export type ErrorCode =
	| 'stale_round' | 'wrong_origin' | 'wrong_state' | 'unauthenticated' | 'forbidden'
	| 'validation' | 'not_found' | 'too_large' | 'bad_type' | 'internal' | 'busy'
	// of an instance about the builder that it passes requests on to
	| 'too_many_open' | 'too_many_today' | 'no_builder' | 'no_answer' | 'not_taken' | 'no_right';
export interface ErrorBody {
	error: { code: ErrorCode; message: string; current?: { round: number; commit: string; tree: string } };
}

export interface StateEvent { id: string; state: State; round: number }
export interface AgentEvent { id: string; at: string; kind: string; text: string }
/** kind "reef-gap": a gap in a reef gap report. id is [a-z0-9._/-], at most 200 characters. */
export interface Ref { kind: 'reef-gap' | string; id: string }
export interface UnitStatus {
	/** tree: units/<unit>'s git tree id at commit; "" for a unit that isn't running */
	unit: string; commit: string; tree: string; healthy: boolean; port: number; url: string; last_apply?: UnitApply;
	/** there while the unit's saved values aren't copied; copy: when the copy that a later start loads was written */
	not_copied?: NotCopied;
	/** the units that this one reads whose values don't come, or come from another version than its own */
	links?: LinkFault[];
	/** the units that it reads over a link that isn't cut */
	reads?: string[];
	/** ended runs whose saved values were not copied, and the files that hold them */
	kept?: KeptValues[];
}
export interface KeptValues { file: string; size: number; at: string; started?: boolean; copy?: string; unread?: boolean; replaceable?: boolean }
/** needs: the naut that links need, with old_naut */
export interface LinkFault { from: string; needs?: string; tags?: string[]; more?: number; why: 'no_broker' | 'old_naut' | 'broker_down' | 'broker_silent' | 'not_running' | 'not_heard' | 'versions' | 'cut' | 'cut_fits' | 'uncompared' | 'unfit' | 'unread' }
export interface NotCopied { why: 'too_big' | 'failed' | 'damaged'; copy?: string; unread?: boolean }
export interface RunnerBudget {
	day: string; cap_usd: number; spent_usd: number; remaining_usd: number; resets_at: string; exhausted: boolean; error?: string;
}
/** A runner Reef has heard from. All but name, auth and blocked is runner says. */
export interface RunnerStatus {
	name: string; auth: string; agent: string; model: string; version: string; seen_at: string; polling: boolean;
	blocked?: string; lease?: { request: string; round: number }; budget?: RunnerBudget;
	/** its runner restarted in the last 10 minutes, or two programs hold its token */
	two_programs?: boolean;
	/** the kernel of the guest it runs in, when it was made for the runner */
	kernel?: string;
}
export interface InstanceEvent { instance: string; units: UnitStatus[]; runners: RunnerStatus[]; stub?: boolean;
	/** from a start with a remote that isn't known to have a revert which the plant runs, until a push carries it */
	unpushed_revert?: UnpushedRevert;
	/** units that couldn't run the commit Reef started on, or that it wasn't tried on, until the next apply */
	start_failed?: StartFailed[];
	/** naut isn't the one Reef started with */
	naut_moved?: 'repointed' | 'changed';
	/** the reverts that a person put on the plant, or sends there now, before their push is through; one on main first */
	ahead?: AheadRevert[];
	/** there on an instance that runs what the builder has signed for it, and has no requests of its own */
	follows?: Follows;
	/** there on a builder that a person made the builder, until it is started as one */
	promoted?: Promoted;
	/** on one that was started as the builder: another instance is that now */
	taken_over?: string;
	/** the instances that follow this builder, as they report themselves; the front's own page only */
	instances?: ReportedInstance[];
}
/** What another instance says it runs, beside what was signed for it. heard: now, once (not since `at`, or since Reef started) or never.
 * twice: two programs report as it. back: it obeys an older go-ahead than before. clock_off: minutes that its clock is ahead.
 * newer: its last report can't be read here. unread: what was signed for it can't be read, so nothing is compared. out: the system doesn't name it any more. number: the go-ahead that it obeys; newest: the newest one. */
export interface ReportedInstance {
	name: string; heard: 'now' | 'once' | 'never' | string; at?: string; newer?: boolean; unread?: boolean; out?: boolean; number?: number; newest: number;
	twice?: boolean; back?: boolean; clock_off?: number; held?: { by: string; at: string; left: string }; hold_unread?: boolean;
	state?: 'ok' | 'refused' | 'waiting' | 'trouble' | string; reef?: string; naut?: string; units: ReportedUnit[];
}
export interface ReportedUnit { unit: string; state: 'runs' | 'unhealthy' | 'other' | 'refused' | 'down' | 'extra' | 'alone' | 'alone-unhealthy' | string; commit?: string; on?: string;
	/** the builder doesn't have commit */
	unknown?: boolean }
/** What the instance on says of a change to its unit: runs is the change or a version after it. at: when, by the builder's clock. held: why it may run nothing newer. */
export interface ReportedChange {
	unit: string; on: string; removed?: boolean; state?: 'runs' | 'unhealthy' | 'refused' | 'without' | 'unknown' | 'down' | 'still' | 'gone' | string;
	commit?: string; heard: 'now' | 'once' | 'never' | string; at?: string; held?: 'refused' | 'waiting' | 'trouble' | string; twice?: boolean;
	/** its last report can't be read here: no state */
	newer?: boolean;
}
/** number: 0 or absent before the first go-ahead. waiting: why no unit is started. refused: why the newest go-ahead isn't obeyed. */
export interface Follows {
	builder?: string; number?: number; made?: string; commit?: string; not_named?: boolean; heard_at?: string; without_server?: boolean;
	waiting?: string; refused?: string; trouble?: string; next_try?: string; reports?: { taken_at?: string; trouble?: string };
	/** it passes the requests of its pages on to the builder */
	requests?: boolean;
	/** there while a person can leave the newest change here. changes: the titles of what is left */
	go_back?: { leaves: string; units: GoBackUnit[]; changes?: string[]; more?: boolean };
	/** a person went back: the instance doesn't follow what is approved until somebody lets go. down: units that the change touched too and that didn't run it */
	held?: { by: string; at: string; left: string; units: GoBackUnit[]; down?: string[] };
	/** why nobody can say whether units are held: new versions wait */
	hold_unread?: string;
	/** this instance is the builder, and why it can't build: nobody does */
	cant_build?: string;
}
/** How an instance that followed became the builder. by: the name that was given, which nobody checked. no_ci: no check on the git server is waited for */
export interface Promoted { by: string; at: string; no_ci?: boolean }
export interface GoBackUnit { unit: string; to: string }
/** applied_at and ok: absent until the units had their result */
export interface AheadRevert { elsewhere?: Elsewhere[]; request: string; by: string; at: string; applied_at?: string; ok?: boolean; again?: Again }
/** Who has a revert put on the plant once more; there until the new result is. */
export interface Again { by: string; at: string }
/** along: the other requests the next push takes along. went_back: those after it that ended on the plant, and that it doesn't run since a start. */
export interface UnpushedRevert {
	request: string; commit: string; why: 'behind' | 'empty' | 'diverged' | 'refused' | 'down' | string; along: string[]; went_back: string[]; elsewhere?: Elsewhere[];
}
/** commit: what the unit runs instead, '' when it is down. request: the newest one in the commit that it couldn't run.
 * still_has: the newest request whose change it runs although a later revert undid it.
 * not_tried: the start didn't try it on the unit, which as a rule didn't take request before. */
export interface StartFailed { unit: string; commit: string; request: string; still_has?: string; not_tried?: boolean }
export interface EventsResponse { round: number; events: AgentEvent[] }
