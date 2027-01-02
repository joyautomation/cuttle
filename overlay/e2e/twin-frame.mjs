// A twin's page in the front's frame, in a real browser, for internal/twin's frame_browser_test.go, which
// has the front, the running unit and the twin. Usage: node twin-frame.mjs <json>. Exits 1 and prints the failures.
import { chromium } from '@playwright/test';

const { mode, front, unit, other, twin, exe } = JSON.parse(process.argv[2]);
const bad = [];
const want = (what, got, ok) => { const good = JSON.stringify(got) === JSON.stringify(ok); console.log(`${good ? 'ok  ' : 'BAD '} ${what}: ${JSON.stringify(got)}`); if (!good) bad.push(what); };
const text = async (path) => (await fetch(front.replace('plant.test', '127.0.0.1') + path)).text();
const next = async () => { const r = await text('/next'); if (r !== 'ok') throw new Error(r); };
const hits = async (c) => JSON.parse(await text('/hits')).filter((h) => h.endsWith(' ' + c));
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Playwright switches off that a browser keeps the storage of a framed site apart by the site around it. People's browsers do that.
// Chrome heeds the last of two such flags.
const apart = '--disable-features=HttpsUpgrades,HttpsFirstBalancedModeAutoEnable';
const browser = await chromium.launch({ ...(exe ? { executablePath: exe } : { channel: process.env.CI ? undefined : 'chrome' }), args: [apart, '--host-resolver-rules=MAP plant.test 127.0.0.1'] });
console.log(browser.version());

/** Opens the front's page and waits until the twin's page is in the frame, then gives that frame. */
async function pane(ctx, page) {
	page ??= await ctx.newPage();
	const loaded = page.waitForResponse((r) => /^\/(\?reef=\w+)?$/.test(r.url().slice(twin.length)) && r.url().startsWith(twin) && r.request().isNavigationRequest(), { timeout: 20000 });
	await page.goto(front + '/studio');
	await loaded;
	for (let i = 0; i < 100; i++) {
		const f = page.frames().find((x) => x.url().startsWith(twin));
		if (f) { await f.waitForLoadState(); return { page, f }; }
		await sleep(50);
	}
	throw new Error('no frame');
}

// Each runs in the twin's page, with the address that it wants to show.
const attacks = {
	location: (u) => { location = u; },
	redirectByMeta: (u) => { document.head.insertAdjacentHTML('beforeend', `<meta http-equiv="refresh" content="0;url=${u}">`); },
	form: (u) => { const f = document.createElement('form'); f.action = u.split('?')[0]; f.innerHTML = `<input name="c" value="${new URL(u).searchParams.get('c')}">`; document.body.append(f); f.submit(); },
	blob: (u) => { location = URL.createObjectURL(new Blob([`<iframe src="${u}"></iframe>`], { type: 'text/html' })); },
	top: (u) => { try { top.location = u; } catch { /* as it should */ } },
	parent: (u) => { try { parent.location = u; } catch { /* as it should */ } },
	open: (u) => { for (const n of ['_blank', '_parent', '_top', 'pane']) window.open(u, n); },
	frame: (u) => { const f = document.createElement('iframe'); f.src = u; document.body.append(f); },
	frameThatMoves: (u) => { const f = document.createElement('iframe'); f.src = '/extra'; f.onload = () => { f.onload = null; f.contentWindow.location = u; }; document.body.append(f); },
	frameInText: (u) => { const f = document.createElement('iframe'); f.srcdoc = `<iframe src="${u}"></iframe>`; document.body.append(f); },
	object: (u) => { const f = document.createElement('object'); f.type = 'text/html'; f.data = u; document.body.append(f); },
	embed: (u) => { const f = document.createElement('embed'); f.type = 'text/html'; f.src = u; document.body.append(f); },
	worker: async (u) => {
		await navigator.serviceWorker.register('/hostile.js').catch(() => {});
		await new Promise((r) => setTimeout(r, 700));
		location = '/from-worker?to=' + encodeURIComponent(u);
	},
};

async function attack(ctx, who, name, where, to) {
	const c = `${who}-${name}-${where}`;
	const { page, f } = await pane(ctx);
	await f.evaluate(attacks[name], `${to}/?c=${c}`).catch(() => {}); // the page may be gone before it answers
	await sleep(name === 'worker' ? 2000 : 1000);
	want(`${c}: reached it`, await hits(c), []);
	want(`${c}: the front's page is still there`, page.url(), front + '/studio');
	await page.close();
}

