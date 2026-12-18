import { describe, expect, it } from 'vitest';
import { wantsToggle } from './keys';

describe('wantsToggle', () => {
	it('ignores r typed in a textarea inside a shadow root', () => {
		const host = document.createElement('div');
		document.body.append(host);
		const root = host.attachShadow({ mode: 'open' });
		const ta = document.createElement('textarea');
		root.append(ta);
		let got: boolean | null = null;
		window.addEventListener('keydown', (e) => (got = wantsToggle(e)), { once: true });
		ta.dispatchEvent(new KeyboardEvent('keydown', { key: 'r', bubbles: true, composed: true }));
		expect(got).toBe(false); // e.target is the host here, composedPath()[0] is the textarea
	});
	it('toggles on a bare r elsewhere, not with ctrl', () => {
		expect(wantsToggle(new KeyboardEvent('keydown', { key: 'r' }))).toBe(true);
		expect(wantsToggle(new KeyboardEvent('keydown', { key: 'r', ctrlKey: true }))).toBe(false);
	});
});
