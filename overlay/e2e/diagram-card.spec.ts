import { expect, test } from '@playwright/test';
import { readFileSync } from 'node:fs';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The review card's diagram, in a real browser with the real viewer. Needs
// dist/diagram (npm run build:diagram, which must run AFTER npm run build);
// without it the tests skip, and CI runs this file again after the build.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18085, 18105); });
// each test starts from round 2 with the original three files
test.beforeEach(() => {
	fake.state.diagrams = structuredClone(origDiagrams);
	fake.state.diagramDelay = {};
	fake.state.diagramStamp = undefined;
	fake.bump(2, (d: any) => { d.diff = structuredClone(original.diff); });
});
let original: any, origDiagrams: any;
test.beforeAll(() => { original = structuredClone(fake.details['r-diagram']); origDiagrams = structuredClone(fake.state.diagrams); });
test.afterAll(() => fake.close());

// CUTTLE_REQUIRE_VIEWER (set in CI): a viewer that is not served is a FAILURE, never a skip.
// The diagrams of a card are drawn without a tap, when they come near the screen: wait for the first to begin.
const shown = async (card: import('@playwright/test').Locator) => { await card.locator('.dg').first().scrollIntoViewIfNeeded(); await expect(card.getByRole('button', { name: 'Hide diagram' }).first()).toBeVisible(); };
const required = !!process.env.CUTTLE_REQUIRE_VIEWER;
const open = async (page: import('@playwright/test').Page) => {
	const r = await page.request.get(fake.front + '/_cuttle/diagram/host.html');
	if (required) expect(r.status(), 'the viewer must be served (npm run build && npm run build:diagram)').toBe(200);
	else test.skip(r.status() !== 200, 'the viewer is not built (npm run build:diagram)');
	await page.goto(fake.front + '/_cuttle/#/requests/r-diagram');
	await expect(page.locator('article.card')).toBeVisible();
	// The changed-file panels start folded; these tests are about what is inside them.
	await expandFiles(page);
};
const expandFiles = async (page: import('@playwright/test').Page) => { await page.locator('details.file > summary').evaluateAll((els) => els.forEach((e) => ((e.parentElement as HTMLDetailsElement).open = true))); };

