import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A revert whose checks failed can be approved, in two steps, by the result that the card shows.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18091, 18111); });
test.afterEach(() => fake.close());
const open = async (page: import('@playwright/test').Page, id: string) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/' + id);
	return page.locator('article.card');
};

test('the second step warns, and only it sends', async ({ page }) => {
	const card = await open(page, 'r-override'), box = card.getByLabel('Decide');
	await expect(box).toContainText('Checks failed on this revert.');
	await expect(box).toContainText('lift-station: naut check, 2 errors');
	await expect(box).toContainText('And 1 more, in the checks above.');
	await expect(box.getByRole('button', { name: 'Approve', exact: true })).toHaveCount(0);
	const first = box.getByRole('button', { name: 'Approve although checks failed' });
	await first.click();
	await expect(box.getByRole('alert')).toContainText('2 checks failed, listed above. The screens were not looked at by Cuttle. Cuttle puts this revert on the plant anyway.');
	await box.getByRole('button', { name: 'Back' }).click();
	await expect(box.getByRole('alert')).toHaveCount(0);
	expect(fake.state.decisions).toEqual([]);
	await first.click();
	const sure = box.getByRole('button', { name: 'Approve anyway' });
	expect((await sure.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await sure.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	const sent = fake.state.decisions[0];
	expect([sent.action, JSON.parse(sent.body).override]).toEqual(['approve', '4b1f'.repeat(16)]);
	// It is still in review with the same result, as after a red CI: the warning comes first again.
	await expect(first).toBeVisible();
	await expect(sure).toHaveCount(0);
});

test('a revert that leaves a link broken takes a second step, which names the link and sends the hash', async ({ page }) => {
	const card = await open(page, 'r-cutlinks'), box = card.getByLabel('Decide');
	await expect(box.getByLabel('Broken links')).toContainText("This revert leaves links between units that don't work.");
	await expect(box.getByLabel('Broken links')).toContainText('units/overview: it reads Level of lift-station as LREAL, and there it is INT');
	await expect(box.getByRole('button', { name: 'Approve', exact: true })).toHaveCount(0);
	await box.getByRole('button', { name: 'Approve…' }).click();
	const sure = box.getByRole('button', { name: 'Approve with broken links' });
	expect((await sure.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	expect(fake.state.decisions).toEqual([]);
	await sure.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body).override).toEqual('7c2e'.repeat(16));
});

test('what nobody can approve says why, and what to do', async ({ page }) => {
	const card = await open(page, 'r-overblocked'), box = card.getByLabel('Decide');
	await expect(box).toContainText("Build naut from Nautilus ebe6bf2b0a93 in a clean clone, restart Cuttle with it, then reject this revert and file it again.");
	await expect(box.getByRole('button', { name: 'Approve', exact: true })).toBeDisabled();
	await expect(box.getByRole('button', { name: /although/ })).toHaveCount(0);
});

test('long names stay inside a phone', async ({ page }) => {
	const card = await open(page, 'r-overwords');
	await card.getByRole('button', { name: 'Approve although checks failed' }).click();
	await expect(card.getByRole('button', { name: 'Approve anyway' })).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('an approved one says who took what upon themselves', async ({ page }) => {
	const card = await open(page, 'r-overrode');
	await expect(card.getByLabel('Failed checks')).toContainText('Approved by admin although checks failed (lift-station: ');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a failed apply after it says what a restart does', async ({ page }) => {
	const card = await open(page, 'r-overfailed');
	await expect(card.getByLabel('Result')).toContainText("After a restart of Cuttle, a unit that still can't run it goes back to what it ran before, and stays off if there is nothing to go back to.");
});

test('an ended card says what the last start did with it, and another card does not', async ({ page }) => {
	const at = (id: string) => 'r-20261209-000' + id;
	const card = await open(page, 'r-unpushed'), result = card.getByLabel('Result');
	await expect(result).toContainText(`Sent to the plant; booster on plc-2, fan (removed from plc-3) not confirmed. The git server doesn't have it: its main is behind. The next approved change takes it to the git server, together with ${at('2')}.`);
	await expect(result).toContainText(`Not on the plant, because the git server isn't known to have them: ${at('5')}.`);
	await expect(result).toContainText(`overview runs 0c9e8d7f6a5b, as before, but isn't healthy, and still has the change ${at('3')}, which was undone. It didn't take this change, and Cuttle didn't try it again at its start.`);
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	const asked = page.waitForResponse('**/_cuttle/api/instance');
	const other = await open(page, 'r-applied');
	await asked;
	await expect(other.getByLabel('Result')).toBeVisible();
	await expect(other).not.toContainText('when Cuttle started');
	await expect(other).not.toContainText('The git server');
});
