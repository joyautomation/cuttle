<script lang="ts">
	import Icon from './Icon.svelte';
	import { clean } from './safe';
	import { kindOf, mayKeep, nameOf, openRows, setLines, standsHead } from './stands';
	import type { StandsOn, StandsValue } from './types';

	// The values that the change sets, as Cuttle read them. What it couldn't read stands above the list, never in the fold.
	let { units }: { units: StandsOn[] } = $props();
	const open = $derived(openRows(units));
	const IS = { added: '', modified: 'changed', deleted: 'gone' };
</script>

{#snippet row(v: StandsValue)}
	<li>
		<b>{clean(v.name) || nameOf(v)}</b> <small>{clean(v.name || v.kind === 'defaults' ? kindOf(v) : '')}{IS[v.is] ? `${v.name || v.kind === 'defaults' ? ', ' : ''}${IS[v.is]}` : ''}</small>
		<p>{#each setLines(v) as l, i}{i ? ' · ' : ''}<span class:amber={l.amber}>{clean(l.text)}</span>{/each}</p>
		{#if v.desc}<small class="desc">{clean(v.desc)}</small>{/if}
	</li>
{/snippet}

<section aria-label="What this stands on">
	<h3>What this stands on</h3>
	<p>Cuttle read these values from the change itself. It can't tell whether they are right for the plant.{#if mayKeep(units)}{' '}A unit that ran before can keep a value it has saved instead of a new start value.{/if}</p>
	{#each units as u, at (u.unit)}
		{@const values = u.values ?? []}
		{@const most = open[at]}
		{@const rest = values.length - most}
		{@const fits = most === 5}
		<div role="group" aria-label="Values of {clean(u.unit)}">
			<p class="head"><b>{clean(u.unit)}</b>: {standsHead(u)}</p>
			{#if u.unread?.length}<ul class="unread" aria-label="Not in this list">{#each u.unread as n}<li>{clean(n)}</li>{/each}</ul>{/if}
			{#if most && values.length}<ul>{#each values.slice(0, rest > 1 || !fits ? most : values.length) as v}{@render row(v)}{/each}</ul>{/if}
			{#if rest > 1 || rest && !fits}
				<details><summary><Icon name="chevron-right" size={18} />{most ? `${rest} more` : `Show ${rest}`}</summary>
					<ul>{#each values.slice(most) as v}{@render row(v)}{/each}</ul>
				</details>
			{/if}
			{#if u.more}<p class="amber">And {u.more} that don't fit here: see the change below.</p>{/if}
		</div>
	{/each}
	<p><small>Not in this list: numbers inside programs, types and screens, scan times, and settings of drivers, of alarm handling and of what the unit sends to others. Read those in the change below.</small></p>
</section>

<style>
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	p { margin: 8px 0; } .head { margin-top: 16px; }
	small { opacity: 0.7; font-size: 13px; }
	ul { list-style: none; margin: 8px 0; padding: 0; }
	li { padding: 8px 0; border-top: 1px solid #333; overflow-wrap: anywhere; } li p { margin: 0; } .desc { display: block; }
	.unread { padding: 4px 12px; border-left: 4px solid #f0b429; background: #232321; border-radius: 0 6px 6px 0; } .unread li { border: 0; padding: 4px 0; }
	.amber { color: #f0b429; }
	summary { cursor: pointer; padding: 8px 0; min-height: 44px; box-sizing: border-box; display: flex; align-items: center; gap: 8px; list-style: none; }
	summary::-webkit-details-marker { display: none; }
	details[open] > summary :global(.icon) { transform: rotate(90deg); }
</style>