for (const [name, size] of [['phone', { width: 390, height: 800 }], ['desktop', { width: 1280, height: 900 }]] as const) {
	test(`${name}: the ladder diff is drawn, the text diff stays, notDrawn and the position note show`, async ({ page }) => {
		await page.setViewportSize(size);
		await open(page);
		const card = page.locator('article.card');
		await shown(card);
		const host = card.locator('.host').first();
		await expect(host).toBeVisible();
		// the viewer is a sandboxed frame; it draws the added rung (a status class in its own page)
		const frame = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
		await expect(frame.locator('body')).toContainText('Latch', { timeout: 15000 });
		await expect(card).toContainText('Not drawn here: Helper (function block, line 22)');
		await expect(card).toContainText('Unnamed rungs are matched by position');
		// the text diff of the same file is still there
		await expect(card.locator('pre.diff').first()).toContainText('+new');
		// nothing sticks out sideways
		const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
		expect(over).toBeLessThanOrEqual(0);
		const box = await host.boundingBox();
		expect(box!.width).toBeLessThanOrEqual(size.width);
		await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/card-diagram-${name}.png`, fullPage: true });
	});
}

// The card on a desktop opens as it always did, at the viewer's fit, so every mark is in view; above it
// one line names what is marked (the same comparison as the marks).
test('desktop: the card diagram opens at the fit and a line names what is marked', async ({ page }) => {
	await page.setViewportSize({ width: 1280, height: 900 });
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const frame = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
	await expect(frame.locator('body')).toContainText('Latch', { timeout: 15000 });
	await page.waitForTimeout(2500);
	await expect(card.locator('p.marks').first()).toHaveText('Marked in the diagram: rung12 (added)');
	// no readable-zoom press: the zoom shown is the viewer's fit
	const fit = await frame.locator('.zpct').textContent();
	await frame.locator('button[aria-label="fit view"]').click();
	await page.waitForTimeout(500);
	expect(await frame.locator('.zpct').textContent()).toBe(fit);
});

test('a file with no model says why and shows only the text diff; a deleted file draws', async ({ page }) => {
	await open(page);
	const card = page.locator('article.card');
	await expect(card).toContainText('No diagram: before: this naut has no diagram command; after: this naut has no diagram command. The text diff is below.');
	await expect(card.locator('iframe[title="Diagram of units/lift/programs/odd.ld"]')).toHaveCount(0);
	await card.locator('details', { hasText: 'gone.ld' }).scrollIntoViewIfNeeded();
	await expect(card).toContainText('The file is deleted.');
});

test('a diagram file in the config group (unit root) gets its diagram control too', async ({ page }) => {
	await open(page);
	const card = page.locator('article.card');
	const sec = card.locator('section[aria-label="Diff: config"]');
	await expect(sec).toContainText('units/booster-1/pressure.fbd');
	await sec.scrollIntoViewIfNeeded();
	await expect(sec).toContainText('config-group file reached the diagram call');
});

test('the viewer\'s "exit diff" button is there but hidden: it would do nothing here', async ({ page }) => {
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const fr = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
	await expect(fr.locator('body')).toContainText('Latch', { timeout: 15000 });
	await expect(fr.locator('button[title^="Leave the diff"]')).toHaveCount(1);
	await expect(fr.locator('button[title^="Leave the diff"]')).toBeHidden();
});

test('a diagram that is not there is a line, not a failure', async ({ page }) => {
	await page.route('**/diagram?path=*', (r) => r.fulfill({ status: 404, contentType: 'application/json', body: '{"error":{"code":"not_found","message":"no diagram for this file"}}' }));
	await open(page);
	const card = page.locator('article.card');
	await expect(card).toContainText('No diagram: no diagram for this file. The text diff is below.');
});


// round 3 of seal.ld draws one more rung, so a picture of round 2 is told apart from round 3's
const round3 = () => fake.state.diagrams['units/lift/programs/seal.ld'].head.model.rungs.push(
	{ key: '#9', name: 'rung16', line: 16, endLine: 17, elements: [{ kind: 'contact', ref: 'Round3Only' }], coils: [{ kind: 'coil', ref: 'Motor' }] });
const file = (path: string, change = 'modified') => ({ path, change, unified: '@@ -1 +1 @@\n-a\n+b\n', diagram: true });
const note = (path: string) => ({ path, lang: 'ld', base: { fallback: 'no model in this test' }, head: { fallback: 'no model in this test' } });

test('a new round while a diagram is open: it loads again and never shows the old round under the new text', async ({ page }) => {
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const frame = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
	await expect(frame.locator('body')).toContainText('Latch', { timeout: 15000 });
	// round 3: the file list is reordered, odd.ld first; seal.ld is no longer in the change
	fake.bump(3, (d: any) => { d.diff.logic = [d.diff.logic[1], d.diff.logic[2]]; });
	await expect(card).toContainText('Updated to round 3');
	await expect(card.locator('summary').first()).toContainText('odd.ld');
	await expect(card.locator('iframe[title="Diagram of units/lift/programs/seal.ld"]')).toHaveCount(0);
	// the odd.ld entry is its own component: nothing of seal.ld is under it
});

test('the same file in a new round loads again, and the old picture is gone', async ({ page }) => {
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await expect(page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body')).toContainText('Latch', { timeout: 15000 });
	const before = fake.state.diagramCalls;
	round3();
	fake.bump(3);
	await expect(card).toContainText('Updated to round 3');
	await expect.poll(() => fake.state.diagramCalls).toBeGreaterThan(before);
	await expect(page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body')).toContainText('Round3Only', { timeout: 15000 });
});

test('a new round while the load is under way: the older answer is dropped', async ({ page }) => {
	fake.state.diagramDelay = { 'units/lift/programs/seal.ld': 1500 };
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await expect(card).toContainText('Reading the diagram');
	await page.waitForTimeout(200); // the server has made its round-2 answer and holds it
	round3();
	fake.bump(3); // the answer in flight is for round 2
	fake.state.diagramDelay = {};
	await expect(card).toContainText('Updated to round 3');
	// the round-2 answer lands now; what is drawn must be round 3's, in one frame
	await expect(page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body')).toContainText('Round3Only', { timeout: 15000 });
	await expect(card.locator('iframe[title="Diagram of units/lift/programs/seal.ld"]')).toHaveCount(1);
	await expect(card).not.toContainText('made for another round');
});

test('hide closes the frame; an answer that lands after hide shows nothing', async ({ page }) => {
	fake.state.diagramDelay = { 'units/lift/programs/seal.ld': 800 };
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await card.getByRole('button', { name: 'Hide diagram' }).first().click();
	await page.waitForTimeout(1200);
	await expect(card.locator('iframe[title="Diagram of units/lift/programs/seal.ld"]')).toHaveCount(0);
	await expect(card.getByRole('button', { name: 'Show diagram' }).first()).toBeVisible();
});

test('a hung endpoint ends in a line, the text diff and the buttons stay', async ({ page }) => {
	await page.clock.install();
	fake.state.diagramDelay = { 'units/lift/programs/seal.ld': 'hang' };
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await expect(card).toContainText('Reading the diagram');
	await page.clock.fastForward(21000);
	await expect(card).toContainText('No diagram: the server did not answer in time');
	await expect(card.locator('pre.diff').first()).toContainText('+new');
	await expect(card.getByRole('button', { name: 'Approve' })).toBeEnabled();
});

test('many diagram files: each is its own viewer, all can be opened and closed', async ({ page }) => {
	const N = 30;
	fake.bump(3, (d: any) => { d.diff.logic = Array.from({ length: N }, (_, i) => file(`units/lift/programs/f${i}.ld`)); });
	for (let i = 0; i < N; i++) fake.state.diagrams[`units/lift/programs/f${i}.ld`] = { ...fake.state.diagrams['units/lift/programs/seal.ld'], path: `units/lift/programs/f${i}.ld` };
	await open(page);
	const card = page.locator('article.card');
	// each has its control; only those near the screen are drawn by themselves, the rest on a tap
	await expect(card.getByRole('button', { name: /^(Show|Hide) diagram$/ })).toHaveCount(N + 1); // + the config file
	for (;;) { const b = card.getByRole('button', { name: 'Show diagram' }); if (!(await b.count())) break; await b.first().click({ timeout: 3000 }).catch(() => {}); }
	await expect(card.locator('iframe')).toHaveCount(N, { timeout: 30000 });
	for (;;) { const b = card.getByRole('button', { name: 'Hide diagram' }); if (!(await b.count())) break; await b.first().click({ timeout: 3000 }).catch(() => {}); }
	await expect(card.locator('iframe')).toHaveCount(0);
});

test('what the viewer does not mark is listed above the picture, and the text diff stays open', async ({ page }) => {
	const m = (await import('../src/testdata/models.json', { with: { type: 'json' } })).default as any;
	fake.bump(3, (d: any) => { d.diff.logic = [file('units/lift/programs/vars.ld')]; });
	fake.state.diagrams['units/lift/programs/vars.ld'] = { path: 'units/lift/programs/vars.ld', lang: 'ld', base: { model: m['ld var init'].base }, head: { model: m['ld var init'].head } };
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await expect(card).toContainText('Changed, but not marked in the diagram');
	await expect(card).toContainText('Variable Cnt: initial value 5 -> 500');
	await expect(card).not.toContainText('Added, changed and removed parts are marked');
	await expect(card.locator('pre.diff').first()).toBeVisible();
});

for (const [what, stamp] of [['round', { round: 1 }], ['commit', { commit: 'f'.repeat(40) }]] as const) {
	test(`a response stamped with another ${what} is never drawn`, async ({ page }) => {
		fake.state.diagramStamp = stamp;
		await open(page);
		const card = page.locator('article.card');
		await shown(card);
		await expect(card).toContainText('made for another round');
		await expect(card.locator('iframe')).toHaveCount(0);
		await expect(card.locator('.host')).toHaveCount(0);
		await expect(card.locator('pre.diff').first()).toContainText('+new');
	});
}

test.describe('a touch screen', () => {
	test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 800 } });
	test('the frame is inert until tapped; a tap opens it full screen with a Close', async ({ page }) => {
		await open(page);
		const card = page.locator('article.card');
		await shown(card);
		await expect(page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body')).toContainText('Latch', { timeout: 15000 });
		await expect(card.locator('iframe').first()).toHaveCSS('pointer-events', 'none');
		await card.getByRole('button', { name: 'Tap to open the diagram full screen' }).first().tap();
		const close = page.getByRole('button', { name: 'Close' });
		await expect(close).toBeVisible();
		const box = await card.locator('.wrap.full').boundingBox();
		expect(box!.width).toBeGreaterThanOrEqual(385);
		expect(box!.height).toBeGreaterThanOrEqual(780);
		// The label as drawn on the screen: its height in the frame (type size x the viewer's zoom)
		// times the scale the frame itself is shown at.
		const fr = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
		await expect(fr.locator('body')).toContainText('Latch', { timeout: 15000 });
		await page.waitForTimeout(1000); // the viewer fits once, two frames after it has the model
		const inFrame = await fr.locator('body').evaluate((b) => {
			const e = [...b.querySelectorAll('*')].find((x) => x.children.length === 0 && x.textContent === 'Latch') as Element;
			return e.getBoundingClientRect().height;
		});
		const scale = await page.locator('iframe[title="Diagram of units/lift/programs/seal.ld"]').evaluate((i) => i.getBoundingClientRect().width / (i as HTMLElement).offsetWidth);
		expect(inFrame * scale, `label ${inFrame} px in the frame, frame scale ${scale}`).toBeGreaterThanOrEqual(12);
		await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/card-diagram-phone-full.png` });
		// Escape pressed with the focus inside the viewer closes full screen too
		await page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body').evaluate((b) => b.ownerDocument.defaultView!.focus());
		await page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('button[aria-label="zoom in"]').focus();
		await page.keyboard.press('Escape');
		await expect(card.locator('.wrap.full')).toHaveCount(0);
		await card.getByRole('button', { name: 'Tap to open the diagram full screen' }).first().tap();
		await expect(close).toBeVisible();
		// focus: in Close, kept there by Tab, given back to the tap button on Close
		await expect(close).toBeFocused();
		await page.keyboard.press('Tab');
		await expect(close).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(card.locator('.wrap.full')).toHaveCount(0);
		await expect(card.getByRole('button', { name: 'Tap to open the diagram full screen' }).first()).toBeFocused();
	});
});


