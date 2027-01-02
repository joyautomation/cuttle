<script lang="ts">
	import { ApiError, type Client } from './api';
	import { safeHref, reportedState } from './card';
	import Places from './Places.svelte';
	import TwinNotes from './TwinNotes.svelte';
	import { RETRY } from './panel';
	import { cardHref } from './route';
	import { clean } from './safe';
	import type { Detail } from './types';

	// One change: its twins open by their links, and its values and answers are on its card. Nothing is approved here, ever:
	// that is for the card.
	let { client, id, tick = '', full = $bindable(false) }: { client: Client; id: string; tick?: string; full?: boolean } = $props();
	let d = $state<Detail>();
	let err = $state('');
	let seq = 0, retry: ReturnType<typeof setTimeout> | undefined;
	async function load() {
		const mine = ++seq;
		clearTimeout(retry);
		try {
			const r = await client.get(id);
			if (mine === seq) { d = r; err = ''; }
		} catch (e) {
			if (mine !== seq) return; // an older answer never shows over a newer one
			err = e instanceof ApiError ? clean(e.message) : 'Cannot reach Reef';
			if (!(e instanceof ApiError) || e.status >= 500) retry = setTimeout(load, RETRY);
		}
	}
	$effect(() => { void tick; void load(); });
	$effect(() => () => { seq++; clearTimeout(retry); });
	const twins = $derived((d?.twins ?? []).filter((t) => safeHref(t.url)));
</script>

<Places title={d ? clean(d.title) : 'Studio'} note={d ? reportedState(d, d.state) : ''} bind:full>
	{#snippet stage()}
		<div class="in">
			{#if err}<p class="err" role="alert">{err}</p>{/if}
			{#each twins as t (t.unit)}<p><a href={safeHref(t.url)} target="_blank" rel="noopener">Open the twin of {clean(t.unit)}</a></p>
			{:else}{#if d}<p>No twin of this change runs now.</p>{/if}{/each}
			{#if d}<TwinNotes twins={d.twins ?? []} />{/if}
		</div>
	{/snippet}
	{#snippet values()}<p>The values of this change are on its card.</p>{/snippet}
	{#snippet talk()}<p>Questions and comments are on its card.</p><p><a href={cardHref(id)}>Go to review</a></p>{/snippet}
</Places>

<style>
	.in { padding: 12px 16px; } p { margin: 0 0 8px; } a { color: #9ecbff; display: inline-flex; align-items: center; min-height: 44px; } .err { color: #ff8a80; }
</style>
