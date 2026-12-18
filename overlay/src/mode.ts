/** The proxy loads the overlay on a twin with `?mode=twin` on the script URL. */
export type Mode = 'live' | 'twin';
export const modeOf = (moduleUrl: string): Mode => {
	try { return new URL(moduleUrl).searchParams.get('mode') === 'twin' ? 'twin' : 'live'; } catch { return 'live'; }
};
