import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18084, 18104); });
test.afterAll(() => fake.close());

test('Show logic: the ST source in a read-only Monaco, loaded from the unit', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	const lines = page.locator('.view-lines');
	await expect(lines).toContainText('IF level > 80.0 THEN', { timeout: 15000 });
	await expect(page.getByText('The diagram view is coming')).toHaveCount(0);
	// read-only: typing does nothing
	await lines.click();
	await page.keyboard.type('HACKED');
	await expect(lines).not.toContainText('HACKED');
	await page.getByRole('button', { name: 'Close' }).click();
	await expect(page.locator('.view-lines')).toHaveCount(0);
	// only ever GETs of /api/program on the unit; nothing else was asked of the plant
	expect(fake.state.programGets).toBeGreaterThanOrEqual(1);
});

test('a program with no diagram from the server shows its text with the reason', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await expect(page.locator('.view-lines')).toContainText('IF level', { timeout: 15000 });
	await page.getByLabel('Choose program').selectOption('seq');
	await expect(page.getByRole('status').filter({ hasText: 'No diagram' })).toContainText('FBD source text is below, read-only');
	await expect(page.locator('.view-lines')).toContainText('NETWORK 1: a AND b');
	await expect(page.locator('iframe')).toHaveCount(0);
});
test('if the code viewer cannot start, the source shows as plain read-only text', async ({ page }) => {
	await page.route('**/monaco-*.js', (r) => r.abort());
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'plain text' })).toBeVisible({ timeout: 15000 });
	const pre = page.locator('pre.plain');
	await expect(pre).toContainText('IF level > 80.0 THEN');
	expect(await pre.evaluate((e) => e.getAttribute('contenteditable'))).toBeNull();
	await expect(page.locator('.view-lines')).toHaveCount(0);
});

test("Show logic: Monaco's stylesheet loads on a unit page (the front marks it same-origin for no-cors loads)", async ({ page }) => {
	const failed: string[] = [];
	page.on('requestfailed', (r) => { if (r.url().endsWith('.css')) failed.push(r.url()); });
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await expect(page.locator('.view-lines')).toContainText('IF level', { timeout: 15000 });
	const loaded = await page.evaluate(() => {
		const out: boolean[] = [];
		const walk = (root: Document | ShadowRoot) => {
			root.querySelectorAll('link[rel=stylesheet]').forEach((l) => out.push((l as HTMLLinkElement).sheet !== null));
			root.querySelectorAll('*').forEach((e) => e.shadowRoot && walk(e.shadowRoot));
		};
		walk(document);
		return out;
	});
	expect(loaded.length).toBeGreaterThan(0);
	expect(loaded.every(Boolean)).toBe(true);
	expect(failed).toEqual([]);
});

