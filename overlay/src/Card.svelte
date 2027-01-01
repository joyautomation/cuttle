<script lang="ts">
	import Icon from './Icon.svelte';
	import { untrack } from 'svelte';
	import { ApiError, NoAnswer, type Client } from './api';
	import { movesOf, alsoText, backKey, aheadLines, atStartText, resultHead, againLines, againOf, applyNowOf, gitFixOf, titleCut, byVia, filedOn, planFiledOn, canApprove, canRevert, cutLinksOf, overrideOf, overrodeText, clip, diffLines, endedText, fileLine, gateByReq, KINDS, latestRound, mergeEvents, NEXT_ROUND, remoteText, runnerText, stopLabel, stopWhat, safeFileUrl, safeHref, screenNotices, sortFlags, startLines, STOPS, lostText, savedText, staysSaid, staysText, revertedText, runsNow, SAVED_LEFT_OUT, undoneText, unitSaid, NO_COPY, withdrawal, NAUT_MOVED, keepTicks, putBackLines, setInitLines, type TickLine, untickedElsewhere, untickedText, undoLines, togetherOf, NOT_RUN_BEFORE } from './card';
	import { askedBeside, besideText, leftOutOf, type LeftOut, drawingLine, drawingNotes } from './card';
	import { changeLines, newChecks, newFailed, newTwin, newUnits, reportedState } from './card';
	import { clean } from './safe';
	import { endedHolds, rolloutOf, rolloutPlanOf, unheardText } from './rollout';
	import { newDraft, type Draft } from './drafts.svelte';
	import Asked from './Asked.svelte';
	import Plan from './Plan.svelte';
	import Stands from './Stands.svelte';
	import { stepRequests } from './plan';
	import Prose from './Prose.svelte';
	import { olderThanSteps } from './plan';
	import DiagramView from './DiagramView.svelte';
	import TwinNotes from './TwinNotes.svelte';
	import type { AgentEvent, Detail, FileDiff, InstanceEvent, LostResponse, Steer } from './types';

	// Front origin only. The server refuses every action below from anywhere else.
	// `draft` lives in the page above, per request id, so unsent text survives going back to the list.
	// `shown` counts the times the page was shown again after being hidden, with no stream meanwhile.
	let { client, id, tick = '', shown = 0, live = [], draft: given, naut, heard = 0, steps = $bindable([]) }: { client: Client; id: string; tick?: string; shown?: number; live?: AgentEvent[]; draft?: Draft; naut?: InstanceEvent['naut_moved']; heard?: number; steps?: string[] } = $props();
	const own = newDraft();
	const draft = $derived(given ?? own);

	let d = $state<Detail | null>(null);
	let msg = $state('');
	$effect(() => { steps = stepRequests(d); }); // the page above reads the card again for these too
	let busy = $state(false);

	let seq = 0;
	let notice = $state('');
	let settling = $state(false);
	// The card may be old from when the page is shown again, or an action got no answer, until a read that
	// began after that answers: no action meanwhile. What is typed stays.
	let readAt = $state(untrack(() => shown + draft.lost));
	const held = $derived(shown + draft.lost !== readAt);
	let lineH = $state(0); // of the pinned no-answer line
	// The line and its room go with the tap on Dismiss: the second tap of a double one would reach a button.
	let dismissed = $state(false);
	function dismiss() {
		draft.noAnswer = '';
		dismissed = true;
		setTimeout(() => (dismissed = false), 700);
	}
	const wait = $derived(busy || held || dismissed);
	// A comment's numbers mean the questions of the round that it was begun on, also when a newer one arrives meanwhile.
	$effect(() => { const begun = !!draft.comment.trim(); untrack(() => { draft.on = begun ? draft.on || (d?.round ?? 0) : 0; }); });
	let slow = $state(false); // held long enough to say so
	$effect(() => {
		if (!held) { slow = false; return; }
		const t = setTimeout(() => (slow = true), 1000);
		return () => clearTimeout(t);
	});
	let retry: ReturnType<typeof setTimeout> | undefined;
	let readFailed = '';
	$effect(() => () => clearTimeout(retry));
	async function load() {
		const mine = ++seq, at = untrack(() => shown + draft.lost);
		clearTimeout(retry);
		try {
			const r = await client.get(id);
			if (mine !== seq) return; // a newer load is under way; never let an older answer show
			readAt = at;
			if (readFailed && msg === readFailed) msg = '';
			readFailed = '';
			if (draft.round && r.round !== draft.round) {
				notice = `Updated to round ${r.round}. Look it over before approving.`;
				settling = true;
				setTimeout(() => (settling = false), 1000);
			}
			draft.round = r.round;
			d = r;
		} catch (e) {
			if (mine !== seq) return;
			msg = readFailed = e instanceof ApiError ? clean(e.message) : 'Cannot reach Cuttle';
			// Held buttons come back only with a read: ask again, unless the server said no.
			const answered = e instanceof ApiError && e.status < 500;
			if (!answered && at !== untrack(() => readAt)) retry = setTimeout(load, 3000);
		}
	}
	// What Cuttle's last start did is not in the request: only an ended one can have it.
	let inst = $state<InstanceEvent>();
	// So can a revert that is on the plant before its push: it is still applying.
	const ended = $derived(d?.state === 'rolling-out' || d?.state === 'stopped' || d?.state === 'applied' || d?.state === 'applied-here' || d?.state === 'unconfirmed' || d?.state === 'merged' || d?.state === 'apply-failed' || (d?.state === 'applying' && !!d.decision?.apply_now));
	const loadInst = () => client.instance().then((i) => (inst = i), () => {});
	$effect(() => { void id; void tick; void heard; if (ended) void untrack(loadInst); });
	const sinceStart = $derived(ended ? startLines(id, inst) : []);
	let fetched = $state<AgentEvent[]>([]);
	async function loadEvents() {
		try { fetched = (await client.events(id)).events; } catch { /* the card still works without the log */ }
	}
	// The result has the names of the values that a unit didn't take over; the values are asked for apart.
	let old = $state<LostResponse['units']>({}), reverted = $state<NonNullable<LostResponse['reverted']>>({}), toPut = $state<Record<string, string[]>>({}), toSet = $state<Record<string, string[]>>({}), oldOf = '', lostSeq = 0;
	const lostKeys = $derived(new Set(Object.entries(reverted).flatMap(([u, x]) => x.values.map((v) => backKey(u, v)))));
	const anyLost = $derived(!!d?.apply?.units.some((u) => u.lost || u.stays) || !!d?.saved?.some((c) => c.lines?.length || c.stays?.length) || !!d?.revert_of && ['review', 'approved', 'applying'].includes(d.state)
		|| !!d?.stays?.length && ['approved', 'applying'].includes(d.state) || d?.state === 'review' && Object.keys(draft.back).length > 0); // a tick is never sent unseen
	$effect(() => {
		void tick;
		void d?.state; // an approval changes what is asked for
		if (oldOf !== id) { oldOf = id; old = {}; reverted = {}; toPut = {}; toSet = {}; } // the same request keeps them until the answer
		if (anyLost) void loadLost();
	});
	async function loadLost() {
		const mine = id, n = ++lostSeq, kept = draft;
		let r: LostResponse;
		try { r = await client.lost(mine); }
		catch { r = { units: {}, reverted: untrack(() => d?.revert_of && d.state === 'review') ? { '': { values: [], why: 'trouble' } } : {} }; } // the names say enough, but a revert's list has none elsewhere
		if (mine !== id || n !== lostSeq) return; // never let an older answer show
		old = r.units; reverted = r.reverted ?? {}; toPut = r.chosen ?? {}; toSet = r.chosen_init ?? {};
		// A tick is for the values that were shown: others are never put back unseen.
		if (untrack(() => d?.state) !== 'review') return;
		const t = keepTicks(kept.back, reverted, old);
		kept.back = t.back;
		kept.unticked = { ...kept.unticked, ...t.gone };
	}
	function tickBack(key: string, value: string, on: boolean) {
		delete draft.unticked[key];
		if (on) draft.back[key] = value; else delete draft.back[key];
	}
	$effect(() => { void id; void tick; void draft.lost; load(); loadEvents(); });

	// What a request waits for, and what the remote says, change without a new state or
	// round, so nothing on the stream tells of it: read them again every 20 s while they show.
	// The rest of the card stays as it is, down to a half typed text.
	async function refresh() {
		if (!d || busy) return;
		const mark = seq;
		let r: Detail;
		try { r = await client.get(id); } catch { return; } // the stream's state shows an outage
		if (mark !== seq || busy || !d) return; // a load or an action got there first
		if (r.state !== d.state || r.round !== d.round || r.picked_by !== d.picked_by) return void load();
		d.waiting = r.waiting; d.remote = r.remote; d.can = r.can; d.decision = r.decision; d.apply = r.apply; d.apply_runs = r.apply_runs; d.apply_again = r.apply_again; d.rollout = r.rollout; d.rollout_offer = r.rollout_offer; d.rollout_plan = r.rollout_plan; d.apply_now = r.apply_now; d.also_puts = r.also_puts; d.undo = r.undo; d.git_fix = r.git_fix; d.plan = r.plan; d.plan_view = r.plan_view; d.reported = r.reported; d.reported_on = r.reported_on;
	}
	// What a unit runs after a change that it didn't take also moves with another request's apply, or by
	// itself, and no event of this request tells of it.
	const failedOn = $derived(!!d?.apply && !d.apply.ok);
	$effect(() => { void heard; if (untrack(() => failedOn || away)) void untrack(refresh); });
	// So does what another instance says it runs. Read again while it shows, or its silence wouldn't.
	const away = $derived(!!d?.reported?.length);
	const watching = $derived(failedOn || away || !!d?.undo?.overlap || !!d?.undo?.out || d?.state === 'planned' || d?.state === 'review' || d?.state === 'queued' || d?.state === 'gating' || d?.state === 'approved' || (d?.state === 'applying' && !!d.remote));
	$effect(() => {
		if (!watching) return;
		const t = setInterval(() => { void refresh(); if (failedOn && ended) void loadInst(); }, 20_000);
		return () => clearInterval(t);
	});
	const runnerLine = $derived(d ? runnerText(d) : undefined);
	const remoteLine = $derived(d ? remoteText(d) : undefined);
	const stop = $derived(STOPS.find((s) => d?.can?.includes(s.can)));
	const withdraw = $derived(d ? withdrawal(d) : undefined);
	const endedLine = $derived(d ? endedText(d) : undefined);
	const events = $derived(mergeEvents(fetched, live));

	async function act(f: () => Promise<Detail | { id: string }>) {
		// Held on to: the card may be gone when the call ends, and what it left belongs to this request.
		const kept = draft;
		busy = true; msg = ''; kept.noAnswer = '';
		try {
			const r = await f();
			if ('state' in r) d = r;
		} catch (e) {
			if (e instanceof NoAnswer) unanswered(kept);
			else if (e instanceof ApiError && (e.body.code === 'stale_round' || e.body.code === 'wrong_state')) {
				msg = e.body.code === 'stale_round' ? 'A newer round arrived. Review it before approving.' : clean(e.message);
				await Promise.all([load(), anyLost && loadLost()]); // what refused it shows before the buttons are back
			} else msg = e instanceof ApiError ? clean(`${e.body.code}: ${e.message}`) : 'Cannot reach Cuttle';
		} finally { busy = false; }
	}

	// Nothing is tried again by itself: the request is read, and the person goes by what it says.
	function unanswered(kept: Draft, more = '') {
		kept.noAnswer = `No answer from Cuttle: this may or may not have reached it. Look at what the request says before you try again.${more}`;
		kept.lost++;
	}

	// A diagram file's code change stays open until its diagram is drawn and shows the whole change; only then
	// does it fold, and only when it is out of the reader's sight (below the screen), so nothing moves under a
	// finger. What the reader opened or folded is kept for that file, round and commit: a new round starts over.
	let folded = $state<Record<string, boolean>>({});
	let chosen = $state<Record<string, boolean>>({});
	const codeEl: Record<string, HTMLElement | undefined> = {};
	const key = (f: FileDiff) => `${f.path}\n${d?.round}\n${d?.commit ?? ''}`;
	// What the card itself would show: a diagram file's code change is open until its diagram folded it; others are folded.
	const autoOpen = (f: FileDiff) => (f.diagram ? !folded[key(f)] : false);
	const isOpen = (f: FileDiff) => chosen[key(f)] ?? autoOpen(f);
	function covered(f: FileDiff, c: boolean | undefined) {
		const k = key(f);
		if (c !== true) { folded[k] = false; return; }
		const el = codeEl[k];
		if (el && el.getBoundingClientRect().top > window.innerHeight) folded[k] = true;
	}
	const byDiagram = (fs: FileDiff[]) => [...fs.filter((f) => f.diagram), ...fs.filter((f) => !f.diagram)];

	// The server cuts a title at 80 characters; say so, so it does not end mid-sentence without a sign.
	const cut = $derived(d ? titleCut(d.title, d.text) : false);
	const PROPOSAL = 'Use your proposal.';
	const useProposals = () => { draft.answers = questions.map((_, i) => draft.answers[i]?.trim() ? draft.answers[i] : PROPOSAL); return act(() => client.answer(d!.id, questions.map((q, i) => ({ q, a: draft.answers[i] })))); };

	const round = $derived(d ? latestRound(d) : undefined);
	const gate = $derived(d ? canApprove(d) : { ok: false });
	const undos = $derived(d ? undoLines(d) : []);
	const together = $derived(d ? togetherOf(d) : undefined);
	const override = $derived(d ? overrideOf(d) : undefined);
	const broken = $derived(d ? cutLinksOf(d) : undefined);
	const overrode = $derived(d ? overrodeText(d) : undefined);
	const ahead = $derived(d ? aheadLines(d) : undefined);
	const fix = $derived(d ? gitFixOf(d) : undefined);
	const now = $derived(d ? applyNowOf(d) : undefined);
	let sureNow = $state(''); // the offer that the second step is about
	const applyNow = () => { const o = d?.apply_now; sureNow = ''; return o && act(() => client.applyNow(d!.id, o)); };
	const again = $derived(d?.can?.includes('apply-again') ? againOf(d) : undefined);
	const onceMore = $derived(d ? againLines(d) : undefined);
	let sureAgain = $state(''); // the offer that the second step is about
	const applyAgain = () => { const o = again; sureAgain = ''; return o && act(() => client.applyAgain(d!.id, o.result)); };
	const going = $derived(d ? rolloutOf(d) : undefined);
	const unheard = $derived(d ? unheardText(d) : undefined);
	const planned = $derived(d ? rolloutPlanOf(d) : undefined);
	let sureRoll = $state(''); // the offer that the second step is about, and which click
	const roll = (what: 'stop' | 'without' | 'again') => { const o = d?.rollout_offer; sureRoll = ''; return o && act(() => client.rollout(d!.id, what, o.seen, what === 'again' ? endedHolds(o.holds) : undefined)); };
	// The second step is about one result: another one, or another request, asks again.
	let sure = $state('');
	const forDrawing = $derived(d ? drawingLine(d) : undefined);
	const drawn = $derived(d ? drawingNotes(d) : undefined);
	const reqs = $derived(round ? gateByReq(round.gate) : []);
	const added = $derived(d ? newUnits(d) : []);
	const unseen = $derived(screenNotices(round));
	const moves = $derived(d?.moves ? movesOf(d.moves) : undefined);
	const beside = $derived(d ? askedBeside(d) : undefined);
	const questions = $derived(d?.state === 'questions' ? (round?.questions ?? []) : []);
	// Reset typed answers only when the questions themselves change, not on every reload.
	const qkey = $derived(`${d?.round ?? 0}\n${questions.join('\n')}`);
	$effect(() => { void qkey; if (!untrack(() => d) || untrack(() => draft.qkey) === qkey) return; draft.qkey = qkey; draft.answers = untrack(() => questions).map(() => ''); });

	const sentPlan = (r: Detail) => ((draft.stepsWere = draft.steps.slice()), r); // nothing of the list is left to lose
	/** Changes the approved plan, and says whether Cuttle took it. A refused text is said at its box, as long as that is there. */
	async function steer(s: Steer): Promise<{ ok: boolean; why: string }> {
		let ok = false, why = '';
		await act(() => client.steerPlan(d!.id, s).then((r) => ((ok = true), r)));
		if (!ok && s.do === 'reword' && d?.plan_view?.edit?.includes(s.step)) { why = msg; msg = ''; }
		return { ok, why };
	}
	const revert = (ids?: string[]) => fileNew(() => client.revert(d!.id, ids), 'A revert');
	/** Files another request, and goes to it. */
	async function fileNew(send: () => Promise<{ id: string }>, what: string) {
		if (!d) return;
		const kept = draft;
		busy = true; msg = ''; kept.noAnswer = '';
		try { const r = await send(); location.hash = `#/requests/${encodeURIComponent(r.id)}`; }
		catch (e) {
			if (e instanceof NoAnswer) unanswered(kept, ` ${what} that was filed is in the list.`);
			else if (e instanceof ApiError && e.body.code === 'wrong_state') {
				msg = clean(e.message);
				await load(); // what is in the way shows before the button is back
			} else msg = e instanceof ApiError ? clean(`${e.body.code}: ${e.message}`) : 'Cannot reach Cuttle';
		}
		finally { busy = false; }
	}
	// A panel the reader taps open fades its content in; one the card opens by itself (a failed check, a change the diagram
	// does not show) is there at once, at full strength.
	function tapped(e: MouseEvent) {
		const sum = (e.target as Element).closest?.('summary');
		if (sum?.parentElement instanceof HTMLDetailsElement) sum.parentElement.classList.add('tapped');
	}
	const approveWith = (override?: string) => {
		const kept = draft, back = Object.values(kept.back), holds = endedHolds(d?.rollout_plan?.boxes.flatMap((b) => (b.held ? [{ name: b.name, ...b.held }] : [])));
		return d && act(() => client.approve(d!.id, { round: d!.round, commit: d!.commit ?? '', tree: d!.tree ?? '', ...(override ? { override } : {}), ...(back.length ? { put_back: back } : {}), ...(d!.rollout_plan?.by_hand?.length ? { by_hand: d!.rollout_plan.by_hand[0].commit } : {}), ...(holds ? { holds } : {}) })
			.then((r) => ((kept.back = {}), (kept.unticked = {}), r)));
	};
	const approve = () => approveWith();
	// Sent: if it comes back to review with the same result, the second step is asked again.
	const approveAnyway = (hash: string) => { sure = ''; return approveWith(hash); };
