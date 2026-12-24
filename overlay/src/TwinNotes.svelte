<script lang="ts">
	// What each twin does differently from the unit on the plant, or why
	// there is none. The notes may quote naut: shown as text.
	import { clean } from './safe';
	import type { Twin } from './types';
	let { twins }: { twins: Twin[] } = $props();
</script>

{#each twins as t}
	{#if t.notes?.length}
		<ul aria-label="Twin of {clean(t.unit)}: what differs">
			{#each t.notes as n}<li>{twins.length > 1 ? `${clean(t.unit)}: ` : ''}{clean(n)}</li>{/each}
		</ul>
	{/if}
{/each}

<style>
	ul { margin: .4rem 0 0; padding-left: 1.1rem; font-size: .9em; overflow-wrap: anywhere; }
</style>