// A big program on a phone: every part can be reached with a finger in full screen.
// The viewer's own pan does it (the frame is not inert there), and its + / - / fit work.
test.describe('large programs at 390 px', () => {
	test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 800 } });
	const big = JSON.parse(readFileSync(new URL('../src/testdata/large.json', import.meta.url), 'utf8')) as Record<string, { lang: string; base: unknown; head: unknown; marker: string }>;
	for (const k of ['ld', 'fbd', 'sfc']) {
		test(`${k}: the last, changed part can be brought into view by dragging`, async ({ page }) => {
			const path = `units/lift/programs/big.${k}`;
			fake.bump(3, (d: any) => { d.diff.logic = [file(path)]; });
			fake.state.diagrams[path] = { path, lang: big[k].lang, base: { model: big[k].base }, head: { model: big[k].head } };
			await open(page);
			const card = page.locator('article.card');
			await shown(card);
			await expect(card.locator('p.marks').first()).toContainText(`Marked in the diagram: ${big[k].line}`);
			await card.getByRole('button', { name: 'Tap to open the diagram full screen' }).first().tap();
			const fr = page.frameLocator(`iframe[title="Diagram of ${path}"]`);
			await expect(fr.locator('body')).toContainText(big[k].marker.slice(0, 1), { timeout: 15000 });
			await page.waitForTimeout(1500); // fit, then the readable zoom
			const inView = () => fr.locator('body').evaluate((b, m) => {
				const re = new RegExp('^' + m + '\\b');
				const e = [...b.querySelectorAll('*')].find((x) => x.children.length === 0 && re.test(x.textContent || ''));
				if (!e) return false;
				const r = e.getBoundingClientRect();
				return r.top >= 0 && r.bottom <= innerHeight && r.left >= 0 && r.right <= innerWidth;
			}, big[k].marker);
			const cdp = await page.context().newCDPSession(page);
			// a real finger drag (touch events through the browser, so the frame's own page handles it)
			const swipe = async (dx: number, dy: number) => {
				const [x0, y0] = [195 - dx / 2, 450 - dy / 2];
				await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: x0, y: y0 }] });
				for (let i = 1; i <= 15; i++) { await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: x0 + (dx * i) / 15, y: y0 + (dy * i) / 15 }] }); await page.waitForTimeout(16); }
				await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
			};
			let seen = await inView();
			for (let i = 0; i < 40 && !seen; i++) { await swipe(0, -300); await page.waitForTimeout(200); seen = await inView(); }
			expect(seen, 'the last part never came into view by dragging').toBe(true);
			if (k === 'fbd') await expect(fr.locator('.svelte-flow__minimap')).toBeHidden(); // no map on a phone
			await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/card-diagram-large-${k}.png` });
			// the viewer's own zoom buttons are shown and work (the flow view has its own control set)
			if (k === 'fbd') {
				const scale = () => fr.locator('.svelte-flow__viewport').evaluate((e) => parseFloat(/scale\(([\d.]+)\)/.exec((e as HTMLElement).style.transform)![1]));
				const s0 = await scale();
				await fr.locator('.svelte-flow__controls-zoomout').tap();
				await expect.poll(scale).toBeLessThan(s0);
			} else {
				const zoom = () => fr.locator('.zpct').textContent();
				const z0 = parseInt((await zoom())!, 10);
				await fr.locator('button[aria-label="zoom out"]').tap();
				await expect.poll(async () => parseInt((await zoom())!, 10)).toBeLessThan(z0);
				await fr.locator('button[aria-label="fit view"]').tap();
			}
		});
	}
});


// A big program on a desktop: the card opens at the fit (every mark in view) and the line names the change.
test.describe('large programs on a desktop', () => {
	test.use({ viewport: { width: 1280, height: 900 } });
	const big = JSON.parse(readFileSync(new URL('../src/testdata/large.json', import.meta.url), 'utf8')) as Record<string, { lang: string; base: unknown; head: unknown; marker: string; line: string }>;
	for (const k of ['ld', 'fbd', 'sfc']) {
		test(`${k}: the line names the change and the card opens at the fit`, async ({ page }) => {
			const path = `units/lift/programs/big.${k}`;
			fake.bump(3, (d: any) => { d.diff.logic = [file(path)]; });
			fake.state.diagrams[path] = { path, lang: big[k].lang, base: { model: big[k].base }, head: { model: big[k].head } };
			await open(page);
			const card = page.locator('article.card');
			await shown(card);
			await expect(page.frameLocator(`iframe[title="Diagram of ${path}"]`).locator('body')).toContainText(big[k].marker.slice(0, 1), { timeout: 15000 });
			await expect(card.locator('p.marks').first()).toContainText(`Marked in the diagram: ${big[k].line}`);
			await page.waitForTimeout(2500);
			await card.locator('.host').first().scrollIntoViewIfNeeded();
			await card.locator('.dg').first().screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/card-large-${k}-desktop.png` });
		});
	}
});

