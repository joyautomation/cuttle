<script lang="ts">
	import { openDiagram } from './diagramFrame';

	// The sandboxed viewer frame, with what both the review card and Show logic need: on a touch
	// screen it stays inert until tapped (a swipe scrolls the page) and then opens full screen;
	// full screen is the live frame (the viewer's own pan, + / - and fit) at a readable zoom, takes
	// focus to Close, keeps Tab inside, and gives focus back. `post` is what the viewer is sent.
	let { base, post, title, onfail, live = false }: { base: string; post: unknown; title: string; onfail: (why: string) => void; live?: boolean } = $props();

	const touch = typeof matchMedia === 'function' && matchMedia('(pointer: coarse)').matches;
	// The viewer fits once, at load, to a small zoom on 390 px, so the host page presses its zoom-in to this.
	const READABLE = 1.2;
	let host = $state<HTMLElement | undefined>(undefined);
	let full = $state(false);
	let tapBtn = $state<HTMLButtonElement | undefined>(undefined);
	let closeBtn = $state<HTMLButtonElement | undefined>(undefined);

	$effect(() => {
		void full; // opening or closing full screen makes a new frame, so the viewer fits to the new width
		const msg = post;
		if (!host) return;
		const f = openDiagram(host, { base, title, onFail: onfail, onEscape: () => { if (full) closeFull(); } });
		if (live) f.send({ type: 'cuttleReadOnly' });
		f.send(msg);
		// Full screen, and Show logic on a desktop (a pointer you can aim): open at a readable size,
		// labels of 12 px or more. A touch card stays at the fit until it is tapped open.
		// The review card keeps the viewer's fit on a desktop (every mark in view; the card names them in a line).
		if (full || (live && !touch)) f.send({ type: 'cuttleZoom', target: READABLE });
		return () => f.close();
	});
	function openFull() { full = true; }
	$effect(() => { if (full && closeBtn) closeBtn.focus(); });
	function closeFull() { full = false; requestAnimationFrame(() => requestAnimationFrame(() => tapBtn?.focus())); }
	const onKey = (e: KeyboardEvent) => {
		if (!full) return;
		if (e.key === 'Escape') closeFull();
		else if (e.key === 'Tab') { e.preventDefault(); closeBtn?.focus(); } // Close is the only control here
	};
</script>

<svelte:window onkeydown={onKey} />

<div class="wrap" class:full class:touch={touch && !full}>
	{#if full}<button class="close" bind:this={closeBtn} onclick={closeFull}>Close</button>{/if}
	<div class="host" bind:this={host} aria-label={title}></div>
	{#if touch && !full}<button class="tap" bind:this={tapBtn} onclick={openFull} aria-label="Tap to open the diagram full screen"><span class="hint">Tap to enlarge</span></button>{/if}
</div>

<style>
	.wrap { position: relative; margin: 6px 0 2px; }
	.host { height: var(--frame-h, 320px); background: #111; border: 1px solid #333; border-radius: 4px; overflow: hidden; }
	.wrap.touch .host :global(iframe) { pointer-events: none; }
	.tap { position: absolute; inset: 0; width: 100%; background: transparent; border: 0; color: transparent; cursor: pointer; padding: 0; min-height: 0; }
	.tap:focus-visible { outline: 3px solid #4da3ff; outline-offset: -3px; background: rgba(77,163,255,0.12); }
	/* The labels of a small diagram are under 12 px until it is opened: say so, where the eye is. */
	.hint { position: absolute; right: 8px; bottom: 8px; padding: 8px 12px; border-radius: 4px; background: #2a2a27; border: 1px solid #666; color: #e8e6e0; font: 13px system-ui, sans-serif; pointer-events: none; }
	.wrap.full { position: fixed; inset: 0; z-index: 2147483000; background: #111; margin: 0; }
	.wrap.full .host { --frame-h: 100dvh; height: 100dvh; border: 0; border-radius: 0; }
	.close { position: fixed; bottom: 16px; right: 16px; z-index: 2; min-height: 44px; min-width: 72px; cursor: pointer; border: 1px solid #666; border-radius: 4px; background: #2a2a27; color: inherit; padding: 6px 12px; }
</style>
