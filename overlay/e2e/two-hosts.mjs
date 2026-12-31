// Two real serves on two hosts and one browser, for cmd/cuttle's TestRequestsFromAnInstancesPageInBrowser.
// Usage: node two-hosts.mjs file|gone '<json>': {builder, instance, unit, builderToken, instanceToken, profile}.
// file: requests from both pages of the instance, and the way to the card. It prints the ids as JSON.
// gone: the builder is stopped. Exits 1 and prints what is wrong.
import { chromium } from '@playwright/test';
import { join } from 'node:path';

const [phase, json] = process.argv.slice(2);
const at = JSON.parse(json);
const bad = [];
const check = (ok, what) => { if (!ok) bad.push(what); };
const ctx = await chromium.launchPersistentContext(at.profile, { channel: process.env.CI ? undefined : 'chrome', viewport: { width: 390, height: 844 } });
ctx.setDefaultTimeout(20_000);
const ids = [];

async function signIn(page, token) {
	await page.getByLabel('Access token').fill(token);
	await page.getByRole('button', { name: 'Sign in' }).click();
}
async function write(page, text) {
	await page.getByLabel('Request text').fill(text);
	await page.locator('input[type=file]').setInputFiles({ name: 'hours.csv', mimeType: 'text/csv', buffer: Buffer.from('pump,hours\n1,20\n') });
	await page.getByRole('button', { name: 'Send request' }).click();
}
const idIn = async (l) => /r-\d{8}-\d{4}/.exec(await l.textContent())?.[0] ?? '';

try {
	const page = await ctx.newPage();
	if (phase === 'file') {
		await page.goto(at.instance + '/_cuttle/');
		await signIn(page, at.instanceToken);
		await page.getByRole('link', { name: 'Request', exact: true }).click();
		await write(page, 'Edit well from the front');
		ids.push(await idIn(page.getByText(/is on the builder\.$/)));
		const row = page.getByRole('link', { name: /Edit well from the front/ });
		await row.waitFor();
		check(await page.getByText(`on the builder, ${new URL(at.builder).host}.`).isVisible(), 'the host of the builder is not shown');

		// The unit's page, on another port of the instance's host.
		await page.goto(at.unit + '/test/page');
		await page.getByRole('button', { name: 'Request', exact: true }).click();
		await write(page, 'Edit well from its page');
		ids.push(await idIn(page.getByRole('status').filter({ hasText: 'sent' })));
		await page.getByRole('button', { name: 'Requests', exact: true }).click();
		const panel = page.getByLabel('Requests', { exact: true });
		await panel.getByText('Edit well from its page').waitFor();
		check(await panel.getByText('Edit well from the front').count() === 0, "the unit's page lists the front's request");

		// To the card: another host, so another sign-in.
		const link = panel.getByRole('link', { name: 'Edit well from its page' });
		const [card] = await Promise.all([ctx.waitForEvent('page'), link.click()]);
		await signIn(card, at.builderToken);
		await card.locator('section').getByText('Edit well from its page').first().waitFor(); // a phone hides the list beside it
		check(new URL(card.url()).origin === at.builder && card.url().includes(ids[1]), 'the link leads to ' + card.url());
		check((await card.locator('body').innerText()).includes('Filed on b, at the page /test/page of well'), 'the card does not say where it was filed');

		// The browser is signed in on both hosts now. Nothing that the instance's pages send reaches the builder's API.
		for (const from of [at.instance + '/_cuttle/', at.unit + '/test/page']) {
			await page.goto(from);
			const got = await page.evaluate(async ([base, id]) => {
				const out = [];
				for (const [path, init] of [['/requests', {}], [`/requests/${id}/reject`, { method: 'POST', body: '{"reason":"x"}' }]]) {
					for (const more of [{ headers: { 'X-Cuttle-Req': '1', 'Content-Type': 'application/json' } }, { mode: 'no-cors' }]) {
						const r = await fetch(`${base}/_cuttle/api${path}`, { credentials: 'include', ...init, ...more }).then((r) => `${r.type} ${r.status}`, () => 'refused');
						if (r !== 'refused' && r !== 'opaque 0') out.push(`${path}: ${r}`);
					}
				}
				return out;
			}, [at.builder, ids[1]]);
			check(got.length === 0, `from ${from}: ${got}`);
		}
	} else {
		await page.goto(at.instance + '/_cuttle/#/new');
		await write(page, 'Kept while the builder is gone');
		await page.getByText("The builder can't be reached, so nothing was sent.").waitFor();
		check(await page.getByLabel('Request text').inputValue() === 'Kept while the builder is gone', 'the text is gone');
		check(await page.getByText('hours.csv').isVisible(), 'the file is gone');
		check(await page.evaluate(() => document.documentElement.scrollWidth) <= 390, 'the page is wider than the phone');
	}
} catch (e) {
	bad.push(String(e));
} finally {
	await ctx.close();
}
if (bad.length) { console.error(bad.join('\n')); process.exit(1); }
console.log(JSON.stringify(ids));
