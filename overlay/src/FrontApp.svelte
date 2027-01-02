<script lang="ts">
	import Icon from './Icon.svelte';
	import { onMount } from 'svelte';
	import { FRONT, loginUrl, makeClient } from './api';
	import Card from './Card.svelte';
	import Hold from './Hold.svelte';
	import Composer from './Composer.svelte';
	import Studio from './Studio.svelte';
	import { routeOf } from './route';
	import { newDraft, type Draft } from './drafts.svelte';
	import { stepsEdited } from './plan';
	import { aheadNotice, reportedState, followLines, promotedLines, reportedLines, startNotice, safeHref, keptValues, linkLines, notCopied, NO_COPY, NAUT_MOVED } from './card';
	import { clean } from './safe';
	import { farCard, farHost, farState, farTrouble, noRight, refused, RETRY, rowNotes, startFeed } from './panel';
	import { mergeEvents } from './card';
	import type { AgentEvent, AheadRevert, BuilderPage, Summary, UnitStatus, InstanceEvent, StartFailed, Follows, ReportedInstance, Promoted } from './types';

	// The reef front's own page (/_reef/): the list, and the review card for #/requests/<id>. Studio is
	// at #/studio/<id> and the site at #/site; nothing links to them.
	// An expired session sends the person to sign in, then back here.
	// Not while something typed would be lost with the page: then the page says so and stays.
	let ended = $state(false);
	const typed = () => (begun && holds) || [...drafts.values()].some((d) => stepsEdited(d) || [d.comment, d.reason, d.withdraw, d.mine, ...d.answers].some((s) => s.trim()));
	const client = makeClient(FRONT, async (...a) => { const r = await fetch(...a); if (r.ok) ended = false; return r; },
		() => { if (typed()) ended = true; else location.assign(loginUrl(FRONT)); });
	// The new request's own client doesn't leave the page when the session has ended: the text would be lost. The form says so instead.
	const filing = makeClient(FRONT);
	let rows = $state<Summary[]>([]);
	let hash = $state(location.hash);
	let down = $state(false);
	let stub = $state(false);
	let units = $state<UnitStatus[]>([]);
	let uncopied = $state<string[]>([]); // units that run although no copy of their saved values could be made
	// Unsent text per request id: the card is unmounted on Back, the draft is not.
	const drafts = new Map<string, Draft>(); // plain: made during render, each draft is reactive itself
	const draftOf = (k: string) => { let d = drafts.get(k); if (!d) drafts.set(k, (d = newDraft())); return d; };
	let all = $state<UnitStatus[]>([]); // also those without a page
	const linked = (u?: UnitStatus[]) => (u ?? []).filter((x) => x.url && safeHref(x.url));
	let ahead = $state<AheadRevert[]>([]);
	let older = $state<StartFailed[]>([]); // units that don't run what Reef started on
	let unsaved = $state<UnitStatus[]>([]); // units whose saved values aren't copied now, or weren't when a run ended
	let cut = $state<{ text: string; bad: boolean }[]>([]); // what units read of others and don't get
	const cutOf = (u?: UnitStatus[]) => (u ?? []).flatMap((x) => linkLines(x.unit, x.links ?? []));
	const unsavedOf = (u?: UnitStatus[]) => (u ?? []).filter((x) => x.not_copied || x.kept?.length);
	let naut = $state<InstanceEvent['naut_moved']>();
	let name = $state(''); // this instance's; '' until it is read
	let promoted = $state<Promoted>(), takenOver = $state<string>(), runners = $state(0);
	let follows = $state<Follows>(); // requests are worked and approved on the builder, not here
	let builder = $state<BuilderPage>(); // the list is of requests that this instance passed on to it
	let trouble = $state(''); // why the builder's list can't be had now
	let onlyReports = $state(false); // its token isn't for requests: no way into the form, and one that is open stays
	let sentNote = $state('');
	const mayFile = $derived(!follows || !!follows.requests);
	let others = $state<ReportedInstance[]>([]); // what the instances that follow this one say of themselves
	// The states in which a revert goes onto the plant first, or stops doing so. Asking costs a health check of every unit.
	const ABOUT_AHEAD = ['approved', 'applying', 'rolling-out', 'stopped', 'applied', 'applied-here', 'unconfirmed', 'merged', 'apply-failed'];
	let asks = 0;
	let instStale = false; // not read since the page was shown again
	let instRetry: ReturnType<typeof setTimeout> | undefined;
	function instance() {
		const mine = ++asks; // an older answer never shows over a newer one
		clearTimeout(instRetry);
		client.instance().then((i) => { if (mine === asks) { instStale = false; name = i.instance; stub = !!i.stub; naut = i.naut_moved; follows = i.follows; promoted = i.promoted; takenOver = i.taken_over; runners = i.runners?.length ?? 0; others = i.instances ?? []; all = i.units ?? []; ahead = i.ahead ?? []; older = i.start_failed ?? []; unsaved = unsavedOf(i.units); cut = cutOf(i.units); uncopied = (i.units ?? []).filter((u) => u.last_apply?.no_copy).map((u) => clean(u.unit)); units = linked(i.units); } }, (e) => { if (mine === asks && instStale && !refused(e)) instRetry = setTimeout(instance, RETRY); });
	}
	onMount(() => { instance(); return () => clearTimeout(instRetry); });
	let live = $state<Record<string, AgentEvent[]>>({});
	let told = $state(0); // state events of the open request
	let steps = $state<string[]>([]); // the requests of the open plan's steps
	// A step is a request of its own. One that the list doesn't hold may have been filed since the card was read.
	const ofPlan = (of: string) => steps.includes(of) || (!!steps.length && !rows.some((r) => r.id === of));
	let heard = $state(0); // instance events
	let shown = $state(0); // times the page was shown again after being hidden
	onMount(() => startFeed({ base: FRONT, onInstance: (i) => { heard++; naut = i.naut_moved; follows = i.follows; promoted = i.promoted; takenOver = i.taken_over; runners = i.runners?.length ?? 0; others = i.instances ?? []; unsaved = unsavedOf(i.units); cut = cutOf(i.units); if (i.follows) { units = linked(i.units); all = i.units ?? []; } }, onState: (e) => { if (e.id === on || ofPlan(e.id)) told++; if (ABOUT_AHEAD.includes(e.state) || ahead.some((a) => a.request === e.id)) instance(); }, list: () => client.list().then((r) => { builder = r.builder; trouble = ''; onlyReports = false; return r; }, (e) => { trouble = farTrouble(e); if (noRight(e)) { onlyReports = true; builder = undefined; rows = []; } throw e; }), onRows: (r) => { for (const x of r) draftOf(x.id); rows = r; },  onDown: (x) => (down = x),
		// Shown again, everything is read at once, and once more when the stream is back.
		onShown: () => { shown++; told++; instStale = true; instance(); }, onCaughtUp: () => { told++; instStale = true; instance(); },
		onEvent: (e) => {
			// Keep events only for the open card; others are fetched when opened.
			if (e.id === id) live = { [e.id]: mergeEvents(live[e.id] ?? [], [e], 100) };
		} }));
	const route = $derived(routeOf(hash));
	const id = $derived(route.page === 'review' ? route.id : '');
	const on = $derived(route.page === 'site' ? '' : route.id); // the request that the page is about, as a card or in Studio
	let full = $state(false);
	$effect(() => { void hash; void ended; full = false; }); // full screen would hide that the session has ended
	const toReview = $derived(builder ? 0 : rows.filter((r) => r.state === 'review').length);
	const tick = $derived((() => { const r = rows.find((x) => x.id === on); return `${r ? `${r.state}/${r.round}/${r.picked_by ?? ''}/${r.remote_wait ?? ''}` : ''}/${told}`; })()); // the list is capped: told counts for a request it doesn't hold too
	const NEW = '#/new';
	const writing = $derived(route.page === 'review' && route.writing && mayFile);
	let begun = $state(false); // the form stays, hidden, while the list or a card is looked at: its text and an unanswered send are kept
	let holds = $state(false); // there is something in that form
	$effect(() => { if (writing) { begun = true; sentNote = ''; } });
	function onsent(sent: string, before = false) {
		begun = false;
		if (follows) { // its card is on the builder
			sentNote = before ? `This is request ${sent}, which was sent a moment ago.` : `Request ${sent} is on the builder.`;
			if (location.hash === NEW) location.hash = '#/';
			return;
		}
		if (location.hash === NEW) location.hash = `#/requests/${encodeURIComponent(sent)}`;
	}
	// Units that couldn't start count: they are there.
	const empty = $derived(!!name && !follows && !all.length && !older.length);
