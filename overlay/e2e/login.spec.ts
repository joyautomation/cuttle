import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18082, 18102); });
test.afterAll(() => fake.close());

test('login: a wrong token is refused in words, the right one goes to next', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/login?next=/_cuttle/%23/requests/r-20261209-0007');
	const box = page.getByLabel('Access token');
	await expect(box).toHaveAttribute('type', 'password');
	await box.fill('nope');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByRole('alert')).toContainText('not accepted');
	await box.fill('good');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page).toHaveURL(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	expect(page.url()).not.toContain('good');
	expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
});

test('login ignores a next that leaves the site', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/login?next=//evil.test/x');
	await page.getByLabel('Access token').fill('good');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page).toHaveURL(fake.front + '/_cuttle/');
});

test('the token field is emptied after a refusal, and nothing is stored', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/login');
	const box = page.getByLabel('Access token');
	await box.fill('nope');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByRole('alert')).toContainText('not accepted');
	await expect(box).toHaveValue('');
	expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
	expect(page.url()).not.toContain('nope');
});

test('a 429 disables Sign in for Retry-After seconds', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/login');
	await page.getByLabel('Access token').fill('slow');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page.getByRole('alert')).toContainText('Too many');
	await page.getByLabel('Access token').fill('good');
	await expect(page.getByRole('button', { name: /Wait \d s/ })).toBeDisabled();
	await expect(page.getByRole('button', { name: 'Sign in' })).toBeEnabled({ timeout: 4000 });
});

// A unit's port sends a person here to sign in, and they go back to it.
test('sent here by a unit: after signing in, back to that page on the unit', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	let signedIn = false;
	await page.route('**/_cuttle/api/instance', (r) => signedIn
		? r.fulfill({ json: { instance: 'i', runners: [], units: [{ unit: 'lift', url: fake.unit, commit: '', tree: '', healthy: true, port: 1 }] } })
		: r.fulfill({ status: 401, json: { error: { code: 'unauthenticated', message: 'no session' } } }));
	const at = (path: string, unit = 'lift') => `${fake.front}/_cuttle/login?` + new URLSearchParams({ unit, path });
	await page.goto(at('/?from=link'));
	await expect(page.getByText('Sign in to use lift.')).toBeVisible();
	for (const c of [page.getByLabel('Access token'), page.getByRole('button', { name: 'Sign in' })]) expect((await c.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await page.getByLabel('Access token').fill('good');
	signedIn = true;
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page).toHaveURL(fake.unit + '/?from=link');
	// Signed in already: a link, never a redirect, so nothing can loop.
	await page.goto(at('//evil.test/x'));
	const back = page.getByRole('link', { name: 'Open lift' });
	await expect(back).toHaveAttribute('href', fake.unit + '/');
	expect((await back.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	await page.addStyleTag({ content: '.go { font-size: 10px !important; }' }); // a device with smaller type
	expect((await back.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
	// A unit Cuttle doesn't have goes to Cuttle's home.
	await page.goto(at('/x', 'http://evil.test'));
	await page.getByLabel('Access token').fill('good');
	await page.getByRole('button', { name: 'Sign in' }).click();
	await expect(page).toHaveURL(fake.front + '/_cuttle/');
});
