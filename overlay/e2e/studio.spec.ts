import { expect, test, type Page } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The frame of Studio: three places at three widths, and the addresses from before it.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18092, 18112); });
test.afterEach(() => fake.close());

const at = async (page: Page, width: number, height: number, hash = '#/studio/r-twin') => {
	await page.setViewportSize({ width, height });
	await page.goto(`${fake.front}/_reef/${hash}`);
};
const place = (page: Page, name: string) => page.getByRole('region', { name, exact: true });
const box = async (page: Page, name: string) => (await place(page, name).boundingBox())!;
const title = (page: Page) => page.locator('section.stage');
const fits = async (page: Page, w: number, h: number) => expect(await page.evaluate(() => [document.documentElement.scrollWidth, document.documentElement.scrollHeight])).toEqual([w, h]);
const shot = async (page: Page, name: string) => { if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/studio-${name}.png` }); };

test('at 1400 the three places stand side by side', async ({ page }) => {
	await at(page, 1400, 900);
	await expect(title(page).getByRole('link', { name: /^Open the twin of/ }).first()).toBeVisible();
	const s = (await title(page).boundingBox())!, v = await box(page, 'Values'), t = await box(page, 'Chat');
	expect([s.x, v.x, v.width, t.x, t.width]).toEqual([0, 720, 320, 1040, 360]);
	expect([s.y, t.y]).toEqual([v.y, v.y]);
	await expect(page.getByRole('button', { name: 'Chat' })).toBeHidden();
	await fits(page, 1400, 900);
	await shot(page, '1400');
});

for (const [w, h] of [[900, 1000], [390, 844], [844, 390]]) test(`at ${w} x ${h} Values and Chat share a place`, async ({ page }) => {
	await at(page, w, h);
	await expect(place(page, 'Values')).toBeVisible();
	await expect(place(page, 'Chat')).toBeHidden();
	const s = (await title(page).boundingBox())!, v = await box(page, 'Values');
	if (w < 800) { expect(s.width).toBe(w); expect(s.height).toBeLessThanOrEqual(h * 0.45); expect(v.y).toBeGreaterThan(s.height); }
	else expect([v.x, v.width]).toEqual([w - 360, 360]);
	expect(v.height).toBeGreaterThan(40);
	await shot(page, String(w));
	for (const n of ['Values', 'Chat', 'Full screen']) expect((await page.getByRole('button', { name: n, exact: true }).boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await page.getByRole('button', { name: 'Chat' }).click();
	await expect(place(page, 'Chat')).toBeVisible();
	await expect(place(page, 'Values')).toBeHidden();
	await fits(page, w, h);
});

test('full screen covers the page, keeps what the stage holds, and Escape or leaving ends it', async ({ page }) => {
	await at(page, 390, 844);
	const link = title(page).getByRole('link', { name: /^Open the twin of/ }).first();
	await expect(link).toBeVisible();
	await link.evaluate((e) => ((e as HTMLElement & { same?: boolean }).same = true));
	await page.getByRole('button', { name: 'Full screen' }).click();
	expect(await title(page).boundingBox()).toEqual({ x: 0, y: 0, width: 390, height: 844 });
	// What is under it is out of reach of the keyboard too.
	for (let i = 0; i < 8; i++) { await page.keyboard.press('Tab'); expect(await page.evaluate(() => document.activeElement === document.body || !!document.activeElement?.closest('.stage'))).toBe(true); }
	expect(await link.evaluate((e) => (e as HTMLElement & { same?: boolean }).same)).toBe(true);
	await page.keyboard.press('Escape');
	await expect(page.getByRole('button', { name: 'Full screen', exact: true })).toBeVisible();
	await page.getByRole('button', { name: 'Full screen', exact: true }).click();
	await page.goto(`${fake.front}/_reef/#/studio/r-q`);
	await expect(title(page)).toContainText('Has questions');
	await expect(page.getByRole('link', { name: /^Review/ })).toBeVisible();
	await page.getByRole('link', { name: /^Review/ }).click();
	await expect(page).toHaveURL(/#\/$/);
});