// LD, FBD and SFC: the model of the commit the unit runs, drawn in the real viewer, with the source
// text always below it. The viewer files need dist/diagram (CI builds it and sets CUTTLE_REQUIRE_VIEWER).
const required = !!process.env.CUTTLE_REQUIRE_VIEWER;
let pristine: Record<string, unknown>;
const reset = () => {
	pristine ??= structuredClone(fake.state.logic);
	for (const t of ['ladder', 'blocks', 'steps']) {
		fake.state.programs[t].source = fake.state.original[t];
		fake.state.logic[t] = structuredClone(pristine[t]);
	}
	fake.state.logicFail = false; fake.state.logicDelay = 0; fake.state.logicCalls = 0;
};
test.beforeEach(async ({ page }) => {
	const r = await page.request.get(fake.front + '/_cuttle/diagram/host.html');
	if (required) expect(r.status(), 'the viewer must be served (npm run build && npm run build:diagram)').toBe(200);
	else test.skip(r.status() !== 200, 'the viewer is not built');
	reset();
});
const openLogic = async (page: import('@playwright/test').Page, task: string) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await expect(page.locator('.view-lines')).toContainText('IF level', { timeout: 15000 });
	await page.getByLabel('Choose program').selectOption(task);
};
for (const [name, size] of [['phone', { width: 390, height: 800 }], ['desktop', { width: 1280, height: 900 }]] as const) {
	for (const [task, title, marker, lang] of [['ladder', 'Seal', 'Start', 'LD'], ['blocks', 'Blocks', 'LevelIn', 'FBD'], ['steps', 'Steps', 'Idle', 'SFC']] as const) {
		test(`${name}: ${lang} is drawn from the unit's commit and its text stays below`, async ({ page }) => {
			await page.setViewportSize(size);
			await openLogic(page, task);
			const frame = page.frameLocator(`iframe[title="Diagram of ${title}"]`);
			await expect(frame.locator('body')).toContainText(marker, { timeout: 15000 });
			await expect(page.locator('section.viewer')).toContainText('Drawn from commit abcdef012');
			await expect(page.locator('.view-lines')).toContainText(task === 'ladder' ? 'RUNG seal' : task === 'blocks' ? 'NETWORK 1' : 'STEP s1');
			if (task === 'ladder') await expect(page.locator('section.viewer')).toContainText('Not drawn here: Helper (function block, line 20)');
			const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
			expect(over).toBeLessThanOrEqual(0);
			const box = await page.locator('section.viewer').boundingBox();
			expect(box!.width).toBeLessThanOrEqual(size.width);
			await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/logic-${lang.toLowerCase()}-${name}.png` });
		});
	}
}

// The picture is of a running unit and must look read-only and be read-only: no edit toolbar, no
// editing hints, and no gesture (double-click, drag, Del, F2, Ctrl+X / V) that moves, renames or removes
// anything on screen. SFC has no read-only mode in the viewer, so it is posted as a diff of itself.
// Where everything is relative to the first element and what it says: panning or scrolling the view
// is the viewer's own and is no change; a step that moves, vanishes or is renamed is.
const geometry = (fr: import('@playwright/test').FrameLocator) => fr.locator('#app').evaluate((app) => {
	const els = Array.from(app.querySelectorAll('svg text, .svelte-flow__node, g.step, g.trans, g.note'));
	const o = els[0]?.getBoundingClientRect();
	return JSON.stringify(els.map((e) => {
		const r = e.getBoundingClientRect();
		return [e.tagName, Math.round(r.x - (o?.x ?? 0)), Math.round(r.y - (o?.y ?? 0)), Math.round(r.width), Math.round(r.height), (e.textContent ?? '').trim()];
	}));
});
for (const [task, title, lang, target] of [['ladder', 'Seal', 'LD', 'text'], ['blocks', 'Blocks', 'FBD', '.svelte-flow__node'], ['steps', 'Steps', 'SFC', 'g.step']] as const) {
	test(`desktop: ${lang} looks read-only and no gesture changes the picture`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await openLogic(page, task);
		const fr = page.frameLocator(`iframe[title="Diagram of ${title}"]`);
		await expect(fr.locator('body')).toContainText(task === 'ladder' ? 'Start' : task === 'blocks' ? 'LevelIn' : 'Idle', { timeout: 15000 });
		await page.waitForTimeout(1500); // the viewer's fit and the readable zoom settle
		// nothing that belongs to editing or to a diff is shown; zoom (and vars, where it only displays) stay
		const labels = await fr.locator('button:visible').evaluateAll((b) => b.map((x) => (x.textContent ?? '').trim() + '|' + (x.getAttribute('aria-label') ?? '')));
		for (const l of labels) expect(l, `a button of the editor: ${l}`).not.toMatch(/\+ |✕|✂|⧉|⎘|exit diff|auto layout|priority|comment|rung|step|transition|branch|join/i);
		await expect(fr.locator('.palette:visible, .legend:visible, .ropill:visible, .hint:visible, .blank:visible, .addform:visible, .error:visible')).toHaveCount(0);
		expect(await fr.locator('body').innerText()).not.toMatch(/\+ action|dblclick|drag body|Leave the diff|read-only · Logix|added\s+removed\s+changed/);
		const before = await geometry(fr);
		const node = fr.locator(target).first();
		const box = (await node.boundingBox())!;
		const cx = box.x + box.width / 2, cy = box.y + box.height / 2;
		await node.dblclick({ force: true });
		await page.mouse.move(cx, cy);
		await page.mouse.down();
		await page.mouse.move(cx + 90, cy + 60, { steps: 8 });
		await page.mouse.up();
		for (const k of ['F2', 'Delete', 'Backspace', 'Control+x', 'Control+v', 'Control+z', 'Alt+ArrowRight', 'ArrowRight']) await page.keyboard.press(k);
		await expect(fr.locator('input:visible, textarea:visible, [contenteditable=true]:visible, .addform')).toHaveCount(0);
		expect(await geometry(fr)).toBe(before);
	});
	test(`desktop: ${lang} opens at a readable size and the diagram takes about half of the panel`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await openLogic(page, task);
		const fr = page.frameLocator(`iframe[title="Diagram of ${title}"]`);
		await expect(fr.locator('body')).toContainText(task === 'ladder' ? 'Start' : task === 'blocks' ? 'LevelIn' : 'Idle', { timeout: 15000 });
		await page.waitForTimeout(1500);
		const panel = (await page.locator('section.viewer').boundingBox())!, frame = (await page.locator('iframe').boundingBox())!;
		expect(frame.height).toBeGreaterThanOrEqual(panel.height * 0.45);
		// labels of 12 px or more, as in full screen
		const heights = await fr.locator('svg text, .svelte-flow__node').evaluateAll((e) => e.filter((x) => (x.textContent ?? '').trim()).map((x) => x.getBoundingClientRect().height));
		expect(heights.length).toBeGreaterThan(0);
		expect(Math.min(...heights)).toBeGreaterThanOrEqual(12);
	});
}

// An edit made on the controller (at the top, at the end, or in a library) is not the text of the
// commit the diagram was made from: no diagram, the reason, and the text of what runs.
for (const [what, edit] of [
	['at the top of the file', (t: string) => '(* top *)\n' + t],
	['at the end of the file', (t: string) => t + '(* end *)\n'],
	['in a library', (t: string) => t.replace('Helper', 'Helper2')],
] as const) {
	test(`an edit ${what} on the controller hides the diagram and says so`, async ({ page }) => {
		fake.state.programs.ladder.source = edit(fake.state.original.ladder);
		await openLogic(page, 'ladder');
		await expect(page.getByRole('status').filter({ hasText: "isn't the one in commit abcdef012" })).toContainText('its program or a library was changed there');
		await expect(page.locator('iframe')).toHaveCount(0);
		await expect(page.locator('.view-lines')).toContainText('RUNG seal');
	});
}

test('a server failure never hides the text, and Try again asks once more', async ({ page }) => {
	fake.state.logicFail = true;
	await openLogic(page, 'ladder');
	await expect(page.getByRole('status').filter({ hasText: 'No diagram' })).toBeVisible();
	await expect(page.locator('.view-lines')).toContainText('RUNG seal');
	await expect(page.locator('iframe')).toHaveCount(0);
	fake.state.logicFail = false;
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page.frameLocator('iframe[title="Diagram of Seal"]').locator('body')).toContainText('Start', { timeout: 15000 });
});

test.describe('a touch screen', () => {
	test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 800 } });
	test('the frame is inert until tapped; a tap opens it full screen with a Close', async ({ page }) => {
		await openLogic(page, 'ladder');
		const fr = page.frameLocator('iframe[title="Diagram of Seal"]');
		await expect(fr.locator('body')).toContainText('Start', { timeout: 15000 });
		await expect(page.locator('iframe')).toHaveCSS('pointer-events', 'none');
		await page.getByRole('button', { name: 'Tap to open the diagram full screen' }).tap();
		await expect(page.getByRole('button', { name: 'Close' }).last()).toBeVisible();
		const box = await page.locator('.wrap.full').boundingBox();
		expect(box!.width).toBeGreaterThanOrEqual(385);
		expect(box!.height).toBeGreaterThanOrEqual(780);
		await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/logic-ld-phone-full.png` });
		await page.keyboard.press('Escape');
		await expect(page.locator('.wrap.full')).toHaveCount(0);
	});
});

