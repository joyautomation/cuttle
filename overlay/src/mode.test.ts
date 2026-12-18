import { describe, expect, it } from 'vitest';
import { modeOf } from './mode';

describe('modeOf', () => {
	it('reads twin from the script url', () => {
		expect(modeOf('http://f:8080/_cuttle/overlay.js?mode=twin')).toBe('twin');
		expect(modeOf('http://f:8080/_cuttle/overlay.js')).toBe('live');
		expect(modeOf('http://f:8080/_cuttle/overlay.js?mode=other')).toBe('live');
		expect(modeOf('not a url')).toBe('live');
	});
});
