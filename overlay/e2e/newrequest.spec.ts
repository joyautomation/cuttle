import { expect, test, type Page, type Route } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// The front page's own + Request, on a plant with nothing in it and on one that runs.
let fake: Awaited<ReturnType<typeof start>>;
test.beforeEach(async () => { fake = await start(18099, 18119); });
test.afterEach(() => fake.close());

const WORDS = 'A drinking water tank, 5 m high. The town draws from it. Show me the level.';
const PHONE = { width: 390, height: 844 }, DESK = { width: 1280, height: 800 };
const add = (page: Page) => page.getByRole('link', { name: 'Request', exact: true });
const box = (page: Page) => page.getByRole('textbox', { name: 'Request text' });
const fits = async (page: Page, w: number) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(w);

async function empty(page: Page, more: object = {}) {
	const filed: object[] = [];
	await page.route('**/_cuttle/api/instance', (r) => r.fulfill({ json: { instance: 'dev-1', runners: [], units: [], ...more } }));
	await page.route('**/_cuttle/api/requests', (r) => r.request().method() === 'GET' ? r.fulfill({ json: { requests: filed } }) : r.fallback());
	return filed;
}

for (const size of [PHONE, DESK]) test(`an empty plant at ${size.width}: the page says so, and the first request is filed there`, async ({ page }) => {
	await page.setViewportSize(size);
	await empty(page);
	await page.goto(fake.front + '/_cuttle/');
	const note = page.getByRole('note', { name: 'Empty plant' });
	await expect(note).toContainText('This plant is empty. What should it be?');
	await expect(note).toContainText('No unit runs on dev-1 yet.');
	await expect(page.getByText('Pick a request.')).toHaveCount(0);
	await fits(page, size.width);
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/empty-${size.width}.png` });
	expect((await add(page).boundingBox())!.height).toBeGreaterThanOrEqual(44);

	await add(page).click();
	await expect(box(page)).toBeVisible();
	// The front shows no plant: nothing to point at.
	await expect(page.getByRole('button', { name: 'Point at something' })).toHaveCount(0);
	await expect(page.getByTestId('where')).toHaveCount(0);
	const send = page.getByRole('button', { name: 'Send request' });
	await expect(send).toBeDisabled();
	await box(page).fill(WORDS);
	await fits(page, size.width);
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/new-${size.width}.png` });
	await send.click();
	await expect(page).toHaveURL(/#\/requests\/r-test-1$/);
	expect(fake.state.created).toHaveLength(1);
	expect(fake.state.created[0].body).toContain(WORDS);
	expect(fake.state.created[0].body).toContain('{"page":"/"}');
	// The form is done: the next one starts empty.
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(box(page)).toHaveValue('');
});

test('a plant that runs has the button too, and no word of an empty plant', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.getByRole('link', { name: 'lift-station' })).toBeVisible();
	await expect(add(page)).toBeVisible();
	await expect(page.getByRole('note', { name: 'Empty plant' })).toHaveCount(0);
});

test('a unit that could not start is there: the plant is not called empty', async ({ page }) => {
	await empty(page, { start_failed: [{ unit: 'tank', commit: '', request: '', why: '' }] });
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.getByText('No requests yet')).toBeVisible();
	await expect(page.locator('.ahead')).toHaveCount(1);
	await expect(page.getByRole('note', { name: 'Empty plant' })).toHaveCount(0);
});

test('on a phone, going back to the list and to a card keeps what was typed', async ({ page }) => {
	await page.setViewportSize(PHONE);
	await page.goto(fake.front + '/_cuttle/#/new');
	await box(page).fill(WORDS);
	await page.getByRole('link', { name: 'All requests' }).click();
	await expect(box(page)).toBeHidden();
	await page.getByRole('link', { name: 'Pump trip draft' }).first().click();
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(box(page)).toHaveValue(WORDS);
	await page.getByRole('button', { name: 'Close' }).click();
	await expect(add(page)).toBeVisible();
	await expect(box(page)).toBeHidden();
});

