import { expect, test, type Page } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A browser holds six HTTP/1.1 connections to a host for all its tabs, and a live stream takes one while it is
// open. Headless Chrome calls every page visible, so the tabs behind are told they are hidden; the connections
// and the streams are real.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18098, 18118); });
test.afterEach(() => fake.close());

const see = (page: Page, v: 'visible' | 'hidden') => page.evaluate((v) => {
	Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v });
	document.dispatchEvent(new Event('visibilitychange'));
}, v);

test('eight tabs: the one in front still loads and approves, and a tab shown again reads its card anew, on a phone', async ({ context }) => {
	test.setTimeout(60_000);
	const card = fake.front + '/_cuttle/#/requests/r-20261209-0007';
	const tabs: Page[] = [];
	for (let n = 0; n < 8; n++) {
		if (tabs.length) await see(tabs.at(-1)!, 'hidden');
		const page = await context.newPage();
		await page.setViewportSize({ width: 390, height: 844 });
		await page.goto(card, { timeout: 8000 });
		await expect(page.locator('article.card h2'), `tab ${n + 1}`).toBeVisible({ timeout: 8000 });
		tabs.push(page);
	}
	const [first, last] = [tabs[0], tabs[7]];
	await last.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect.poll(() => fake.state.decisions.length, { timeout: 5000 }).toBe(1);

	// The fake's approve changes nothing by itself; no stream tells of this, so only a new read can.
	fake.details['r-20261209-0007'].state = 'approved';
	// Behind, the first tab still shows the card as it was. Shown, it reads it again and keeps what was typed.
	await expect(first.locator('article.card .meta').first()).toContainText('review');
	await see(last, 'hidden');
	// The instance's answer (the ahead notice, the units' health) is read again too.
	const instance = first.waitForRequest('**/_cuttle/api/instance', { timeout: 5000 });
	await see(first, 'visible');
	await instance;
	await expect(first.locator('article.card .meta').first()).toContainText('approved', { timeout: 5000 });
	await expect(first.getByRole('alert')).toHaveCount(0);
	expect(await first.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a card shown again takes no action until it is read, and keeps half-typed text', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await page.getByPlaceholder('Comment: another round').fill('half a sentence');
	await see(page, 'hidden');
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	await page.route('**/_cuttle/api/requests/r-20261209-0007', async (route) => { await answered; await route.continue(); });
	await see(page, 'visible');
	await expect(approve).toBeDisabled();
	await expect(page.getByRole('button', { name: 'Comment' })).toBeDisabled();
	await expect(page.getByText('Not read again since this tab was shown.')).toBeVisible();
	await expect(page.getByPlaceholder('Comment: another round')).toBeEditable();
	await expect(page.getByText('Cannot reach Cuttle')).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	answer();
	await expect(approve).toBeEnabled();
	await expect(page.getByText('Not read again since this tab was shown.')).toHaveCount(0);
	await expect(page.getByPlaceholder('Comment: another round')).toHaveValue('half a sentence');
});

const one = '**/_cuttle/api/requests/r-20261209-0007';

// A stream that never opens: nothing but the reads that showing the page starts can change the card.
const noStream = (page: Page) => page.route('**/_cuttle/api/stream', () => {});

test('a read that began before the page was shown again does not free the card', async ({ page }) => {
	await noStream(page);
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	let reads = 0; // the first is answered below, a later one never
	await page.route(one, async (route) => { if (reads++) return; await answered; await route.continue(); });
	// A read under way when the page is hidden.
	const asked = page.waitForRequest(one);
	await page.evaluate(() => (location.hash = '#/requests/r-q'));
	await page.evaluate(() => (location.hash = '#/requests/r-20261209-0007'));
	await asked;
	await see(page, 'hidden');
	await see(page, 'visible');
	const got = page.waitForResponse(one);
	answer();
	await got;
	await page.waitForTimeout(1500); // whatever the old answer does is done, past the card's one-second guard
	expect(await page.getByRole('button', { name: 'Approve', exact: true, disabled: false }).count()).toBe(0);
});

test('a read that fails after the page is shown again is asked again', async ({ page }) => {
	await noStream(page);
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await see(page, 'hidden');
	let reads = 0;
	await page.route(one, (route) => (reads++ === 0 ? route.abort() : route.continue()));
	await see(page, 'visible');
	await expect(page.getByRole('alert')).toHaveText('Cannot reach Cuttle');
	await expect(approve).toBeDisabled();
	await expect(approve).toBeEnabled({ timeout: 8000 });
	await expect(page.getByRole('alert')).toHaveCount(0);
});

test('a request the list does not hold is read again too', async ({ page }) => {
	await noStream(page);
	fake.state.listed = (id: string) => id !== 'r-20261209-0007';
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await see(page, 'hidden');
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	await page.route(one, async (route) => { await answered; await route.continue(); });
	await see(page, 'visible');
	await expect(approve).toBeDisabled();
	answer();
	await expect(approve).toBeEnabled({ timeout: 5000 });
});

test('a read the server refuses is not asked again and again', async ({ page }) => {
	await noStream(page);
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeEnabled();
	await see(page, 'hidden');
	let reads = 0;
	await page.route(one, (route) => { reads++; return route.fulfill({ status: 404, contentType: 'application/json', body: '{"error":{"code":"not_found","message":"no such request"}}' }); });
	await see(page, 'visible');
	await expect(page.getByRole('alert')).toHaveText('no such request');
	const asked = reads;
	await page.waitForTimeout(4000);
	expect(reads).toBe(asked);
});

test('a unit page with the list and the logic open holds one stream', async ({ page }) => {
	let streams = 0;
	page.on('request', (r) => { if (r.url().endsWith('/_cuttle/api/stream')) streams++; });
	await page.goto(fake.unit + '/');
	await page.getByRole('button', { name: 'Requests' }).click();
	await expect(page.getByRole('region', { name: 'Requests' })).toContainText('Pump trip draft');
	await page.getByRole('button', { name: 'Show logic' }).click();
	await page.waitForTimeout(1500);
	expect(streams).toBe(1);
});

test('signed out while hidden: showing the tab leads to the sign-in, on a phone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeEnabled();
	await see(page, 'hidden');
	await page.route('**/_cuttle/api/**', (route) => route.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"unauthenticated","message":"no session"}}' }));
	await see(page, 'visible');
	// Each read that is refused starts the same navigation again, which aborts the one before: poll the address.
	await expect(page).toHaveURL(/\/_cuttle\/login\?next=.*r-20261209-0007/, { timeout: 5000 });
});

