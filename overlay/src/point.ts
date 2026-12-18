import type { Where } from './types';

/** Element ids the mimic renderer will carry once Nautilus adds them. Until
 * then none are present and point mode records only the position. */
const ATTRS = { file: 'data-mimic-file', eq: 'data-eq-id', label: 'data-label-index', pipe: 'data-pipe' };

/** The viewport the person is looking at. The server renders the same page at
 * this size in headless Chrome and crops around the click (no capture in the browser). */
export function viewInfo(w: Window = window): Pick<Where, 'page' | 'query' | 'vw' | 'vh' | 'sx' | 'sy' | 'dpr'> {
	return {
		page: w.location.pathname, query: w.location.search.slice(0, 500) || undefined,
		vw: w.innerWidth, vh: w.innerHeight, sx: Math.round(w.scrollX), sy: Math.round(w.scrollY),
		dpr: w.devicePixelRatio || 1,
	};
}

/** Build the `where` for a click. `path` is the event's composed path. */
export function whereFor(path: EventTarget[], view: ReturnType<typeof viewInfo>, x: number, y: number): Where {
	const w: Where = { ...view, x: Math.round(x), y: Math.round(y) };
	const els = path.filter((n): n is Element => n instanceof Element);
	const eq = els.find((e) => e.hasAttribute(ATTRS.eq));
	const pipe = els.find((e) => e.hasAttribute(ATTRS.pipe));
	const lbl = els.find((e) => e.hasAttribute(ATTRS.label));
	const id = eq?.getAttribute(ATTRS.eq) ?? (lbl ? `label:${lbl.getAttribute(ATTRS.label)}` : undefined) ?? (pipe ? `pipe:${pipe.getAttribute(ATTRS.pipe)}` : undefined);
	if (id) w.element = id.slice(0, 200);
	const file = els.find((e) => e.hasAttribute(ATTRS.file))?.getAttribute(ATTRS.file);
	if (file) w.file = file.slice(0, 300);
	return w;
}