test('an answer that comes after the person has moved on does not take them away', async ({ page }) => {
	await empty(page);
	let answer = () => {};
	const held = new Promise<void>((r) => (answer = r));
	await page.route('**/_cuttle/api/requests', async (r) => { if (r.request().method() === 'POST') await held; await r.fallback(); });
	await page.goto(fake.front + '/_cuttle/#/new');
	await box(page).fill(WORDS);
	await page.getByRole('button', { name: 'Send request' }).click();
	await page.goto(fake.front + '/_cuttle/#/');
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(page.getByRole('button', { name: 'Sending…' })).toBeDisabled(); // it can't be sent twice
	await page.goto(fake.front + '/_cuttle/#/');
	answer();
	await expect.poll(() => fake.state.created.length).toBe(1);
	await page.waitForTimeout(300);
	expect(new URL(page.url()).hash).toBe('#/');
});

test('signed out while typing: the text stays, with a link to sign in', async ({ page }) => {
	await empty(page);
	await page.route('**/_cuttle/api/requests', (r) => r.request().method() === 'POST' ? r.fulfill({ status: 401, json: { error: { code: 'unauthenticated', message: 'sign in' } } }) : r.fallback());
	await page.goto(fake.front + '/_cuttle/#/new');
	await box(page).fill(WORDS);
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(page.getByRole('alert')).toContainText('You are signed out.');
	await expect(box(page)).toHaveValue(WORDS);
});

test('an instance that follows the builder offers no request', async ({ page }) => {
	await empty(page, { follows: { builder: 'plc-1', number: 1, made: '2026-12-09T18:10:00Z', commit: 'c'.repeat(40) } });
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(page.getByText('Requests are made and approved on the builder.')).toBeVisible();
	await expect(add(page)).toHaveCount(0);
	await expect(box(page)).toHaveCount(0);
	await expect(page.getByRole('note', { name: 'Empty plant' })).toHaveCount(0);
});

// Every read of the front is refused, as when the session has ended.
async function endSession(page: Page) {
	const no = (r: Route) => r.fulfill({ status: 401, json: { error: { code: 'unauthenticated', message: 'no session' } } });
	await page.route('**/_cuttle/api/**', no);
	return () => page.unroute('**/_cuttle/api/**', no);
}
const flip = (page: Page) => page.evaluate(async () => {
	for (const v of ['hidden', 'visible']) {
		Object.defineProperty(document, 'visibilityState', { value: v, configurable: true });
		document.dispatchEvent(new Event('visibilitychange'));
		await new Promise((r) => setTimeout(r, 50));
	}
});
const over = (page: Page) => page.getByRole('alert').filter({ hasText: 'Your session has ended.' });