// A two-network program on a small desktop: no overview map lies over it, and the viewer's fit
// shows all of it.
const twoNetworks = async (page: import('@playwright/test').Page, width: number, height: number) => {
	const path = 'units/lift/programs/two.fbd';
	const two = JSON.parse(readFileSync(new URL('../src/testdata/networks.json', import.meta.url), 'utf8'));
	fake.bump(3, (d: any) => { d.diff.logic = [file(path)]; d.diff.config = []; });
	fake.state.diagrams[path] = { path, lang: 'fbd', ...two };
	await page.setViewportSize({ width, height });
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const fr = page.frameLocator(`iframe[title="Diagram of ${path}"]`);
	await expect(fr.locator('.svelte-flow__node').first()).toBeVisible({ timeout: 15000 });
	return { card, fr };
};

test('desktop 720p: a two-network diagram has no map over it, and fit shows every block', async ({ page }) => {
	const { fr } = await twoNetworks(page, 1280, 720);
	const cut = () => fr.locator('.svelte-flow').evaluate((f) => {
		const p = f.getBoundingClientRect();
		return [...f.querySelectorAll('.svelte-flow__node')].filter((n) => { const r = n.getBoundingClientRect(); return r.left < p.left || r.top < p.top || r.right > p.right || r.bottom > p.bottom; }).map((n) => (n as HTMLElement).dataset.id);
	});
	await expect(fr.locator('.svelte-flow__minimap')).toBeHidden();
	await expect.poll(cut).toEqual([]); // as it opens
	await fr.locator('.svelte-flow__controls-fitview').click();
	await expect.poll(cut).toEqual([]);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});

