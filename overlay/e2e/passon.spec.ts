import { expect, test, type Page } from '@playwright/test';
import { readFileSync } from 'node:fs';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The pages of an instance that passes requests on to the builder.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18197, 18217); });
test.afterEach(() => fake.close());
const list = JSON.parse(readFileSync(new URL('../../internal/api/testdata/list_builder.json', import.meta.url), 'utf8'));
const gone = { status: 503, code: 'no_builder', message: "The builder can't be reached, so nothing was sent. What you typed stays in this page only: send it again later" };
type No = { status: number; code: string; message: string };
const state: { list: object | No; create: object | No; lists: number; bodies: string[] } = { list, create: {}, lists: 0, bodies: [] };

async function open(page: Page, url: string) {
	Object.assign(state, { list, create: { id: 'r-20261231-0009' }, lists: 0, bodies: [] });
	const cors = { 'access-control-allow-origin': fake.unit, 'access-control-allow-credentials': 'true', 'access-control-allow-headers': 'X-Cuttle-Req, Content-Type' };
	await page.setViewportSize({ width: 390, height: 844 });
	await page.route('**/_cuttle/api/instance', (r) => r.fulfill({ json: { instance: 'plc-2', runners: [], units: [], follows: { builder: 'plc-1', number: 42, made: '2026-12-09T18:10:00Z', commit: '5d0f3c2a9e1b7c4d', requests: true } } }));
	await page.route('**/_cuttle/api/requests*', (r) => {
		if (r.request().method() === 'OPTIONS') return r.fulfill({ status: 204, headers: cors });
		const post = r.request().method() === 'POST', a = (post ? state.create : state.list) as No;
		if (post) state.bodies.push(r.request().postDataBuffer()!.toString()); else state.lists++;
		return r.fulfill(a.code ? { status: a.status, headers: cors, json: { error: { code: a.code, message: a.message } } } : { status: post ? 201 : 200, headers: cors, json: a });
	});
	await page.goto(url);
}
const narrow = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

test('the front lists what was filed here, and links to the builder by its host', async ({ page }) => {
	await open(page, fake.front + '/_cuttle/');
	await expect(page.getByText('on the builder, cuttle.example. These were filed here:')).toBeVisible();
	const row = page.getByRole('link', { name: /Show the run hours/ });
	await expect(row).toHaveAttribute('href', 'https://cuttle.example/_cuttle/#/requests/r-20261231-0004');
	await expect(row).toContainText('waits for a pool runner, or for a person on the builder');
	await expect(row).not.toContainText('round');
	await narrow(page);
});

test('without an address that other machines can open there is no link', async ({ page }) => {
	await open(page, fake.front + '/_cuttle/');
	for (const front of [undefined, 'javascript:alert(1)']) {
		state.list = { ...list, builder: { front } };
		await page.reload();
		await expect(page.getByText('Requests are read and approved on the builder. These')).toBeVisible();
		await expect(page.getByText('Show the run hours')).toBeVisible();
		await expect(page.getByRole('link', { name: /Show the run hours/ })).toHaveCount(0);
	}
});

test('a request is sent from the front, and the list is shown', async ({ page }) => {
	await open(page, fake.front + '/_cuttle/');
	await page.getByRole('link', { name: 'Request', exact: true }).click();
	await page.getByLabel('Request text').fill('Show the hours');
	state.create = { id: 'r-20261231-0009', before: true };
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText('This is request r-20261231-0009, which was sent a moment ago.')).toBeVisible();
	await expect(page.getByText('These were filed here')).toBeVisible();
	expect(state.bodies).toHaveLength(1);
	expect(state.bodies[0]).toContain('Show the hours');
});

test('the builder is gone: the text and the files stay, and go out when it is back', async ({ page }) => {
	await open(page, fake.front + '/_cuttle/#/new');
	await page.getByLabel('Request text').fill('Show the hours');
	await page.locator('input[type=file]').setInputFiles({ name: 'hours.csv', mimeType: 'text/csv', buffer: Buffer.from('1,2') });
	state.create = gone; state.list = gone;
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText(gone.message, { exact: true })).toBeVisible();
	await expect(page.getByLabel('Request text')).toHaveValue('Show the hours');
	await expect(page.getByText('hours.csv')).toBeVisible();
	await page.goto(fake.front + '/_cuttle/#/');
	await page.goto(fake.front + '/_cuttle/#/new'); // back and forth in the page
	await expect(page.getByLabel('Request text')).toHaveValue('Show the hours');
	await narrow(page);
	state.create = { id: 'r-20261231-0009' }; state.list = list;
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText('Request r-20261231-0009 is on the builder.')).toBeVisible();
	expect(state.bodies[1]).toContain('hours.csv');
});

