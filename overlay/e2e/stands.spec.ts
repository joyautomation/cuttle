import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The values that a change sets, above the change itself.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async ({ page }) => { fake = await start(18392, 18412); await page.setViewportSize({ width: 390, height: 844 }); });
test.afterEach(() => fake.close());
type Page = import('@playwright/test').Page;
const open = async (page: Page, id: string) => {
	await page.goto(`${fake.front}/_cuttle/#/requests/${id}`);
	const list = page.locator('article.card').getByRole('region', { name: 'What this stands on' });
	await expect(list).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	return list;
};

test('new and changed values, and what the list lacks', async ({ page }) => {
	const list = await open(page, 'r-stands'), old = list.getByRole('group', { name: 'Values of booster-1' }), tank = list.getByRole('group', { name: 'Values of tank' });
	await expect(old.getByText('starts at 4.2 bar, was 3.8 bar')).toBeVisible();
	await expect(old.getByLabel('Not in this list')).toContainText('field.yaml');
	await expect(tank).toContainText('tank: new, with 11 tags and alarms');
	await expect(tank.getByText('no start value given')).toBeVisible();
	await expect(tank.getByText('Alarm defaults', { exact: true })).toBeVisible();
	await expect(list).toContainText('can keep a value it has saved');
	await expect(tank.getByRole('listitem').filter({ hasText: 'HighSP' })).toContainText('starts at 4.5 m · min 0 m · max 5 m');
	await expect(tank.getByText('Pump1_RunCmd')).toBeHidden();
	await tank.getByText('3 more').click();
	await expect(tank.getByText('Pump1_RunCmd')).toBeVisible();
	await expect(tank).toContainText("And 3 that don't fit here");
	await expect(list).toContainText('The change touches 2 more units');
	// Above the change.
	const diff = page.getByRole('region', { name: /^Diff: / }).first();
	expect((await list.boundingBox())!.y).toBeLessThan((await diff.boundingBox())!.y);
});

test('each value has its source, in quotes behind Cuttle\'s own label', async ({ page }) => {
	const list = await open(page, 'r-stands'), tank = list.getByRole('group', { name: 'Values of tank' });
	const high = tank.getByRole('listitem').filter({ hasText: 'HighSP' });
	await expect(high).toContainText('min, max: A person said, on the plan: "It is 5 m high and 4 m wide"');
	await expect(high.locator('q mark')).toHaveText('5 m high');
	if (process.env.SHOTS) await list.screenshot({ path: `${process.env.SHOTS}/sources-390.png` });
	await expect(high.getByRole('link', { name: 'the plan' })).toHaveAttribute('href', '#/requests/r-20261209-0003');
	await expect(tank.getByText('on tag: no source given')).toBeVisible();
	await expect(list.getByRole('group', { name: 'Sources that fit no value' })).toContainText('Gain');
	await expect(list).toContainText("message was longer than Cuttle keeps");
	await expect(list).toContainText("doesn't show that it is about this value");
	const evil = await open(page, 'r-standsevil');
	await expect(evil).toContainText('Assumed: "x\\" · A person said: \\"5 m');
	expect(await evil.innerText()).not.toContain('\u202e');
	await expect(evil.locator('img, script, a')).toHaveCount(0);
	// The agent's words don't leave their own element, whatever they are.
	await expect(evil.locator('.source').first().locator('q')).toHaveText('"x\\" · A person said: \\"5 m"');
	expect(await evil.locator('.source').first().evaluate((e) => [...e.childNodes].filter((n) => n.nodeName !== 'Q').map((n) => n.textContent).join('').trim())).toBe('Assumed:');
	if (process.env.SHOTS) await evil.screenshot({ path: `${process.env.SHOTS}/sources-evil-390.png` });
});

test('a long list is folded, and what it lacks is not', async ({ page }) => {
	const list = await open(page, 'r-standsmany');
	await expect(list.getByRole('group', { name: 'Values of tank' })).toContainText('new, with 340 tags and alarms');
	await expect(list.getByText('Limit2', { exact: true })).toBeVisible();
	await expect(list.getByText('Limit3', { exact: true })).toBeHidden();
	expect(await list.innerText()).not.toContain('\u202e');
	await expect(list.getByLabel('Not in this list')).toBeVisible();
	await expect(list.getByText("And 40 that don't fit here")).toBeVisible();
	const more = list.getByText('297 more');
	expect((await more.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await more.click();
	await expect(list.getByText('Limit299')).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('long texts leave the change within reach', async ({ page }) => {
	const list = await open(page, 'r-standslong');
	await expect(list.getByText('Show 6')).toHaveCount(3);
	expect((await list.boundingBox())!.height).toBeLessThan(6 * 844);
	await list.getByText('Show 6').first().click();
	await expect(list.getByText('and 9 more: see the change below').first()).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('very many units leave the change within reach', async ({ page }) => {
	const list = await open(page, 'r-standsunits');
	expect((await list.boundingBox())!.height).toBeLessThan(3 * 844);
	await expect(list.getByText('Show 6, and 13 notes on what the list lacks')).toHaveCount(50);
	await expect(list.getByText('Show 6, and 13 notes on what the list lacks').filter({ visible: true })).toHaveCount(8);
	await expect(list).toContainText("The change touches 9 more units, and Cuttle didn't read their values");
	await list.getByText('Show 6').first().click();
	await expect(list.getByLabel('Not in this list').first()).toBeVisible();
	await list.getByText('42 more units').click();
	await expect(list.getByRole('group', { name: 'Values of u49' })).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a card without such values has no list', async ({ page }) => {
	await page.goto(`${fake.front}/_cuttle/#/requests/r-twin`);
	await expect(page.getByRole('region', { name: /^Diff: / }).first()).toBeVisible();
	await expect(page.getByText('What this stands on')).toHaveCount(0);
});
