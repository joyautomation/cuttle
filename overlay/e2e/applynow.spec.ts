import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// An approved revert that waits for the git server can go onto the plant first, in two steps, and both pages then say so.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18093, 18113); });
test.afterEach(() => fake.close());
const open = async (page: import('@playwright/test').Page, id: string) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/' + id);
	return page.locator('article.card');
};
const fits = async (page: import('@playwright/test').Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

test('the second step warns, and only it sends what the card got', async ({ page }) => {
	const card = await open(page, 'r-now'), box = card.getByLabel('Apply now', { exact: true });
	const first = box.getByRole('button', { name: 'Apply now, push later' });
	await first.click();
	const warn = box.getByRole('alert');
	await expect(warn).toContainText('Put this revert on the plant before the git server has it?');
	await expect(warn).toContainText("Cuttle can't reach the git server. It keeps trying.");
	await expect(warn).toContainText('r-20261212-0003 goes along.');
	await expect(warn).toContainText("r-20261209-0007, which this undoes, doesn't run on every unit now. It doesn't come back.");
	await fits(page);
	await box.getByRole('button', { name: 'Back' }).click();
	await expect(warn).toHaveCount(0);
	expect(fake.state.decisions).toEqual([]);
	await first.click();
	const sure = box.getByRole('button', { name: 'Apply now', exact: true });
	expect((await sure.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await sure.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	const sent = fake.state.decisions[0];
	expect([sent.action, JSON.parse(sent.body)]).toEqual(['apply-now', { round: 1, commit: '9f8e7d6c5b4a39281706f5e4d3c2b1a098765432', tree: '1234567890abcdef1234567890abcdef12345678',
		at: '2026-12-15T16:08:00.123456789Z', why: 'down', along: ['r-20261212-0003', 'r-20261209-0007'] }]);
	// The card goes on by itself: on its way, then on the plant.
	const red = card.getByLabel('Ahead of the git server');
	await expect(red).toContainText('admin is putting this revert on the plant before the git server has it');
	await expect(box).toHaveCount(0);
	fake.state.onPlant('r-now');
	await expect(red).toContainText("The plant runs this revert, and the git server isn't known to have it.");
	await expect(red).toContainText('If it is gone for good, start Cuttle with another one, or with none.');
	await fits(page);
});

test('another offer asks again', async ({ page }) => {
	const card = await open(page, 'r-now'), box = card.getByLabel('Apply now', { exact: true });
	await box.getByRole('button', { name: 'Apply now, push later' }).click();
	await expect(box.getByRole('alert')).toBeVisible();
	fake.state.offer('r-now', { along: ['r-20261212-0003', 'r-other'] });
	await expect(box.getByRole('alert')).toHaveCount(0);
	await box.getByRole('button', { name: 'Apply now, push later' }).click();
	await expect(box.getByRole('alert')).toContainText('r-20261212-0003, r-other go along.');
});

test('the card reads a changed offer, and then the plant, by itself', async ({ page }) => {
	await page.clock.install();
	const card = await open(page, 'r-now'), box = card.getByLabel('Apply now', { exact: true });
	await box.getByRole('button', { name: 'Apply now, push later' }).click();
	await expect(box.getByRole('alert')).toBeVisible();
	fake.details['r-now'].apply_now.why = 'diverged'; // nothing on the stream tells of it
	await page.clock.runFor(21_000);
	await expect(box.getByRole('alert')).toHaveCount(0);
	await box.getByRole('button', { name: 'Apply now, push later' }).click();
	await expect(box.getByRole('alert')).toContainText('Somebody changed main on the git server by hand.');
	await box.getByRole('button', { name: 'Apply now', exact: true }).click();
	const red = card.getByLabel('Ahead of the git server');
	await expect(red).toContainText('is putting this revert on the plant');
	fake.details['r-now'].decision = { ...fake.details['r-now'].decision, apply_now: { by: 'admin', at: '2026-12-15T16:10:00Z', applied_at: '2026-12-15T16:10:20Z' } };
	Object.assign(fake.details['r-now'], { state: 'applying', apply: { commit: 'c', ok: true, units: [] } });
	await page.clock.runFor(21_000);
	await expect(red).toContainText('The plant runs this revert');
});

test('one that has to wait says for what, and why the last word was dropped', async ({ page }) => {
	const card = await open(page, 'r-nowblocked'), box = card.getByLabel('Apply now', { exact: true });
	await expect(box).toContainText('r-20261212-0003 is merged and still on its way.');
	await expect(box).toContainText('Not applied: r-20261212-0003 was merged meanwhile and held it up. Look at it again.');
	await expect(box.getByRole('button')).toHaveCount(0);
	await fits(page);
});

test('a main that was changed by hand comes with the commands that put it back', async ({ page }) => {
	await page.clock.install();
	const card = await open(page, 'r-now'), there = card.getByLabel('At the git server');
	await expect(card.getByLabel('Apply now', { exact: true })).toBeVisible();
	await expect(there).toHaveCount(0);
	const a = 'a'.repeat(40), b = 'b'.repeat(40);
	const commands = `git fetch origin refs/heads/main && git push --force-with-lease=refs/heads/main:${a} origin ${b}:refs/heads/main`;
	Object.assign(fake.details['r-now'], { git_fix: commands, remote: { ...fake.details['r-now'].remote, trouble: 'diverged' } });
	await page.clock.runFor(21_000); // the open card reads it by itself
	await expect(there).toContainText('Somebody who may change main on the git server can put it back.');
	expect(await there.locator('pre').textContent()).toBe(commands); // one line, however the card wraps it
	expect(await there.locator('pre').evaluate((p) => p.scrollWidth <= p.clientWidth)).toBe(true);
	await fits(page);
});

test('a unit that the start left on its older version is on the card before the push', async ({ page }) => {
	const card = await open(page, 'r-ahead');
	await expect(card.getByLabel('Result')).toContainText("overview runs 0c9e8d7f6a5b, as before, but isn't healthy, and still has the change r-20261209-0003, which was undone. It didn't take this change, and Cuttle didn't try it again at its start.");
	await expect(card.getByLabel('Result')).not.toContainText('A revert files a new request');
	await expect(card.getByRole('button', { name: 'Stop the push' })).toHaveCount(0);
});

test('a revert that a unit did not take goes there once more, in two steps', async ({ page }) => {
	const card = await open(page, 'r-ahead'), box = card.getByLabel('Try again', { exact: true });
	const red = card.getByLabel('Ahead of the git server');
	await expect(red).toContainText('This revert did not go onto every unit');
	const first = box.getByRole('button', { name: 'Try again' });
	await first.click();
	await expect(box.getByRole('alert')).toContainText('Put this revert on the plant once more?');
	await expect(box.getByRole('alert')).toContainText('lift-station runs 5d0f3c2a9e1b, without this revert.');
	await fits(page);
	await box.getByRole('button', { name: 'Back' }).click();
	expect(fake.state.decisions).toEqual([]);
	await first.click();
	fake.details['r-ahead'].apply_again.result = 2; // another result asks again
	fake.state.tell('r-ahead');
	await expect(box.getByRole('alert')).toHaveCount(0);
	await first.click();
	const sure = box.getByRole('button', { name: 'Put it on the plant' });
	expect((await sure.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await sure.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	const sent = fake.state.decisions[0];
	expect([sent.action, JSON.parse(sent.body)]).toEqual(['apply-again', { result: 2 }]);
	await expect(red).toContainText('admin is putting this revert on the plant once more');
	await expect(box).toHaveCount(0);
	await fits(page);
});

test('a change that a unit did not take goes there once more, and the card says whose result it shows', async ({ page }) => {
	const card = await open(page, 'r-applyfail'), box = card.getByLabel('Try again', { exact: true });
	// under each unit that didn't take it: what it runs now, and nothing made up for one that is down
	const result = card.getByRole('region', { name: 'Result' });
	await expect(result).toContainText('lift-station runs 0c9e8d7f6a5b, without this change.');
	await expect(result).toContainText('booster is down now.');
	await expect(result).not.toContainText('wet-well runs');
	await box.getByRole('button', { name: 'Try again' }).click();
	const warn = box.getByRole('alert');
	await expect(warn).toContainText('Put this change on the plant once more?');
	await expect(warn).toContainText('booster is down.');
	await expect(warn).toContainText('wet-well runs this change.');
	await expect(warn).toContainText('Old values that were ticked to be put back are not put back this time.');
	await fits(page);
	await box.getByRole('button', { name: 'Put it on the plant' }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body)).toEqual({ result: 1 });
	const red = card.getByLabel('Once more');
	await expect(red).toContainText('admin is putting this change on the plant once more');
	await expect(red).toContainText('The result below is from the try before.');
	await expect(box).toHaveCount(0);
	await expect(card.getByRole('button', { name: 'Revert this change' })).toHaveCount(0);
	await fits(page);
});

test('the list says which units run an older version since the start', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/');
	const line = page.getByLabel('Requests').getByLabel("Since Cuttle's start").filter({ hasText: 'r-ahead' });
	await expect(line).toContainText("overview runs an older version, 0c9e8d7f6a5b, without the change r-ahead. It didn't take that change, and Cuttle didn't try it again at its start.");
	await fits(page);
	await line.getByRole('link', { name: 'r-ahead' }).click();
	await expect(page).toHaveURL(/#\/requests\/r-ahead$/);
});

test('the list has no link when the commit of the start has no request', async ({ page }) => {
	await page.route('**/_cuttle/api/instance', async (route) => {
		const res = await route.fetch(), i = await res.json();
		await route.fulfill({ response: res, json: { ...i, start_failed: [{ unit: 'overview', commit: '', request: '' }] } });
	});
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/');
	const line = page.getByLabel('Requests').getByLabel("Since Cuttle's start");
	await expect(line).toHaveText("overview is down. It couldn't run the commit that Cuttle started on.");
	await expect(line.getByRole('link')).toHaveCount(0);
	await fits(page);
});

test('the list says it to everybody, until the push', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/');
	const top = page.getByLabel('Requests').getByLabel('Ahead of the git server');
	await expect(top).toHaveCount(0);
	fake.state.ahead = [{ request: 'r-ahead', by: 'admin', at: '2026-12-15T16:10:00Z' }];
	fake.state.tell('r-ahead');
	await expect(top).toContainText('admin is putting the revert r-ahead on the plant before the git server has it');
	fake.state.ahead = [{ ...fake.state.ahead[0], applied_at: '2026-12-15T16:10:20Z', ok: true }];
	fake.state.tell('r-ahead');
	await expect(top).toContainText("The plant runs the revert r-ahead, which the git server isn't known to have.");
	await fits(page);
	fake.state.ahead = undefined;
	fake.state.tell('r-ahead');
	await expect(top).toHaveCount(0);
});

test('a change in review says which changes it also puts on a unit, and stops when the unit has them', async ({ page }) => {
	await page.clock.install();
	const card = await open(page, 'r-alsoputs'), line = card.getByLabel('Also on lift-station');
	await expect(line).toHaveText("Approving this also puts the change r-applyfail and the revert r-ahead on lift-station, which didn't take them.");
	await expect(line.getByRole('link', { name: 'r-ahead' })).toHaveAttribute('href', '#/requests/r-ahead');
	// The saved values' line about the same unit doesn't say it a second time.
	await expect(card.getByLabel('Saved values of lift-station')).toContainText("which main has and the unit doesn't run.");
	await expect(card.getByLabel('Saved values of lift-station')).not.toContainText('failed and was put back');
	await fits(page);
	// Another request gives the unit what it lacked: the open card finds out on its own.
	fake.details['r-alsoputs'].also_puts = undefined;
	await page.clock.fastForward(21_000);
	await expect(line).toHaveCount(0);
	await fits(page);
});