const frameOf = (page: import('@playwright/test').Page, title: string) => page.frameLocator(`iframe[title="Diagram of ${title}"]`);
const MARK = { ladder: 'Start', blocks: 'LevelIn', steps: 'Idle' } as const;
const setText = (task: string, t: string, commit = '1234567890abcdef1234567890abcdef12345678') => {
	fake.state.programs[task].source = t;
	fake.state.programs[task].hash = 'h2-' + t.length;
	Object.assign(fake.state.logic[task], { commit, source_sha256: fake.state.sha(t), source_bytes: Buffer.byteLength(t) });
};

// The picture of a running unit shows no editing help and offers no live write: the viewer's "?" lists
// Toggle Bit and Force, its lock offers dragging, and a right-click offers a menu. Every button of the
// frame is pressed, and what is on screen after that is read.
for (const [task, title, lang] of [['ladder', 'Seal', 'LD'], ['blocks', 'Blocks', 'FBD'], ['steps', 'Steps', 'SFC']] as const) {
	test(`desktop: ${lang} has no help, lock or menu that talks of editing or of writing to the controller`, async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		await openLogic(page, task);
		const fr = frameOf(page, title);
		await expect(fr.locator('body')).toContainText(MARK[task], { timeout: 15000 });
		await page.waitForTimeout(1000);
		await expect(fr.locator('.nx-help:visible, [class*="controls-interactive"]:visible, [aria-label="Toggle Interactivity"]:visible')).toHaveCount(0);
		// press everything that can be pressed, force: a hidden control must not be reachable either
		const n = await fr.locator('button').count();
		for (let i = 0; i < n; i++) await fr.locator('button').nth(i).click({ force: true, timeout: 1000 }).catch(() => {});
		const el = fr.locator(task === 'ladder' ? 'text' : task === 'blocks' ? '.svelte-flow__node' : 'g.step').first();
		await el.click({ button: 'right', force: true });
		const text = await fr.locator('body').innerText();
		expect(text).not.toMatch(/Drag|Del\b|Double-click|Force|Set Live|Toggle Bit|Find All References|Ctrl\+S|Shift\+F12/);
	});
}

