import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18080, 18100); });
test.afterAll(() => fake.close());

test('composer on a unit page: r opens it, point mode records the element, send posts to the front', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.keyboard.press('r');
	const box = page.locator('textarea[aria-label="Request text"]');
	await expect(box).toBeVisible();
	await box.fill('Make the pump bigger, r r r'); // typing r must not close it
	await expect(box).toBeVisible();
	await page.getByRole('button', { name: 'Point at something' }).click();
	await page.mouse.click(140, 140);
	await expect(page.getByTestId('where')).toContainText('element pump-2');
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByRole('status')).toContainText('r-test-1');
	expect(fake.state.created).toHaveLength(1);
	const c = fake.state.created[0];
	expect(c.origin).toBe(fake.unit);
	// A unit origin makes exactly one API call: the create.
	expect(fake.state.api.filter((r: { origin: string }) => r.origin === fake.unit && r.method !== 'OPTIONS').map((r: { method: string; path: string }) => `${r.method} ${r.path}`)).toEqual(['POST /_cuttle/api/requests']);
	expect(c.body).toContain('Make the pump bigger');
	expect(c.body).toContain('"element":"pump-2"');
	expect(c.body).toContain('"file":"lift.mimic.json"');
	for (const k of ['"vw":', '"vh":', '"sx":', '"sy":', '"dpr":']) expect(c.body).toContain(k);
});

test('a twin page offers no composer: banner, no button, r does nothing', async ({ page }) => {
	await page.goto(fake.unit + '/twin');
	await expect(page.getByRole('status')).toContainText('Twin');
	await expect(page.getByRole('button', { name: 'Request', exact: true })).toHaveCount(0);
	await page.keyboard.press('r');
	await expect(page.locator('textarea')).toHaveCount(0);
});

test('the panel lists requests and follows a live state change', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Requests', exact: true }).click();
	const row = page.getByRole('listitem').filter({ hasText: 'Pump trip draft' });
	await expect(row).toContainText('Working');
	await expect(row).toContainText('Ready for review');
	await expect(row).toContainText('round 2');
});

test('a twin page has a way back to the front, as a plain link (a twin may not call the API)', async ({ page }) => {
	const calls: string[] = [];
	page.on('request', (r) => { if (r.url().includes('/_cuttle/api/')) calls.push(r.url()); });
	await page.goto(fake.unit + '/twin');
	await expect(page.getByRole('link', { name: 'Back to the review' })).toHaveAttribute('href', fake.front + '/_cuttle/');
	await page.waitForTimeout(500);
	expect(calls).toEqual([]);
});

test('twin banner at 390: one line, and it covers nothing at the top of the page', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await page.goto(fake.unit + '/twin');
	const banner = page.getByRole('status');
	await expect(banner).toContainText('Twin');
	await expect(page.getByRole('link', { name: 'Back to the review' })).toBeVisible();
	const b = (await banner.boundingBox())!;
	expect(b.height).toBeLessThanOrEqual(48);
	const top = await page.evaluate(() => (document.querySelector('[data-mimic-file]') as HTMLElement).getBoundingClientRect().top);
	expect(top).toBeGreaterThanOrEqual(b.y + b.height); // the page starts below the banner
});
