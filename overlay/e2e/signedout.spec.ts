import { expect, test } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18083, 18103, { unauth: true }); });
test.afterAll(() => fake.close());

test('an expired session on the front goes to login and comes back to the same card', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page).toHaveURL(/\/_cuttle\/login\?next=/);
	const next = new URL(page.url()).searchParams.get('next');
	expect(next).toBe('/_cuttle/#/requests/r-20261209-0007');
});

test('on a unit page the panel and composer say to sign in at the front, not a raw code', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Requests', exact: true }).click();
	const link = page.getByRole('link', { name: 'Sign in at the front' });
	await expect(link).toHaveAttribute('href', /18083\/_cuttle\/login\?next=/);
	await expect(page.getByText('unauthenticated')).toHaveCount(0);
	await page.keyboard.press('r');
	await page.locator('textarea[aria-label="Request text"]').fill('hello');
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByRole('alert').filter({ hasText: 'signed out' })).toHaveCount(2);
});

test('Show logic on a unit page, signed out: says to sign in, and the text is still there', async ({ page }) => {
	await page.goto(fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await expect(page.locator('.view-lines')).toContainText('IF level', { timeout: 15000 });
	await page.getByLabel('Choose program').selectOption('ladder');
	const note = page.getByRole('status').filter({ hasText: 'Sign in to Cuttle to see the diagram' });
	await expect(note).toBeVisible();
	await expect(note.getByRole('link', { name: 'Sign in at the front' })).toHaveAttribute('href', /18083\/_cuttle\/login\?next=/);
	await expect(page.getByText('Failed to fetch')).toHaveCount(0);
	await expect(page.locator('.view-lines')).toContainText('RUNG seal');
});
