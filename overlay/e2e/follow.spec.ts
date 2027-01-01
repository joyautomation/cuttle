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
	await page.route('**/_reef/api/instance', (r) => r.fulfill({ json: { instance: 'plc-2', runners: [], units: [], follows: { ...follows, ...more } } }));
	await page.route('**/_reef/api/requests*', (r) => r.fulfill({ status: 409, json: { error: { code: 'wrong_state', message: NO } } }));
	await page.goto(fake.front + '/_reef/');
	await expect(page.getByText('go-ahead number 42')).toBeVisible();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
}

test('all is well', async ({ page }) => {
	await open(page, {});
	await expect(page.getByText('Requests are made and approved on the builder.')).toBeVisible();
	await expect(page.getByText('No requests yet')).toHaveCount(0);
	await expect(page.locator('.ahead')).toHaveCount(0);
});

test('what is wrong comes first', async ({ page }) => {
	await open(page, { without_server: true, waiting: 'The state folder is from a copy: its files are copies of the ones that were saved. If no other copy of plc-2 runs, confirm it on this machine: reef instance confirm --state /home/plc/a/rather/long/path/to/the/state',
		refused: 'the version ' + follows.commit + " can't be used here", trouble: "the git server doesn't answer" });
	await expect(page.locator('.ahead')).toHaveCount(4);
	await expect(page.locator('.ahead').first()).toContainText('No unit is started. The state folder is from a copy');
});

const A = 'a'.repeat(40), runs = (unit: string) => ({ unit, commit: follows.commit, healthy: true, url: '' });
test('going back and letting go take two clicks each, and name what the page showed', async ({ page }) => {
	const back = { leaves: follows.commit, units: [{ unit: 'tank', to: A }], changes: ['Raise the limit of the tank to 92 percent'] };
	const held = { by: 'admin', at: '2026-12-31T18:00:00Z', left: follows.commit, units: [{ unit: 'tank', to: A }] };
	const sent: string[] = [];
	const lost = { unit: 'tank', action: 'restart', ok: true, error: '', commit: A, at: '2026-12-31T18:00:05Z', lost: { n: 2, at: '2026-12-31T18:00:00Z', lines: [{ kind: 'lost-gone', names: ['HighLevelAlarmDelaySeconds_Setpoint_For_The_North_Tank'] }, { kind: 'lost-type', names: ['LevelSP'] }] } };
	const inst = (more: { held?: object; go_back?: object }) => ({ instance: 'plc-2', runners: [], units: [more.held ? { ...runs('tank'), commit: A, last_apply: lost } : runs('tank'), { ...runs('lift-station'), reads: ['tank'] }], follows: { ...follows, ...more } });
	await open(page, {});
	await expect(page.getByRole('group', { name: 'Go back' })).toHaveCount(0);
	await page.route('**/_reef/api/instance', (r) => r.fulfill({ json: inst({ go_back: back }) }));
	for (const op of ['go-back', 'let-go']) await page.route(`**/_reef/api/instance/${op}`, (r) => { sent.push(`${op} ${r.request().postData()}`); return r.fulfill({ json: inst(op === 'go-back' ? { held } : { go_back: back }) }); });
	await page.reload();
	await page.getByRole('button', { name: /^Go back: leave/ }).click();
	await expect(page.getByText('It leaves: "Raise the limit of the tank to 92 percent".')).toBeVisible();
	await expect(page.getByText('lift-station stays as it is and reads tags of tank.')).toBeVisible();
	await expect(page.getByText('also brings back what you leave')).toBeVisible();
	const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	await fits();
	await page.screenshot({ path: test.info().outputPath('before.png'), fullPage: true });
	expect(sent).toEqual([]);
	await page.getByRole('button', { name: 'Go back now' }).click();
	await expect(page.getByText("THIS MACHINE DOESN'T FOLLOW APPROVED VERSIONS. admin went back")).toBeVisible();
	await expect(page.getByRole('note', { name: "Saved values that tank didn't take over" })).toContainText('2 saved values were not taken over by tank.');
	await fits();
	await page.screenshot({ path: test.info().outputPath('held.png'), fullPage: true });
	await page.getByRole('button', { name: 'Let go' }).click();
	await page.getByRole('button', { name: 'Let go and follow' }).click();
	await expect(page.getByRole('group', { name: 'Go back' })).toBeVisible();
	expect(sent).toEqual([`go-back {"commit":"${follows.commit}"}`, `let-go {"commit":"${follows.commit}"}`]);
});

test('the builder that can\'t build says so first, and one that was promoted who named it', async ({ page }) => {
	await open(page, { cant_build: 'This instance is the builder, by the newest signed go-ahead, and it can\'t build: open /home/plc/keys/a/rather/long/path/to/plc-2: permission denied.', trouble: 'the git server doesn\'t answer' });
	await expect(page.locator('.ahead').first()).toContainText('NOBODY BUILDS NOW');
	await page.unroute('**/_reef/api/instance');
	await page.unroute('**/_reef/api/requests*');
	await page.route('**/_reef/api/instance', (r) => r.fulfill({ json: { instance: 'plc-2', runners: [], units: [], promoted: { by: 'ann', at: '2026-12-31T18:00:00Z', no_ci: true } } }));
	await page.reload();
	await expect(page.getByText('named by ann')).toContainText('It waits for no CI');
	await expect(page.locator('.ahead')).toContainText('No runner is connected, so requests wait');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a page that is open when its instance becomes the builder turns into the builder\'s by itself', async ({ page }) => {
	await open(page, {});
	await expect(page.getByText('Requests are made and approved on the builder.')).toBeVisible();
	await page.evaluate(() => { (window as unknown as { same: boolean }).same = true; });
	await page.unroute('**/_reef/api/requests*'); // the fake's own list
	await page.route('**/_reef/api/instance', (r) => r.fulfill({ json: { instance: 'plc-2', runners: [], units: [runs('tank')], promoted: { by: 'ann', at: '2026-12-31T18:00:00Z', no_ci: true } } }));
	fake.state.cut();
	await expect(page.getByText('named by ann')).toBeVisible({ timeout: 15_000 });
	await expect(page.getByText('Pump trip draft')).toBeVisible();
	await expect(page.getByText('go-ahead number 42')).toHaveCount(0);
	await expect(page.getByText('Requests are made and approved on the builder.')).toHaveCount(0);
	expect(await page.evaluate(() => (window as unknown as { same?: boolean }).same)).toBe(true); // it wasn't loaded again
});

test('a builder that was replaced says so, with no request open', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.route('**/_reef/api/instance', (r) => r.fulfill({ json: { instance: 'plc-1', runners: [], units: [], taken_over: 'plc-2 is the builder now (term 2): this Reef puts nothing on the git server any more. An instance can still obey this one: its own page says which builder it obeys' } }));
	await page.goto(fake.front + '/_reef/');
	await expect(page.locator('.ahead')).toContainText('NO LONGER THE BUILDER. plc-2 is the builder now (term 2)');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});