test.describe('a large touch screen', () => {
	test.use({ hasTouch: true, isMobile: true });
	test('the diagram opened full screen keeps the overview map', async ({ page }) => {
		const { card, fr } = await twoNetworks(page, 1920, 1080);
		await expect(fr.locator('.svelte-flow__minimap')).toBeHidden(); // in the card's frame
		await card.getByRole('button', { name: 'Tap to open the diagram full screen' }).tap();
		await expect(card.locator('.wrap.full')).toBeVisible();
		await expect(fr.locator('.svelte-flow__minimap')).toBeVisible({ timeout: 15000 });
	});
});

// The fit button is pressed for the reader only while the picture is still theirs to be given.
test('a reader who touches the diagram before it settles keeps the picture where it is', async ({ page }) => {
	// In the viewer's frame: a wheel the moment the first block is there; count presses of fit.
	await page.addInitScript(() => {
		if (!location.pathname.endsWith('/diagram/host.html')) return;
		addEventListener('click', (e) => { if ((e.target as Element).closest?.('.svelte-flow__controls-fitview')) (window as any).fitPresses = ((window as any).fitPresses ?? 0) + 1; }, true);
		const seen = new MutationObserver(() => {
			if (!document.querySelector('.svelte-flow__node')) return;
			seen.disconnect();
			dispatchEvent(new WheelEvent('wheel'));
			(window as any).wheeled = true;
		});
		seen.observe(document, { childList: true, subtree: true });
	});
	const { fr } = await twoNetworks(page, 1280, 720);
	await page.waitForTimeout(2000); // long past the settling
	expect(await fr.locator('body').evaluate(() => [(window as any).wheeled, (window as any).fitPresses ?? 0])).toEqual([true, 0]);
});