test('a stream refused while the API answers does not hold the card', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await see(page, 'hidden');
	await page.route('**/_cuttle/api/stream', (route) => route.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"busy","message":"too many streams"}}' }));
	await see(page, 'visible');
	await expect(approve).toBeEnabled({ timeout: 3000 });
	await approve.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
});

test('when the stream is back, the card and the instance are read once more', async ({ page }) => {
	// Not in the list: for a listed request a changed row would read the card anyway.
	fake.state.listed = (id: string) => id !== 'r-20261209-0007';
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const meta = page.locator('article.card .meta').first();
	await expect(meta).toContainText('review');
	await see(page, 'hidden');
	let open = () => {};
	const opened = new Promise<void>((r) => (open = r));
	await page.route('**/_cuttle/api/stream', async (route) => { await opened; await route.continue(); });
	let instances = 0;
	page.on('request', (r) => { if (r.url().endsWith('/_cuttle/api/instance')) instances++; });
	await see(page, 'visible');
	await expect.poll(() => instances).toBe(1);
	await page.waitForTimeout(800);
	// A change that no stream tells of, after the first reads.
	fake.details['r-20261209-0007'].state = 'approved';
	await page.waitForTimeout(300);
	await expect(meta).toContainText('review');
	open();
	await expect(meta).toContainText('approved', { timeout: 5000 });
	await expect.poll(() => instances).toBe(2);
});

test('an instance read that fails after the page is shown again is asked again', async ({ page }) => {
	await noStream(page);
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.getByRole('navigation')).toContainText('Pump trip draft');
	await see(page, 'hidden');
	let reads = 0;
	await page.route('**/_cuttle/api/instance', (route) => (reads++ === 0 ? route.abort() : route.continue()));
	await see(page, 'visible');
	await expect.poll(() => reads, { timeout: 6000 }).toBe(2);
	await page.waitForTimeout(3500);
	expect(reads).toBe(2);
});

test('the line that says the card is not read again moves no button, and is on the screen, on a phone', async ({ page }) => {
	await noStream(page); // the fake's stream adds lines to the card by itself
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await approve.scrollIntoViewIfNeeded();
	await see(page, 'hidden');
	await page.route(one, () => {});
	await see(page, 'visible');
	const top = () => approve.evaluate((e) => e.getBoundingClientRect().top + window.scrollY);
	const before = await top();
	const line = page.getByText('Not read again since this tab was shown.');
	await expect(line).toBeVisible();
	await expect(line).toBeInViewport();
	expect(await top()).toBe(before);
	// And with the card read from its top.
	await page.evaluate(() => window.scrollTo(0, 0));
	await expect(line).toBeInViewport();
});

