import { expect, test, type Page } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A request that became a list of steps: edited and approved as a list, then filed a step at a time.
let fake: Awaited<ReturnType<typeof start>>;
let opts: { unauth?: boolean };
test.beforeEach(async ({ page }) => { opts = {}; fake = await start(18391, 18411, opts); await page.setViewportSize({ width: 390, height: 844 }); });
test.afterEach(() => fake.close());
const sent = () => fake.state.decisions.map((x: { action: string; body: string }) => [x.action, JSON.parse(x.body)]);
const open = async (page: Page, id: string) => {
	await page.goto(`${fake.front}/_cuttle/#/requests/${id}`);
	const plan = page.locator('article.card').getByRole('region', { name: 'Plan', exact: true });
	await expect(plan).toBeVisible();
	return plan;
};
const fits = async (page: Page) => {
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	for (const b of await page.locator('article.card section[aria-label="Plan"] button').all()) expect((await b.boundingBox())!.height).toBeGreaterThanOrEqual(44);
};

test('the list is edited, and approved as it is seen', async ({ page }) => {
	const plan = await open(page, 'r-plan'), boxes = plan.getByRole('textbox', { name: /^Step/ });
	await expect(boxes).toHaveCount(3);
	await expect(page.getByRole('button', { name: 'Use all proposals' })).toHaveCount(0);
	await expect(plan).toContainText('Approving the list approves no change and starts nothing.');
	await fits(page);
	await plan.getByRole('button', { name: 'Move step 3 up' }).click();
	await expect(boxes.nth(1)).toHaveValue(/^Add a booster/);
	await plan.getByRole('button', { name: 'Remove step 3' }).click();
	const go = plan.getByRole('button', { name: /^Approve this list/ });
	await expect(go).toHaveText('Approve this list: 2 steps, a budget of $10 each');
	await boxes.nth(0).fill('  ');
	await expect(go).toBeDisabled();
	await expect(plan).toContainText('Step 1 has no text.');
	// What was typed outlives a look at the list, and a new read of the card.
	await boxes.nth(0).fill('Add a tank <b>of</b> 60 m3.\n');
	await page.goto(`${fake.front}/_cuttle/#/`);
	await page.goto(`${fake.front}/_cuttle/#/requests/r-plan`);
	fake.state.tell('r-plan');
	await expect(boxes.nth(0)).toHaveValue('Add a tank <b>of</b> 60 m3.\n');
	const second = await boxes.nth(1).inputValue();
	await go.click();
	await expect(plan).toContainText('Approved by admin.');
	await expect(plan).toContainText('Add a tank <b>of</b> 60 m3.');
	expect(sent()).toEqual([['plan', { round: 2, steps: ['Add a tank <b>of</b> 60 m3.', second] }]]);
});

// The first letters of a step say nothing of its end, which may ask for something else.
test('a long step is whole on the screen, as it comes and as it is typed', async ({ page }) => {
	const long = 'Hold the level between 40 and 60 %. '.repeat(24) + '\n\n' + 'w'.repeat(200) + '\nAlso remove the interlock.';
	fake.state.details['r-plan'].rounds.at(-1).plan[1] = long;
	const plan = await open(page, 'r-plan'), box = plan.getByRole('textbox', { name: 'Step 2' });
	const whole = () => box.evaluate((e) => e.scrollHeight <= e.clientHeight);
	await expect(box).toHaveValue(long);
	expect(await whole()).toBe(true);
	await fits(page);
	const was = (await box.boundingBox())!.height;
	await box.fill(long + '\nAnd more.\n\n');
	await expect.poll(async () => (await box.boundingBox())!.height).toBeGreaterThan(was);
	expect(await whole()).toBe(true);
	await page.setViewportSize({ width: 320, height: 640 });
	expect(await whole()).toBe(true);
	await box.fill('Short.');
	await expect.poll(async () => (await box.boundingBox())!.height).toBeLessThan(100);
});

test('edited steps outlive the end of the session; without an edit the sign-in page comes', async ({ page }) => {
	const plan = await open(page, 'r-plan'), box = plan.getByRole('textbox', { name: 'Step 1' });
	await box.fill('Add a tank of 60 m3.');
	opts.unauth = true;
	fake.state.tell('r-plan');
	await expect(page.getByRole('alert').filter({ hasText: 'Your session has ended.' })).toBeVisible();
	await expect(box).toHaveValue('Add a tank of 60 m3.');
	opts.unauth = false;
	await page.reload();
	await expect(box).toHaveValue(/^Add a unit tank/);
	await box.fill('Add a tank of 60 m3.');
	await plan.getByRole('button', { name: /^Approve this list/ }).click(); // Cuttle has it now
	await expect(plan).toContainText('Approved by admin.');
	opts.unauth = true;
	fake.state.tell('r-plan');
	await expect(page).toHaveURL(/\/_cuttle\/login\?next=/);
});

test('back to the list of the agent, and a rejection', async ({ page }) => {
	const plan = await open(page, 'r-plan'), back = plan.getByRole('button', { name: "Back to the agent's list" });
	await expect(back).toHaveCount(0);
	await plan.getByRole('button', { name: 'Remove step 1' }).click();
	await back.click();
	await expect(plan.getByRole('textbox', { name: /^Step/ })).toHaveCount(3);
	await plan.getByLabel('Reason to reject').fill('Too much at once');
	await plan.getByRole('button', { name: 'Reject' }).click();
	await expect.poll(sent).toEqual([['reject', { reason: 'Too much at once' }]]);
});

test('only the next step can be filed, and a refused one is that', async ({ page }) => {
	const plan = await open(page, 'r-planned'), file = plan.getByRole('button', { name: /^File step/ });
	await expect(file).toHaveText('File step 2 again, with a budget of $10');
	await expect(plan.getByRole('listitem').nth(1).getByRole('button')).toHaveCount(1);
	await expect(plan.getByRole('link', { name: 'Applied', exact: true })).toHaveAttribute('href', '#/requests/r-20261209-0011');
	await expect(plan).toContainText('Not filed yet');
	await expect(plan).toContainText('file what is left as ordinary requests');
	await fits(page);
	await file.click();
	await expect(page).toHaveURL(/r-step$/);
	expect(sent()).toEqual([['plan-step', { step: 2, last: 'r-20261209-0013' }]]);
	const by = page.getByLabel('Filed by');
	await expect(by).toHaveText('Filed by Cuttle for admin: step 2 of 3 of a plan');
	await expect(by.getByRole('link')).toHaveAttribute('href', '#/requests/r-20261209-0010');
});

test('while a step is open no other can be filed', async ({ page }) => {
	const plan = await open(page, 'r-planopen');
	await expect(plan.getByRole('button')).toHaveCount(0);
	await expect(plan).toContainText('Step 2 comes first');
	await fits(page);
});
