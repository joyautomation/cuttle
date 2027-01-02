import { describe, expect, it } from 'vitest';
import { cardHref, routeOf, studioHref } from './route';

describe('the addresses of the front page', () => {
	const review = { page: 'review', id: '', writing: false };
	it.each([
		['', review], ['#/', review], ['#/review', review], ['#/requests', review], ['#/studio', review], ['#/other', review], ['#x', review],
		['#/new', { ...review, writing: true }], ['#/new/x', review],
		['#/requests/r-1', { ...review, id: 'r-1' }], ['#/requests/r-1/x', review],
		['#/studio/r-1', { page: 'studio', id: 'r-1' }], ['#/studio/r-1/x', review],
		['#/site', { page: 'site' }], ['#/site/x', review],
		['#/requests/%E0', review], ['#/studio/%E0', review],
	])('%s', (hash, want) => expect(routeOf(hash)).toEqual(want));
	it('an id comes back from its own link', () => {
		for (const id of ['r-20261209-0007', 'a/b', 'ä %', '#/new']) {
			expect(routeOf(cardHref(id))).toEqual({ ...review, id });
			expect(routeOf(studioHref(id))).toEqual({ page: 'studio', id });
		}
	});
});
