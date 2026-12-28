import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The front of an instance that follows the builder: what it runs, what is wrong, and no list of requests.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18097, 18117); });
test.afterEach(() => fake.close());
const NO = 'this instance runs what the builder has signed for it. Requests are made and approved on the builder';
const follows = { builder: 'plc-1', number: 42, made: '2026-12-09T18:10:00Z', commit: '5d0f3c2a9e1b7c4d8f6a0b2e3c5d7f9a1b3c5e7d', heard_at: '2026-12-09T18:12:30Z' };

async function open(page: import('@playwright/test').Page, more: object) {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.route('**/_cuttle/api/instance', (r) => r.fulfill({ json: { instance: 'plc-2', runners: [], units: [], follows: { ...follows, ...more } } }));
	await page.route('**/_cuttle/api/requests*', (r) => r.fulfill({ status: 409, json: { error: { code: 'wrong_state', message: NO } } }));
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.getByText('go-ahead number 42')).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
}

test('all is well', async ({ page }) => {
	await open(page, {});
	await expect(page.getByText('Requests are made and approved on the builder.')).toBeVisible();
	await expect(page.getByText('No requests yet')).toHaveCount(0);
	await expect(page.locator('.ahead')).toHaveCount(0);
	await page.screenshot({ path: 'test-results/follow-well.png' });
});

test('what is wrong comes first', async ({ page }) => {
	await open(page, { without_server: true, waiting: 'The state folder is from a copy: its files are copies of the ones that were saved. If no other copy of plc-2 runs, confirm it on this machine: cuttle instance confirm --state /home/plc/a/rather/long/path/to/the/state',
		refused: 'the version ' + follows.commit + " can't be used here", trouble: "the git server doesn't answer" });
	await expect(page.locator('.ahead')).toHaveCount(4);
	await expect(page.locator('.ahead').first()).toContainText('No unit is started. The state folder is from a copy');
	await page.screenshot({ path: 'test-results/follow-wrong.png' });
});
