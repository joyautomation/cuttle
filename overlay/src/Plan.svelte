<script lang="ts">
	import { untrack } from 'svelte';
	import { stateLabel, waitsFor } from './panel';
	import { approveLabel, fileLabel, moved, openStep, planProblem, planSays, proposed, stepsEdited, toSend, waitsElsewhere, onlyMerged } from './plan';
	import { clean } from './safe';
	import type { Draft } from './drafts.svelte';
	import { stepsAreYours, when } from './card';
	import type { Detail, Steer } from './types';

	// The list of steps that a request became: edited and approved here, then filed a step at a time.
	// The steps are plain text in boxes, never Markdown: what is seen is what is approved.
	let { d, draft, wait, approve, reject, file, steer }: { d: Detail; draft: Draft; wait: boolean; approve: (steps: string[]) => void; reject: () => void; file: (step: number, last: string) => void; steer: (s: Steer) => Promise<{ ok: boolean; why: string }> } = $props();
	const steps = $derived(proposed(d));
	const view = $derived(d.plan_view);
	// The person's edits stay until another round brings another list.
	$effect(() => { if (steps && untrack(() => draft.stepsOf) !== d.round) { draft.steps = steps.slice(); draft.stepsWere = steps.slice(); draft.stepsOf = d.round; } });
	const problem = $derived(planProblem(draft.steps));
	const open = $derived(d.plan ? openStep(d) : undefined);
	let sure = $state(false); // to end the plan
	let leave = $state(''); // the step to leave out that the second step is about
	const leaves = (n: number, s: { request?: string }) => `${n}/${s.request ?? ''}`;
	let refusal = $state<Record<number, string>>({}); // why Cuttle didn't take a step's new text
	async function reword(i: number, last: string) {
		delete refusal[i];
		const r = await steer({ do: 'reword', step: i + 1, last, text: toSend([draft.reword[i]])[0] });
		if (r.ok) delete draft.reword[i]; else if (r.why) refusal[i] = r.why;
	}
	const stateOf = (i: number) => view?.states?.[i] ?? '';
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
			<p>Approving the list approves no change: each step's change waits for your approval. Cuttle files step 1 at once, and each next one by itself when the one before it is applied. You can stop that at any time. A step's agent gets only the text of that step{d.attachments.length ? ', without the files of this request' : ''}.</p>
			{#if stepsAreYours(d)}<p class="notice" aria-label="Whose the steps are">{stepsAreYours(d)}</p>{/if}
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
		<p class={d.plan.now === 'stopped' ? 'notice' : ''} role="status" aria-label="How the plan is">{clean(planSays(d))}</p>
		{#if view.why && view.why !== d.plan.why}<p class="notice" role="status">{clean(view.why)}</p>{/if}
		{#if d.plan.now === 'runs'}
			<div class="actions">
				<button disabled={wait} onclick={() => steer({ do: 'stop' })}>Stop the plan</button>
				<small>Cuttle then files no further step.{#if open}{' '}Step {open} goes on: withdraw or reject it on its own card if you don't want it.{/if}</small>
			</div>
		{/if}
		<ol>
			{#each d.plan.steps as s, i}
				{@const n = i + 1}
				<li>
					<b>Step {n}</b>
					{#if s.skipped}<small>Left out</small>
					{:else if stateOf(i) && s.request}<a href="#/requests/{encodeURIComponent(s.request)}">{stateLabel(stateOf(i))}</a>{#if view.waiting && view.waiting_step === n}<small class="notice">{waitsFor(view.waiting)}</small>{/if}{#if view.filed?.[i]}<small>Filed {when(view.filed[i])}</small>{/if}
					{:else if view.unsure?.includes(n) && s.request}<small>Perhaps this one:</small><a href="#/requests/{encodeURIComponent(s.request)}">{clean(s.request)}</a>
					{:else}<small>Not filed yet</small>{/if}
					{#if view.reworded?.includes(n)}<small>Reworded by {clean(d.plan.by)}</small>{/if}
					{#if s.earlier?.length}<small>Tried before: {#each s.earlier as id, k}{k ? ', ' : ''}<a href="#/requests/{encodeURIComponent(id)}">{clean(id)}</a>{/each}</small>{/if}
					{#if view.edit?.includes(n) && draft.reword[i] !== undefined}
						<div class="grow" data-text="{draft.reword[i]} "><textarea aria-label="Step {n}" rows="2" bind:value={draft.reword[i]} oninput={() => delete refusal[i]}></textarea></div>
						{@const problem = planProblem([draft.reword[i]])?.replace('Step 1', `Step ${n}`)}
						{#if problem}<span class="why" role="status">{problem}</span>
						{:else if refusal[i]}<span class="why" role="alert">{refusal[i]}</span>{/if}
						<div class="row">
							<button class="primary" disabled={wait || !!problem} onclick={() => reword(i, s.request ?? '')}>Save step {n}</button>
							<button disabled={wait} onclick={() => { delete draft.reword[i]; delete refusal[i]; }}>Cancel</button>
						</div>
					{:else}
						<p class="text">{clean(s.text)}</p>
						{#if view.next === n}<button class="primary" disabled={wait} onclick={() => file(n, s.request ?? '')}>{fileLabel(view)}</button>{/if}
						{#if view.resume === n}<button class="primary" disabled={wait} onclick={() => file(n, s.request ?? '')}>Let the plan go on after step {n}</button>{/if}
						{#if view.edit?.includes(n) && leave === leaves(n, s)}
							<p class="notice" role="alert">The plan then goes on without step {n}, and there is no way back.</p>
							<div class="row">
								<button class="reject" disabled={wait} onclick={() => { leave = ''; void steer({ do: 'skip', step: n, last: s.request ?? '' }); }}>Leave out step {n} for good</button>
								<button disabled={wait} onclick={() => (leave = '')}>Back</button>
							</div>
						{:else if view.edit?.includes(n)}
							<div class="row">
								<button aria-label="Reword step {n}" disabled={wait} onclick={() => (draft.reword[i] = s.text)}>Reword</button>
								<button aria-label="Leave out step {n}" disabled={wait} onclick={() => (leave = leaves(n, s))}>Leave out</button>
							</div>
						{/if}
					{/if}
				</li>
			{/each}
		</ol>
		{#if waitsElsewhere(view)}<p>A step that waits only for other instances to confirm it counts as applied.</p>{/if}
		{#if onlyMerged(view)}<p>A step that says Merged changed only units that no instance ran then. The plan goes on after it.</p>{/if}
		{#if view.end}
			<div class="actions">
				{#if sure}
					<p class="notice" role="alert">Nothing that is left is ever filed then, and the plan can't be started again.{#if open}{' '}Step {open} goes on.{/if}</p>
					<button class="reject" disabled={wait} onclick={() => steer({ do: 'end' })}>End the plan for good</button>
					<button disabled={wait} onclick={() => (sure = false)}>Back</button>
				{:else}<button disabled={wait} onclick={() => (sure = true)}>End the plan</button>{/if}
			</div>
		{/if}
	</section>
{/if}

<style>
	h3 { margin: 24px 0 8px; font-size: 13px; font-weight: 650; text-transform: uppercase; letter-spacing: 0.06em; opacity: 0.7; }
	p { margin: 8px 0; } small { opacity: 0.7; font-size: 13px; } a { color: #9ecbff; }
	ol { list-style: none; margin: 12px 0 0; padding: 0; }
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