// A diagram that loads below the fold: the viewer cannot frame it until it is scrolled to.
const belowTheFold = async (page: import('@playwright/test').Page, second: 'big' | 'two') => {
	const two = JSON.parse(readFileSync(new URL('../src/testdata/networks.json', import.meta.url), 'utf8'));
	const big = JSON.parse(readFileSync(new URL('../src/testdata/large.json', import.meta.url), 'utf8')).fbd;
	const paths = ['units/lift/programs/first.fbd', 'units/lift/programs/second.fbd'];
	fake.bump(3, (d: any) => { d.diff.logic = paths.map((p) => file(p)); d.diff.config = []; });
	fake.state.diagrams[paths[0]] = { path: paths[0], lang: 'fbd', ...two };
	fake.state.diagrams[paths[1]] = { path: paths[1], lang: 'fbd', ...(second === 'two' ? two : { base: { model: big.base }, head: { model: big.head } }) };
	await page.addInitScript(() => {
		if (!location.pathname.endsWith('/diagram/host.html')) return;
		addEventListener('click', (e) => { if ((e.target as Element).closest?.('.svelte-flow__controls-fitview')) (window as any).fitPresses = ((window as any).fitPresses ?? 0) + 1; }, true);
	});
	await page.setViewportSize({ width: 1280, height: 720 });
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const frame = card.locator(`iframe[title="Diagram of ${paths[1]}"]`);
	await expect(frame).toHaveCount(1);
	expect((await frame.boundingBox())!.y, 'the second diagram starts below the fold').toBeGreaterThan(720);
	await page.waitForTimeout(8000); // longer than the watch of a framed picture lasts
	await frame.scrollIntoViewIfNeeded();
	const fr = page.frameLocator(`iframe[title="Diagram of ${paths[1]}"]`);
	await expect(fr.locator('.svelte-flow__node').first()).toBeVisible({ timeout: 15000 });
	await page.waitForTimeout(2000);
	const read = () => fr.locator('.svelte-flow').evaluate((f) => {
		const p = f.getBoundingClientRect();
		return {
			zoom: parseFloat(/scale\(([\d.]+)\)/.exec((f.querySelector('.svelte-flow__viewport') as HTMLElement).style.transform)![1]),
			outside: [...f.querySelectorAll('.svelte-flow__node')].filter((n) => { const r = n.getBoundingClientRect(); return r.left < p.left || r.top < p.top || r.right > p.right || r.bottom > p.bottom; }).length,
			presses: (window as any).fitPresses ?? 0,
		};
	});
	return { fr, read };
};

