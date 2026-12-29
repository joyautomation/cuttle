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

// The label is only as good as the last report: when the instance falls silent, nobody has to reload.
test('a change on another instance: reported running, and not confirmed again once it is silent', async ({ page }) => {
	const d = JSON.parse(JSON.stringify(fake.details['r-applied']));
	const away = [{ unit: 'well', on: 'plc-2' }];
	const said = { unit: 'well', on: 'plc-2', state: 'runs', commit, heard: 'now', at: '2026-12-09T18:12:40Z' };
	Object.assign(d, { id: 'r-away', state: 'unconfirmed', apply: { commit, ok: true, units: [], elsewhere: away, none_here: true }, reported: [said], reported_on: ['plc-2'] });
	const row = { id: 'r-away', title: d.title, state: 'unconfirmed', round: 1, cost_usd: 0, by: 'admin', created_at: '', updated_at: '', unit: 'well', flags_count: 0, elsewhere: away, reported_on: ['plc-2'] as string[] | undefined };
	await page.setViewportSize({ width: 390, height: 844 });
	await page.route('**/_cuttle/api/requests', (r) => r.fulfill({ json: { requests: [row] } }));
	await page.route('**/_cuttle/api/requests/r-away', (r) => r.fulfill({ json: d }));
	await page.goto(fake.front + '/_cuttle/');
	const link = page.locator('nav a[href="#/requests/r-away"]');
	await expect(link).toContainText('Reported running on plc-2 · round 1');
	await expect(link).not.toContainText('confirmed');
	await link.click();
	const card = page.locator('article.card'), res = card.getByRole('region', { name: 'Result' });
	await expect(card.locator('p.meta').first()).toContainText('Reported running on plc-2');
	const head = res.getByText('Merged; reported running on plc-2.');
	await expect(head).toHaveClass(/notice/);
	await expect(res).toContainText(/plc-2 reports \(.*\): well runs this change or a newer version\./);
	await expect(res.locator('.ok')).toHaveCount(0); // nothing green
	await expect(card).not.toContainText('Applied');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

	Object.assign(d, { reported: [{ ...said, heard: 'once' }], reported_on: undefined });
	row.reported_on = undefined;
	fake.state.saved(undefined); // only the instance event
	await expect(res).toContainText('Merged; well on plc-2 not confirmed.');
	await expect(res).toContainText(/Not heard from plc-2 since .* It reported then: well ran this change or a newer version\./);
	await expect(card.locator('p.meta').first()).toContainText('unconfirmed');
	await expect(card).not.toContainText('Reported running');
	await page.getByRole('link', { name: 'All requests' }).first().click();
	await expect(link).toContainText('unconfirmed · well on plc-2 not confirmed');
});
