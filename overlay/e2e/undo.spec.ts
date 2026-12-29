import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// What a revert takes out and what stays: beside the button, above Approve, and when it can't be done alone.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18094, 18114); });
test.afterEach(() => fake.close());
type Page = import('@playwright/test').Page;
const open = async (page: Page, id: string) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/' + id);
	return page.locator('article.card');
};
const NOTE = 'What a revert takes out';
const fits = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

test('a change says what stays, and the click asks again', async ({ page }) => {
	const card = await open(page, 'r-undo'), note = card.getByLabel(NOTE), button = card.getByRole('button', { name: 'Revert this change' });
	await expect(note).toHaveText('Takes out only this change. Later changes stay: Add a low level alarm, Rename the booster pump, Show the flow on the overview and 3 more.');
	await expect(note.getByRole('link', { name: 'Rename the booster pump' })).toHaveAttribute('href', '#/requests/r-20261211-0001');
	await fits(page);
	// Main moved while the card was open: the server refuses, and the card shows what is in the way.
	const over = fake.details['r-undoway'];
	fake.state.refuseRevert = { undo: over.undo };
	await button.click();
	await expect(card.getByRole('alert')).toContainText("it can't be taken out alone");
	await expect(note).toContainText("Can't be taken out alone: it overlaps with what changed later. Add a low level alarm and Rename the booster pump changed the same file since, and may be in the way. File a request");
	await expect(button).toBeDisabled();
});

test('an overlap is said before the click, and on a revert that failed for it', async ({ page }) => {
	let card = await open(page, 'r-undoway');
	await expect(card.getByLabel(NOTE)).toContainText("Can't be taken out alone");
	await expect(card.getByRole('button', { name: 'Revert this change' })).toBeDisabled();
	await fits(page);
	card = await open(page, 'r-undofailed');
	await expect(card.getByLabel(NOTE)).toContainText("Trip P-2 on high discharge pressure can't be taken out alone");
	card = await open(page, 'r-undogone');
	await expect(card.getByLabel(NOTE)).toHaveText("Taken out on main by Revert: Trip P-2 on high discharge pressure, but the plant didn't take that revert. The plant may still run this change: see the card of that revert.");
	await fits(page);
	await expect(card.getByRole('button', { name: 'Revert this change' })).toBeDisabled();
});

test('a revert says above Approve what it takes out, what stays, and that the mix has not run', async ({ page }) => {
	const card = await open(page, 'r-undorev'), box = card.getByLabel('Decide'), note = box.getByLabel(NOTE);
	await expect(note).toContainText('Takes out Trip P-2 on high discharge pressure. These stay: Add a low level alarm, ');
	await expect(note).toContainText('and 3 more. This mix has not run before.');
	await expect(note).toContainText("Whether a later change needs what this takes out couldn't be looked up.");
	await expect(note).toContainText('A later change may need what this takes out: Add a low level alarm, Rename the booster pump, Faster scan and 1 more changed the same file since.');
	const first = box.getByRole('button', { name: 'Approve although checks failed' });
	expect((await note.boundingBox())!.y).toBeLessThan((await first.boundingBox())!.y);
	await first.click();
	await expect(box.getByRole('alert')).toContainText('on the plant anyway. This mix has not run before. A unit');
	await fits(page);
	await open(page, 'r-undowords');
	await expect(note).toBeVisible();
	await fits(page);
});

test('a screen that loses its tag is said by itself at Approve', async ({ page }) => {
	const card = await open(page, 'r-undotag'), line = card.getByLabel('Decide').getByLabel('About the screens').filter({ hasText: 'binds Gone' });
	await expect(line).toContainText("With this revert, a screen uses a tag that the unit doesn't have");
	const approve = card.getByRole('button', { name: 'Approve', exact: true });
	expect((await line.boundingBox())!.y).toBeLessThan((await approve.boundingBox())!.y);
	await expect(approve).toBeDisabled();
	await expect(card.getByLabel('Decide')).toContainText("Can't be approved: the build of the screens of lift-station failed. File a change that fixes it instead.");
	await fits(page);
});

test('several changes go out together, with one click', async ({ page }) => {
	let card = await open(page, 'r-undotogether');
	const note = card.getByLabel(NOTE);
	await expect(note).toHaveText("Can't be taken out alone: what Add a low level alarm and Rename the booster pump changed since is in the way. Revert them all together, or file a request that says what to take out and what to keep.");
	await expect(card.getByRole('button', { name: 'Revert this change' })).toBeDisabled();
	const all = card.getByRole('button', { name: 'Revert all 3 together' });
	await fits(page);
	await all.click();
	await expect.poll(() => fake.state.decisions.at(-1)?.together).toEqual(fake.details['r-undotogether'].undo.together.map((x: { id: string }) => x.id));
	await page.waitForURL(/r-rev$/);

	card = await open(page, 'r-undomay');
	await expect(card.getByLabel(NOTE)).toContainText('A later change may need this one: Add a low level alarm changed the same file since. Reverting them all together takes out ');
	await expect(card.getByRole('button', { name: 'Revert this change' })).toBeEnabled();
	const alone = await card.getByRole('button', { name: 'Revert this change' }).boundingBox(), more = await card.getByRole('button', { name: 'Revert with 2 later changes too' }).boundingBox();
	expect(more!.x >= alone!.x + alone!.width + 8 || more!.y >= alone!.y + alone!.height + 8).toBe(true); // no slip of a finger
	await fits(page);

	card = await open(page, 'r-undoseveral');
	await expect(card.getByLabel('Decide').getByLabel(NOTE)).toContainText('Takes out Add a low level alarm, Rename the booster pump and Trip P-2 on high discharge pressure.');
	await expect(card.getByLabel('Decide').getByLabel(NOTE)).toContainText('This brings back Start P-2 with P-1, which was taken out earlier.');
	await fits(page);
	card = await open(page, 'r-undoback');
	await expect(card.getByLabel(NOTE)).toContainText('Reverting them all brings back old');
	await expect(card.getByRole('button', { name: 'Revert all 3 together' })).toBeEnabled();
	await fits(page);
	card = await open(page, 'r-undomany');
	await expect(card.getByLabel(NOTE)).toContainText('begin with Add a low level alarm, then look here again.');
	await expect(card.getByRole('button', { name: /^Revert (all|with)/ })).toHaveCount(0);
	await fits(page);
});

test('of two old values of one name, one can be ticked', async ({ page }) => {
	const v = { kind: 'lost-type', what: 'tag', name: 'LevelSP', now: '62' };
	fake.state.revertedAnswer = { units: {}, reverted: { 'lift-station': { values: [{ ...v, was: '61.5', tick: 't1', before: 'Whole numbers' }, { ...v, was: '70', tick: 't2', before: 'Out with it' }] } } };
	const card = await open(page, 'r-revlost'), box = (b: string) => card.getByRole('checkbox', { name: `Put the old value of LevelSP before “${b}” back` });
	await expect(box('Whole numbers')).not.toBeChecked();
	await expect(box('Out with it')).not.toBeChecked();
	await box('Whole numbers').check();
	await box('Out with it').check();
	await expect(box('Whole numbers')).not.toBeChecked();
	await fits(page);
});