test('no answer: the newest are shown before it can be sent again', async ({ page }) => {
	await open(page, fake.front + '/_cuttle/#/new');
	await page.getByLabel('Request text').fill('Show the hours');
	state.create = { status: 504, code: 'no_answer', message: 'x' };
	const why = "The builder can't be reached, so its answer to requests from here can't be shown";
	state.list = { ...gone, message: why };
	await page.getByRole('button', { name: 'Send request' }).click();
	const form = page.locator('form'), told = form.getByText(why, { exact: true });
	await expect(form.getByText('may or may not have been sent')).toBeVisible();
	await expect(told).toBeVisible();
	await expect(form.getByRole('button', { name: 'Reading the list…' })).toBeDisabled();
	const had = state.lists;
	await expect.poll(() => state.lists, { timeout: 10_000 }).toBeGreaterThan(had);
	await expect(told).toHaveCount(1);
	await narrow(page);
	state.list = { ...list, requests: [...list.requests, { ...list.requests[0], id: 'r-20261231-0008', title: 'pump\u202Egnp.exe', state: 'approved-by-the-owner' }] };
	await expect(form.getByText('pumpgnp.exe · Unknown state')).toBeVisible();
	await expect(told).toHaveCount(0);
	await expect(form.getByText('may or may not have been sent')).toBeVisible();
	await expect(page.getByText('Newest requests', { exact: true })).toBeVisible();
	await expect(page.getByRole('status').getByText('Show the run hours')).toBeVisible();
	await expect(page.getByLabel('Request text')).toHaveValue('Show the hours');
});

test('a unit page sends and lists too', async ({ page }) => {
	await open(page, fake.unit + '/pumps');
	await page.getByRole('button', { name: 'Request', exact: true }).click();
	await page.getByLabel('Request text').fill('Show the hours');
	state.create = gone;
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText(gone.message, { exact: true })).toBeVisible();
	state.create = { id: 'r-20261231-0009' };
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText('Request r-20261231-0009 sent')).toBeVisible();
	await page.getByRole('button', { name: 'Requests', exact: true }).click();
	const panel = page.getByLabel('Requests', { exact: true });
	await expect(panel).toContainText('Filed on this instance. They are read and approved on the builder, cuttle.example');
	await expect(panel.getByRole('link', { name: 'Show the run hours' })).toHaveAttribute('href', 'https://cuttle.example/_cuttle/#/requests/r-20261231-0004');
	await expect(panel).not.toContainText('$');
	await narrow(page);
	state.list = { status: 409, code: 'not_taken', message: 'The builder takes no request from this instance: why' };
	await page.reload();
	await page.getByRole('button', { name: 'Requests', exact: true }).click();
	await expect(panel).toContainText('from this instance: why');
	await expect(panel).toContainText('Not known');
});

test('a token that is only for reports: the page is as it was before, and a form that is open stays', async ({ page }) => {
	const no = { status: 409, code: 'no_right', message: "Requests are made and approved on the builder: this instance's token is only for reports" };
	await open(page, fake.front + '/_cuttle/');
	await page.getByRole('link', { name: 'Request', exact: true }).click();
	const text = page.getByRole('textbox').first();
	await text.fill('A longer run');
	const had = state.lists;
	state.list = no; state.create = no;
	await expect.poll(() => state.lists, { timeout: 25_000 }).toBeGreaterThan(had);
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByText('token is only for reports')).toBeVisible();
	await expect(text).toHaveValue('A longer run');
	await page.reload();
	await page.goto(fake.front + '/_cuttle/#/');
	await expect(page.getByText('Requests are made and approved on the builder.', { exact: true })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Request', exact: true })).toHaveCount(0);
	await expect(page.getByRole('link', { name: /Show the run hours/ })).toHaveCount(0);
	await expect(page.getByRole('alert')).toHaveCount(0);
	await narrow(page);
});
