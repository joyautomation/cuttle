<script lang="ts">
	import { NoAnswer, type Client } from './api';
	import { heldLost, holdOf } from './hold';
	import { clean } from './safe';
	import type { Follows, InstanceEvent, UnitStatus } from './types';
	let { client, follows, units, onDone }: { client: Client; follows: Follows; units: UnitStatus[]; onDone: (i: InstanceEvent) => void } = $props();
	const v = $derived(holdOf(follows, units));
	const lost = $derived(heldLost(follows, units));
	let asked = $state(''), busy = $state(false), err = $state('');
	// What was read belongs to one version: with another one it is asked anew.
	const key = $derived(v ? `${v.what} ${v.commit}` : '');
	async function go() {
		if (!v || busy) return;
		busy = true; err = '';
		try { onDone(await client.hold(v.what, v.commit)); asked = ''; }
		catch (e) { err = e instanceof NoAnswer ? 'No answer from Cuttle: whether it was done shows here in a moment.' : clean((e as Error).message); }
		finally { busy = false; }
	}
</script>

{#if v}
	<div class="hold" class:red={v.red} role="group" aria-label={v.what === 'go-back' ? 'Go back' : 'Held here'}>
		{#each v.now as l (l)}<p role="status">{l}</p>{/each}
		{#each lost as x (x.unit)}
			<div role="note" aria-label="Saved values that {x.unit} didn't take over">
				<p><b>{x.head}</b>{#if x.at}{' '}{x.at}{/if}</p>
				<ul>{#each x.lines as l}<li>{l.text}</li>{/each}</ul>
				<p>{x.end}</p>
			</div>
		{/each}
		{#if asked === key}
			{#each v.sure as l (l)}<p>{l}</p>{/each}
			<div class="do"><button class="yes" disabled={busy} onclick={go}>{busy ? 'Working: an apply that runs ends first' : v.yes}</button><button disabled={busy} onclick={() => (asked = '')}>Cancel</button></div>
		{:else}
			<button onclick={() => { asked = key; err = ''; }}>{v.button}</button>
		{/if}
		{#if err}<p class="err" role="alert">{err}</p>{/if}
	</div>
{/if}

<style>
	.hold { padding: 12px 16px; border-bottom: 1px solid #333; display: grid; gap: 8px; overflow-wrap: anywhere; } .hold p { margin: 0; } .hold ul { margin: 4px 0; padding-left: 20px; }
	.hold.red { border-left: 4px solid #ff5252; background: #232321; }
	.do { display: flex; flex-wrap: wrap; gap: 8px; }
	button { min-height: 48px; padding: 8px 16px; font: inherit; text-align: left; color: #e8e6e0; background: #2a2a27; border: 1px solid #55554f; border-radius: 6px; cursor: pointer; } button:disabled { opacity: 0.6; cursor: default; }
	.yes { font-weight: 600; border-color: #f0b45a; }
	.err { color: #ff8a80; }
</style>
