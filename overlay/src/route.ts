/** The front page's addresses. Review is the list with the cards and the page to start on: #/requests/<id> and #/new, from
 * before there were others, are in it. */
export type Route = { page: 'review'; id: string; writing: boolean } | { page: 'studio'; id: string } | { page: 'site' };

const part = (s: string) => { try { return decodeURIComponent(s); } catch { return ''; } };

export function routeOf(hash: string): Route {
	const [, page, id] = /^#\/([a-z]+)(?:\/([^/]+))?$/.exec(hash) ?? [];
	if (page === 'site' && !id) return { page: 'site' };
	if (page === 'studio' && id && part(id)) return { page: 'studio', id: part(id) };
	return { page: 'review', id: page === 'requests' && id ? part(id) : '', writing: page === 'new' && !id };
}

export const cardHref = (id: string) => `#/requests/${encodeURIComponent(id)}`;
export const studioHref = (id: string) => `#/studio/${encodeURIComponent(id)}`;