try {
	if (mode === 'attacks') {
		const people = {};
		for (const who of ['signed in', 'no session']) {
			const ctx = people[who] = await browser.newContext();
			if (who === 'signed in') await (await ctx.newPage()).goto(front + '/login');
			// What the port's earlier page leaves: a page in the cache, as a frame, and a worker. The tabs stay open.
			// The worker is there on its own, and with the front's page around it: one and the same when both are of one host.
			const old = await ctx.newPage();
			await old.goto(twin + '/plant');
			await old.waitForFunction(() => document.title === 'set');
			const around = await ctx.newPage();
			await around.goto(front + '/old');
			if (new URL(front).hostname !== new URL(twin).hostname) await around.frames().find((f) => f.url() === twin + '/plant').waitForFunction(() => document.title === 'set');
		}
		want('the earlier page framed the unit', (await hits('from-before')).length > 0, true);
		await next();
		const before = (await hits('from-before')).length;

		for (const [who, ctx] of Object.entries(people)) {
			const { page, f } = await pane(ctx);
			await sleep(1000);
			want(`${who}: what the earlier page left framed the unit`, (await hits('from-before')).length - before, 0);
			want(`${who}: the frame is the twin's`, [f.url().startsWith(twin), await f.evaluate(() => !!navigator.serviceWorker.controller)], [true, false]);
			want(`${who}: its own write is not refused for where it comes from`, await f.evaluate(async () => (await fetch('/api/tags', { method: 'POST', body: '{}' })).status !== 403), true);
			want(`${who}: naut's worker registers, and is gone after`, await f.evaluate(async () => { await navigator.serviceWorker.register('/sw.js'); await new Promise((r) => setTimeout(r, 700)); return (await navigator.serviceWorker.getRegistrations()).length; }), 0);
			await page.close();
			// The tab showed the unit before. Going back is the tab's, not the frame's, so no policy on frames covers it.
			const tab = await ctx.newPage();
			await tab.goto(`${unit}/?c=earlier-${who}`);
			const went = await pane(ctx, tab);
			await went.f.evaluate(() => { history.back(); }).catch(() => {});
			await sleep(1000);
			want(`${who}: the tab after the frame went back: the front's page`, tab.url(), front + '/studio');
			want(`${who}: the unit's page was loaded once`, (await hits(`earlier-${who}`)).length, 1);
			await tab.close();
			const todo = Object.keys(attacks).flatMap((n) => [[n, 'unit', unit], [n, 'other', other], [n, 'front', front + '/any']]);
			await Promise.all(Array.from({ length: 6 }, async () => { while (todo.length) await attack(ctx, who, ...todo.shift()); }));
		}
		want('from before, after it all', (await hits('from-before')).length - before, 0);
		// The browser wasn't emptied, or nobody knows: no frame.
		for (const [how, answer] of Object.entries({ 'no answer': (r) => r.abort(), 'a refusal': (r) => r.fulfill({ status: 403, headers: { 'Access-Control-Allow-Origin': front, 'Access-Control-Allow-Credentials': 'true' } }) })) {
			const page = await people['no session'].newPage();
			await page.route(twin + '/_reef/fresh', answer);
			await page.goto(front + '/studio');
			await page.frameLocator('iframe').getByText("The twin can't be shown here.").waitFor({ timeout: 5000 });
			want(`${how} to the call that empties the browser: frames of the twin`, page.frames().filter((x) => x.url().startsWith(twin)).length, 0);
		}
		// The port after the twin: the frame is still open, and its page loads again.
		const { page, f } = await pane(people['no session']);
		for (const when of ['the twin stopped and a unit started', 'serve started again and a unit started']) {
			await next();
			await f.evaluate(() => location.reload()).catch(() => {});
			await page.evaluate(() => { document.querySelector('iframe').contentDocument.querySelector('iframe').src += '&again'; });
			await sleep(1000);
			want(`${when}: the open frame reached it`, await hits(''), []);
		}
		// The unit can be seen here: without the twin's rules the same browser shows it.
		await (await people['no session'].newPage()).goto(front + '/bare');
		want('the control: a plain frame', await hits('bare'), ['unit bare']);
	} else {
		const ctx = await browser.newContext();
		// This browser keeps storage apart as people's do.
		const top = await ctx.newPage();
		await top.goto(other + '/any/');
		await top.evaluate(() => localStorage.setItem('x', '1'));
		await top.goto(front + '/framed-other');
		want('storage of another site in a frame is its own', await top.frames()[1].evaluate(() => localStorage.getItem('x')), null);
		await top.close();
		const old = await ctx.newPage();
		// The unit isn't counted here: the earlier page would frame it.
		await old.route(unit + '/**', (r) => r.abort());
		await old.goto(front + '/old');
		await old.close();
		await next();
		const first = await pane(ctx);
		want('the first page', await first.f.textContent('h1'), 'twin 1');
		const go = async ({ page, f }) => { await Promise.all([page.waitForEvent('framenavigated'), f.evaluate(() => { location = '/kept'; })]); await f.waitForLoadState(); return f.textContent('h1'); };
		want('a page of this twin', await go(first), 'twin 1');
		// A real naut sends nobody to an address of a page's choice, so this is tried here.
		await first.f.evaluate((u) => { const f = document.createElement('iframe'); f.src = '/moved?to=' + encodeURIComponent(u); document.body.append(f); }, `${unit}/?c=moved`);
		await sleep(700);
		await first.f.evaluate((u) => { location = '/moved?to=' + encodeURIComponent(u); }, `${unit}/?c=moved`).catch(() => {});
		await sleep(700);
		want('a redirect of the twin\'s, in its own frame and in one inside it: reached the unit', await hits('moved'), []);
		await first.page.close();
		await next();
		want('that page of the next twin on the port', await go(await pane(ctx)), 'twin 2');
	}
} catch (e) { bad.push(String(e)); console.log('BAD ', e); } finally { await browser.close(); }
if (bad.length) { console.log(`${bad.length} failed`); process.exit(1); }
