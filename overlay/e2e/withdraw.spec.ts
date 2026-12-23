import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// Withdraw: ends a request in its checks, or an approved one. And who ended a request, on its card.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18089, 18109); });
test.afterEach(() => fake.close());

for (const [id, body, what, ended] of [
	['r-gating', { phase: 'checks', round: 1, reason: 'Not this week.' }, 'The checks stop and the request ends.', 'Withdrawn by admin while round 1 was being checked.'],
	['r-again', { phase: 'merge', round: 1, reason: 'Not this week.' }, "It isn't merged, and the request ends.", 'Withdrawn by admin before it was merged; approved by admin (round 1).'],
] as const) {
	test(`${id}: Withdraw says what it does, sends the round and the reason, and the card says how it ended`, async ({ page }) => {
		await page.goto(fake.front + '/_cuttle/#/requests/' + id);
		const card = page.locator('article.card'), box = card.getByLabel('Withdraw', { exact: true });
		await expect(box).toContainText(what + ' Nothing has changed on main.');
		await box.getByLabel('Reason to withdraw').fill('Not this week.');
		await box.getByRole('button', { name: 'Withdraw' }).click();
		await expect(card.getByLabel('How it ended')).toContainText(ended);
		await expect(card.getByLabel('How it ended')).toContainText('Not this week.');
		await expect(box).toHaveCount(0);
		expect(fake.state.decisions.map((x: { action: string; body: string }) => [x.action, JSON.parse(x.body)])).toEqual([['stop', body]]);
	});
}

test('what is out for CI, in review or ended has no Withdraw; a rejection says who and why', async ({ page }) => {
	const card = page.locator('article.card');
	for (const id of ['r-ci', 'r-cifailed', 'r-withdrawn', 'r-rejected']) {
		await page.goto(fake.front + '/_cuttle/#/requests/' + id);
		await expect(card.locator('.meta').first()).toContainText({ 'r-ci': 'approved', 'r-cifailed': 'review' }[id] ?? 'rejected');
		await expect(card.getByRole('button', { name: 'Withdraw' })).toHaveCount(0);
	}
	await expect(card.getByLabel('How it ended')).toHaveText(/^Rejected by admin\.\s*Keep the trip\.$/);
});

test('long names and reasons stay inside a phone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-wordsgone');
	await expect(page.getByLabel('How it ended')).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});