// Every button that changes something, by a request that shows it. `step` opens a second step.
const actions: [string, string | undefined, string[]][] = [
	['r-20261209-0007', undefined, ['Approve', 'Comment', 'Reject']],
	['r-q', undefined, ['Use all proposals', 'Send answers']],
	['r-applied', undefined, ['Revert this change']],
	['r-ci', undefined, ['Stop waiting for CI']],
	['r-push', undefined, ['Stop the push']],
	['r-wordswait', undefined, ['Pick up', 'Drop the pickup']],
	['r-gating', undefined, ['Withdraw']],
	['r-override', undefined, ['Approve although checks failed']],
	['r-override', 'Approve although checks failed', ['Approve anyway']],
	['r-now', undefined, ['Apply now, push later']],
	['r-now', 'Apply now, push later', ['Apply now']],
	['r-ahead', undefined, ['Try again']],
	['r-ahead', 'Try again', ['Put it on the plant']],
];

test('every button that changes something is held after a show, and comes back', async ({ page }) => {
	test.setTimeout(90_000);
	await noStream(page);
	for (const [id, step, names] of actions) {
		await test.step(`${id} ${step ?? ''}`, async () => {
			await page.unroute(`**/_cuttle/api/requests/${id}`);
			await page.goto(`${fake.front}/_cuttle/?${id}${step ? 'b' : ''}#/requests/${id}`);
			const card = page.locator('article.card');
			await expect(card.locator('h2')).toBeVisible();
			// What needs text to be offered gets some.
			for (const box of await card.locator('textarea').all()) await box.fill('x');
			if (step) await card.getByRole('button', { name: step, exact: true }).click();
			const buttons = names.map((name) => card.getByRole('button', { name, exact: true }));
			for (const b of buttons) await expect(b).toBeEnabled();
			await see(page, 'hidden');
			let answer = () => {};
			const answered = new Promise<void>((r) => (answer = r));
			await page.route(`**/_cuttle/api/requests/${id}`, async (route) => { await answered; await route.continue(); });
			await see(page, 'visible');
			for (const b of buttons) await expect(b).toBeDisabled();
			answer();
			for (const b of buttons) await expect(b).toBeEnabled();
		});
	}
});

// Fill the browser's connections to the front: with the page's stream, six. free() gives one back.
const useUp = (page: Page) => page.evaluate(async () => {
	const held: AbortController[] = [];
	for (let n = 0; n < 5; n++) {
		const ac = new AbortController();
		held.push(ac);
		await fetch('/_cuttle/api/stream', { signal: ac.signal, credentials: 'include' }); // answers, and stays open
	}
	(window as unknown as { free: () => void }).free = () => held.pop()?.abort();
});
const free = (page: Page) => page.evaluate(() => (window as unknown as { free: () => void }).free());

test('an Approve that gets no answer is given up and never sent, and the card reads the request before offering it again, on a phone', async ({ page }) => {
	await page.clock.install();
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await page.getByPlaceholder('Comment: another round').fill('half a sentence');
	await useUp(page);
	await approve.click();
	await expect(approve).toBeDisabled();
	await page.clock.runFor(14_000);
	await expect(page.getByRole('alert')).toHaveCount(0);
	await page.clock.runFor(2_000);
	await expect(page.getByRole('alert')).toContainText('No answer from Cuttle: this may or may not have reached it.');
	await expect(page.getByRole('alert')).toContainText('not read again yet');
	// On the screen wherever the card is read from, and what is under it can be scrolled clear.
	const said = page.getByRole('alert');
	await expect(said).toBeInViewport();
	await page.evaluate(() => window.scrollTo(0, 0));
	await expect(said).toBeInViewport();
	await page.evaluate(() => window.scrollTo(0, document.body.scrollHeight));
	const reject = await page.getByRole('button', { name: 'Reject' }).boundingBox();
	expect(reject!.y + reject!.height).toBeLessThanOrEqual((await said.boundingBox())!.y);
	// Not read yet, so not offered.
	await expect(approve).toBeDisabled();
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	await free(page);
	await expect(approve).toBeEnabled();
	await page.waitForTimeout(1000); // the freed connection has carried what was waiting
	expect(fake.state.decisions).toEqual([]);
	await expect(page.getByPlaceholder('Comment: another round')).toHaveValue('half a sentence');
	await expect(page.getByRole('alert')).toContainText('No answer from Cuttle');
	await expect(page.getByRole('alert')).not.toContainText('not read again yet');
	// A tap on the line reaches nothing under it: Approve is brought under its middle first.
	const at = (await page.getByRole('alert').boundingBox())!, under = (await approve.boundingBox())!;
	await page.evaluate((by) => window.scrollBy(0, by), under.y + under.height / 2 - (at.y + at.height / 2));
	const [b, line] = [(await approve.boundingBox())!, (await page.getByRole('alert').boundingBox())!];
	const tap = { x: b.x + b.width / 2, y: b.y + b.height / 2 };
	expect(tap.y > line.y && tap.y < line.y + line.height && tap.x > line.x && tap.x < line.x + line.width).toBe(true);
	await page.mouse.click(tap.x, tap.y);
	await page.waitForTimeout(500);
	expect(fake.state.decisions).toEqual([]);
	// The person's own second try goes, and takes the old line with it.
	await approve.click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	await expect(page.getByRole('alert')).toHaveCount(0);
});

