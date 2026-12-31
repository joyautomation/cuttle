<script lang="ts">
	import Icon from './Icon.svelte';
	import { accept } from './attach';
	import { onDestroy } from 'svelte';
	import { ApiError, FRONT, isUnauth, loginUrl, NoAnswer, type Client } from './api';
	import { viewInfo, whereFor } from './point';
	import { farLabel, farTrouble, refused, RETRY } from './panel';
	import { clean } from './safe';
	import type { Summary, Where } from './types';

	// front: on the front's own page, which shows no plant: there is nothing to point at, and the form is part of the page.
	let { client, onsent, onclose, front = false, placeholder = 'What should change?', holds = $bindable(false) }: { client: Client; onsent: (id: string, before?: boolean) => void; onclose: () => void; front?: boolean; placeholder?: string; /** there is something in it to lose */ holds?: boolean } = $props();

	// The builder's answers, which this instance has put into words.
	const SAID = new Set<string>(['no_builder', 'not_taken', 'no_right', 'too_many_open', 'too_many_today', 'busy']);
	let text = $state('');
	let files = $state<File[]>([]);
	let errors = $state<string[]>([]);
	// svelte-ignore state_referenced_locally: a form is on one kind of page for as long as it lives
	let where = $state<Where>(front ? { page: '/' } : viewInfo());
	let pointing = $state(false);
	let busy = $state(false);
	let reading = $state(false); // no answer: the list is read, nothing is sent
	let needSignIn = $state(false);
	$effect(() => { holds = busy || !!text.trim() || files.length > 0; });
	const locked = $derived(busy && !reading); // sent as it is: what is typed now would be lost with the form
	let noList = $state(''); // why that list can't be had
	let newest = $state<Summary[]>(); // after no answer: the list's top, as this form covers the list

	function pick(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const r = accept(files, [...(input.files ?? [])]);
		files = r.files;
		errors = r.errors;
		input.value = '';
	}

	function startPoint() { pointing = true; }
	function onPointClick(e: MouseEvent) {
		e.preventDefault();
		e.stopPropagation();
		pointing = false;
		// The capture layer is in our shadow root, so elementsFromPoint on the
		// document sees only the plant page's elements.
		const path = document.elementsFromPoint(e.clientX, e.clientY);
		where = whereFor(path, viewInfo(), e.pageX, e.pageY);
	}

	let gone = false, again: ReturnType<typeof setTimeout> | undefined;
	onDestroy(() => { gone = true; clearTimeout(again); });
	// After no answer, Send is offered again only once the list has answered: a request that did arrive is in it.
	async function readList(): Promise<void> {
		try { newest = (await client.list()).requests.slice(0, 3); noList = ''; } catch (e) {
			noList = farTrouble(e);
			if (isUnauth(e)) needSignIn = true;
			if (!refused(e) && !gone) { await new Promise((r) => (again = setTimeout(r, RETRY))); return readList(); }
		}
	}

	async function send() {
		if (!text.trim() || busy) return;
		busy = true;
		errors = []; needSignIn = false; newest = undefined; noList = '';
		try {
			const { id, before } = await client.create({ text, where, files });
			onsent(id, before);
		} catch (e) {
			if (isUnauth(e)) needSignIn = true;
			else if (e instanceof NoAnswer) {
				errors = ['No answer from Cuttle: the request may or may not have been sent. Check that it is not among the newest requests before you send it again.'];
				reading = true;
				await readList();
				reading = false;
			} else errors = [e instanceof ApiError ? (SAID.has(e.body.code) ? e.message : `${e.body.code}: ${e.message}`) : 'could not reach Cuttle'];
		} finally {
			busy = false;
		}
	}
	const whereText = $derived(
		[where.page, where.element && `element ${where.element}`, where.x != null && `at ${where.x},${where.y}`].filter(Boolean).join(' · '),
	);
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && (pointing = false)} />
{#if pointing}
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div class="capture" onclick={onPointClick}><span>Click the thing you mean (Esc to cancel)</span></div>
{/if}

<form class="composer" class:front onsubmit={(e) => { e.preventDefault(); send(); }}>
	<header><b>New request</b><button type="button" class="x" aria-label="Close" onclick={onclose}><Icon name="x-mark" /></button></header>
	<textarea bind:value={text} rows="5" {placeholder} readonly={locked} aria-label="Request text"></textarea>
	{#if !front}<div class="row">
		<span class="where" data-testid="where">{whereText}</span>
		<button type="button" onclick={startPoint}>Point at something</button>
	</div>{/if}
	<div class="row">
		<label class="file">Attach<input type="file" multiple accept=".png,.jpg,.jpeg,.pdf,.svg,.txt,.csv" disabled={locked} onchange={pick} /></label>
		<span>{files.map((f) => f.name).join(', ')}</span>
	</div>
	{#if needSignIn}<p class="err" role="alert">You are signed out. <a href={loginUrl(FRONT, { pathname: '/_cuttle/', search: '', hash: '' })} target="_blank" rel="noopener">Sign in at the front</a>, then send again.</p>{/if}
	{#each errors as er}<p class="err" role="alert">{er}</p>{/each}
	{#if noList}<p class="err" role="alert">{noList}</p>{/if}
	{#if newest}
		<div class="newest" role="status"><b>Newest requests</b>
			<ul>{#each newest as r (r.id)}<li>{clean(r.title)} · <span>{farLabel(r.state)}</span></li>{:else}<li>None yet</li>{/each}</ul>
		</div>
	{/if}
	<footer><button type="submit" disabled={busy || !text.trim()}>{reading ? 'Reading the list…' : busy ? 'Sending…' : 'Send request'}</button></footer>
</form>

<style>
	.composer { position: fixed; right: 16px; bottom: 76px; width: min(380px, calc(100vw - 32px)); box-sizing: border-box; max-height: calc(100vh - 92px); overflow: auto;
		background: #1d1d1b; color: #e8e6e0; border: 1px solid #444; border-radius: 8px; padding: 12px; font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif; z-index: 2147483647; }
	.composer.front { position: static; width: 100%; max-width: 640px; max-height: none; border: 0; background: none; padding: 16px; } .front .row span { min-width: 0; overflow-wrap: anywhere; }
	header, .row, footer { display: flex; gap: 8px; align-items: center; justify-content: space-between; margin: 8px 0; }
	textarea { width: 100%; box-sizing: border-box; background: #111; color: inherit; border: 1px solid #555; border-radius: 4px; padding: 10px; font: inherit; }
	.where { font-size: 12px; opacity: 0.7; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
	.err { color: #ff8a80; margin: 4px 0; font-size: 13px; } .err a { color: #9ecbff; }
	.x { background: none; border: 0; color: inherit; min-width: 44px; min-height: 44px; display: grid; place-items: center; margin: -8px -8px -8px 0; }
	.newest { font-size: 13px; overflow-wrap: anywhere; } .newest ul { margin: 4px 0; padding-left: 18px; }
	.file input { display: none; }
	.file, button { cursor: pointer; border: 1px solid #666; border-radius: 6px; background: #2a2a27; color: inherit; padding: 10px 14px; min-height: 44px; box-sizing: border-box; display: inline-flex; align-items: center; font: inherit; }
	button[disabled] { opacity: 0.5; cursor: default; }
	.capture { position: fixed; inset: 0; cursor: crosshair; background: rgba(0, 120, 255, 0.08); z-index: 2147483646; display: grid; place-items: start center; }
	.capture span { margin-top: 12px; background: #000c; color: #fff; padding: 4px 10px; border-radius: 4px; font: 13px system-ui; }
</style>
