import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The builder's front page, on a phone: what the other instances say they run.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18088, 18108); });
test.afterEach(() => fake.close());
const commit = '5d0f3c2a9e1b7c4d8f6a0b2e3c5d7f9a1b3c5e7d';

async function open(page: import('@playwright/test').Page, instances: object[] | undefined) {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.route('**/_cuttle/api/instance', (r) => r.fulfill({ json: { instance: 'plc-1', runners: [], units: [], instances } }));
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.locator('nav a.new')).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
}

test('each instance and what it reports', async ({ page }) => {
	await open(page, [
		{ name: 'plc-2', heard: 'now', number: 42, newest: 42, state: 'ok', units: [{ unit: 'well', state: 'runs', commit }] },
		{ name: 'a-rather-long-name-of-a-machine-that-stands-far-away-in-the-field', heard: 'once', at: '2026-12-09T18:12:40Z', number: 41, newest: 42, state: 'ok', units: [{ unit: 'pump', state: 'other', commit }] },
		{ name: 'plc-4', heard: 'never', newest: 42, units: [] },
	]);
	const g = page.getByRole('group', { name: 'Other instances' });
	await expect(g.getByText('well runs the approved version.')).toBeVisible();
	await expect(g.locator('.gone')).toHaveCount(2);
	await expect(g.locator('.gone').first()).toContainText(/NOT HEARD SINCE .* What it reported then:/);
	await expect(g.locator('.gone').last()).toContainText('plc-4Never heard.');
});

test('a system of one instance has no such list', async ({ page }) => {
	await open(page, undefined);
	await expect(page.getByText('Other instances')).toHaveCount(0);
});
