import { expect, test, type Page } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A browser holds six HTTP/1.1 connections to a host for all its tabs, and a live stream takes one while it is
// open. Headless Chrome calls every page visible, so the tabs behind are told they are hidden; the connections
// and the streams are real.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18098, 18118); });
test.afterEach(() => fake.close());

const see = (page: Page, v: 'visible' | 'hidden') => page.evaluate((v) => {
	Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v });
	document.dispatchEvent(new Event('visibilitychange'));
}, v);

test('eight tabs: the one in front still loads and approves, and a tab shown again reads its card anew, on a phone', async ({ context }) => {
	test.setTimeout(60_000);
	const card = fake.front + '/_cuttle/#/requests/r-20261209-0007';
	const tabs: Page[] = [];
	for (let n = 0; n < 8; n++) {
		if (tabs.length) await see(tabs.at(-1)!, 'hidden');
		const page = await context.newPage();
		await page.setViewportSize({ width: 390, height: 844 });
		await page.goto(card, { timeout: 8000 });
		await expect(page.locator('article.card h2'), `tab ${n + 1}`).toBeVisible({ timeout: 8000 });
		tabs.push(page);
	}
	const [first, last] = [tabs[0], tabs[7]];
	await last.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect.poll(() => fake.state.decisions.length, { timeout: 5000 }).toBe(1);

	// The fake's approve changes nothing by itself; no stream tells of this, so only a new read can.
	fake.details['r-20261209-0007'].state = 'approved';
	// Behind, the first tab still shows the card as it was. Shown, it reads it again and keeps what was typed.
	await expect(first.locator('article.card .meta').first()).toContainText('review');
	await see(last, 'hidden');
	// The instance's answer (the ahead notice, the units' health) is read again too.
	const instance = first.waitForRequest('**/_cuttle/api/instance', { timeout: 5000 });
	await see(first, 'visible');
	await instance;
	await expect(first.locator('article.card .meta').first()).toContainText('approved', { timeout: 5000 });
	await expect(first.getByRole('alert')).toHaveCount(0);
	expect(await first.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a card shown again takes no action until it is read, and keeps half-typed text', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await page.getByPlaceholder('Comment: another round').fill('half a sentence');
	await see(page, 'hidden');
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	await page.route('**/_cuttle/api/requests/r-20261209-0007', async (route) => { await answered; await route.continue(); });
	await see(page, 'visible');
	await expect(approve).toBeDisabled();
	await expect(page.getByRole('button', { name: 'Comment' })).toBeDisabled();
	await expect(page.getByText('Not read again since this tab was shown.')).toBeVisible();
	await expect(page.getByPlaceholder('Comment: another round')).toBeEditable();
	await expect(page.getByText('Cannot reach Cuttle')).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	answer();
	await expect(approve).toBeEnabled();
	await expect(page.getByText('Not read again since this tab was shown.')).toHaveCount(0);
	await expect(page.getByPlaceholder('Comment: another round')).toHaveValue('half a sentence');
});

const one = '**/_cuttle/api/requests/r-20261209-0007';

test('a read that began before the page was shown again does not free the card', async ({ page }) => {
	// No stream opens here, so nothing but the old read answers.
	await page.route('**/_cuttle/api/stream', () => {});
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	await page.route(one, async (route) => { await answered; await route.continue(); });
	// The card's own read after an action: under way when the page is hidden.
	const asked = page.waitForRequest(one);
	await page.evaluate(() => (location.hash = '#/requests/r-q'));
	await page.evaluate(() => (location.hash = '#/requests/r-20261209-0007'));
	await asked;
	await see(page, 'hidden');
	await see(page, 'visible');
	const got = page.waitForResponse(one);
	answer();
	await got;
	await expect(approve).toBeVisible();
	await page.waitForTimeout(1500); // the old answer is on the card, and past the card's one-second guard
	expect(await approve.isDisabled()).toBe(true);
});

test('a read that fails after the page is shown again is asked again', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await see(page, 'hidden');
	let reads = 0;
	await page.route(one, (route) => (reads++ === 0 ? route.abort() : route.continue()));
	await see(page, 'visible');
	await expect(page.getByRole('alert')).toHaveText('Cannot reach Cuttle');
	await expect(approve).toBeDisabled();
	await expect(approve).toBeEnabled({ timeout: 8000 });
	await expect(page.getByRole('alert')).toHaveCount(0);
});

test('a request the list does not hold is read again too', async ({ page }) => {
	fake.state.listed = (id: string) => id !== 'r-20261209-0007';
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await see(page, 'hidden');
	await see(page, 'visible');
	await expect(approve).toBeDisabled();
	await expect(approve).toBeEnabled({ timeout: 5000 });
});

test('a read the server refuses is not asked again and again', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeEnabled();
	await see(page, 'hidden');
	let reads = 0;
	await page.route(one, (route) => { reads++; return route.fulfill({ status: 404, contentType: 'application/json', body: '{"error":{"code":"not_found","message":"no such request"}}' }); });
	await see(page, 'visible');
	await expect(page.getByRole('alert')).toHaveText('no such request');
	const asked = reads;
	await page.waitForTimeout(4000);
	expect(reads).toBe(asked);
});

test('a unit page with the list and the logic open holds one stream', async ({ page }) => {
	let streams = 0;
	page.on('request', (r) => { if (r.url().endsWith('/_cuttle/api/stream')) streams++; });
	await page.goto(fake.unit + '/');
	await page.getByRole('button', { name: 'Requests' }).click();
	await expect(page.getByRole('region', { name: 'Requests' })).toContainText('Pump trip draft');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await page.waitForTimeout(1500);
	expect(streams).toBe(1);
});
