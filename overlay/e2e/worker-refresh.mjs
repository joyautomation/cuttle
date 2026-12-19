// A unit's page with a service worker in a real browser, for internal/proxy's
// TestRefreshWithAWorkerInBrowser. The front, the units and the other page (a
// twin's) are ports of one host, so each is same-site to the rest. Usage:
// node worker-refresh.mjs <front> <unit> <later> <twin>, all origins; the
// port <later> asks for a sign-in for everything only once <twin>/on was
// opened. Exits 1 and prints the failures.
import { chromium } from '@playwright/test';

const [front, unit, later, other] = process.argv.slice(2);
const bad = [];
const want = (what, got, ok) => { console.log(`${what}: ${got}`); if (got !== ok) bad.push(`${what}: ${got}, want ${ok}`); };

const browser = await chromium.launch({ channel: process.env.CI ? undefined : 'chrome' });
try {
	const ctx = await browser.newContext();
	const page = await ctx.newPage();
	const open = async (id) => {
		await page.goto(front + '/');
		const [r] = await Promise.all([page.waitForNavigation(), page.click('#' + id)]);
		return r.status();
	};
	const live = () => page.evaluate(async () => { await navigator.serviceWorker.ready; for (let i = 0; i < 100 && !navigator.serviceWorker.controller; i++) await new Promise((r) => setTimeout(r, 50)); return !!navigator.serviceWorker.controller; });

	want('a link from the front', await open('unit'), 200);
	want('the worker is live', await live(), true);
	const file = page.waitForResponse(unit + '/file.txt');
	await page.evaluate(() => fetch('/file.txt'));
	want('the worker answers the page\'s own reads', (await file).fromServiceWorker(), true);
	want('the worker is as strict as it was', await page.evaluate(async () => (await fetch('/strict')).text()), 'true');
	want('a refresh', (await page.reload()).status(), 200);
	want('another refresh', (await page.reload()).status(), 200);
	want('a link from the front, with the worker live', await open('unit'), 200);
	want('the address typed', (await page.goto(unit + '/')).status(), 200);

	// Another page of the same host, with the unit's worker live.
	const framed = page.waitForResponse(unit + '/');
	await page.goto(other + '/frame');
	want('another page\'s frame', (await framed).status(), 403);
	// The Go test checks what the port answered to these.
	await page.evaluate(async (u) => {
		const done = (e) => new Promise((r) => { e.onload = e.onerror = r; });
		const img = new Image(); img.src = u + '/?image'; await done(img);
		const script = document.createElement('script'); script.src = u + '/?script'; document.head.append(script); await done(script);
		await fetch(u + '/?fetch', { mode: 'no-cors', credentials: 'include' }).catch(() => {});
		await fetch(u + '/?cors', { credentials: 'include' }).catch(() => {});
	}, unit);
	// Its link is a person opening the page in a tab: the same answer as with
	// no worker, and nothing the other page can read.
	await page.goto(other + '/link');
	const [linked] = await Promise.all([page.waitForNavigation(), page.click('a')]);
	want('another page\'s link, opened in the tab', linked.status(), 200);
	const nobody = await (await browser.newContext()).newPage();
	const signIn = nobody.waitForResponse(unit + '/');
	await nobody.goto(unit + '/');
	want('opened signed out', (await signIn).status(), 303);

	// A browser that has the worker from before: it gets the new one by
	// itself a moment after a page load, and then a refresh works. Each load
	// starts that moment again, so the refreshes are a few seconds apart.
	want('a link from the front, reading open', await open('later'), 200);
	want('the worker is live there', await live(), true);
	await page.goto(other + '/on');
	const seen = [await open('later')];
	for (let i = 0; i < 5 && seen.at(-1) !== 200; i++) { await page.waitForTimeout(4000); seen.push((await page.reload()).status()); }
	console.log('with the worker from before:', seen.join(' '));
	want('with the worker from before, in the end', seen.at(-1), 200);
	want('and the refresh after it', (await page.reload()).status(), 200);
} finally {
	await browser.close();
}
if (bad.length) { console.log(bad.map((b) => 'FAILED ' + b).join('\n')); process.exit(1); }
