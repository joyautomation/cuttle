<script lang="ts">
	import type { Snippet } from 'svelte';

	// The frame that Studio and Site share, with three places. stage: what it is about (a twin, a drawing), which gets a
	// size and draws what it likes. values: rows to move. talk: the thread.
	// From 1200 px three columns; from 800 the last two share one, by tabs; below that the stage stays on top, so that a
	// thumb on a slider sees what it does. Every place stays mounted, whatever is shown: a frame doesn't load again when it
	// opens full screen, and what is typed stays. Escape closes full screen, but for a stage that takes the key itself (preventDefault). `full` tells the page around it to put its own controls out of reach.
	let { title, note = '', stage, values, talk, full = $bindable(false) }: { title: string; note?: string; stage: Snippet; values: Snippet; talk: Snippet; full?: boolean } = $props();
	let tab = $state<'values' | 'talk'>('values');
</script>

<svelte:window onkeydown={(e) => { if (full && e.key === 'Escape' && !e.defaultPrevented) full = false; }} />
<div class="places" class:full>
	<section class="stage" aria-label={title}>
		<div class="head"><div><h1>{title}</h1>{#if note}<small>{note}</small>{/if}</div><button type="button" onclick={() => (full = !full)}>{full ? 'Close full screen' : 'Full screen'}</button></div>
		<div class="view">{@render stage()}</div>
	</section>
	<div class="tabs" role="group" aria-label="Beside it" inert={full}>
		<button type="button" aria-pressed={tab === 'values'} onclick={() => (tab = 'values')}>Values</button>
		<button type="button" aria-pressed={tab === 'talk'} onclick={() => (tab = 'talk')}>Chat</button>
	</div>
	<section class="values" class:off={tab !== 'values'} aria-label="Values" inert={full}>{@render values()}</section>
	<section class="talk" class:off={tab !== 'talk'} aria-label="Chat" inert={full}>{@render talk()}</section>
</div>

<style>
	.places { flex: 1; min-height: 0; display: grid; grid-template: minmax(0, 1fr) / minmax(0, 1fr) 320px 360px; }
	section { min-width: 0; min-height: 0; overflow: auto; overflow-wrap: anywhere; box-sizing: border-box; }
	.values, .talk { padding: 12px 16px; border-left: 1px solid #333; }
	.stage { display: flex; flex-direction: column; overflow: hidden; background: #161614; }
	.head { display: flex; gap: 12px; align-items: center; justify-content: space-between; padding: 4px 16px; border-bottom: 1px solid #333; } .head div { min-width: 0; } h1 { margin: 0; font: inherit; font-weight: 600; } .head small { display: block; color: #a3a19a; font-size: 13px; }
	.view { flex: 1; min-height: 0; position: relative; overflow: auto; }
	.tabs { display: none; }
	button { flex: none; min-height: 44px; padding: 8px 16px; font: inherit; color: #e8e6e0; background: #2a2a27; border: 1px solid #55554f; border-radius: 6px; cursor: pointer; }
	@media (max-width: 1199.98px) {
		.places { grid-template: auto minmax(0, 1fr) / minmax(0, 1fr) 360px; }
		.stage { grid-row: 1 / 3; }
		.values, .talk { grid-area: 2 / 2; } .off { display: none; }
		.tabs { display: flex; gap: 8px; padding: 8px 16px; border-left: 1px solid #333; border-bottom: 1px solid #333; } .tabs button { flex: 1; } .tabs [aria-pressed='true'] { background: #3a3a35; border-color: #9ecbff; }
	}
	@media (max-width: 799.98px) {
		.places { grid-template: 45% auto minmax(0, 1fr) / minmax(0, 1fr); }
		.stage { grid-row: 1; border-bottom: 1px solid #333; }
		.values, .talk { grid-area: 3 / 1; border-left: 0; } .tabs { border-left: 0; }
	}
	.full .stage { position: fixed; inset: 0; z-index: 10; }
</style>
