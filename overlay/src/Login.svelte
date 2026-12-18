<script lang="ts">
	import { onMount } from 'svelte';
	import { FRONT, makeClient } from './api';
	import { login, safeNext, unitHref, unitOf } from './login';

	let token = $state('');
	let msg = $state('');
	let busy = $state(false);
	let wait = $state(0);
	let timer: ReturnType<typeof setInterval> | undefined;
	const unit = unitOf(location.search);
	// Set when the person is signed in already and a unit's port still sent them here: a link
	// back, not a redirect, so a session that can't reach the unit never loops.
	let back = $state('');

	const home = async () => {
		if (!unit) return '';
		try { return unitHref(location.search, (await makeClient(FRONT).instance()).units); } catch { return ''; }
	};
	onMount(async () => { back = await home(); });

	function cooldown(secs: number) {
		wait = secs;
		clearInterval(timer);
		timer = setInterval(() => { wait -= 1; if (wait <= 0) clearInterval(timer); }, 1000);
	}

	async function submit(e: Event) {
		e.preventDefault();
		if (!token || busy || wait > 0) return;
		busy = true; msg = '';
		let r;
		try { r = await login(token); } finally { token = ''; busy = false; } // cleared whatever the outcome
		if (r.ok) location.assign((await home()) || safeNext(location.search));
		else { msg = r.message; if (r.retryAfter) cooldown(r.retryAfter); }
	}
</script>

<main>
	{#if back}
	<div class="box">
		<h1>Cuttle</h1>
		<p>You are signed in.</p>
		<a class="go" href={back}>Open {unit}</a>
	</div>
	{:else}
	<form class="box" onsubmit={submit}>
		<h1>Cuttle</h1>
		{#if unit}<p>Sign in to use <b>{unit}</b>.</p>{/if}
		<label>Access token
			<input type="password" name="token" autocomplete="current-password" bind:value={token} required />
		</label>
		{#if msg}<p class="err" role="alert">{msg}</p>{/if}
		<button type="submit" disabled={busy || wait > 0 || !token}>{busy ? 'Checking…' : wait > 0 ? `Wait ${wait} s` : 'Sign in'}</button>
	</form>
	{/if}
</main>

<style>
	main { min-height: 100vh; display: grid; place-items: center; background: #161614; color: #e8e6e0; font: 14px system-ui, sans-serif; padding: 16px; box-sizing: border-box; }
	.box { display: grid; gap: 12px; width: min(340px, 100%); }
	h1 { margin: 0; font-size: 20px; }
	p { margin: 0; overflow-wrap: anywhere; }
	.go { border: 1px solid #666; border-radius: 4px; background: #1d4d2b; color: inherit; padding: 12px; text-align: center; text-decoration: none; overflow-wrap: anywhere; }
	/* A finger's size whatever font the device has. */
	.go, input, button { min-height: 44px; box-sizing: border-box; }
	.go { display: grid; place-items: center; }
	label { display: grid; gap: 4px; }
	input { background: #111; color: inherit; border: 1px solid #555; border-radius: 4px; padding: 10px; font: inherit; }
	button { cursor: pointer; border: 1px solid #666; border-radius: 4px; background: #1d4d2b; color: inherit; padding: 10px 12px; font: inherit; }
	button[disabled] { opacity: 0.5; cursor: default; } .err { color: #ff8a80; margin: 0; }
</style>
