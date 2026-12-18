import { expect, it } from 'vitest';
import { EDITOR_OPTIONS } from './options';

it('the viewer is read-only and shows no links', () => {
	expect(EDITOR_OPTIONS.readOnly).toBe(true);
	expect(EDITOR_OPTIONS.domReadOnly).toBe(true);
	expect(EDITOR_OPTIONS.links).toBe(false);
});
