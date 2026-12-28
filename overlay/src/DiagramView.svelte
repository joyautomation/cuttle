<script lang="ts">
	import { ApiError, type Client } from './api';
	import { clean } from './safe';
	import { diffMessage, hasPositionKeys } from './diagramKeys';
	import { markedLine, unmarkedChanges } from './diagramNotes';
	import FramePane from './FramePane.svelte';
	import type { DiagramResponse, FileDiff, NotDrawnUnit } from './types';

	// One changed .ld/.fbd/.sfc file: the diagram before and after, drawn by
	// Nautilus's viewer in a sandboxed frame from naut's parsed models. The text
	// diff stays next to it, open, always; this only adds. Everything shown here
	// that the server or an agent wrote goes through clean() as plain text.
	//
	// round and commit are the ones the card shows. A response is drawn only
	// when it was made for them (the server says which tip it read), and one that
	// is for another file or round, or that arrives after a newer load began, is
	// dropped. When the round changes while the diagram is open it loads again.
	let { client, id, file, round, commit, oncover, auto = false }: { client: Client; id: string; file: FileDiff; round: number; commit: string; oncover?: (covered: boolean | undefined) => void; auto?: boolean } = $props();

	const TIMEOUT_MS = 20000;
	let open = $state(false);
	let busy = $state(false);
	// raw: the models are posted to the frame, and a reactive proxy cannot be cloned.
	let res = $state.raw<DiagramResponse | null>(null);
	let err = $state('');
	let frameFail = $state('');
	let seq = 0;
	let ctl: AbortController | undefined;

	async function load() {
		const mine = ++seq;
		ctl?.abort();
		const c = (ctl = new AbortController());
		const timer = setTimeout(() => c.abort(), TIMEOUT_MS);
		const [wantPath, wantRound, wantCommit] = [file.path, round, commit];
		open = true; busy = true; err = ''; frameFail = ''; res = null;
		try {
			const r = await client.diagram(id, wantPath, c.signal);
			if (mine !== seq) return; // a newer load, or hidden: never let an older answer show
			if (r.path !== wantPath || r.round !== wantRound || (wantCommit && r.commit !== wantCommit)) {
				err = 'the diagram was made for another round; reload the card';
				return;
			}
			res = r;
		} catch (e) {
			if (mine !== seq) return;
			err = c.signal.aborted ? 'the server did not answer in time' : e instanceof ApiError ? clean(e.message) : 'Cannot reach Cuttle';
		} finally {
			clearTimeout(timer);
			if (mine === seq) busy = false;
		}
	}
	function hide() { seq++; ctl?.abort(); open = false; busy = false; res = null; err = ''; frameFail = ''; }

	// The round (or commit, or file) the card shows changed while this is open: load again.
	let shown = '';
	$effect(() => {
		const now = `${id}\n${file.path}\n${round}\n${commit}`;
		if (shown && shown !== now && open) void load();
		shown = now;
	});
	$effect(() => () => { seq++; ctl?.abort(); });

	const current = $derived(!!res && res.path === file.path && res.round === round && (!commit || res.commit === commit));

	// Why there is no diagram, in plain words; empty when there is one to draw.
	const msg = $derived.by(() => {
		if (!res || !current) return undefined;
		const why: string[] = [];
		if (res.base.fallback) why.push(`before: ${res.base.fallback}`);
		if (res.head.fallback) why.push(`after: ${res.head.fallback}`);
		if (why.length) return { why: why.join('; ') };
		if (!res.lang || res.base.model === undefined || res.head.model === undefined) return { why: 'no diagram model for this file' };
		const m = diffMessage(res.lang, res.base.model, res.head.model);
		return 'error' in m ? { why: m.error } : { post: { ...m, title: file.path } };
	});
	const notDrawn = $derived.by(() => {
		const seen = new Map<string, NotDrawnUnit>();
		for (const u of [...(res?.base.notDrawn ?? []), ...(res?.head.notDrawn ?? [])]) seen.set(`${u.kind}/${u.name}`, u);
		return [...seen.values()];
	});
	const positions = $derived(!!res && current && (hasPositionKeys(res.lang, res.base.model) || hasPositionKeys(res.lang, res.head.model)));
	// What the viewer does not mark, worked out from the two models (fails closed).
	const unmarked = $derived(res && current && res.lang && msg && 'post' in msg ? unmarkedChanges(res.lang, res.base.model, res.head.model, true) : undefined);

	// Tells the card whether the diagram shows all of the change: true only when it is drawn with nothing
	// left unmarked or undrawn. false means the text diff is the only way to see (some of) it, so the card
	// opens it. undefined: no diagram asked for yet, or still reading it.
	const covered = $derived.by((): boolean | undefined => {
		if (!open || busy) return undefined;
		if (err || !res || !current) return false;
		if (!msg || 'why' in msg || frameFail) return false;
		if (unmarked && (unmarked.items.length || unmarked.other)) return false;
		return notDrawn.length === 0;
	});
	$effect(() => { oncover?.(covered); });

	// auto: draw it without a tap, once it is near the screen (not all at once for a card of many files). A "Hide
	// diagram" is respected: it is drawn on its own once only.
	let root = $state<HTMLElement | undefined>();
	let autoDone = false;
	$effect(() => {
		if (!auto || autoDone || !root) return;
		const go = () => { if (autoDone) return; autoDone = true; void load(); };
		if (typeof IntersectionObserver === 'undefined') { go(); return; }
		const io = new IntersectionObserver((es) => { if (es.some((e) => e.isIntersecting)) { io.disconnect(); go(); } }, { rootMargin: '300px' });
		io.observe(root);
		return () => io.disconnect();
	});