test('Studio names the change, has no way to approve it, and leads to its card', async ({ page }) => {
	await at(page, 1400, 900);
	await expect(page.getByRole('navigation', { name: 'Pages' }).getByRole('link', { name: 'Studio' })).toHaveAttribute('aria-current', 'page');
	await expect(page.getByRole('link', { name: /^Review \(\d+\)$/ })).toBeVisible();
	await expect(title(page).getByRole('link').first()).toBeVisible();
	await expect(page.getByRole('button', { name: /approve/i })).toHaveCount(0);
	await page.getByRole('link', { name: 'Go to review' }).click();
	await expect(page).toHaveURL(/#\/requests\/r-twin$/);
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeVisible();
});

test("a title out of a request is text, and a request that isn't there says so", async ({ page }) => {
	await at(page, 1400, 900, '#/studio/r-hostile');
	await expect(title(page)).toContainText('Hostile');
	expect(await title(page).locator('img, script, iframe').count()).toBe(0);
	await page.goto(`${fake.front}/_reef/#/studio/r-none`);
	await expect(title(page).getByRole('alert')).toBeVisible();
});

test('the old addresses hold, and nothing leads to Studio or Site yet', async ({ page }) => {
	await at(page, 1400, 900, '');
	for (const hash of ['', '#/', '#/review']) {
		await page.goto(`${fake.front}/_reef/${hash}`);
		await expect(page.getByText('Pick a request.')).toBeVisible();
	}
	await expect(page.locator('a[href^="#/studio"], a[href^="#/site"]')).toHaveCount(0);
	await page.goto(`${fake.front}/_reef/#/requests/r-twin`);
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeVisible();
	await expect(page.locator('a[href^="#/studio"], a[href^="#/site"]')).toHaveCount(0);
	await page.goto(`${fake.front}/_reef/#/site`);
	await expect(page.getByText('The site has nothing to show yet.')).toBeVisible();
	await expect(page.getByText('Pick a request.')).toBeHidden();
});

test('a request that is half typed is still there after a look at Studio', async ({ page }) => {
	await at(page, 1400, 900, '#/new');
	const text = page.getByRole('textbox', { name: 'Request text' });
	await text.fill('A tank with two pumps');
	await page.goto(`${fake.front}/_reef/#/studio/r-twin`);
	await expect(text).toBeHidden();
	await page.goto(`${fake.front}/_reef/#/new`);
	await expect(text).toHaveValue('A tank with two pumps');
});

test('Studio says what the twins do differently, and why one is missing', async ({ page }) => {
	await at(page, 390, 844);
	for (const t of ['Pages not shown.', 'Switched off here.', 'well-1: No twin was started for any unit of this request']) await expect(title(page)).toContainText(t);
	expect(await title(page).locator('img').count()).toBe(0); // what naut said is text
	fake.state.details['r-twin'].twins.shift();
	fake.state.tell('r-twin');
	await expect(title(page)).toContainText('No twin of this change runs now.');
	await expect(title(page)).toContainText('naut ended before it answered');
});

test('Studio reads the change again when it moves, and an older answer never shows over a newer one', async ({ page }) => {
	await at(page, 1400, 900);
	const h = page.getByRole('heading', { level: 1 });
	const old = await h.textContent();
	const rename = (t: string) => { fake.state.details['r-twin'].title = t; fake.state.tell('r-twin'); };
	rename('Second title');
	await expect(h).toHaveText('Second title');
	// The next answer is held back until the one after it is there.
	let first = true, release = () => {};
	const held = new Promise<void>((r) => (release = r));
	let late = () => {};
	const came = new Promise<void>((r) => (late = r));
	await page.route('**/_reef/api/requests/r-twin', async (route) => {
		if (!first) return route.continue();
		first = false;
		const answer = await route.fetch();
		await held;
		await route.fulfill({ response: answer });
		late();
	});
	rename('Third title');
	await expect.poll(() => first).toBe(false);
	await page.waitForTimeout(200); // the fake has answered it with the third title
	rename('Fourth title');
	await expect(h).toHaveText('Fourth title');
	release();
	await came;
	await page.waitForTimeout(200);
	await expect(h).toHaveText('Fourth title');
	expect(old).not.toBe('Fourth title');
});

test('the words of an address are no heading', async ({ page }) => {
	await at(page, 1400, 900, '#/studio/%E2%80%AEApproved%20by%20Ana');
	await expect(title(page).getByRole('alert')).toBeVisible();
	await expect(page.getByRole('heading', { level: 1 })).toHaveText('Studio');
	await expect(title(page)).toHaveAttribute('aria-label', 'Studio');
});

test('each page has one main part and one heading', async ({ page }) => {
	for (const [hash, name] of [['#/studio/r-q', 'Has questions'], ['#/site', 'Site']]) {
		await at(page, 1400, 900, hash);
		await expect(page.getByRole('main')).toHaveCount(1);
		await expect(page.getByRole('main').getByRole('heading', { level: 1 })).toContainText(name);
		await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
	}
	await page.goto(`${fake.front}/_reef/#/`);
	await expect(page.getByRole('main')).toHaveCount(1);
});

test('Escape that the stage takes for itself leaves full screen open', async ({ page }) => {
	await at(page, 1400, 900);
	await expect(title(page).getByRole('link').first()).toBeVisible();
	await page.getByRole('button', { name: 'Full screen' }).click();
	await page.locator('.view').evaluate((e) => e.addEventListener('keydown', (k) => k.preventDefault(), { once: true }));
	await title(page).getByRole('link').first().focus();
	await page.keyboard.press('Escape');
	await expect(page.getByRole('button', { name: 'Close full screen' })).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(page.getByRole('button', { name: 'Full screen', exact: true })).toBeVisible();
});

for (const [w, h] of [[390, 844], [1400, 900]]) test(`a session that ends is said over full screen, and the page still fits ${w} x ${h}`, async ({ page }) => {
	await fake.close();
	const opts = { unauth: false };
	fake = await start(18092, 18112, opts);
	await at(page, w, h, '#/new');
	await page.getByRole('textbox', { name: 'Request text' }).fill('A tank with two pumps');
	await page.goto(`${fake.front}/_reef/#/studio/r-twin`);
	await expect(title(page).getByRole('link').first()).toBeVisible();
	await page.getByRole('button', { name: 'Full screen' }).click();
	opts.unauth = true;
	fake.state.tell('r-twin');
	const said = page.getByRole('alert').filter({ hasText: 'Your session has ended' });
	await expect(said).toBeVisible();
	await expect(page.getByRole('button', { name: 'Full screen', exact: true })).toBeVisible();
	await fits(page, w, h);
	await shot(page, `ended-${w}`);
	await page.getByRole('button', { name: 'Full screen', exact: true }).click();
	for (let i = 0; i < 8; i++) { await page.keyboard.press('Tab'); expect(await page.evaluate(() => document.activeElement === document.body || !!document.activeElement?.closest('.stage'))).toBe(true); }
});
