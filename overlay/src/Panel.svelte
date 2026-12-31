<script lang="ts">
	import { clean } from './safe';
	import Icon from './Icon.svelte';
	import { onMount } from 'svelte';
	import { FRONT, isUnauth, loginUrl, type Client } from './api';
	import { refused, needsYou, rowNotes, startFeed, stateLabel } from './panel';
	import type { Summary } from './types';

	let { client, onclose }: { client: Client; onclose: () => void } = $props();
	let rows = $state<Summary[]>([]);
	let more = $state(false);
	let down = $state(false);
	let signedOut = $state(false);
	let no = $state(''); // why this instance has no list

	onMount(() => startFeed({
		base: client.base,
		list: () => client.list().then((r) => ((signedOut = false), (no = ''), r), (e) => { if (isUnauth(e)) signedOut = true; else if (refused(e)) no = (e as Error).message; throw e; }),
		onRows: (r, m) => { rows = r; if (m !== undefined) more = m; },
		onDown: (d) => (down = d),
	}));
	const money = (n: number) => `$${n.toFixed(2)}`;
	// The review card lives on the front origin only; a row always links there.
	const href = (id: string) => `${client.base}/_cuttle/#/requests/${encodeURIComponent(id)}`;
</script>

<section class="panel" aria-label="Requests">
	<header><b>Requests</b><button type="button" class="x" aria-label="Close" onclick={onclose}><Icon name="x-mark" /></button></header>
	{#if signedOut}<p class="err" role="alert">You are signed out. <a href={loginUrl(FRONT, { pathname: '/_cuttle/', search: '', hash: '' })} target="_blank" rel="noopener">Sign in at the front</a></p>{/if}
	{#if down && !signedOut}<p class="err" role="alert">Cannot reach Cuttle</p>{/if}
	<ul>
		{#each rows as r (r.id)}
			<li class:attn={needsYou(r.state)}>
				<a href={href(r.id)} target="_blank" rel="noopener">{r.title}</a>
				<span class="meta">{[stateLabel(r.state), ...rowNotes(r)].join(' · ')} · round {r.round} · {money(r.cost_usd)}{r.flags_count ? ` · ${r.flags_count} flags` : ''}{r.via ? ' · via agent' : ''}{r.from_instance ? ` · filed on ${clean(r.from_instance)}` : ''}</span>
			</li>
		{:else}
			<li class="none">{no || 'No requests yet'}</li>
		{/each}
	</ul>
	{#if more}<p class="none">Showing the latest {rows.length}</p>{/if}
</section>

<style>
	.panel { position: fixed; right: 16px; bottom: 76px; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; color: #e8e6e0; background: #1d1d1b; border: 1px solid #444;
		border-radius: 8px; padding: 12px 16px; width: min(380px, calc(100vw - 32px)); box-sizing: border-box; z-index: 2147483647; }
	header { display: flex; justify-content: space-between; align-items: center; margin-bottom: 6px; }
	.x { background: none; border: 0; color: inherit; cursor: pointer; min-width: 44px; min-height: 44px; display: grid; place-items: center; margin: -8px -8px -8px 0; }
	ul { list-style: none; margin: 0; padding: 0; max-height: 40vh; overflow: auto; }
	li { padding: 0; min-height: 44px; box-sizing: border-box; border-top: 1px solid #333; display: grid; gap: 2px; overflow-wrap: anywhere; }
	li.attn { border-left: 3px solid #f0b429; padding-left: 8px; }
	li a { color: #9ecbff; display: block; padding: 12px 0 2px; min-height: 44px; box-sizing: border-box; } li .meta { padding-bottom: 10px; }
	a { color: #9ecbff; }
	.meta { font-size: 13px; opacity: 0.75; }
	.err { color: #ff8a80; }
	.none { opacity: 0.6; }
</style>
