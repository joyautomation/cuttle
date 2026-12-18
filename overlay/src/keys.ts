/** Should this keydown toggle the composer? Inside the shadow root `e.target`
 * is retargeted to the host, so look at the real origin in the composed path. */
export function wantsToggle(e: KeyboardEvent): boolean {
	if (e.key !== 'r' || e.metaKey || e.ctrlKey || e.altKey) return false;
	const t = (e.composedPath()[0] ?? e.target) as HTMLElement | null;
	if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName ?? ''))) return false;
	return true;
}
