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
	{:else if b.t === 'table'}
		<!-- The roles: a browser that lays a table out as blocks no longer says that it is one. -->
		<!-- svelte-ignore a11y_no_redundant_roles -->
		<table class:many={b.head.length > 3 && b.rows.length > 0} role="table">
			<thead role="rowgroup"><tr role="row">{#each b.head as c}<th role="columnheader">{@render spans(c)}</th>{/each}</tr></thead>
			<tbody role="rowgroup">{#each b.rows as r}<tr role="row">{#each r as c, i}<td role="cell"><span class="of" aria-hidden="true">{@render spans(b.head[i])}</span><span>{@render spans(c)}</span></td>{/each}</tr>{/each}</tbody>
		</table>
	{:else}<p>{@render spans(b.text)}</p>{/if}
{/each}

<style>
	p, h4 { margin: 8px 0; }
	h4 { font-size: 15px; }
	.li { padding-left: 20px; position: relative; } .li::before { content: ''; position: absolute; left: 6px; top: 0.7em; width: 5px; height: 5px; border-radius: 50%; background: currentColor; opacity: 0.6; }
	pre { background: #111; padding: 8px; overflow: auto; margin: 8px 0; border-radius: 6px; }
	table { border-collapse: collapse; margin: 8px 0; max-width: 100%; } .of { display: none; }
	th, td { border: 1px solid #444; padding: 6px 8px; text-align: left; vertical-align: top; overflow-wrap: anywhere; } th { font-weight: 600; background: #1b1b19; }
	/* On a phone more than three columns are too narrow to read: each row is a block there, and each cell a line with its column's name. Without rows nothing would say the names, so the head stays. */
	@media (max-width: 600px) {
		.many, .many tbody, .many tr { display: block; } .many { position: relative; } .many thead { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
		.many tr { border: 1px solid #444; padding: 4px 0; } .many tr + tr { margin-top: 8px; }
		.many td { display: grid; grid-template-columns: 2fr 3fr; gap: 8px; border: 0; padding: 4px 8px; } .many .of { display: inline; opacity: 0.7; }
	}
	code { background: #111; padding: 0 4px; border-radius: 3px; font-size: 0.92em; }
</style>