</script>

{#snippet code(f: FileDiff, label: string)}
	<details class="code" open={isOpen(f)} ontoggle={(e) => { const o = e.currentTarget.open; if (o !== autoOpen(f)) chosen[key(f)] = o; }} bind:this={codeEl[key(f)]}>
		<summary><Icon name="chevron-right" size={18} />{label}</summary>
		<pre class="diff">{#each diffLines(f.unified) as l}<span class={l.t}>{l.text}
</span>{/each}</pre>
	</details>
{/snippet}

<!-- A place can be in both lists of a revert: one note says why it is unticked. -->
{#snippet stays(unit: string, s: ReturnType<typeof staysText>, look: string)}
	{#if s}
		<div class={look} role="note" aria-label="Saved values that {clean(unit)} keeps">
			<p><b>{s.head}</b></p>
			<ul>{#each s.lines as l}<li>{l.text}{#if d?.state === 'review'}{@render box(l, !d.revert_of || !lostKeys.has(l.key ?? ''))}{/if}{#if l.whole}<details><summary><Icon name="chevron-right" size={18} />The whole value</summary><pre class="commands">{l.whole}</pre></details>{/if}</li>{/each}</ul>
			{#if s.end}<p>{s.end}</p>{/if}
		</div>
	{/if}
{/snippet}
{#snippet box(l: TickLine, first: boolean)}
	{@const k = l.key ?? ''}
	{#if l.tick}{@const t = l.tick}<label class="back"><input type="checkbox" aria-label={l.label} checked={draft.back[k] === t} disabled={wait || settling} onchange={(e) => tickBack(k, t, e.currentTarget.checked)} />{l.put}</label>{/if}
	{#if first && draft.unticked[k]}<p class="why" role="status">{untickedText(l)}</p>{/if}
{/snippet}
{#snippet leftOut(l?: LeftOut)}
	{#if l}<p class="notice">{l.say}</p><div class="said">{#each l.names as n}<div>{n}</div>{/each}</div>{/if}
{/snippet}

{#snippet undo()}
	{#if undos.length}<div class="undo" role="note" aria-label="What a revert takes out">{#each undos as l}<p class={l.amber ? 'flag amber' : ''}>{#each l.parts as p}{#if typeof p === 'string'}{p}{:else}<a href="#/requests/{encodeURIComponent(p.id)}">{p.title}</a>{/if}{/each}</p>{/each}</div>{/if}
{/snippet}

{#if !d}
	{#if msg}<p class="err" role="alert">{msg}</p>{:else}<div class="spin" role="status" aria-label="Loading"></div>{/if}
{:else}
<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions: delegation for the summaries inside; a key press on a summary is a click too -->
<article class="card" class:fresh={settling} onclick={tapped}>
	<h2>{clean(d.title)}{#if cut}…{/if}</h2>
	<p class="meta">{clean(reportedState(d, d.state))} · round {d.round} · ${d.cost_usd.toFixed(2)} · {clean(d.where.unit || d.where.page)}{d.timed_out ? ' · timed out' : ''}</p>
	{#if msg}<p class="err" role="alert">{msg}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}
	{#if naut}<p class="notice" role="status" aria-label="naut">{NAUT_MOVED[naut]}</p>{/if}
	{#if forDrawing}<p class="notice" role="note" aria-label="Round for the drawing">{forDrawing}</p>{/if}
	{#if drawn}
		<div class="notice drawn" role="note" aria-label="Warnings about the drawing">
			{#each drawn.lines as l}<p>{l}</p>{/each}
			{#if drawn.lists.length}<details><summary><Icon name="chevron-right" size={18} />The warnings</summary>{#each drawn.lists as x}<b>{x.head}</b><ul>{#each x.items as i}<li>{i}</li>{/each}</ul>{/each}</details>{/if}
			{#if drawn.words}<details aria-label="The round that is not shown"><summary><Icon name="chevron-right" size={18} />What the agent said of the round that isn't shown</summary><p>This is about a change that you don't see here, not about the one below.</p><div class="said"><Prose text={drawn.words} /></div></details>{/if}
		</div>
	{/if}
	{#if d.failed_reason}<p class="err">{clean(d.failed_reason)}</p>{/if}
	{#if d.state === 'failed'}{@render undo()}{/if}
	{#if overrode}<p class="notice" aria-label="Failed checks">{overrode}</p>{/if}
	{#if ahead}
		<div class={ahead.red ? 'flag red' : 'meta'} role={ahead.red ? 'status' : undefined} aria-label={ahead.red ? 'Ahead of the git server' : undefined}>{#each ahead.lines as l, i}<p>{#if ahead.red && !i}<b>{l}</b>{:else}{l}{/if}</p>{/each}</div>
	{/if}
	{#if onceMore}
		<div class="flag red" role="status" aria-label="Once more">{#each onceMore as l, i}<p>{#if i}{l}{:else}<b>{l}</b>{/if}</p>{/each}</div>
	{/if}
	{#if endedLine}
		<section aria-label="How it ended"><p class="notice">{endedLine}</p>{#if d.decision?.reason}<Prose text={d.decision.reason} />{/if}</section>
	{/if}
	{#if d.refs?.length}
		<p class="refs" aria-label="Filed for">Filed by {clean(d.service || d.by)} for {#each d.refs as r, i}{i ? ', ' : ''}<code>{clean(r.kind)}:{clean(r.id)}</code>{/each}</p>
	{:else if d.of_plan}
		<p class="refs" aria-label="Filed by">Filed by Cuttle for {clean(d.by)}: step {d.of_plan.step} of {d.of_plan.of} of <a href="#/requests/{encodeURIComponent(d.of_plan.wish)}">a plan</a>{#if d.plan_from}. {planFiledOn(d)}{/if}</p>
	{:else if d.from_instance}
		<p class="refs" aria-label="Filed by">{filedOn(d)}</p>
	{:else if d.via}
		<p class="refs" aria-label="Filed by">Filed by {byVia(d.by, d.via)}</p>
	{/if}

	<!-- What was asked comes first. A picked-up request is worked from the picker's words alone, so both show. -->
	<Asked text={d.text} label="What was asked" startOpen={!!d.via || !!d.from_instance} />
	{#if d.pickup_text}<Asked text={d.pickup_text} label="What {clean(d.picked_by)} asked, picking it up" />{/if}

	{#if round?.final}
		<section aria-label="What the agent says">
			<h3>Summary</h3><Prose text={round.final.summary} />
			{#if round.final.assumptions.length}<h3>Assumptions</h3>{#if olderThanSteps(d)}<p class="notice">{olderThanSteps(d)}</p>{/if}{#each round.final.assumptions as a}<Prose text={'- ' + a} />{/each}{/if}
			{#if round.final.overrides.length}<h3>Overrides</h3>{#each round.final.overrides as a}<Prose text={'- ' + a} />{/each}{/if}
		</section>
	{/if}

	{#if moves}
		<section aria-label="What moves">
			<h3>What the agent says about what moves</h3>
			{#if moves.amber}<p class="flag amber">{moves.amber}</p>{/if}
			{#if moves.nothing}<div class="move"><b>Nothing moves</b> <small>the agent says</small><Prose text={moves.nothing} /></div>{/if}
			{#each moves.lines as l}
				{#if l.how}<div class="move"><b>{clean(l.name)}</b> <small>{clean(l.how)}</small><Prose text={l.answer} /></div>
				{:else}<p class="flag amber"><b>{clean(l.name)}</b>: not said</p>{/if}
			{/each}
			{#if moves.other.length}<div class="move"><b>Also written there</b>{#each moves.other as o}<Prose text={'- ' + o} />{/each}</div>{/if}
			{#if moves.note}<p class="note">{moves.note}</p>{/if}
		</section>
	{/if}

	{#if d.flags.length}
		<section aria-label="Flags">
			{#each sortFlags(d.flags) as f}
				<p class="flag {f.severity}"><b>{clean(f.kind)}</b> {clean(f.detail)}{#if f.kind === 'ci-failed' && d.remote?.url && safeHref(d.remote.url)}{' '}<a href={safeHref(d.remote.url)} target="_blank" rel="noopener">Open the check</a>{/if}{#if f.paths?.length}<br /><small>{f.paths.map(clean).join(', ')}</small>{/if}</p>
			{/each}
		</section>
	{/if}

	{#if questions.length}
		<section aria-label="Questions">
			<h3>Questions</h3>
			{#if round?.questions_background}<Prose text={round.questions_background} />{/if}
			{@render leftOut(leftOutOf(round))}
			{#each questions as q, i}
				<label><Prose text={q} /><textarea rows="2" bind:value={draft.answers[i]}></textarea></label>
			{/each}
			<button class="primary" disabled={wait} onclick={useProposals}>Use all proposals</button>
			<button disabled={wait || draft.answers.some((a) => !a.trim())} onclick={() => act(() => client.answer(d!.id, questions.map((q, i) => ({ q, a: draft.answers[i] }))))}>Send answers</button>
		</section>
	{/if}

	<Plan {d} {draft} {wait} approve={(steps) => act(() => client.approvePlan(d!.id, d!.round, steps).then(sentPlan))} reject={() => act(() => client.reject(d!.id, draft.reason).then((r) => ((draft.reason = ''), sentPlan(r))))}
		file={(step, last) => act(() => client.fileStep(d!.id, step, last).then(() => client.get(d!.id)))} {steer} />

	{#if beside}
		<section aria-label="Questions beside the change">
			<h3>Questions beside the change</h3>
			<p class="notice">{beside.say}{#if d.state === 'review'}{' '}To answer, comment with the question's number: that starts another round.{/if}</p>
			{#if beside.background}<div class="said"><Prose text={beside.background} /></div>{/if}
			{@render leftOut(beside.left)}
			{#each beside.questions as q, i}<h4>Question {i + 1}</h4><div class="said"><Prose text={q} /></div>{/each}
		</section>
	{/if}

	{#if d.stands_on?.length || d.stands_more || d.sources_other?.length}<Stands units={d.stands_on ?? []} more={d.stands_more} other={d.sources_other} cut={d.sources_cut} />{/if}

	{#each KINDS as k}
		{#if d.diff[k].length}
			<section aria-label="Diff: {k}">
				<h3>{k}</h3>
				{#each byDiagram(d.diff[k]) as f (f.path)}
					{#if f.diagram}
						<details class="file">
							<summary><Icon name="chevron-right" size={18} />{clean(f.change)} {clean(f.path)}</summary>
							<p class="what">{fileLine(k, f)}</p>
							<DiagramView {client} {id} file={f} round={d.round} commit={d.commit ?? ''} auto oncover={(c) => covered(f, c)} />
							{#if f.binary}<p class="meta">binary file</p>{/if}
							{@render code(f, 'The code change')}
						</details>
					{:else}
						<p class="what">{fileLine(k, f)}</p>
						{@render code(f, 'Show the code change · ' + clean(f.path))}
					{/if}
				{/each}
			</section>
		{/if}
	{/each}

	{#if reqs.length}
		<section aria-label="Checks">
			<h3>Checks by requirement</h3>
			{#if added.length}<p class="notice">{newChecks(added)}</p>{/if}
			{#each reqs as r}
				<div class="req">
					<b>{clean(r.req) || 'No requirement cited'}</b>
					{#each r.results as x}<span class={x.blind ? 'notice' : x.seen ? 'seen' : x.ok ? 'ok' : 'bad'}><Icon name={x.blind ? 'exclamation-triangle' : x.seen ? 'eye' : x.ok ? 'check-circle' : 'x-circle'} size={16} /> {x.unit ? clean(x.unit) + ' ' : ''}{clean(x.text)}</span>{/each}
					{#each r.diagnostics as g}<p class="diag {g.severity}">{clean(g.severity)}: {g.about ? clean(g.about) + ': ' : ''}{clean(g.message)}{g.file ? ` (${clean(g.file)}${g.line ? ':' + g.line : ''})` : ''}</p>{/each}
				</div>
			{/each}
		</section>
	{/if}

	{#if d.picked_by}<p class="meta" aria-label="Picked up by">Picked up by {clean(d.picked_by)}. Only their own runner works it, and only they answer and comment.</p>{/if}

	{#if remoteLine}
		<section class="actions" aria-label="Remote">
			<p class="notice">{remoteLine}{#if d.waiting?.why === 'rollout' && d.waiting.request}{' '}<a href="#/requests/{encodeURIComponent(d.waiting.request)}">Open {clean(d.waiting.request)}</a>{/if}{#if d.remote?.url && safeHref(d.remote.url)}{' '}<a href={safeHref(d.remote.url)} target="_blank" rel="noopener">Open the check</a>{/if}</p>
			{#if stop}<button disabled={wait} onclick={() => act(() => client.stop(d!.id, stop.phase))}>{stopLabel(d!, stop)}</button><small>{stopWhat(d!, stop)}</small>{/if}
		</section>
	{/if}
	{#if unheard}<p class="flag amber" role="note" aria-label="Not heard at the end">{unheard}</p>{/if}
	{#if going}
		{@const seen = d.rollout_offer?.seen ?? ''}
		<section class="actions" aria-label="From one instance to the next">
			<h3>From one instance to the next</h3>
			<p class={going.stopped ? 'bad' : 'notice'}>{going.head}</p>
			<ul class="boxes">{#each going.lines as l}<li><b>{l.name}</b> <span class={l.tone === 'wait' ? '' : l.tone}>{l.text}</span></li>{/each}</ul>
			{#each going.notes as n}<p>{n}</p>{/each}
			{#if going.can.stop}<button disabled={wait} onclick={() => roll('stop')}>Stop here</button><small>{going.can.stop}</small>{/if}
			{#each [['again', going.can.again, 'Try again', 'Have it go on?'], ['without', going.can.without, `Go on without ${clean(d.rollout?.stop?.box ?? '')}`, 'Go on without knowing how it does there?']] as const as [what, says, label, ask]}
				{#if says}
					{#if sureRoll === what + seen}
						<div class="flag red" role="alert"><p><b>{ask}</b></p><p>{says}</p></div>
						<button class="reject" disabled={wait} onclick={() => roll(what)}>{label}</button>
						<button disabled={wait} onclick={() => (sureRoll = '')}>Back</button>
					{:else}<button disabled={wait} onclick={() => (sureRoll = what + seen)}>{label}</button>{/if}
				{/if}
			{/each}
		</section>
	{/if}
	{#if fix}
		<section aria-label="At the git server">
			<p>{fix.say}</p>
			<pre class="commands">{fix.commands}</pre>
		</section>
	{/if}
	{#if now}
		<section class="actions" aria-label="Apply now">
			{#if now.dropped}<p class="flag red">{now.dropped}</p>{/if}
			{#if now.blocked}<p class="meta">{now.blocked}</p>
			{:else if sureNow === now.key}
				<div class="flag red" role="alert"><p><b>Put this revert on the plant before the git server has it?</b></p>{#each now.lines as l}<p>{l}</p>{/each}</div>
				<button class="reject" disabled={wait} onclick={applyNow}>Apply now</button>
				<button disabled={wait} onclick={() => (sureNow = '')}>Back</button>
			{:else}<button disabled={wait} onclick={() => (sureNow = now.key)}>Apply now, push later</button>{/if}
		</section>
	{/if}
	{#if again}
		<section class="actions" aria-label="Try again">
			{#if sureAgain === again.key}
				<div class="flag red" role="alert"><p><b>{again.head}</b></p>{#each again.lines as l}<p>{l}</p>{/each}</div>
				<button class="reject" disabled={wait} onclick={applyAgain}>Put it on the plant</button>
				<button disabled={wait} onclick={() => (sureAgain = '')}>Back</button>
			{:else}<button disabled={wait} onclick={() => (sureAgain = again.key)}>Try again</button>{/if}
		</section>
	{/if}
	{#if d.can?.includes('pickup')}
		<section class="actions" aria-label="Pick up">
			<label for="pick-{d.id}">To take this on yourself, say what you want done. Your runner gets only your words, not {clean(d.by)}'s text or files.</label>
			<textarea id="pick-{d.id}" rows="3" placeholder="In your own words" bind:value={draft.mine}></textarea>
			<button disabled={wait || !draft.mine.trim()} onclick={() => act(() => client.pickup(d!.id, draft.mine).then((r) => ((draft.mine = ''), r)))}>Pick up</button>
		</section>
	{/if}
	{#if d.can?.includes('drop')}
		<section class="actions" aria-label="Drop">
			<button disabled={wait} onclick={() => act(() => client.drop(d!.id))}>Drop the pickup</button>
			<small>It goes back to the shared queue as {clean(d.by)} wrote it.</small>
		</section>
	{/if}
	{#if d.state === 'queued' && d.next_round}
		<section aria-label="Queued"><p class="notice">{NEXT_ROUND[d.next_round] ?? 'Queued.'}</p>
			{#if d.conflict}<pre class="diff">{clean(d.conflict)}</pre>{/if}
		</section>
	{/if}

	{#if d.state === 'approved' || d.state === 'applying'}
		{#each Object.keys(toPut).sort() as u}
			<p class="notice" role="note" aria-label="To be put back: {clean(u)}">{clean(u)} starts with {toPut[u].length === 1 ? 'an old value' : `${toPut[u].length} old values`} of what the reverted {(d.reverts?.length ?? 0) > 1 ? 'changes' : 'change'} lost: {toPut[u].map(clean).join(', ')}.</p>
		{/each}
		{#each Object.keys(toSet).sort() as u}
			<p class="notice" role="note" aria-label="To start with new values: {clean(u)}">{clean(u)} starts with the new initial {toSet[u].length === 1 ? 'value' : 'values'} of this change, not with {toSet[u].length === 1 ? 'the saved one' : 'the saved ones'}: {toSet[u].map(clean).join(', ')}.</p>
		{/each}
	{/if}
	{#if d.state !== 'review'}
		{#each staysSaid(d, toPut, toSet) as x}
			{@render stays(x.unit, staysText(x.unit, x.lines, 'then', undefined, x.at), 'notice')}
		{/each}
	{/if}
	{#if d.merge || d.apply}
		<section aria-label="Result">
			<h3>Result</h3>
			{#if d.merge}<p>Merged into main as <code>{clean(d.merge).slice(0, 12)}</code>.</p>{/if}
			{#if d.apply}
				{@const head = resultHead(d.apply, d.state, d.remote, d.reported_on)}
				<p class={head.tone}>{head.text}</p>
				{#each changeLines(d) as l}<p class="unit {l.bad ? 'bad' : ''}">{l.text}</p>{/each}
				{#if d.apply.error}<p class="bad">The last try didn't get to any unit: {clean(d.apply.error)}{#if d.apply.units.length}. What each unit runs is from the try before:{/if}</p>{/if}
				{#if d.apply.at_start}<p class="notice">{atStartText(d.apply)}</p>{/if}
				{#each d.apply.units.filter((u) => !(d?.apply?.none_here && u.ok && u.action === 'none')) as u}
					<p class="unit {u.ok ? 'ok' : 'bad'}"><b>{clean(u.unit)}</b> {clean(unitSaid(u))}{u.error ? ` (${clean(u.error)})` : ''}</p>
					{@const runs = runsNow(d, u.unit, inst)}
					{#if runs}<p class="unit">{runs}</p>{/if}
					{#if newFailed(d, added, u)}<p class="unit">{newFailed(d, added, u)}</p>{/if}
					{@const undone = undoneText(u)}
					{#if undone}
						<div class="notice" role="note" aria-label="Saved values of {clean(u.unit)}">
							<p>{undone.head}</p>
							{#if undone.lines.length}<ul>{#each undone.lines as l}<li>{l}</li>{/each}</ul>{/if}
							{#if undone.rest}<details><summary><Icon name="chevron-right" size={18} />Other values that changed</summary><p>{undone.rest}</p></details>{/if}
						</div>
					{/if}
					{@const lost = lostText(u, old[u.unit])}
					{#if lost}
						<div class="notice lost" role="note" aria-label="Saved values that {clean(u.unit)} didn't take over">
							<p><b>{lost.head}</b>{#if lost.at}{' '}{lost.at}{/if}</p>
							{#if lost.lines.length}<ul>{#each lost.lines as l}<li>{l.text}{#if l.whole}<details><summary><Icon name="chevron-right" size={18} />The whole value</summary><pre class="commands">{l.whole}</pre></details>{/if}</li>{/each}</ul>{/if}
							{#if lost.end}<p>{lost.end}</p>{/if}
						</div>
					{/if}
					{@render stays(u.unit, staysText(u.unit, u.stays?.lines, 'after', old[u.unit]), 'notice')}
					{#if u.no_copy}<p class="notice">{NO_COPY}</p>{/if}
					{#if u.put_back?.length}<ul class="notice" aria-label="Old values of {clean(u.unit)}">{#each putBackLines(u) as l}<li>{l}</li>{/each}</ul>{/if}
					{#if u.set_init?.length}<ul class="notice" aria-label="New initial values of {clean(u.unit)}">{#each setInitLines(u) as l}<li>{l}</li>{/each}</ul>{/if}
				{/each}
				{#if !d.apply.ok && !d.apply.units.length && d.remote?.detail && !head.whole}<p>{clean(d.remote.detail)}</p>{/if}
				{#if !d.apply.ok && d.state !== 'applying'}<p class="meta">{d.remote?.detail && !d.apply.units.length ? '' : 'Main keeps the change. '}{again ? 'Try again, above, puts it on the plant once more. ' : ''}A revert files a new request.</p>{/if}
				{#if !d.apply.ok && d.decision?.overrode}<p class="notice">It was approved although checks failed, and main keeps it. After a restart of Cuttle, a unit that still can't run it goes back to what it ran before, and stays off if there is nothing to go back to.</p>{/if}
			{/if}
			{#each sinceStart as l}<p class="notice">{l}</p>{/each}
			{#if canRevert(d)}{@render undo()}<div class="reverts"><button disabled={wait || !!d.undo?.overlap || !!d.undo?.out} onclick={() => revert()}>Revert this change</button>{#if together}<button disabled={wait} onclick={() => revert(together.ids)}>{together.label}</button>{/if}</div>{/if}
		</section>
	{/if}

	{#if d.attachments.length}
		<section aria-label="Attachments"><h3>Attachments</h3>
			{#each d.attachments as a}
				<!-- Served from a cookieless path as a download; never rendered inline. -->
				<p>{#if safeFileUrl(a.url)}<a href={safeFileUrl(a.url)} download rel="noopener">{clean(a.name)}</a>{:else}{clean(a.name)} (no download){/if} <small>{clean(a.kind)} · {Math.ceil(a.size / 1024)} KB</small></p>
			{/each}
		</section>
	{/if}

	{#if d.twins.length}
		<section aria-label="Twins"><h3>Try it</h3>
			{#each d.twins as t}{#if safeHref(t.url)}<a href={safeHref(t.url)} target="_blank" rel="noopener">Twin of {clean(t.unit)}</a>{' '}{/if}{/each}
			{#if newTwin(added, d.twins)}<p class="notice">{newTwin(added, d.twins)}</p>{/if}
			<TwinNotes twins={d.twins} />
		</section>
	{/if}

	{#if d.comments.length || d.answers.length}
		<section class="talk" aria-label="Conversation">
			{#each d.answers as a}<p><small>round {a.round}{a.by ? ` · answered by ${byVia(a.by, a.via)}` : ''}</small> Q: {clean(a.q)}<br />A: {clean(a.a)}</p>{/each}
			{#each d.comments as c}<p><small>round {c.round} · {byVia(c.by, c.via)}</small> {clean(c.text)}</p>{/each}
		</section>
	{/if}

	{#if events.length}
		<section aria-label="Activity"><h3>Activity</h3>
			<ul class="log">{#each events.slice(-40) as e}<li><small>{clean(e.kind)}</small> {clip(clean(e.text))}</li>{/each}</ul>
		</section>
	{/if}

	{#if runnerLine}<p class="notice" aria-label="Runner">{runnerLine}</p>{/if}
	{#if d.interrupted}<p class="notice">{d.interrupted} {d.interrupted === 1 ? 'round was' : 'rounds were'} cut off; at 3 the request fails.</p>{/if}

	{#if withdraw}
		<section class="actions" aria-label="Withdraw">
			<textarea rows="1" aria-label="Reason to withdraw" placeholder="Reason to withdraw (optional)" bind:value={draft.withdraw}></textarea>
			<button class="reject" disabled={wait || settling} onclick={() => act(() => client.withdraw(d!.id, withdraw.phase, withdraw.round, draft.withdraw).then((r) => ((draft.withdraw = ''), r)))}>Withdraw</button>
			<small>{withdraw.what}</small>
		</section>
	{/if}
	{#if d.state === 'review'}
		<section class="actions" aria-label="Decide">
			{@render undo()}
			{#if planned}
				<div role="group" aria-label="How it goes to the instances">
					{#if planned.hand}
						<div class="flag amber"><p>{planned.hand.head}</p><ul>{#each planned.hand.commits as c}<li><code>{c.sha}</code> {c.text}</li>{/each}</ul>{#if planned.hand.more}<p>And {planned.hand.more} more.</p>{/if}<p>{planned.hand.end}</p></div>
					{/if}
					{#each planned.troubles as x}<div class="flag amber"><p>{x.text}</p>{#if x.command}<pre class="commands">{x.command}</pre>{/if}</div>{/each}
					{#if planned.lines.length}
						<p>It goes to one instance after the other:</p>
						<ol class="boxes">{#each planned.lines as l}<li><b>{l.name}</b> {l.text}</li>{/each}</ol>
					{/if}
					{#each planned.notes as n}<p class="meta">{n}</p>{/each}
				</div>
			{/if}
			{#each d.also_puts ?? [] as a}
				{@const t = alsoText(a)}
				<p class="notice" role="note" aria-label="Also on {clean(a.unit)}">{t.pre}{#each t.items as it, i}{i === 0 ? '' : i < t.items.length - 1 || t.more ? ', ' : ' and '}{it.word}<a href="#/requests/{encodeURIComponent(it.id)}">{clean(it.id)}</a>{/each}{#if t.more} and {t.more} more{/if}{t.post}</p>
			{/each}
			{#each d.saved ?? [] as c}
				{@const s = savedText(c, old[c.unit], !!d.also_puts?.some((a) => a.unit === c.unit))}
				<div class={s.mild ? 'saved' : 'flag amber saved'} role="note" aria-label="Saved values{c.unit ? ` of ${clean(c.unit)}` : ''}">
					<p>{#if s.mild}{s.head}{:else}<b>{s.head}</b>{/if}{#if s.at}{' '}{s.at}{/if}</p>
					{#if s.lines.length}<ul>{#each s.lines as l}<li>{l.text}{#if l.whole}<details><summary><Icon name="chevron-right" size={18} />The whole value</summary><pre class="commands">{l.whole}</pre></details>{/if}</li>{/each}</ul>{/if}
					{#if s.end}<p>{s.end}</p>{/if}
					{#if s.left}<details><summary><Icon name="chevron-right" size={18} />What isn't checked</summary><p>{SAVED_LEFT_OUT}</p></details>{/if}
				</div>
				{@render stays(c.unit, staysText(c.unit, c.stays, 'before', old[c.unit]), 'flag amber saved')}
			{/each}
			{#each d.revert_of ? Object.keys(reverted).sort() : [] as u}
				{@const s = revertedText(u, reverted[u], (d.reverts?.length ?? 0) > 1)}
				<div class="flag amber saved" role="note" aria-label="Lost by the reverted change{u ? `: ${clean(u)}` : ''}">
					<p><b>{s.head}</b>{#if s.at}{' '}{s.at}{/if}</p>
					{#if s.lines.length}<ul>{#each s.lines as l, i}<li>{l.text}{@render box(l, s.lines.findIndex((x) => x.key === l.key) === i)}{#if l.whole}<details><summary><Icon name="chevron-right" size={18} />{l.cut ? 'The beginning of the value' : 'The whole value'}</summary><pre class="commands">{l.whole}</pre></details>{/if}</li>{/each}</ul>{/if}
					{#if s.end}<p>{s.end}</p>{/if}
				</div>
			{/each}
			{#each untickedElsewhere(draft.unticked, reverted, old) as l}<p class="why" role="status">{l}</p>{/each}
			{#each broken ? unseen.filter((n) => !n.cut) : unseen as n}<p class="flag amber" aria-label={n.links ? 'About tag links' : 'About the screens'}>{#if n.unit}<b>{clean(n.unit)}</b>{/if} {clean(n.message)}</p>{/each}
			{#if override}
				<div class="flag red" role="group" aria-label="Failed checks">
					<p><b>Checks failed on this revert.</b></p>
					{#each override.steps as s}<p>{clean(s)}</p>{/each}
					<ul>{#each override.findings as f}<li>{clip(clean(f))}</li>{/each}</ul>
					{#if override.more}<p>And {override.more} more, in the checks above.</p>{/if}
				</div>
				{#if sure === override.hash}
					<p class="flag red" role="alert"><b>{override.count}, listed above. The screens were not looked at by Cuttle.</b> Cuttle puts this revert on the plant anyway.{#if d.undo?.mixed}{' '}{NOT_RUN_BEFORE}{/if} A unit that doesn't start with it is put back as it runs now.</p>
					<button class="reject" disabled={wait || settling} onclick={() => approveAnyway(override.hash)}>Approve anyway</button>
					<button disabled={wait} onclick={() => (sure = '')}>Back</button>
				{:else}
					<button disabled={wait || settling} onclick={() => (sure = override.hash)}>Approve although checks failed</button>
				{/if}
			{:else if broken && gate.ok}
				<div class="flag red" role="group" aria-label="Broken links">
					<p><b>This revert breaks links between units.</b> No value comes over them until another change mends them.</p>
					<ul>{#each broken.links as l}<li>{clip(clean(l))}</li>{/each}</ul>
					{#if broken.more}<p>And {broken.more} more, in the checks above.</p>{/if}
				</div>
				{#if sure === broken.hash}
					<p class="flag red" role="alert"><b>Approve with the broken links listed above?</b> Until they are mended, those units get nothing over them.</p>
					<button class="reject" disabled={wait || settling} onclick={() => approveAnyway(broken.hash)}>Approve with broken links</button>
					<button disabled={wait} onclick={() => (sure = '')}>Back</button>
				{:else}
					<button disabled={wait || settling} onclick={() => (sure = broken.hash)}>Approve…</button>
				{/if}
			{:else}
				{#if beside}<p class="notice" role="note" aria-label="Questions">{besideText(beside)}</p>{/if}
				<button class="primary" disabled={wait || settling || !gate.ok} onclick={approve}>Approve</button>
				{#if !gate.ok}<span class="why" role="status">{gate.reason}</span>{/if}
			{/if}
			<textarea rows="2" placeholder="Comment: another round" bind:value={draft.comment}></textarea>
			{#if draft.on && draft.on !== d.round}<p class="notice" role="note" aria-label="Your comment">You began this comment on round {draft.on}: a question's number in it means a question of that round. For this round's, clear it and write it again.</p>{/if}
			<button disabled={wait || !draft.comment.trim()} onclick={() => act(() => client.comment(d!.id, draft.comment, draft.on || d!.round).then((r) => ((draft.comment = ''), r)))}>Comment</button>
			<textarea rows="1" placeholder="Reason to reject" bind:value={draft.reason}></textarea>
			<button class="reject" disabled={wait} onclick={() => act(() => client.reject(d!.id, draft.reason).then((r) => ((draft.reason = ''), r)))}>Reject</button>
		</section>
	{/if}
	<!-- Laid over the page, at the bottom: it moves no button, and is seen however far down the card is read.
	     What got no answer stays until the next action or its dismiss: it takes the taps on it, which must not
	     reach a button underneath, and the card gets room to scroll clear of it. -->
	{#if draft.noAnswer}
		<div style:height="{lineH + 24}px"></div>
		<div class="unread lost" bind:offsetHeight={lineH}>
			<p class="err" role="alert">{draft.noAnswer}{held ? ' The request is not read again yet.' : ''}</p>
			<button type="button" aria-label="Dismiss" onclick={dismiss}><Icon name="x-mark" /></button>
		</div>
	{:else if slow}<p class="notice unread" role="status">Not read again since this tab was shown.</p>{/if}
</article>
{/if}

<style>
	.commands { background: #111; padding: 8px; white-space: pre-wrap; overflow-wrap: anywhere; margin: 8px 0; border-radius: 6px; }
	/* Type scale: 13 small, 15 body, 17 section, 22 title. Space scale: 4 8 12 16 24. Touch targets 44. */
	/* No word may make the page wider than a phone: what lies beside the screen is not seen. */
	.card { font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; color: #e8e6e0; max-width: 900px; margin: 0 auto; padding: 16px; overflow-wrap: anywhere; }
	h2 { margin: 0 0 4px; line-height: 1.25; font-size: 22px; font-weight: 650; letter-spacing: -0.01em; }
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	.meta, small { opacity: 0.7; font-size: 13px; }
	p { margin: 8px 0; }
	.flag { padding: 8px 12px; border-left: 4px solid #888; background: #232321; border-radius: 0 6px 6px 0; margin: 8px 0; }
	.flag.red { border-color: #ff5252; } .flag.amber { border-color: #f0b429; }
	.what { margin: 8px 0 4px; font-weight: 600; }
	summary { cursor: pointer; padding: 8px 0; min-height: 44px; box-sizing: border-box; display: flex; align-items: center; gap: 8px; list-style: none; }
	summary::-webkit-details-marker { display: none; }
	details > summary :global(.icon) { opacity: 0.7; }
	details[open] > summary :global(.icon) { transform: rotate(90deg); }
	details.file { border-top: 1px solid #2c2c29; }
	.diff { background: #111; padding: 8px; overflow: auto; font: 12px/1.45 ui-monospace, SFMono-Regular, Menlo, monospace; margin: 8px 0; border-radius: 6px; }
	.diff .add { color: #7ee787; display: block; } .diff .del { color: #ff8a80; display: block; }
	.diff .hunk { color: #9ecbff; display: block; } .diff .ctx { display: block; }
	.req { display: flex; flex-wrap: wrap; gap: 4px 12px; align-items: baseline; padding: 12px 0; border-top: 1px solid #333; }
	.req b { flex-basis: 100%; }
	.req span { display: inline-flex; gap: 4px; align-items: center; }
	.diag { flex-basis: 100%; margin: 0; font-size: 13px; } .ok { color: #7ee787; } .bad { color: #ff8a80; }
	.reverts { display: flex; flex-wrap: wrap; gap: 12px; }
	.back { display: flex; gap: 12px; align-items: center; min-height: 44px; cursor: pointer; font-weight: 600; } .back input { width: 22px; height: 22px; flex: none; margin: 0; }
	.actions { display: grid; gap: 12px; margin-top: 24px; }
	textarea { width: 100%; box-sizing: border-box; background: #111; color: inherit; border: 1px solid #555; border-radius: 6px; padding: 10px; font: inherit; }
	/* Cuttle's own numbers stand outside the box that holds the agent's words, whose headings can say anything. */
	section[aria-label="Questions beside the change"] h4 { margin: 20px 0 8px; font-size: 17px; } .said { padding: 4px 12px; background: #1b1b19; border-left: 4px solid #555; border-radius: 0 6px 6px 0; overflow-wrap: anywhere; }
	section[aria-label="Questions"] label { display: grid; gap: 8px; margin: 16px 0; }
	button { cursor: pointer; border: 1px solid #666; border-radius: 6px; background: #2a2a27; color: inherit; padding: 10px 16px; min-height: 44px; font: inherit; }
	button.reject { color: #ff8a80; border-color: #6b3a37; background: transparent; }
	button.primary { background: #1d4d2b; border-color: #2f7a45; } button[disabled] { opacity: 0.5; cursor: default; }
	.move { margin: 8px 0; } .move small { opacity: .75; }
	.notice { color: #f0b429; } .drawn details { color: #e8e6e0; }
	.unread { position: fixed; left: 12px; right: 12px; bottom: 12px; z-index: 10; margin: 0; padding: 10px 12px; background: #232321; border: 1px solid #666; border-radius: 8px; pointer-events: none; }
	.unread.lost { pointer-events: auto; display: flex; gap: 8px; align-items: flex-start; }
	.lost p { margin: 0; flex: 1; } .lost button { flex: none; min-width: 44px; min-height: 44px; padding: 0; display: grid; place-items: center; }
	.log { list-style: none; padding: 0; margin: 0; max-height: 200px; overflow: auto; font-size: 13px; } .unit { margin: 4px 0; }
	.err, .why { color: #ff8a80; } a { color: #9ecbff; }
	.spin { width: 28px; height: 28px; margin: 64px auto; border: 3px solid #3a3a37; border-top-color: #9ecbff; border-radius: 50%; animation: spin 0.8s linear infinite; }
	@keyframes spin { to { transform: rotate(360deg); } }
	/* Motion: short and calm. The card slides in when opened from the list, a panel's content fades in, the chevron turns,
	   and a card that moved to a new round flashes once. prefers-reduced-motion: none of it, only the spinner turns, slowly. */
	.card { animation: enter 200ms ease-out; position: relative; } /* once: this property never changes while the card stays */
	.card.fresh::after { content: ''; position: absolute; inset: 0; pointer-events: none; border-radius: 8px; animation: flash 1s ease-out; }
	.card :global(details.tapped[open] > :not(summary)) { animation: reveal 180ms ease-out; }
	details > summary :global(.icon) { transition: transform 150ms ease; }
	button { transition: background-color 120ms, opacity 120ms; }
	@keyframes enter { from { opacity: 0; transform: translateY(8px); } }
	@keyframes reveal { from { opacity: 0; transform: translateY(-4px); } }
	@keyframes flash { 0% { background-color: rgba(240, 180, 41, 0.16); } 100% { background-color: transparent; } }
	@media (prefers-reduced-motion: reduce) {
		.card, .card.fresh::after, .card :global(details.tapped[open] > :not(summary)), details > summary :global(.icon), button { animation: none; transition: none; }
		.spin { animation-duration: 3s; }
	}
</style>
