<script lang="ts">
	import { sharedStream } from './stream';
	import Icon from './Icon.svelte';
	import { onMount } from 'svelte';
	import { EDITOR_OPTIONS } from './logic/options';
	import { fetchProgram, isText, langName, programLine, type ProgramInfo } from './logic/program';
	import { decide, type Draw, type TextOnly } from './logic/liveDiagram';
	import FramePane from './FramePane.svelte';
	import { clean } from './safe';
	import { FRONT, isUnauth, loginUrl, type Client } from './api';

	let { onclose, client }: { onclose: () => void; client: Client } = $props();
	let info = $state<ProgramInfo | null>(null);
	// What the server says the diagram is, once the program is known. raw: it is posted to a frame.
	let shown = $state.raw<Draw | TextOnly | null>(null);
	let busy = $state(false);
	let frameFail = $state('');
	let signIn = $state(false); // the diagram call was refused: signed out
	let checkedAt = $state<Date | null>(null);
	let updating = $state(false); // an apply was announced: the old text and picture are not shown until the new ones are read
	const POLL_MS = 10000;
	let ctl: AbortController | undefined;
	let err = $state('');
	let plain = $state(false); // Monaco (or its worker) could not start: show the text in a <pre>
	let host: HTMLDivElement | undefined = $state();
	type Ed = import('monaco-editor').editor.IStandaloneCodeEditor;
	let editor: Ed | undefined;
	let model: import('monaco-editor').editor.ITextModel | undefined;
	// Monaco's stylesheet is a file next to overlay.js; a shadow root needs its own copy.
	const css = new URL('./overlay.css', import.meta.url).href;

	let seq = 0;
	let loading = false;
	let current = $state(''); // the task shown, so a reload keeps the choice
	const fmt = (d: Date) => d.toLocaleTimeString([], { hour12: false });
	/** Reads the program and then its diagram; true when the program itself could be read. */
	async function load(task = current): Promise<boolean> {
		const mine = ++seq;
		current = task;
		ctl?.abort();
		const c = (ctl = new AbortController());
		err = ''; shown = null; frameFail = ''; signIn = false; loading = true;
		try {
			const r = await fetchProgram(task);
			if (mine !== seq) return false; // an older answer never replaces a newer choice
			info = r; checkedAt = new Date(); updating = false;
			if (isText(r.language)) return true;
			// LD, FBD, SFC: the model of the commit the unit runs, drawn only if it is of this very text.
			busy = true;
			const timer = setTimeout(() => c.abort(), 20000);
			try {
				const d = await client.logicDiagram(r.task, c.signal);
				if (mine === seq) shown = decide(r, d);
			} catch (e) {
				if (mine === seq) {
					// Signed out: the call is refused (a 401 has no CORS headers on a unit origin, so the browser
					// only says it failed). Say what to do; the text stays.
					signIn = isUnauth(e) || e instanceof TypeError;
					shown = { kind: 'text', why: signIn ? 'Sign in to Cuttle to see the diagram.' : c.signal.aborted ? 'No diagram: the server did not answer in time.' : `No diagram: ${clean((e as Error).message)}.` };
				}
			} finally { clearTimeout(timer); if (mine === seq) busy = false; }
			return true;
		} catch (e) {
			if (mine !== seq) return false;
			unreadable(e);
			return false;
		} finally { if (mine === seq) loading = false; }
	}
	// The running program cannot be read: no diagram and no text are shown as if they were current, the
	// picker stays (info is kept for it) and Try again is offered.
	function unreadable(e: unknown) {
		const m = e instanceof TypeError ? 'The controller did not answer.' : (e as Error).message;
		err = m.startsWith('This unit has no program') ? m : `The running program can't be read now. ${m}`;
		shown = null; frameFail = ''; busy = false; checkedAt = new Date();
	}
	// While the panel is open and the page is visible, the controller is asked again every 10 s. An edit
	// made on the controller raises no event, so the hash it carries is compared with the one shown; a
	// change reloads the text and the diagram together.
	let polling = false;
	async function check() {
		if (polling || loading || !info || document.visibilityState !== 'visible') return;
		polling = true;
		const mine = seq, task = current, ac = new AbortController(), to = setTimeout(() => ac.abort(), 8000);
		try {
			const r = await fetchProgram(task, (u, i) => fetch(u, { ...i, signal: ac.signal }));
			if (mine !== seq) return;
			checkedAt = new Date();
			if (err || updating || !info || r.hash !== info.hash || r.sourceSha256 !== info.sourceSha256 || r.task !== info.task || r.dirty !== info.dirty) void load();
		} catch (e) {
			if (mine !== seq) return;
			unreadable(ac.signal.aborted ? new Error('The controller did not answer in time.') : e);
		} finally { clearTimeout(to); polling = false; }
	}
	onMount(() => {
		load('');
		// Loaded when the panel opens, when the controller's program changes (the poll above) and when an
		// apply is announced on the stream as a request that reached "applied": the unit restarts, so the
		// old picture and text go at once and the new ones are read a moment later, again if it is slow.
		let t: ReturnType<typeof setTimeout> | undefined, alive = true, iv: ReturnType<typeof setInterval> | undefined;
		const afterApply = async (n: number) => {
			if (!alive) return;
			if (!(await load()) && alive && n < 3) t = setTimeout(() => afterApply(n + 1), 2500 * 2 ** n);
		};
		// An apply announced while the page was hidden is not announced again: check() finds it by the hash.
		const unsubscribe = typeof EventSource === 'undefined' ? undefined : sharedStream(client.base).subscribe({ on: { 'request.state': (m) => {
			try {
				if ((JSON.parse(m.data) as { state?: string }).state === 'applied' || (JSON.parse(m.data) as { state?: string }).state === 'applied-here') {
					clearTimeout(t); ctl?.abort(); seq++; loading = false; busy = false; shown = null; frameFail = ''; updating = true; err = '';
					t = setTimeout(() => afterApply(0), 2500);
				}
			} catch { /* a bad frame */ }
		} } });
		const arm = () => { clearInterval(iv); iv = setInterval(check, POLL_MS); };
		const vis = () => { if (document.visibilityState === 'visible') { void check(); arm(); } else clearInterval(iv); };
		document.addEventListener('visibilitychange', vis);
		if (document.visibilityState === 'visible') arm();
		return () => { alive = false; unsubscribe?.(); clearTimeout(t); clearInterval(iv); document.removeEventListener('visibilitychange', vis); ctl?.abort(); model?.dispose(); editor?.dispose(); };
	});

	// (Re)show the source whenever it changes: read-only, no cursor into the plant.
	$effect(() => {
		const i = info, h = host;
		if (!i || !h) return;
		let dead = false;
		import('./logic/monaco').then(({ monaco }) => {
			if (dead) return;
			model?.dispose();
			model = monaco.editor.createModel(i.source, isText(i.language) ? 'st' : 'plaintext');
			if (!editor) editor = monaco.editor.create(h, { model, ...EDITOR_OPTIONS });
			else editor.setModel(model);
			// Open at the chosen program: the text above it is the shared library, the same for every program.
			const at = programLine(i.source, i.pou);
			if (at > 1) editor.revealLineNearTop(at, 1); // 1: at once, no smooth scroll
			plain = false;
		}).catch(() => { if (!dead) plain = true; });
		return () => { dead = true; };
	});