test('a big program below the fold opens at the readable zoom, and has the overview map', async ({ page }) => {
	const { fr, read } = await belowTheFold(page, 'big');
	const got = await read();
	expect([got.zoom, got.presses]).toEqual([0.9, 0]);
	expect(got.outside).toBeGreaterThan(0);
	await expect(fr.locator('.svelte-flow__minimap')).toBeVisible();
});

test('a two-network program below the fold has every block in view when scrolled to, and no map', async ({ page }) => {
	const { fr, read } = await belowTheFold(page, 'two');
	expect((await read()).outside).toBe(0);
	await expect(fr.locator('.svelte-flow__minimap')).toBeHidden();
});

test('the watch for a framed picture ends on a diagram that is never framed', async ({ page }) => {
	// In the viewer's frame: count the animation frames that host.js asks for.
	await page.addInitScript(() => {
		if (!location.pathname.endsWith('/diagram/host.html')) return;
		const raf = requestAnimationFrame.bind(window);
		window.requestAnimationFrame = (cb) => { if (new Error().stack!.includes('/host.js')) (window as any).asked = ((window as any).asked ?? 0) + 1; return raf(cb); };
	});
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	const body = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]').locator('body');
	await expect(body).toContainText('Latch', { timeout: 15000 });
	const asked = () => body.evaluate(() => (window as any).asked ?? 0);
	await expect.poll(asked).toBeGreaterThan(0);
	await page.waitForTimeout(8000); // longer than the wait, with the frame on screen
	const then = await asked();
	await page.waitForTimeout(500);
	expect(await asked()).toBe(then);
});

// The rule behind the card: nobody reaches Approve without a visible sign of every changed file, and of what a
// diagram does not show. A diagram file's code change is open, with its plain line, until its diagram is drawn
// and covers the whole change.
const codeOf = (card: import('@playwright/test').Locator, path: string) => card.locator('details:not(.code)', { hasText: path }).locator('details.code').first();
const SEAL = 'units/lift/programs/seal.ld';
// bring each diagram near the screen in turn, as a reader scrolling down does (they draw themselves then)
const scrollAll = async (card: import('@playwright/test').Locator) => { for (const d of await card.locator('.dg').all()) await d.scrollIntoViewIfNeeded(); await card.locator('.dg').first().scrollIntoViewIfNeeded(); };

test('every diagram file has its plain line and an open code change while its diagram is still loading', async ({ page }) => {
	fake.state.diagramDelay = { [SEAL]: 2500 };
	await open(page);
	const card = page.locator('article.card');
	await expect(card).toContainText('Reading the diagram');
	await expect(card.locator('p.what', { hasText: 'Changed logic program ' + SEAL })).toBeVisible();
	await expect(codeOf(card, SEAL)).toHaveAttribute('open', '');
	await expect(codeOf(card, SEAL).locator('pre.diff')).toBeVisible();
});

