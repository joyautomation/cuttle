<script lang="ts">
	import { ICONS, type IconName } from './icons';
	// A Heroicon, inline. Decorative unless given a label (then it is an image with that name).
	let { name, size = 20, label }: { name: IconName; size?: number; label?: string } = $props();
</script>

<svg class="icon" width={size} height={size} viewBox="0 0 20 20" fill="currentColor" aria-hidden={label ? undefined : 'true'} role={label ? 'img' : undefined} aria-label={label}>
	{#each ICONS[name] as [d, eo]}<path {d} fill-rule={eo ? 'evenodd' : undefined} clip-rule={eo ? 'evenodd' : undefined} />{/each}
</svg>

<style>
	.icon { flex: none; vertical-align: -0.2em; }
</style>
