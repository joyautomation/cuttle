<script lang="ts">
	import { untrack } from 'svelte';
	import { stateLabel } from './panel';
	import { approveLabel, fileLabel, moved, planProblem, proposed, stepsEdited, toSend, unfinished, waitsElsewhere } from './plan';
	import { clean } from './safe';
	import type { Draft } from './drafts.svelte';
	import type { Detail } from './types';

	// The list of steps that a request became: edited and approved here, then filed a step at a time.
	// The steps are plain text in boxes, never Markdown: what is seen is what is approved.
	let { d, draft, wait, approve, reject, file }: { d: Detail; draft: Draft; wait: boolean; approve: (steps: string[]) => void; reject: () => void; file: (step: number, last: string) => void } = $props();
	const steps = $derived(proposed(d));
	const view = $derived(d.plan_view);
	// The person's edits stay until another round brings another list.
	$effect(() => { if (steps && untrack(() => draft.stepsOf) !== d.round) { draft.steps = steps.slice(); draft.stepsWere = steps.slice(); draft.stepsOf = d.round; } });
	const problem = $derived(planProblem(draft.steps));
	const state = (i: number) => view?.states?.[i] ?? '';
</script>

{#if steps && view && draft.stepsOf === d.round}
	<section aria-label="Plan">
		<h3>A plan to approve</h3>
		<p>The agent proposes these steps instead of one big change. Change, move or remove them as you like.</p>
		{#if d.rounds.at(-1)?.plan_note}<p class="note" aria-label="The agent's note">{clean(d.rounds.at(-1)!.plan_note!)}</p>{/if}
		<ol>
			{#each draft.steps as _, i}
				<li>
					<label for="step-{d.id}-{i}">Step {i + 1}</label>
					<div class="grow" data-text="{draft.steps[i]} "><textarea id="step-{d.id}-{i}" rows="2" bind:value={draft.steps[i]}></textarea></div>
					<div class="row">
						<button aria-label="Move step {i + 1} up" disabled={wait || i === 0} onclick={() => (draft.steps = moved(draft.steps, i, -1))}>Up</button>
						<button aria-label="Move step {i + 1} down" disabled={wait || i === draft.steps.length - 1} onclick={() => (draft.steps = moved(draft.steps, i, 1))}>Down</button>
						<button aria-label="Remove step {i + 1}" disabled={wait} onclick={() => (draft.steps = draft.steps.filter((_, j) => j !== i))}>Remove</button>
					</div>
				</li>
			{/each}
		</ol>
		{#if stepsEdited(draft)}<button disabled={wait} onclick={() => (draft.steps = steps.slice())}>Back to the agent's list</button>{/if}
		<div class="actions">
			<p>Approving the list approves no change and starts nothing. You then file one step at a time, and each step's change waits for your approval. A step's agent gets only the text of that step{d.attachments.length ? ', without the files of this request' : ''}.</p>
			<button class="primary" disabled={wait || !!problem} onclick={() => approve(toSend(draft.steps))}>{approveLabel(draft.steps.length, view)}</button>
			{#if problem}<span class="why" role="status">{problem}</span>{/if}
			<textarea rows="1" aria-label="Reason to reject" placeholder="Reason to reject" bind:value={draft.reason}></textarea>
			<button class="reject" disabled={wait} onclick={reject}>Reject</button>
		</div>
	</section>
{:else if d.plan && view}
	<section aria-label="Plan">
		<h3>The plan</h3>
		<p>Approved by {clean(d.plan.by)}. Each step is a request of its own.</p>
		<ol>
			{#each d.plan.steps as s, i}
				<li>
					<b>Step {i + 1}</b>
					{#if state(i) && s.request}<a href="#/requests/{encodeURIComponent(s.request)}">{stateLabel(state(i))}</a>{:else}<small>Not filed yet</small>{/if}
					{#if s.earlier?.length}<small>Tried before: {#each s.earlier as id, k}{k ? ', ' : ''}<a href="#/requests/{encodeURIComponent(id)}">{clean(id)}</a>{/each}</small>{/if}
					<p class="text">{clean(s.text)}</p>
					{#if view.next === i + 1}<button class="primary" disabled={wait} onclick={() => file(i + 1, s.request ?? '')}>{fileLabel(view)}</button>{/if}
				</li>
			{/each}
		</ol>
		{#if view.why}<p class="notice" role="status">{clean(view.why)}</p>{/if}
		{#if waitsElsewhere(view)}<p>A step that waits only for other instances to confirm it counts as applied.</p>{/if}
		{#if unfinished(view)}<p><small>A step can't be reworded or skipped yet. If one doesn't fit any more, file what is left as ordinary requests.</small></p>{/if}
	</section>
{/if}

<style>
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	p { margin: 8px 0; } small { opacity: 0.7; font-size: 13px; } a { color: #9ecbff; }
	ol { list-style: none; margin: 0; padding: 0; }
	li { padding: 12px 0; border-top: 1px solid #333; display: grid; gap: 8px; } li p { margin: 0; }
	li a { min-height: 44px; display: inline-flex; align-items: center; } label { font-weight: 600; }
	.text, .note { white-space: pre-wrap; overflow-wrap: anywhere; } .note { padding: 8px 12px; background: #1b1b19; border-left: 4px solid #555; border-radius: 0 6px 6px 0; }
	/* A box as high as its text: a step is whole on the screen before the list is approved. The same text lies unseen under the
	   box and gives the height, so it must be set as the box is. */
	.grow { display: grid; } .grow::after { content: attr(data-text); visibility: hidden; white-space: pre-wrap; }
	.grow::after, .grow textarea { grid-area: 1 / 1; min-width: 0; box-sizing: border-box; border: 1px solid #555; padding: 10px; font: inherit; letter-spacing: normal; overflow-wrap: anywhere; }
	.grow textarea { height: 100%; resize: none; }
	.row { display: flex; gap: 8px; flex-wrap: wrap; } .actions { display: grid; gap: 12px; margin-top: 16px; }
	textarea { width: 100%; box-sizing: border-box; background: #111; color: inherit; border: 1px solid #555; border-radius: 6px; padding: 10px; font: inherit; }
	button { cursor: pointer; border: 1px solid #666; border-radius: 6px; background: #2a2a27; color: inherit; padding: 10px 16px; min-height: 44px; font: inherit; }
	button.primary { background: #1d4d2b; border-color: #2f7a45; } button.reject { color: #ff8a80; border-color: #6b3a37; background: transparent; } button[disabled] { opacity: 0.5; cursor: default; }
	.notice { color: #f0b429; } .why { color: #ff8a80; }
</style>