// A message from any window but the card that framed the viewer is dropped before the viewer sees it.
test('a cuttleReadOnly from another window does not change the viewer (it only listens to its own card)', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-diagram');
	await expect(page.locator('article.card')).toBeVisible();
	await page.locator('details.file > summary').evaluateAll((els) => els.forEach((e) => ((e.parentElement as HTMLDetailsElement).open = true))); // the file panels start folded
	// The card draws its diagrams by itself once its panel is open; nothing to tap.
	const fr = page.frameLocator('iframe[title="Diagram of units/lift/programs/seal.ld"]');
	await expect(fr.locator('body')).toContainText('Latch', { timeout: 15000 });
	const before = await fr.locator('.legend:visible').count();
	expect(before).toBeGreaterThan(0); // the card's diagram keeps the viewer's diff legend (Show logic hides it)
	await page.evaluate(() => {
		const sib = document.createElement('iframe');
		document.body.appendChild(sib);
		(sib.contentWindow as Window & { eval(s: string): void }).eval("for (let i = 0; i < window.parent.frames.length; i++) window.parent.frames[i].postMessage({ type: 'cuttleReadOnly' }, '*')"); // every frame: the card draws more than one
	});
	await page.waitForTimeout(500);
	expect(await fr.locator('.legend:visible').count()).toBe(before);
});

