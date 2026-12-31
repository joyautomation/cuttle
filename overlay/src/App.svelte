<script lang="ts">
	import Icon from './Icon.svelte';
	import Composer from './Composer.svelte';
	import LogicViewer from './LogicViewer.svelte';
	import Panel from './Panel.svelte';
	import { FRONT, makeClient } from './api';
	import { wantsToggle } from './keys';
	import { modeOf } from './mode';

	const twin = modeOf(import.meta.url) === 'twin';

	let open = $state(false);
	let listing = $state(false);
	let logic = $state(false);
	let sent = $state('');
	const client = makeClient(FRONT);

	// On a twin: a way back to the review. A twin's origin may not call the API (it is a copy that must not act), so
	// this is a plain link to the front's list, not a lookup of the request.
	const back = `${FRONT}/_cuttle/`;
	// The banner is fixed, so the page below it is pushed down by its height: none of the page's own header is covered.
	let bannerH = $state(0);
	$effect(() => {
		if (!twin || !bannerH) return;
		const el = document.documentElement, was = el.style.paddingTop;
		el.style.paddingTop = `${bannerH}px`;
		return () => { el.style.paddingTop = was; };
	});

	function onkey(e: KeyboardEvent) {
		if (!twin && wantsToggle(e)) open = !open;
	}
	function onsent(id: string, before = false) {
		sent = before ? `This is request ${id}, which was sent a moment ago` : `Request ${id} sent`;
		open = false;
		setTimeout(() => (sent = ''), 6000);
	}
</script>

<svelte:window onkeydown={onkey} />
{#if twin}
<div class="banner" role="status" bind:clientHeight={bannerH}><span title="Twin: a copy for review. Requests are off here.">Twin: a copy for review</span><a href={back} aria-label="Back to the review"><Icon name="arrow-left" size={16} /> Back</a></div>
{:else}
<button class="fab logic" onclick={() => (logic = !logic)}>Show logic</button>
<button class="fab list" onclick={() => (listing = !listing)}>Requests</button>
<button class="fab" onclick={() => (open = !open)}><Icon name="plus" size={16} /> Request</button>
{#if logic}<LogicViewer {client} onclose={() => (logic = false)} />{/if}
{#if listing}<Panel {client} onclose={() => (listing = false)} />{/if}
{#if sent}<div class="toast" role="status">{sent}</div>{/if}
{#if open}<Composer {client} {onsent} onclose={() => (open = false)} />{/if}
{/if}

<style>
	.banner { position: fixed; top: 0; left: 0; right: 0; display: flex; gap: 12px; justify-content: space-between; align-items: center; background: #b8860b; color: #000; font: 600 14px/1.4 ui-sans-serif, system-ui, sans-serif; padding: 0 12px; min-height: 44px; box-sizing: border-box; z-index: 2147483647; }
	.banner span { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
	.banner a { color: #000; display: inline-flex; gap: 4px; align-items: center; min-height: 44px; flex: none; }
	.fab { position: fixed; right: 16px; bottom: 16px; z-index: 2147483647; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; padding: 10px 14px; min-height: 44px; display: inline-flex; gap: 6px; align-items: center;
		background: #2a2a27; color: #e8e6e0; border: 1px solid #666; border-radius: 8px; cursor: pointer; }
	.fab.list { right: 130px; } .fab.logic { right: 236px; }
	.toast { position: fixed; right: 16px; bottom: 76px; background: #1d4d2b; color: #fff; padding: 10px 14px; border-radius: 8px; font: 15px/1.5 ui-sans-serif, system-ui, sans-serif; z-index: 2147483647; }
</style>