</script>

<svelte:window onhashchange={() => (hash = location.hash)} />
{#snippet gone()}{#if ended}<p class="ended" role="alert">Your session has ended. What you typed is still here. <a href={loginUrl(FRONT, { pathname: '/_reef/', search: '', hash: '' })} target="_blank" rel="noopener">Sign in in a new tab</a>, then come back to this one.</p>{/if}{/snippet}
{#if route.page === 'review'}{@render gone()}{:else}
	<div class="shell" role="main">
		<header inert={full}>
			{@render gone()}
			<nav class="pages" aria-label="Pages">
				{#if route.page === 'studio'}<a href={hash} aria-current="page">Studio</a>{:else}<a href="#/site" aria-current="page">Site</a>{/if}
				<a href="#/">Review{toReview ? ` (${toReview})` : ''}</a>
			</nav>
			{#if stub}<p class="err" role="status">Development stand-in: no real agent runs here.</p>{/if}
			{#if down}<p class="err" role="alert">Cannot reach Reef</p>{/if}
		</header>
		{#if route.page === 'studio'}{#key route.id}<Studio {client} id={route.id} {tick} bind:full />{/key}{:else}<h1>Site</h1><p class="hint">The site has nothing to show yet.</p>{/if}
	</div>
{/if}
<!-- Hidden and not gone while another page is shown: the form in it keeps its text. -->
<main class:open={!!id || writing} class:away={route.page !== 'review'}>
	<nav aria-label="Requests">
		{#if stub}<p class="err" role="status">Development stand-in: no real agent runs here.</p>{/if}
		{#if down}<p class="err" role="alert">Cannot reach Reef</p>{/if}
		{#each ahead as a (a.request)}{@const t = aheadNotice(a)}<p class="ahead" role="status" aria-label="Ahead of the git server"><b>{t.before}<a href="#/requests/{encodeURIComponent(a.request)}">{a.request}</a>{t.after}</b></p>{/each}
		{#each older as u (u.unit + u.request)}{@const t = startNotice(u)}<p class="ahead" role="status" aria-label="Since Reef's start"><b>{t.before}{#if u.request}<a href="#/requests/{encodeURIComponent(u.request)}">{u.request}</a>{/if}{t.after}</b></p>{/each}
		{#if follows}{@const f = followLines(follows, all)}
			{#each f.bad as l (l)}<p class="ahead" role="status">{l}</p>{/each}
			<Hold {client} {follows} units={all} onDone={(i) => { follows = i.follows; all = i.units ?? []; units = linked(i.units); }} />
			<p class="now" role="status">{f.now}</p>
		{/if}
		{#if takenOver}<p class="ahead" role="status">THIS MACHINE IS NO LONGER THE BUILDER. {clean(takenOver)}. Its units run on, and nothing approved here goes out. To have it follow the new builder, see "The old builder comes back" in docs/Git-server.md.</p>{/if}
		{#if promoted}{@const p = promotedLines(promoted, runners)}
			{#if p.todo}<p class="ahead" role="status">{p.todo}</p>{/if}
			<p class="now" role="status">{p.now}</p>
		{/if}
		{#if naut}<p class="ahead" role="status">{NAUT_MOVED[naut]}</p>{/if}
		{#each cut as l (l.text)}<p class="ahead" role={l.bad ? 'alert' : 'status'}>{l.text}</p>{/each}
		{#each uncopied as u (u)}<p class="ahead" role="status">{u}: {NO_COPY}</p>{/each}
		{#each unsaved as u (u.unit)}
			{#if u.not_copied}<p class="ahead" role="status">{clean(u.unit)}: {notCopied(u.not_copied)}</p>{/if}
			{#each u.kept ?? [] as k (k.file)}<p class="ahead" role="status">{clean(u.unit)}: {keptValues(k)}</p>{/each}
		{/each}
		{#if units.length}
			<div class="screens" aria-label="Plant screens"><b>Plant screens</b>
				{#each units as u (u.unit)}<a href={safeHref(u.url)}>{u.unit}{u.healthy ? '' : ' (not running)'}</a>{/each}
			</div>
		{/if}
		{#if others.length}
			<div class="others" role="group" aria-label="Other instances"><b>Other instances, as they report</b>
				{#each others as o (o.name)}<div class:gone={o.heard !== 'now'}><b>{clean(o.name)}</b>{#each reportedLines(o) as l (l.text)}<p class:bad={l.bad}>{l.text}</p>{/each}</div>{/each}
			</div>
		{/if}
		{#if sentNote}<p class="now" role="status">{sentNote}</p>{/if}
		{#if trouble}<p class="ahead" role="alert">{trouble}{rows.length ? '. This is how it was before' : ''}</p>{/if}
		{#if mayFile && !onlyReports}<a class="new" class:cur={writing} href={NEW}><Icon name="plus" size={16} /> Request</a>{/if}
		{#if empty}
			<div class="now" role="note" aria-label="Empty plant"><p><b>This plant is empty. What should it be?</b></p>
				<p>No unit runs on {clean(name)} yet. Start with one thing, such as a tank and its level. Send the next request when the first is applied: each starts from the plant as it is then.</p></div>
		{/if}
		{#if builder}<p class="now">{farHost(builder) ? `Requests are read and approved on the builder, ${farHost(builder)}.` : 'Requests are read and approved on the builder.'} These were filed here:</p>{/if}
		{#each rows as r (r.id)}{@const card = farCard(builder, r.id)}
			{#if builder}{#if card}<a href={card} target="_blank" rel="noopener noreferrer">{clean(r.title)}<small>{farState(r)}</small></a>{:else}<p class="now">{clean(r.title)}<small class="far">{farState(r)}</small></p>{/if}
			{:else}<a href="#/requests/{encodeURIComponent(r.id)}" class:cur={r.id === id}>{r.title}<small>{[reportedState(r, r.state), ...rowNotes(r)].join(' · ')} · round {r.round}{r.via ? ' · via agent' : ''}{r.from_instance ? ` · filed on ${clean(r.from_instance)}` : ''}</small>{#if drafts.get(r.id)?.noAnswer}<small class="err">no answer to your last action</small>{/if}</a>{/if}
		{:else}<p class="now">{trouble ? 'What was filed here isn\'t known now.' : builder ? 'None yet' : follows ? 'Requests are made and approved on the builder.' : 'No requests yet'}</p>{/each}
	</nav>
	<section>{#if id}<a class="back" href="#/"><Icon name="arrow-left" size={18} /> All requests</a>{#key id}<Card {client} {id} {tick} {naut} {heard} live={live[id] ?? []} draft={draftOf(id)} {shown} bind:steps />{/key}<a class="back end" href="#/"><Icon name="arrow-left" size={18} /> All requests</a>{:else if !follows && !writing && rows.length}<p class="hint">Pick a request.</p>{/if}
		{#if begun && mayFile}<div hidden={!writing}><a class="back" href="#/"><Icon name="arrow-left" size={18} /> All requests</a><Composer client={filing} front bind:holds placeholder={empty ? 'A tank with a level, 5 m high' : undefined} {onsent} onclose={() => (location.hash = '#/')} /></div>{/if}</section>
</main>

<style>
	/* minmax(0, 1fr): a plain 1fr grows to its longest line, and a line of a diff scrolls in its own box. */
	main { display: grid; grid-template-columns: minmax(180px, 280px) minmax(0, 1fr); gap: 12px; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; color: #e8e6e0; background: #161614; min-height: 100vh; }
	main.away { display: none; }
	.shell { display: flex; flex-direction: column; height: 100vh; height: 100dvh; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; color: #e8e6e0; background: #161614; }
	h1 { margin: 0; padding: 16px 16px 0; font: inherit; font-weight: 600; }
	header { border-bottom: 1px solid #333; } header p { margin: 0; }
	nav.pages { display: flex; border: 0; } nav.pages a { padding: 0 16px; min-height: 48px; align-items: center; border-bottom: 2px solid transparent; } nav.pages a[aria-current] { color: #e8e6e0; font-weight: 600; border-bottom-color: #9ecbff; }
	/* A phone shows the list or the open card, never both stacked: the card has a way back to the list. */
	.back { display: none; }
	@media (max-width: 700px) {
		main { grid-template-columns: minmax(0, 1fr); }
		main.open nav, main:not(.open) section { display: none; }
		.back { display: flex; gap: 8px; align-items: center; padding: 12px 16px; color: #9ecbff; text-decoration: none; min-height: 48px; box-sizing: border-box; border-bottom: 1px solid #262624; } .back.end { border-top: 1px solid #262624; border-bottom: 0; margin-top: 12px; }
		nav a { padding: 16px; }
	}
	.others { padding: 12px 16px; border-bottom: 1px solid #333; display: grid; gap: 8px; overflow-wrap: anywhere; } .others p { margin: 0; } .others .bad { color: #f0b45a; } .others .gone { color: #a3a19a; }
	.screens { padding: 12px 16px; border-bottom: 1px solid #333; display: flex; flex-wrap: wrap; gap: 4px 20px; align-items: baseline; } .screens a { border: 0; padding: 0; min-height: 44px; display: inline-flex; align-items: center; }
	.ahead { margin: 0; padding: 12px 16px; border-left: 4px solid #ff5252; border-bottom: 1px solid #333; background: #232321; overflow-wrap: anywhere; } .ahead a { display: inline; padding: 0; border: 0; text-decoration: underline; }
	.now { margin: 0; padding: 12px 16px; border-bottom: 1px solid #262624; overflow-wrap: anywhere; }
	nav { display: grid; align-content: start; border-right: 1px solid #333; } nav a { padding: 12px 16px; gap: 2px; color: #9ecbff; text-decoration: none; display: grid; border-bottom: 1px solid #262624; overflow-wrap: anywhere; }
	.ended { margin: 0; padding: 12px 16px; background: #3a1f1d; color: #ffb4ab; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; } .ended a { color: inherit; font-weight: 600; }
	nav a.new { display: flex; align-items: center; gap: 8px; min-height: 48px; box-sizing: border-box; font-weight: 600; color: #e8e6e0; background: #2a2a27; } nav a.new.cur { background: #3a3a35; } .now p { margin: 0 0 8px; }
	nav a { transition: background-color 120ms; } nav a.cur { background: #232321; }
	@media (prefers-reduced-motion: reduce) { nav a { transition: none; } } small { opacity: 0.7; font-size: 13px; } small.far { display: block; } .err { color: #ff8a80; padding: 0 16px; } .hint { padding: 16px; opacity: 0.7; }
</style>