// S1: an edit on the controller raises no event, so the page asks again every 10 s while it is open and visible.
test.describe('the controller is read again while the panel is open', () => {
	test('a change made on the controller replaces text and diagram together; the line says when it was checked', async ({ page }) => {
		await page.clock.install();
		await openLogic(page, 'ladder');
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		await expect(page.locator('section.viewer')).toContainText('Checked against the running controller at');
		const t = fake.state.original.ladder + '(* new *)\n';
		setText('ladder', t, 'fedcba9876543210fedcba9876543210fedcba98');
		await page.clock.runFor(10500);
		await expect(page.locator('section.viewer')).toContainText('Drawn from commit fedcba987', { timeout: 15000 });
		await expect(page.locator('.view-lines')).toContainText('(* new *)');
		await expect(page.getByLabel('Choose program')).toHaveValue('ladder');
	});
	test('a change that is not in the commit hides the diagram at the next check', async ({ page }) => {
		await page.clock.install();
		await openLogic(page, 'ladder');
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		fake.state.programs.ladder.source += '(* edited on the controller *)\n';
		fake.state.programs.ladder.hash = 'edited';
		await page.clock.runFor(10500);
		await expect(page.getByRole('status').filter({ hasText: "isn't the one in commit" })).toBeVisible({ timeout: 15000 });
		await expect(page.locator('iframe')).toHaveCount(0);
	});
	test('if the controller cannot be read the diagram and the old text go, and it recovers by itself', async ({ page }) => {
		await page.clock.install();
		await openLogic(page, 'ladder');
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		fake.state.programFail = 502;
		await page.clock.runFor(10500);
		await expect(page.locator('p.err')).toContainText("can't be read", { timeout: 15000 });
		await expect(page.locator('iframe')).toHaveCount(0);
		await expect(page.locator('.ed')).toBeHidden();
		await expect(page.getByLabel('Choose program')).toBeVisible();
		fake.state.programFail = 0;
		await page.clock.runFor(10500);
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		await expect(page.locator('p.err')).toHaveCount(0);
	});
	test('it stops when the panel is closed and while the page is hidden, and checks at once when visible again', async ({ page }) => {
		await page.clock.install();
		await openLogic(page, 'ladder');
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		const hide = (v: string) => page.evaluate((x) => { Object.defineProperty(document, 'visibilityState', { value: x, configurable: true }); document.dispatchEvent(new Event('visibilitychange')); }, v);
		await hide('hidden');
		const n = fake.state.programGets;
		await page.clock.runFor(35000);
		expect(fake.state.programGets).toBe(n);
		await hide('visible');
		await expect.poll(() => fake.state.programGets).toBe(n + 1);
		await page.getByRole('button', { name: 'Close' }).click();
		const m = fake.state.programGets;
		await page.clock.runFor(35000);
		expect(fake.state.programGets).toBe(m);
	});
});

test('an apply hides the old picture and text at once; a failed reload says so, keeps the picker, and Try again recovers', async ({ page }) => {
	await openLogic(page, 'ladder');
	await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
	fake.state.programFail = 502;
	fake.state.applied();
	await expect(page.locator('iframe')).toHaveCount(0, { timeout: 1000 });
	await expect(page.getByRole('status').filter({ hasText: 'being updated' })).toBeVisible();
	await expect(page.locator('p.err')).toContainText("can't be read", { timeout: 20000 });
	await expect(page.locator('.ed')).toBeHidden(); // no text from before, as if it were current
	await expect(page.getByLabel('Choose program')).toHaveValue('ladder');
	await page.screenshot({ path: `${process.env.SHOTS ?? '/tmp'}/logic-apply-502.png` });
	fake.state.programFail = 0;
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
	await expect(page.locator('.view-lines')).toContainText('RUNG seal');
});

test('after an apply the new commit is drawn', async ({ page }) => {
	await openLogic(page, 'ladder');
	await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
	setText('ladder', fake.state.original.ladder + '(* new *)\n');
	fake.state.applied();
	await expect(page.locator('iframe')).toHaveCount(0, { timeout: 1000 });
	await expect(page.locator('section.viewer')).toContainText('Drawn from commit 123456789', { timeout: 15000 });
});

