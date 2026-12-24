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

test('a twin whose naut ends loses its link on an open card, on a phone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-twin');
	const card = page.locator('article.card');
	const twins = card.getByLabel('Twins');
	await expect(twins.getByRole('link', { name: 'Twin of lift-station' })).toBeVisible();
	// What the person typed stays.
	await card.getByRole('textbox').first().fill('half a sentence');
	const words = 'panic: ' + 'x'.repeat(180) + ' <img src=x onerror=alert(1)>';
	fake.state.details['r-twin'].twins[0] = { unit: 'lift-station', url: '', notes: [{ text: 'naut ended after this twin had started, so the twin no longer answers. Cuttle does not start it again.', naut: words }] };
	fake.state.tell('r-twin');
	// Well before the card's 20 s re-read.
	await expect(twins).toContainText('lift-station: naut ended after this twin had started', { timeout: 3000 });
	await expect(twins.getByRole('link', { name: 'Twin of lift-station' })).toHaveCount(0);
	await expect(twins.locator('li > span', { hasText: 'naut says: panic:' })).toBeVisible();
	await expect(twins.locator('img')).toHaveCount(0);
	await expect(card.getByRole('textbox').first()).toHaveValue('half a sentence');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});
