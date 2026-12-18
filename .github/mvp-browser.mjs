// README step 7 in a real browser: sign in, open a plant screen from the front page, file a request, approve it.
// usage: node mvp-browser.mjs <origin> <token file> <cuttle checkout>   (Playwright comes from overlay/node_modules)
import { createRequire } from 'node:module';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
const [origin, tokenFile, checkout] = process.argv.slice(2);
const { chromium } = createRequire(join(checkout, 'overlay', 'package.json'))('@playwright/test');
const token = readFileSync(tokenFile, 'utf8').trim();
const step = (s) => console.log(`[${new Date().toISOString().slice(11, 19)}] ${s}`);
const b = await chromium.launch({ headless: true, ...(process.env.MVP_CHROME ? { executablePath: process.env.MVP_CHROME } : {}) });
try {
	const ctx = await b.newContext({ viewport: { width: 1280, height: 900 } });
	const front = await ctx.newPage();
	await front.goto(`${origin}/_cuttle/login`);
	await front.getByLabel('Access token').fill(token);
	await front.getByRole('button', { name: 'Sign in' }).click();
	await front.waitForURL(`${origin}/_cuttle/`);
	step('signed in');
	const link = front.getByLabel('Plant screens').getByRole('link', { name: 'scada' });
	await link.waitFor({ timeout: 120_000 });
	step('the front page links to scada');
	const href = await link.getAttribute('href');
	const unit = await ctx.newPage();
	await unit.goto(href);
	await unit.getByRole('button', { name: 'Request', exact: true }).click({ timeout: 60_000 });
	await unit.locator('textarea[aria-label="Request text"]').fill('Add a comment line to the top of fleet.st saying what the program does');
	await unit.getByRole('button', { name: 'Send request' }).click();
	const status = unit.getByRole('status').first();
	await status.waitFor({ timeout: 60_000 });
	const id = /r-\d{8}-\d+/.exec(await status.innerText())?.[0];
	if (!id) throw new Error('no request id after Send request');
	step(`filed ${id}`);
	await front.goto(`${origin}/_cuttle/#/requests/${id}`);
	const api = async () => front.evaluate(async (i) => (await fetch(`/_cuttle/api/requests/${i}`, { credentials: 'include', headers: { 'X-Cuttle-Req': '1' } })).json(), id);
	for (let i = 0; ; i++) {
		const d = await api();
		if (d.state === 'review') break;
		if (['failed', 'rejected', 'questions'].includes(d.state) || i > 100) throw new Error(`request is ${d.state}, wanted review: ${JSON.stringify(d).slice(0, 600)}`);
		await front.waitForTimeout(3000);
	}
	step('review');
	await front.reload();
	await front.locator('article.card').waitFor({ timeout: 30_000 });
	await front.getByRole('button', { name: 'Approve' }).click();
	for (let i = 0; ; i++) {
		const d = await api();
		if (d.state === 'applied') break;
		if (i > 60) throw new Error(`request is ${d.state}, wanted applied`);
		await front.waitForTimeout(2000);
	}
	step('applied');
} finally {
	await b.close();
}