// S2: repeated rung names and two transitions on one line are drawn; a model that cannot be drawn is text with a reason.
test('repeated rung names are drawn, both rungs', async ({ page }) => {
	const rung = (key: string, line: number, ref: string) => ({ key, name: 'r1', line, endLine: line + 1, elements: [{ kind: 'contact', ref }], coils: [{ kind: 'coil', ref: 'Motor' }] });
	fake.state.logic.ladder.diagram.model = { name: 'Seal', rungs: [rung('r1', 4, 'FirstOne'), rung('r1~2', 8, 'SecondOne')] };
	await openLogic(page, 'ladder');
	const fr = frameOf(page, 'Seal');
	await expect(fr.locator('body')).toContainText('FirstOne', { timeout: 15000 });
	await expect(fr.locator('body')).toContainText('SecondOne');
	await expect(page.locator('section.viewer')).toContainText('Drawn from commit');
});
test('two transitions on one line are drawn', async ({ page }) => {
	const m = structuredClone(fake.state.logic.steps.diagram.model);
	m.trans = [{ ...m.trans[0], key: 'Idle>Run', id: 'tr:17', name: '', cond: 'FirstCond' }, { ...m.trans[0], key: 'Idle>Run~2', id: 'tr:17', name: '', cond: 'SecondCond' }];
	fake.state.logic.steps.diagram.model = m;
	await openLogic(page, 'steps');
	const fr = frameOf(page, 'Steps');
	await expect(fr.locator('body')).toContainText('FirstCond', { timeout: 15000 });
	await expect(fr.locator('body')).toContainText('SecondCond');
	await expect(page.locator('section.viewer')).toContainText('The variables of the program are in the text');
});
test('a model the viewer cannot draw shows the text with a reason, never an empty canvas under "Drawn from"', async ({ page }) => {
	fake.state.logic.ladder.diagram.model = { name: 'Seal', rungs: [{ name: 'x' }] };
	await openLogic(page, 'ladder');
	await expect(page.getByRole('status').filter({ hasText: 'No diagram:' })).toBeVisible();
	await expect(page.locator('section.viewer')).not.toContainText('Drawn from commit');
	await expect(page.locator('iframe')).toHaveCount(0);
	await expect(page.locator('.view-lines')).toContainText('RUNG seal');
});
test('an empty program text is never drawn', async ({ page }) => {
	setText('ladder', '');
	await openLogic(page, 'ladder').catch(() => {});
	await expect(page.locator('iframe')).toHaveCount(0);
});

test('phone: the FBD mini-map does not cover the picture', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await openLogic(page, 'blocks');
	await expect(frameOf(page, 'Blocks').locator('body')).toContainText('LevelIn', { timeout: 15000 });
	await expect(frameOf(page, 'Blocks').locator('.svelte-flow__minimap:visible')).toHaveCount(0);
});

test.describe('a touch screen: size of controls', () => {
	test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 800 } });
	test('Close is at least 44 px and a visible hint says to tap the diagram', async ({ page }) => {
		await openLogic(page, 'ladder');
		await expect(frameOf(page, 'Seal').locator('body')).toContainText('Start', { timeout: 15000 });
		const x = (await page.locator('section.viewer button.x').boundingBox())!;
		expect(x.width).toBeGreaterThanOrEqual(44);
		expect(x.height).toBeGreaterThanOrEqual(44);
		await expect(page.getByText('Tap to enlarge')).toBeVisible();
	});
});

test('Show logic: the text opens at the chosen program, below the shared library, and the page does not scroll', async ({ page }) => {
	const lib = Array.from({ length: 150 }, (_, i) => `(* library line ${i + 1} *)`).join('\n') + '\n';
	const keep = fake.state.programs[''].source;
	fake.state.programs[''].source = lib + keep;
	try {
		await page.setViewportSize({ width: 390, height: 800 });
		await page.goto(fake.unit + '/pumps');
		await page.getByRole('button', { name: 'Show logic' }).click();
		const lines = page.locator('.view-lines');
		await expect(lines).toContainText('PROGRAM LiftStation', { timeout: 15000 });
		// the first line shown is in the library's tail, not its head: the pane did not open at the top
		const first = Number(await page.locator('.line-numbers').first().textContent());
		expect(first).toBeGreaterThan(100);
		// the program line is near the top of the pane, in view (visible rows are rendered)
		await expect(page.locator('.view-line', { hasText: 'PROGRAM LiftStation' }).first()).toBeInViewport();
		expect(await page.evaluate(() => window.scrollY)).toBe(0);
	} finally { fake.state.programs[''].source = keep; }
});
