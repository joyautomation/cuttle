<script lang="ts">
	// What each twin does differently from the unit on the plant, or why
	// there is none. What naut said quotes the change: it stands in an element
	// of its own, never inside a sentence of Cuttle's.
	import { clean } from './safe';
	import type { Twin } from './types';
	let { twins }: { twins: Twin[] } = $props();
</script>

{#each twins as t}
	{#if t.notes?.length}
		<ul aria-label="Twin of {clean(t.unit)}: what differs">
			{#each t.notes as n}<li>
				{twins.length > 1 || !t.url ? `${clean(t.unit)}: ` : ''}{clean(n.text)}
				{#if n.naut}<span>naut says: {clean(n.naut)}</span>{/if}
			</li>{/each}
		</ul>
	{/if}
{/each}

<style>
	span { display: block; opacity: .8; }
	ul { margin: .4rem 0 0; padding-left: 1.1rem; font-size: .9em; overflow-wrap: anywhere; }
</style>
