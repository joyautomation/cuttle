import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The card says what a twin does differently from the plant, or why there is none.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18096, 18116); });
test.afterEach(() => fake.close());

test('each twin says what differs, as text, on a phone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-twin');
	const twins = page.locator('article.card').getByLabel('Twins');
	await expect(twins.getByRole('link', { name: 'Twin of lift-station' })).toBeVisible();
	await expect(twins.getByRole('link', { name: 'Twin of well-1' })).toHaveCount(0);
	await expect(twins).toContainText('lift-station: Pages not shown.');
	// naut's words stand apart from Cuttle's.
	await expect(twins.locator('li > span', { hasText: 'naut says: <img src=x onerror=alert(1)>' })).toBeVisible();
	await expect(twins).toContainText('well-1: No twin was started for any unit of this request');
	await expect(twins.locator('img')).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});