for (const how of ['hides and shows the tab', 'opens a card'] as const) test(`the session ends while typing, and the person ${how}: the text stays`, async ({ page }) => {
	await page.setViewportSize(PHONE);
	await page.goto(fake.front + '/_cuttle/#/new');
	await box(page).fill(WORDS);
	const back = await endSession(page);
	if (how === 'opens a card') {
		await page.getByRole('link', { name: 'All requests' }).click();
		await page.getByRole('link', { name: 'Pump trip draft' }).first().click();
	} else await flip(page);
	await expect(over(page)).toContainText('What you typed is still here.');
	const signIn = over(page).getByRole('link', { name: 'Sign in in a new tab' });
	await expect(signIn).toHaveAttribute('target', '_blank');
	expect(new URL(page.url()).pathname).toBe('/_cuttle/');
	await fits(page, PHONE.width);
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/ended-${how.split(' ')[0]}.png` });
	// Signed in again in the other tab: the line goes, the text is there.
	await back();
	await flip(page);
	await expect(over(page)).toHaveCount(0);
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(box(page)).toHaveValue(WORDS);
});

test('the session ends with a comment half typed on a card: it stays', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const comment = page.getByPlaceholder('Comment: another round');
	await comment.fill('2: five metres');
	await endSession(page);
	await flip(page);
	await expect(over(page)).toBeVisible();
	await expect(comment).toHaveValue('2: five metres');
});

test('the session ends with nothing typed: the page goes to sign in', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/new');
	await expect(box(page)).toBeVisible();
	await endSession(page);
	await flip(page).catch(() => {}); // the page may leave before it is done
	await expect(page).toHaveURL(/\/_cuttle\/login\?next=/);
});

test('while it is sent, the text cannot be changed', async ({ page }) => {
	let answer = () => {};
	const held = new Promise<void>((r) => (answer = r));
	await page.route('**/_cuttle/api/requests', async (r) => { if (r.request().method() === 'POST') { await held; await r.fulfill({ status: 500, json: { error: { code: 'internal', message: 'no' } } }); } else await r.fallback(); });
	await page.goto(fake.front + '/_cuttle/#/new');
	await box(page).fill(WORDS);
	await page.getByRole('button', { name: 'Send request' }).click();
	await expect(box(page)).not.toBeEditable();
	answer();
	await expect(box(page)).toBeEditable();
	await expect(box(page)).toHaveValue(WORDS);
});

for (const size of [PHONE, DESK]) test(`questions beside a change at ${size.width} are on the card in review`, async ({ page }) => {
	await page.setViewportSize(size);
	const d = fake.state.details['r-20261209-0007'];
	Object.assign(d.rounds.at(-1), { questions: ['**Tank width.** Proposal: 8 m.\n\n#### Question 7', 'What on a lost level signal? <img src=x onerror=alert(1)>'], questions_background: 'I built on my proposals.', left_out: ['units/tank/programs/a-trial-with-a-long-name.st'] });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const open = page.locator('section[aria-label="Questions beside the change"]');
	await expect(open).toContainText('Question 1');
	await expect(open).toContainText('Tank width.');
	await expect(open).toContainText('<img src=x');
	await expect(open).toContainText('I built on my proposals.');
	await expect(open).toContainText('Cuttle left it out:');
	await expect(open.locator('.notice', { hasText: 'a-trial-with' })).toHaveCount(0);
	await expect(open.locator('.said', { hasText: 'a-trial-with' })).toHaveText('units/tank/programs/a-trial-with-a-long-name.st');
	await expect(open).toContainText(`Asked in round ${d.rounds.at(-1).n}, together with the change. To answer, comment with the question's number`);
	// Only Cuttle's own numbers are headings outside the agent's box.
	await expect(open.locator('h4:not(.said *)')).toHaveText(['Question 1', 'Question 2']);
	await expect(open.locator('.said h4')).toHaveText('Question 7');
	await expect(page.getByRole('note', { name: 'Questions', exact: true })).toHaveText(`The agent asked 2 questions in round ${d.rounds.at(-1).n}: see above.`);
	await expect(open.locator('textarea, img')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Approve', exact: true })).toBeEnabled();
	await fits(page, size.width);
	await open.scrollIntoViewIfNeeded();
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/questions-${size.width}.png` });
	await page.getByPlaceholder('Comment: another round').fill('2: hold the pump');
	const sent = page.waitForRequest((r) => r.url().endsWith('/comment'));
	await page.getByRole('button', { name: 'Comment', exact: true }).click();
	expect((await sent).postDataJSON()).toEqual({ text: '2: hold the pump', round: d.round });
});

test('a comment begun before a newer round arrived keeps the round it was written on', async ({ page }) => {
	const id = 'r-20261209-0007', d = fake.state.details[id], was = d.round, last = d.rounds.at(-1);
	Object.assign(last, { questions: ['How wide?', 'How deep?'] });
	await page.goto(`${fake.front}/_cuttle/#/requests/${id}`);
	const comment = page.getByPlaceholder('Comment: another round');
	await comment.fill('2: five metres');
	d.rounds.push({ ...last, n: was + 1, questions: ['Which pump?', 'Which valve?'] });
	d.round = was + 1;
	fake.state.tell(id);
	await expect(page.getByText(`Updated to round ${was + 1}.`)).toBeVisible();
	await expect(comment).toHaveValue('2: five metres');
	await expect(page.getByRole('note', { name: 'Your comment' })).toContainText(`You began this comment on round ${was}`);
	const sent = page.waitForRequest((r) => r.url().endsWith('/comment'));
	await page.getByRole('button', { name: 'Comment', exact: true }).click();
	expect((await sent).postDataJSON()).toEqual({ text: '2: five metres', round: was });
});