</script>

<div class="dg" bind:this={root}>
	{#if !open}
		<button onclick={load}>Show diagram</button>
	{:else}
		<button onclick={hide}>Hide diagram</button>
		{#if busy}<p class="meta">Reading the diagram…</p>{/if}
		{#if err}<p class="meta" role="status">No diagram: {err}. The text diff is below.</p>{/if}
		{#if res && current}
			{#if msg && 'why' in msg}<p class="meta" role="status">No diagram: {clean(msg.why)}. The text diff is below.</p>{/if}
			{#if frameFail}<p class="meta" role="status">No diagram: {clean(frameFail)}. The text diff is below.</p>{/if}
			{#if msg && 'post' in msg && !frameFail}
				{#if unmarked && unmarked.marks.length}<p class="meta marks">{clean(markedLine(unmarked.marks))}</p>{/if}
				<FramePane base={client.base} post={msg.post} title="Diagram of {clean(file.path)}" onfail={(w) => (frameFail = w)} />
				<p class="meta">The diagram marks changed, added and removed {res.lang === 'ld' ? 'rungs' : res.lang === 'sfc' ? 'steps, transitions and actions' : 'blocks and wires'} only. {res.base.missing ? 'The file is new. Its variables and function blocks are in the text diff.' : res.head.missing ? 'The file is deleted. Its variables and function blocks are in the text diff.' : ''}</p>
			{/if}
			{#if unmarked && (unmarked.items.length || unmarked.other)}
				<div class="unm" role="status">
					<p class="meta"><b>Changed, but not marked in the diagram:</b></p>
					{#if unmarked.items.length}
						<ul>{#each unmarked.items.slice(0, 12) as it}<li>{clean(it)}</li>{/each}</ul>
						{#if unmarked.items.length > 12}<p class="meta">and {unmarked.items.length - 12} more. Read the text diff.</p>{/if}
					{/if}
					{#if unmarked.other}<p class="meta">Other changes are not marked here. Read the text diff.</p>{/if}
				</div>
			{/if}
			{#if positions}<p class="meta">Unnamed {res.lang === 'sfc' ? 'transitions' : 'rungs'} are matched by position: one inserted above shifts the ones below.</p>{/if}
			{#if notDrawn.length}
				<p class="meta">Not drawn here:
					{#each notDrawn as u, i}{i ? ', ' : ''}{clean(u.name)} ({clean(u.kind.toLowerCase().replace('_', ' '))}, line {u.line}){/each}.
					The diagram is not the whole file; changes in these show only in the text diff.</p>
			{/if}
		{/if}
	{/if}
</div>

<style>
	.dg { margin: 8px 0; }
	/* A window wider than a phone has the room for a diagram of two networks at once. */
	@media (min-width: 601px) { .dg { --frame-h: max(320px, min(460px, 70vh)); } }
	.meta { opacity: 0.8; font-size: 13px; margin: 8px 0; }
	.unm { border-left: 3px solid #c9a227; padding-left: 8px; margin: 6px 0; }
	.unm ul { margin: 2px 0; padding-left: 18px; font-size: 12px; }
	button { cursor: pointer; border: 1px solid #666; border-radius: 6px; background: #2a2a27; color: inherit; padding: 10px 16px; min-height: 44px; font: inherit; }
</style>