test('no answer to an action on a card that was left is said in the list and on the card, until dismissed, on a phone', async ({ page }) => {
	await page.clock.install();
	await page.setViewportSize({ width: 390, height: 844 });
	const card = '#/requests/r-20261209-0007';
	await page.goto(fake.front + '/_cuttle/' + card);
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await useUp(page);
	await approve.click();
	await page.evaluate(() => (location.hash = '#/'));
	const note = page.getByRole('navigation').getByText('no answer to your last action');
	await expect(note).toHaveCount(0);
	await page.clock.runFor(16_000);
	await expect(note).toHaveCount(1);
	await free(page);
	await page.evaluate((c) => (location.hash = c), card);
	await expect(page.getByRole('alert')).toContainText('may or may not have reached it');
	const dismiss = page.getByRole('button', { name: 'Dismiss' });
	const size = (await dismiss.boundingBox())!;
	expect(Math.min(size.width, size.height)).toBeGreaterThanOrEqual(44);
	await dismiss.click();
	await expect(page.getByRole('alert')).toHaveCount(0);
	await page.evaluate(() => (location.hash = '#/'));
	await expect(note).toHaveCount(0);
	expect(fake.state.decisions).toEqual([]);
});

test('a double tap on Dismiss sends nothing, and the buttons come back, on a phone', async ({ page }) => {
	await page.clock.install();
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await useUp(page);
	await approve.click();
	await page.clock.runFor(16_000);
	await free(page);
	await expect(page.getByRole('alert')).not.toContainText('not read again yet');
	await expect(approve).toBeEnabled();
	// Approve is brought under Dismiss: the second tap lands where the line was.
	const dismiss = page.getByRole('button', { name: 'Dismiss' });
	const d = (await dismiss.boundingBox())!, a = (await approve.boundingBox())!;
	await page.evaluate((by) => window.scrollBy(0, by), a.y + a.height / 2 - (d.y + d.height / 2));
	const [x, b] = [(await dismiss.boundingBox())!, (await approve.boundingBox())!];
	const tap = { x: x.x + x.width / 2, y: x.y + x.height / 2 };
	expect(tap.x > b.x && tap.x < b.x + b.width && tap.y > b.y && tap.y < b.y + b.height).toBe(true);
	await page.mouse.dblclick(tap.x, tap.y);
	await expect(page.getByRole('alert')).toHaveCount(0);
	await page.clock.runFor(1_000);
	await expect(approve).toBeEnabled();
	await page.waitForTimeout(500);
	expect(fake.state.decisions).toEqual([]);
});

test('back on a card before its waiting call is given up, the line comes and the card reads the request again', async ({ page }) => {
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	await page.route('**/approve', () => {}); // never answered
	await approve.click();
	await page.evaluate(() => (location.hash = '#/'));
	await page.evaluate(() => (location.hash = '#/requests/r-20261209-0007'));
	await expect(approve).toBeEnabled();
	await page.route(one, () => {});
	await page.clock.runFor(16_000);
	await expect(page.getByRole('alert')).toContainText('not read again yet');
	await expect(approve).toBeDisabled();
});

