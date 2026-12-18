<script lang="ts">
	import { blocks, inline } from './safe';
	let { text }: { text: string } = $props();
	const bs = $derived(blocks(text));
</script>

<!-- Agent text: plain text nodes only. No links, no images, no HTML. -->
{#snippet spans(s: string)}{#each inline(s) as x}{#if x.t === 'b'}<b>{x.text}</b>{:else if x.t === 'i'}<i>{x.text}</i>{:else if x.t === 'code'}<code>{x.text}</code>{:else}{x.text}{/if}{/each}{/snippet}
{#each bs as b}
	{#if b.t === 'h'}<h4>{@render spans(b.text)}</h4>
	{:else if b.t === 'li'}<p class="li">{@render spans(b.text)}</p>
	{:else if b.t === 'code'}<pre>{b.text}</pre>
	{:else}<p>{@render spans(b.text)}</p>{/if}
{/each}

<style>
	p, h4 { margin: 8px 0; }
	h4 { font-size: 15px; }
	.li { padding-left: 20px; position: relative; } .li::before { content: ''; position: absolute; left: 6px; top: 0.7em; width: 5px; height: 5px; border-radius: 50%; background: currentColor; opacity: 0.6; }
	pre { background: #111; padding: 8px; overflow: auto; margin: 8px 0; border-radius: 6px; }
	code { background: #111; padding: 0 4px; border-radius: 3px; font-size: 0.92em; }
</style>
