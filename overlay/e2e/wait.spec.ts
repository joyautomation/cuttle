import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// What a request waits for: the remote's CI, the push of main, a runner; and the buttons that go with it.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18087, 18107); });
test.afterEach(() => fake.close());
const sent = (action: string) => fake.state.decisions.filter((x: { action: string }) => x.action === action).map((x: { id: string; body: string }) => [x.id, x.body]);

test('waiting for CI: the card says so, links the check, and Stop sends it back to review', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-ci');
	const card = page.locator('article.card'), remote = card.getByLabel('Remote');
	await expect(remote).toContainText('Approved, waiting for CI. plant-ci: in progress.');
	await expect(remote.getByRole('link', { name: 'Open the check' })).toHaveAttribute('href', 'https://github.com/acme/plant/runs/42');
	await expect(remote).toContainText('It goes back to review.');
	await expect(page.locator('nav a[href="#/requests/r-ci"]')).toContainText('approved · waiting for CI');
	await remote.getByRole('button', { name: 'Stop waiting for CI' }).click();
	await expect(card.getByLabel('Flags')).toContainText('ci-failed stopped by admin while CI ran');
	await expect(remote).toHaveCount(0);
	await expect(card.getByRole('button', { name: 'Approve' })).toBeEnabled();
	await expect(page.locator('nav a[href="#/requests/r-ci"]')).toContainText('review · round 1');
	expect(sent('stop')).toEqual([['r-ci', '{"phase":"ci"}']]);
});

test('the branch is up and CI starts: no new state, and the card says it at once', async ({ page }) => {
	const d = fake.details['r-ci'], waiting = d.remote;
	d.remote = { ...waiting, phase: 'staged' };
	await page.goto(fake.front + '/_cuttle/#/requests/r-ci');
	const remote = page.getByLabel('Remote');
	await expect(remote).toContainText('On its way to the remote');
	await expect(page.locator('nav a[href="#/requests/r-ci"]')).toBeVisible();
	d.remote = waiting;
	fake.state.tell('r-ci');
	await expect(remote).toContainText('waiting for CI. plant-ci', { timeout: 3000 });
});

test('a pending push: Stop says that it ends the request, and the result says where the change is', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-push');
	const card = page.locator('article.card'), remote = card.getByLabel('Remote');
	await expect(remote).toContainText('Merged, push pending: dial tcp: i/o timeout.');
	await expect(remote).toContainText('The request ends without being applied.');
	await expect(remote.getByRole('link')).toHaveCount(0);
	await remote.getByRole('button', { name: 'Stop the push' }).click();
	const result = card.getByLabel('Result');
	await expect(result).toContainText('Not applied to any unit.');
	await expect(result).toContainText('merged here, not pushed: stopped by admin');
	await expect(result).not.toContainText('at least one unit');
	await expect(result.getByRole('button', { name: 'Revert this change' })).toBeVisible();
	expect(sent('stop')).toEqual([['r-push', '{"phase":"push"}']]);
});

test('a stop that comes too late says so, and the card shows where the request is now', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-cimoved');
	await page.getByRole('button', { name: 'Stop waiting for CI' }).click();
	await expect(page.getByRole('alert')).toContainText('moved on from the wait');
	await expect(page.getByRole('button', { name: /^Stop/ })).toHaveCount(0);
	await expect(page.locator('article.card .meta').first()).toContainText('applying');
});

test('an approval behind another, and the flags of a remote that said no', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-behind');
	const card = page.locator('article.card');
	await expect(card.getByLabel('Remote')).toContainText('Approved; waits for r-ci to reach the remote.');
	await expect(card.getByRole('button', { name: /^Stop/ })).toHaveCount(0);
	await page.goto(fake.front + '/_cuttle/#/requests/r-cifailed');
	const flags = card.getByLabel('Flags').locator('.flag.red');
	await expect(flags).toHaveText([/^ci-failed CI failed: plant-ci: failure/, /^remote-refused the remote refused: bad credential/, /^protected-path runner-labels\.yaml changed\s*runner-labels\.yaml$/]);
	await expect(flags.first().getByRole('link', { name: 'Open the check' })).toHaveAttribute('href', 'https://github.com/acme/plant/runs/43');
	await expect(flags.nth(1).getByRole('link')).toHaveCount(0);
	await expect(card.getByLabel('Remote')).toHaveCount(0);
});