test('the code change stays open when the diagram failed, has no model, or leaves parts undrawn', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 330 }); // small, so a wrongly "covered" diagram would fold its diff out of sight
	await open(page);
	const card = page.locator('article.card');
	await scrollAll(card);
	// seal.ld is drawn, but its "Helper" is not drawn: the text is the only way to see that part
	await expect(card).toContainText('Not drawn here: Helper');
	await expect(codeOf(card, SEAL)).toHaveAttribute('open', '');
	// odd.ld: no diagram model
	await expect(card).toContainText('No diagram: before: this naut has no diagram command');
	await expect(codeOf(card, 'odd.ld')).toHaveAttribute('open', '');
});

test('a diagram that failed to load leaves the code change open', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 50 }); // tiny, so a wrongly "covered" diagram would fold its diff out of sight
	await page.route('**/diagram?path=*', (r) => r.fulfill({ status: 404, contentType: 'application/json', body: '{"error":{"code":"not_found","message":"no diagram for this file"}}' }));
	await open(page);
	const card = page.locator('article.card');
	await scrollAll(card);
	await expect(card).toContainText('No diagram: no diagram for this file');
	await expect(codeOf(card, SEAL)).toHaveAttribute('open', '');
});

test('a hung diagram leaves the code change open', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 50 }); // tiny, so a wrongly "covered" diagram would fold its diff out of sight
	await page.clock.install();
	fake.state.diagramDelay = { [SEAL]: 'hang' };
	await open(page);
	const card = page.locator('article.card');
	await scrollAll(card);
	await expect(card).toContainText('Reading the diagram');
	await page.clock.fastForward(21000);
	await expect(card).toContainText('No diagram: the server did not answer in time');
	await expect(codeOf(card, SEAL)).toHaveAttribute('open', '');
});

test('a reader who closed the code change does not close the next round\'s: it starts over', async ({ page }) => {
	const m = (await import('../src/testdata/models.json', { with: { type: 'json' } })).default as any;
	const vars = 'units/lift/programs/vars.ld';
	fake.bump(3, (d: any) => { d.diff.logic = [file(vars)]; });
	fake.state.diagrams[vars] = { path: vars, lang: 'ld', base: { model: m['ld var init'].base }, head: { model: m['ld var init'].head } };
	await open(page);
	const card = page.locator('article.card');
	await expect(card).toContainText('Changed, but not marked in the diagram');
	const code = codeOf(card, vars);
	await expect(code).toHaveAttribute('open', '');
	await code.locator('summary').click(); // the reader folds it
	await expect(code).not.toHaveAttribute('open', '');
	fake.bump(4, (d: any) => { d.diff.logic = [file(vars)]; });
	await expect(card).toContainText('Updated to round 4');
	await expect(card).toContainText('Changed, but not marked in the diagram');
	await expect(codeOf(card, vars)).toHaveAttribute('open', '');
});

test('a diagram that shows the whole change folds the code change, when it is out of sight; the reader can open it', async ({ page }) => {
	const m = (await import('../src/testdata/models.json', { with: { type: 'json' } })).default as any;
	const p = 'units/lift/programs/blocks.fbd';
	fake.bump(3, (d: any) => { d.diff.logic = [file(p)]; });
	fake.state.diagrams[p] = { path: p, lang: 'fbd', base: { model: m['fbd threshold'].base }, head: { model: m['fbd threshold'].head } };
	await page.setViewportSize({ width: 390, height: 330 });
	await open(page);
	const card = page.locator('article.card');
	await shown(card);
	await expect(page.frameLocator(`iframe[title="Diagram of ${p}"]`).locator('body')).toContainText(/.+/, { timeout: 15000 });
	await expect(card).not.toContainText('Changed, but not marked in the diagram');
	const code = codeOf(card, p);
	await expect(code).not.toHaveAttribute('open', '', { timeout: 10000 });
	await code.locator('summary').click();
	await expect(code.locator('pre.diff')).toBeVisible();
});

test('the changed-file panels start folded and open on a tap', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-diagram');
	const card = page.locator('article.card');
	await expect(card).toBeVisible();
	const files = card.locator('details.file');
	expect(await files.count()).toBeGreaterThan(0);
	for (const f of await files.all()) await expect(f).not.toHaveAttribute('open', '');
	await files.first().locator(':scope > summary').click();
	await expect(files.first()).toHaveAttribute('open', '');
});