</script>

<!-- crossorigin: this is the front's file, loaded from a unit page, and the front marks its files same-origin
	 for a no-cors load; with CORS the unit origin is allowed. -->
<link rel="stylesheet" href={css} crossorigin="anonymous" />
<section class="viewer" aria-label="Program">
	<header>
		<b>Show the logic</b>
		{#if info && info.programs.length > 1}
			<select aria-label="Choose program" onchange={(e) => load((e.currentTarget as HTMLSelectElement).value)}>
				{#each info.programs as p}<option value={p.task} selected={p.task === current}>{p.pou || p.task} ({langName(p.language)})</option>{/each}
			</select>
		{:else if info}<span>{info.pou} · {langName(info.language)}</span>{/if}
		<button type="button" class="x" aria-label="Close" onclick={onclose}><Icon name="x-mark" size={24} /></button>
	</header>
	{#if err}<p class="err" role="alert">{err} The text and diagram from before are not shown, because they may not be what runs. <button type="button" class="retry" onclick={() => load()}>Try again</button></p>{/if}
	{#if updating && !err}<p class="note" role="status">The program is being updated. The text and diagram from before are not shown; the new ones appear when the unit answers.</p>{/if}
	<div class="body">
	{#if info && !isText(info.language)}
		{#if busy}<p class="meta" role="status">Reading the diagram…</p>{/if}
		{#if shown?.kind === 'text'}<p class="note" role="status">{shown.why}{#if signIn} <a href={loginUrl(FRONT, { pathname: '/_cuttle/', search: '', hash: '' })} target="_blank" rel="noopener">Sign in at the front</a>.{/if} The {langName(info.language)} source text is below, read-only. <button type="button" class="retry" onclick={() => load()}>Try again</button></p>{/if}
		{#if shown?.kind === 'draw' && frameFail}<p class="note" role="status">No diagram: {clean(frameFail)}. The {langName(info.language)} source text is below, read-only.</p>{/if}
		{#if shown?.kind === 'draw' && !frameFail}
			<div class="fp"><FramePane live base={client.base} post={shown.post} title="Diagram of {clean(info.pou || info.task)}" onfail={(w) => (frameFail = w)} /></div>
			<p class="meta">Drawn from commit {shown.commit}, the one this unit runs. The source text is below.{#if shown.post.type === 'sfcDiff'} The variables of the program are in the text.{/if}</p>
			{#if shown.notDrawn.length}
				<p class="meta">Not drawn here:
					{#each shown.notDrawn as u, i}{i ? ', ' : ''}{clean(u.name)} ({clean(u.kind.toLowerCase().replace('_', ' '))}, line {u.line}){/each}.
					The diagram is not the whole file; read the text.</p>
			{/if}
		{/if}
	{/if}
	{#if info && !err && checkedAt}<p class="meta">Checked against the running controller at {fmt(checkedAt)}; read again every 10 s while this is open.</p>{/if}
	{#if info?.dirty && !err && !updating}<p class="note">This program has unsaved changes on the controller.</p>{/if}
	{#if plain && info && !err && !updating}
		<p class="note" role="status">The code viewer could not start here, so this is plain text.</p>
		<pre class="plain">{info.source}</pre>
	{/if}
	<div class="ed" class:gone={plain || !!err || updating} bind:this={host}></div>
	</div>
</section>

<style>
	.viewer { position: fixed; inset: 5vh 5vw; z-index: 2147483647; background: #1e1e1e; color: #e8e6e0; border: 1px solid #555; border-radius: 8px;
		display: flex; flex-direction: column; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; overflow: hidden; }
	header b { white-space: nowrap; }
	header { display: flex; flex-wrap: wrap; gap: 8px 12px; align-items: center; padding: 8px 12px; border-bottom: 1px solid #333; }
	.x { margin-left: auto; background: none; border: 0; color: inherit; cursor: pointer; min-width: 44px; min-height: 44px; display: grid; place-items: center; }
	select { background: #111; color: inherit; border: 1px solid #555; border-radius: 6px; padding: 8px 10px; min-height: 44px; font: inherit; flex: 1 1 220px; order: 3; min-width: 0; text-overflow: ellipsis; }
	.body { flex: 1; min-height: 0; overflow: auto; display: flex; flex-direction: column; }
	.ed { flex: 1; min-height: 260px; } .ed.gone { display: none; }
	.retry { margin-left: 6px; background: #2a2a27; color: inherit; border: 1px solid #666; border-radius: 6px; padding: 8px 14px; min-height: 44px; cursor: pointer; font: inherit; }
	/* The diagram gets about half of the panel (90vh) where a pointer can aim; a phone keeps 320 px
	   and the tap for full screen. */
	.fp { --frame-h: 320px; }
	@media (pointer: fine) { .fp { --frame-h: 46vh; } }
	.meta { opacity: 0.8; font-size: 12px; margin: 4px 12px; }
	.plain { flex: 1; min-height: 160px; margin: 0; padding: 8px 12px; overflow: auto; font: 13px ui-monospace, monospace; white-space: pre; }
	.note { margin: 0; padding: 6px 12px; color: #f0b429; background: #2a2412; } .err { color: #ff8a80; padding: 8px 12px; margin: 0; }
</style>