test('pick up a shared request in your own words, and drop it again', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-shared');
	const card = page.locator('article.card'), row = page.locator('nav a[href="#/requests/r-shared"]');
	const pick = card.getByRole('button', { name: 'Pick up' }), drop = card.getByRole('button', { name: 'Drop the pickup' });
	await expect(card.getByLabel('Runner', { exact: true })).toHaveText('waiting for a runner.');
	await expect(row).toContainText('queued · no runner for it');
	await expect(pick).toBeDisabled(); // no words yet
	await expect(drop).toHaveCount(0);
	await card.getByLabel(/^To take this on yourself/).fill('Tag next to the valve');
	await pick.click();
	await expect(card.getByLabel('Picked up by')).toContainText('Picked up by admin.');
	await expect(card.getByLabel('What admin asked, picking it up')).toContainText('Tag next to the valve');
	await expect(card.getByLabel('Runner', { exact: true })).toHaveText('waiting for your runner: you have none.');
	await expect(row).toContainText('queued · picked up by admin · waiting for its own runner'); // from the stream
	await expect(pick).toHaveCount(0);
	await drop.click();
	await expect(card.getByLabel('Picked up by')).toHaveCount(0);
	await expect(pick).toBeVisible();
	await expect(card.getByLabel(/^To take this on yourself/)).toHaveValue('');
	await expect(row).not.toContainText('picked up');
	expect(sent('pickup')).toEqual([['r-shared', '{"text":"Tag next to the valve"}']]);
	expect(sent('drop')).toEqual([['r-shared', '']]);
	// your own request, or one in review, offers neither
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(card.getByRole('button', { name: 'Approve' })).toBeVisible();
	await expect(card.getByLabel('Pick up')).toHaveCount(0);
});

test('why it waits is read again by itself, and a half typed text stays', async ({ page }) => {
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-shared');
	const card = page.locator('article.card'), words = card.getByLabel(/^To take this on yourself/);
	await words.fill('half a sen');
	fake.details['r-shared'].waiting = { why: 'blocked', text: "waiting for a runner (box: its day's budget is used up)" };
	await page.clock.runFor(21_000);
	await expect(card.getByLabel('Runner', { exact: true })).toHaveText("waiting for a runner (box: its day's budget is used up).");
	await expect(words).toHaveValue('half a sen');
	// someone else picks it up meanwhile: the offer goes
	Object.assign(fake.details['r-shared'], { picked_by: 'carol', can: undefined });
	await page.clock.runFor(21_000);
	await expect(card.getByLabel('Picked up by')).toContainText('carol');
	await expect(words).toHaveCount(0);
});

test('an approval and a revert say whose end they wait for, and the line goes by itself', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-turn');
	const card = page.locator('article.card'), line = card.getByLabel('Runner', { exact: true });
	await expect(line).toHaveText('waiting for the checks of r-1 to end. Opening screens in a browser is part of them, which can take some minutes.');
	await expect(card.getByLabel('Remote')).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
	delete fake.details['r-turn'].waiting; // its turn: still approved, and no event says so
	await page.clock.runFor(21_000);
	await expect(line).toHaveCount(0);
	await page.goto(fake.front + '/_cuttle/#/requests/r-revturn');
	await expect(line).toHaveText('waiting for the runner that works on r-1 to end its round.');
	await expect(card.getByLabel('Pick up')).toHaveCount(0);
});

test('the panel on a unit page says whose a request is and what it waits for', async ({ page }) => {
	await page.goto(fake.unit);
	await page.getByRole('button', { name: 'Requests', exact: true }).click();
	const panel = page.getByRole('region', { name: 'Requests' });
	await expect(panel.locator('li', { hasText: 'Label the bypass valve' }).or(panel.locator('li', { hasText: 'Shared by bob' })).first()).toBeVisible();
	await expect(panel.locator('li', { hasText: 'Shared by bob' })).toContainText('Queued · no runner for it · round 0');
	await expect(panel.locator('li', { hasText: 'Raise the level limit' }).first()).toContainText('Approved · waiting for CI · round 1');
});
