<script lang="ts">
	import { foldText } from './card';
	import { clean } from './safe';

	// What was asked, whole: the runner's agent gets all of it, so the person who approves must
	// be able to read all of it, and must be told when some is folded away. Plain text with its
	// own line breaks, never Prose: a "## " line here must not look like a heading of the card.
	let { text, label, startOpen = false }: { text: string; label: string; startOpen?: boolean } = $props();
	const shown = $derived(clean(text));
	const fold = $derived(foldText(shown));
	let chosen = $state<boolean | undefined>(undefined); // the reader's own choice outlives a reload
	const open = $derived(chosen ?? startOpen);
	const n = (x: number) => x.toLocaleString('en-US');
</script>

<section aria-label={label}>
	<h3>{label}</h3>
	{#if fold.hidden && open}<button aria-expanded="true" onclick={() => (chosen = false)}>Fold this text ({n(fold.total)} characters)</button>{/if}
	<p class="asked">{open ? shown : fold.head}{#if fold.hidden && !open}…{/if}</p>
	{#if fold.hidden && !open}<button aria-expanded="false" onclick={() => (chosen = true)}>Show all: {n(fold.hidden)} of {n(fold.total)} characters are hidden</button>{/if}
</section>

<style>
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	.asked { margin: 8px 0; padding: 12px; background: #1b1b19; border-left: 4px solid #555; border-radius: 0 6px 6px 0; white-space: pre-wrap; overflow-wrap: anywhere; }
	button { cursor: pointer; border: 1px solid #666; border-radius: 6px; background: #2a2a27; color: inherit; padding: 10px 16px; min-height: 44px; font: inherit; }
</style>
