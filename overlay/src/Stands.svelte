<script lang="ts">
	import Icon from './Icon.svelte';
	import { clean } from './safe';
	import { few, foldText, kindOf, mayKeep, nameOf, openRows, setLines, sourceLine, standsHead, unitsOpen } from './stands';
	import type { StandsOn, StandsValue } from './types';

	// The values that the change sets, as Cuttle read them. What it couldn't read stands above the list, and in the fold only when there are many units.
	let { units, more = 0, other = [], cut = false }: { units: StandsOn[]; more?: number; other?: string[]; cut?: boolean } = $props();
	const sourced = $derived(other.length > 0 || units.some((u) => u.values?.some((v) => v.sources)));
	const many = $derived(units.length > few);
	const open = $derived(openRows(units));
	const IS = { added: '', modified: 'changed', deleted: 'gone' };
</script>

{#snippet row(v: StandsValue)}
	<li>
		<b>{clean(v.name) || nameOf(v)}</b> <small>{clean(v.name || v.kind === 'defaults' ? kindOf(v) : '')}{IS[v.is] ? `${v.name || v.kind === 'defaults' ? ', ' : ''}${IS[v.is]}` : ''}</small>
		<p>{#each setLines(v) as l, i}{i ? ' · ' : ''}<span class:amber={l.amber}>{clean(l.text)}</span>{/each}</p>
		{#each v.sources ?? [] as s}{@const l = sourceLine(s)}<p class="source" class:amber={l.amber}>{clean(l.before)}{#if l.plan}, on <a href="#/requests/{encodeURIComponent(l.plan)}">the plan</a>{/if}{#if l.said}: <q>"{#if l.said.before || l.said.after}{clean(l.said.before)}<mark>{clean(l.said.words)}</mark>{clean(l.said.after)}{:else}{clean(l.said.words)}{/if}"</q>{/if}{#if l.asked}{' '}The agent had asked: <q>"{clean(l.asked)}"</q>{/if}</p>{/each}
		{#if v.desc}<small class="desc">{clean(v.desc)}</small>{/if}
	</li>
{/snippet}

{#snippet notes(u: StandsOn)}
	{#if u.unread?.length}<ul class="unread" aria-label="Not in this list">{#each u.unread as n}<li>{clean(n)}</li>{/each}</ul>{/if}
{/snippet}

{#snippet unit(u: StandsOn, most: number)}
	{@const values = u.values ?? []}
	{@const rest = values.length - most}
	{@const fits = most === 5}
	{@const folded = many && !!u.unread?.length}
	<div role="group" aria-label="Values of {clean(u.unit)}">
		<p class="head"><b>{clean(u.unit)}</b>: {standsHead(u)}</p>
		{#if !folded}{@render notes(u)}{/if}
		{#if most && values.length}<ul>{#each values.slice(0, rest > 1 || !fits ? most : values.length) as v}{@render row(v)}{/each}</ul>{/if}
		{#if folded || rest > 1 || rest && !fits}
			<details><summary><Icon name="chevron-right" size={18} />{most ? `${rest} more` : foldText(values.length, folded ? u.unread!.length : 0)}</summary>
				{#if folded}{@render notes(u)}{/if}
				<ul>{#each values.slice(most) as v}{@render row(v)}{/each}</ul>
			</details>
		{/if}
		{#if u.more}<p class="amber">And {u.more} that don't fit here: see the change below.</p>{/if}
	</div>
{/snippet}

<section aria-label="What this stands on">
	<h3>What this stands on</h3>
	<p>Cuttle read these values from the change itself. It can't tell whether they are right for the plant.{#if mayKeep(units)}{' '}A unit that ran before can keep a value it has saved instead of a new start value.{/if}</p>
	{#each units.slice(0, unitsOpen) as u, at (u.unit)}{@render unit(u, open[at])}{/each}
	{#if units.length > unitsOpen}
		<details><summary><Icon name="chevron-right" size={18} />{units.length === unitsOpen + 1 ? '1 more unit' : `${units.length - unitsOpen} more units`}</summary>
			{#each units.slice(unitsOpen) as u (u.unit)}{@render unit(u, 0)}{/each}
		</details>
	{/if}
	{#if more}<p class="amber">The change touches {more === 1 ? 'one more unit' : `${more} more units`}, and Cuttle didn't read {more === 1 ? 'its' : 'their'} values: see the change below.</p>{/if}
	{#if other.length}
		<div role="group" aria-label="Sources that fit no value">
			<p>The agent also gave a source for these, which aren't in the list{units.some((u) => u.more) || more ? ' or are among those that don\'t fit' : ''}:</p>
			<ul>{#each other as o}<li>{clean(o)}</li>{/each}</ul>
		</div>
	{/if}
	{#if cut}<p class="amber">The agent's message was longer than Cuttle keeps, so a value with no source given can have had one.</p>{/if}
	{#if sourced}<p><small>Cuttle looked for each quote in what people wrote on the request, whatever the spacing and the capitals. What a person wrote stands with a few of their words around the quote, which is bold. That it is there doesn't show that it is about this value: read the words.</small></p>{/if}
	<p><small>Not in this list: numbers inside programs, types and screens, scan times, and settings of drivers, of alarm handling and of what the unit sends to others. Read those in the change below.</small></p>
</section>

<style>
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	p { margin: 8px 0; } .head { margin-top: 16px; }
	small { opacity: 0.7; font-size: 13px; }
	ul { list-style: none; margin: 8px 0; padding: 0; }
	li { padding: 8px 0; border-top: 1px solid #333; overflow-wrap: anywhere; } li p { margin: 0; } .desc { display: block; }
	.unread { padding: 4px 12px; border-left: 4px solid #f0b429; background: #232321; border-radius: 0 6px 6px 0; } .unread li { border: 0; padding: 4px 0; }
	li .source { font-size: 14px; opacity: 0.85; } li .source.amber { opacity: 1; }
	q { quotes: none; padding: 1px 4px; border-radius: 4px; background: #33332f; color: #e8e6df; -webkit-box-decoration-break: clone; box-decoration-break: clone; }
	mark { background: none; color: inherit; font-weight: 650; }
	.amber { color: #f0b429; } a { color: #9ecbff; }
	summary { cursor: pointer; padding: 8px 0; min-height: 44px; box-sizing: border-box; display: flex; align-items: center; gap: 8px; list-style: none; }
	summary::-webkit-details-marker { display: none; }
	details[open] > summary :global(.icon) { transform: rotate(90deg); }
</style>
