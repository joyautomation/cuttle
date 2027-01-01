import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A change that goes from one instance to the next: what the card says before the approval, on the way, and at a stop.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18095, 18115); });
test.afterEach(() => fake.close());
type Page = import('@playwright/test').Page;
const open = async (page: Page, id: string) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/' + id);
	return page.locator('article.card');
};
const PLAN = 'How it goes to the instances', WAY = 'From one instance to the next';
const fits = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
const shot = async (page: Page, label: string, name: string) => { if (process.env.SHOTS) await page.getByLabel(label, { exact: true }).screenshot({ path: `${process.env.SHOTS}/${name}.png` }); };

test('before the approval: the order, and the command for one without a token', async ({ page }) => {
	const card = await open(page, 'r-plan-order'), plan = card.getByLabel(PLAN);
	await expect(plan.getByRole('listitem')).toHaveText([/^dev-1 \(the builder\)/, /^plc-2 changes booster and intake/, /^plc-3 changes tank/, /^plc-4 has nothing to change/]);
	await expect(plan).toContainText('The change will stop at plc-2: it has no token');
	await expect(plan.locator('pre')).toHaveText("cuttle instance-token add --state <the builder's state folder> --name plc-2 --out plc-2.token");
	await expect(plan).toContainText("plc-3 isn't heard from now.");
	await fits(page); await shot(page, PLAN, 'plan');
	await card.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body)).not.toHaveProperty('by_hand');
});

test('a revert names the commits by hand, and its approval names the newest', async ({ page }) => {
	const card = await open(page, 'r-plan-revert'), plan = card.getByLabel(PLAN);
	await expect(plan).toContainText('Somebody put 5 commits of their own on main');
	await expect(plan).toContainText('9a8b7c6d Raise the high level limit, by Ana');
	await expect(plan).toContainText('And 3 more.');
	await expect(plan).toContainText('So it also changes plc-3, which never got r-20261212-0003.');
	await fits(page); await shot(page, PLAN, 'revert');
	await card.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body).by_hand).toBe('9a8b7c6d5e4f30211234567890abcdef12345678');
});

test('on its way it can be stopped', async ({ page }) => {
	const card = await open(page, 'r-rolling'), way = card.getByLabel(WAY);
	await expect(way).toContainText('on its way to the next.');
	await fits(page); await shot(page, WAY, 'rolling');
	await way.getByRole('button', { name: 'Stop here' }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(fake.state.decisions[0].action).toBe('rollout');
	expect(JSON.parse(fake.state.decisions[0].body)).toMatchObject({ do: 'stop', seen: '1-0' });
});

test('stopped by hand it says who got it, and asks before it goes on', async ({ page }) => {
	const card = await open(page, 'r-stopped'), way = card.getByLabel(WAY);
	await expect(way).toContainText('admin stopped it.');
	await expect(way).toContainText('plc-2 was on its way just then, and got the change.');
	await fits(page); await shot(page, WAY, 'stopped');
	await way.getByRole('button', { name: 'Try again' }).click();
	await expect(way.getByRole('alert')).toContainText('Have it go on?');
	expect(fake.state.decisions).toHaveLength(0);
	await way.getByRole('button', { name: 'Back' }).click();
	await expect(way.getByRole('alert')).toHaveCount(0);
	await way.getByRole('button', { name: 'Try again' }).click();
	await way.getByRole('button', { name: 'Try again' }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body)).toMatchObject({ do: 'again' });
});

test('at one that nobody hears it can go on without it, and with a commit above it says why not', async ({ page }) => {
	let card = await open(page, 'r-stopped-silent'), way = card.getByLabel(WAY);
	await way.getByRole('button', { name: 'Go on without plc-2' }).click();
	await expect(way.getByRole('alert')).toContainText('The others get the change without anybody knowing how plc-2 does with it.');
	await fits(page); await shot(page, WAY, 'silent');
	card = await open(page, 'r-stopped-above'); way = card.getByLabel(WAY);
	await expect(way).toContainText("It can't be tried again: somebody put a commit");
	await expect(way.getByRole('button')).toHaveCount(0);
});

test('long names stay on the page', async ({ page }) => {
	const card = await open(page, 'r-planwords');
	await expect(card.getByLabel(PLAN)).toContainText('subject_');
	await fits(page);
});

test('stopped by the approval of its revert, which has none now: it says so and can be tried again', async ({ page }) => {
	const card = await open(page, 'r-stopped-revert'), way = card.getByLabel(WAY);
	await expect(way).toContainText('admin approved r-20261210-0009, which takes this out, so it stopped.');
	await expect(way).toContainText("r-20261210-0009 isn't approved now.");
	await expect(way.getByRole('button', { name: 'Try again' })).toBeVisible();
	await fits(page); await shot(page, WAY, 'stopped-revert');
});

test('a go-ahead that was refused is a stop with its words', async ({ page }) => {
	const card = await open(page, 'r-not-signed'), way = card.getByLabel(WAY);
	await expect(way).toContainText('It stopped before plc-2, as its go-ahead was refused: another builder took over');
	await fits(page); await shot(page, WAY, 'not-signed');
});

test('at the end it names those that nobody heard', async ({ page }) => {
	const card = await open(page, 'r-unheard'), note = card.getByRole('note', { name: 'Not heard at the end' });
	await expect(note).toContainText('plc-3 was not heard at all');
	await fits(page); await shot(page, 'Not heard at the end', 'unheard');
});

test('an instance that a person holds: the card says what ends, and each click names just that', async ({ page }) => {
	const hold = { name: 'plc-2', by: 'Ana', at: '2026-12-10T09:40:00Z', left: '7e6d5c4b3a29180f7e6d5c4b3a29180f7e6d5c4b' };
	let card = await open(page, 'r-held-plan');
	const plan = card.getByLabel(PLAN);
	await expect(plan).toContainText('This ends that, and brings "Add a low level alarm" there too.');
	await expect(plan).toContainText('and stays so: this gives it nothing new');
	await expect(plan.locator('pre')).toHaveText('cuttle instance let-go --state <its state folder> --by <your name>');
	await fits(page); await shot(page, PLAN, 'held-plan');
	await card.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	expect(JSON.parse(fake.state.decisions[0].body).holds).toEqual([hold]);

	card = await open(page, 'r-held');
	const way = card.getByLabel(WAY);
	await expect(way).toContainText('It stopped at plc-2: Ana went back there');
	await way.getByRole('button', { name: 'Try again' }).click();
	await expect(way.getByRole('alert')).toContainText('This ends that, and brings "Add a low level alarm" there too.');
	await fits(page); await shot(page, WAY, 'held');
	await way.getByRole('button', { name: 'Try again' }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(2);
	expect(JSON.parse(fake.state.decisions[1].body)).toMatchObject({ do: 'again', holds: [hold] });

	card = await open(page, 'r-held-end');
	await expect(card).toContainText("plc-4 couldn't read whether somebody holds it. So they don't run this.");
	await fits(page);
});