test('an action answered after its card was left leaves no note', async ({ page }) => {
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	let answer = () => {};
	const answered = new Promise<void>((r) => (answer = r));
	await page.route('**/approve', async (route) => { await answered; await route.continue(); });
	await approve.click();
	await page.evaluate(() => (location.hash = '#/'));
	answer();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	await page.clock.runFor(20_000);
	await expect(page.getByRole('navigation')).toContainText('Pump trip draft');
	await expect(page.getByText('no answer to your last action')).toHaveCount(0);
});

test('a list read that is refused after no answer frees the new-request form', async ({ page }) => {
	await page.clock.install();
	await page.goto(fake.unit + '/');
	await page.getByRole('button', { name: 'Request', exact: false }).last().click();
	await page.getByRole('textbox', { name: 'Request text' }).fill('make it faster');
	await page.route('**/_cuttle/api/requests', (route) => {
		if (route.request().method() === 'POST') return; // never answered
		if (route.request().method() !== 'GET') return route.continue();
		return route.fulfill({ status: 401, contentType: 'application/json', headers: { 'access-control-allow-origin': fake.unit, 'access-control-allow-credentials': 'true' }, body: '{"error":{"code":"unauthenticated","message":"no session"}}' });
	});
	const send = page.locator('form.composer button[type="submit"]');
	await send.click();
	await page.clock.runFor(16_000);
	await expect(send).toBeEnabled();
	await expect(page.getByRole('alert').filter({ hasText: 'signed out' })).toBeVisible();
});

test('a revert that gets no answer says where a filed one is', async ({ page }) => {
	Object.assign(fake.details['r-20261209-0007'], { state: 'applied', merge: 'm'.repeat(40) });
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const revert = page.getByRole('button', { name: 'Revert this change' });
	await expect(revert).toBeEnabled();
	await useUp(page);
	await revert.click();
	await page.clock.runFor(16_000);
	await expect(page.getByRole('alert')).toContainText('A revert that was filed is in the list.');
	await expect(revert).toBeDisabled();
	await free(page);
	await expect(revert).toBeEnabled();
	expect(fake.state.decisions).toEqual([]);
});

test('a new request that gets no answer keeps its text, and Send comes back only with the list', async ({ page }) => {
	await page.clock.install();
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.unit + '/');
	await page.getByRole('button', { name: 'Request', exact: false }).last().click();
	const text = page.getByRole('textbox', { name: 'Request text' });
	await text.fill('make it faster');
	// From the unit's page the calls go to the front: fill the front's connections from here.
	await page.evaluate(async (front) => {
		const held: AbortController[] = [];
		for (let n = 0; n < 6; n++) {
			const ac = new AbortController();
			held.push(ac);
			await fetch(front + '/_cuttle/api/stream', { signal: ac.signal, credentials: 'include' });
		}
		(window as unknown as { free: () => void }).free = () => held.pop()?.abort();
	}, fake.front);
	const send = page.locator('form.composer button[type="submit"]');
	await send.click();
	await page.clock.runFor(16_000);
	await expect(page.getByRole('alert')).toContainText('may or may not have been sent');
	await expect(send).toBeDisabled();
	await expect(send).toHaveText('Reading the list…');
	await free(page);
	await expect(send).toBeEnabled();
	await expect(send).toHaveText('Send request');
	// The form covers the list, so it shows the newest of it itself, above Send.
	const newest = page.locator('form.composer .newest');
	await expect(newest.locator('li')).toHaveCount(3);
	await expect(newest).toContainText('Pump trip draft');
	await expect(newest).toBeInViewport();
	await expect(send).toBeInViewport();
	expect((await newest.boundingBox())!.y).toBeLessThan((await send.boundingBox())!.y);
	await page.waitForTimeout(1000);
	expect(fake.state.created).toEqual([]);
	await expect(text).toHaveValue('make it faster');
});

test('Send is not offered while the list cannot be read', async ({ page }) => {
	await page.clock.install();
	await page.goto(fake.unit + '/');
	await page.getByRole('button', { name: 'Request', exact: false }).last().click();
	await page.getByRole('textbox', { name: 'Request text' }).fill('make it faster');
	let reads = 0;
	await page.route('**/_cuttle/api/requests', (route) => {
		if (route.request().method() === 'POST') return; // never answered
		if (route.request().method() !== 'GET') return route.continue();
		return reads++ === 0 ? route.abort() : route.continue();
	});
	const send = page.locator('form.composer button[type="submit"]');
	await send.click();
	await page.clock.runFor(16_000);
	await expect.poll(() => reads).toBe(1);
	await expect(send).toBeDisabled();
	await page.clock.runFor(3_500);
	await expect(send).toBeEnabled();
	expect(reads).toBe(2);
});
