import { expect, test } from '@playwright/test';
import { readFileSync } from 'node:fs';
// @ts-expect-error plain module
import { start } from './fake.mjs';

let fake: Awaited<ReturnType<typeof start>>;
test.beforeAll(async () => { fake = await start(18081, 18101); });
test.afterAll(() => fake.close());

test('the review card on the front: what was asked, summary, flags, diff by kind, gate by requirement, approve sends what was seen', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const card = page.locator('article.card');
	await expect(card.getByRole('heading', { name: 'Trip P-2 on high discharge pressure' })).toBeVisible();
	// the summary comes before the flags, which come before the diff, which comes before the checks and Approve
	const order = await card.locator('section').evaluateAll((s) => s.map((x) => x.getAttribute('aria-label')));
	expect(order.indexOf('What the agent says')).toBeLessThan(order.indexOf('Flags'));
	expect(order.indexOf('Flags')).toBeLessThan(order.indexOf('Diff: screens'));
	expect(order.indexOf('Diff: screens')).toBeLessThan(order.indexOf('Checks'));
	expect(order.indexOf('Checks')).toBeLessThan(order.indexOf('Decide'));
	// a file with no diagram: one plain line, and its code change folded one tap away
	const plain = card.locator('p.what').first();
	await expect(plain).toContainText(/^(New|Changed|Removed) .* \(.*(added|binary)/);
	const code = card.locator('section[aria-label^="Diff:"] > details.code').first();
	await expect(code).not.toHaveAttribute('open', '');
	await code.locator('summary').click();
	await expect(code.locator('pre.diff')).toBeVisible();
	await expect(card).toContainText('REQ-014');
	await expect(card).toContainText('Twin of lift-station');
	// a service's request names the service and its ref
	await expect(card.getByLabel('Filed for')).toHaveText('Filed by reef for reef-gap:lift-station/req-7.2/trip-latency');
	await page.getByRole('button', { name: 'Approve' }).click();
	await expect.poll(() => fake.state.decisions.length).toBe(1);
	const dcs = fake.state.decisions[0];
	expect(dcs.action).toBe('approve');
	expect(dcs.origin).toBe(fake.front); // the front's own origin
	expect(JSON.parse(dcs.body)).toEqual({ round: 2, commit: '5d0f3c2a9e1b7c4d8f6a0b2e3c5d7f9a1b3c5e7d', tree: 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678' });
});

test('screens nobody looked at: a notice at Approve, and no tick on that check', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-blind');
	const notes = page.getByLabel('Decide').getByLabel('About the screens');
	await expect(notes).toHaveCount(2);
	await expect(notes.nth(0)).toContainText("booster The unit's own screens were NOT checked: the gate has no browser");
	await expect(notes.nth(1)).toContainText(`doesn't open it. These were NOT checked either: "spare" (it belongs to another project`);
	const approve = page.getByRole('button', { name: 'Approve' });
	await expect(approve).toBeEnabled();
	expect((await notes.nth(1).boundingBox())!.y).toBeLessThan((await approve.boundingBox())!.y);
	const checks = page.getByLabel('Checks');
	await expect(checks).toContainText('booster check, but not the screens');
	await expect(checks.locator('.ok', { hasText: 'lift-station check' })).toHaveCount(1); // a tick
	await expect(checks.locator('.ok', { hasText: 'booster' })).toHaveCount(0); // booster has no tick: nobody looked at its screens
	// a request whose screens were looked at has none of it
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Approve' })).toBeVisible();
	await expect(page.getByLabel('About the screens')).toHaveCount(0);
});

test('screens that were opened: a line of its own, no word that they are right, and a page\'s words stay text', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-screens');
	const checks = page.getByLabel('Checks');
	await expect(checks).toContainText('booster screens: opened in a browser');
	await expect(checks).toContainText('info: booster: All screens were opened in a browser without 3D, and naut saw no error. This does not show that a screen is right.');
	await expect(checks).toContainText('info: well-site: The other screens were opened');
	await expect(checks.locator('.seen', { hasText: 'booster screens: opened in a browser' })).toHaveCount(1); // no tick
	await expect(checks.locator('.ok', { hasText: 'booster screens' })).toHaveCount(0);
	await expect(checks.locator('.notice', { hasText: 'well-site screens: only some opened' })).toHaveCount(1);
	await expect(checks.locator('.notice', { hasText: 'epic screens: NOT opened' })).toHaveCount(1);
	await expect(checks.locator('.bad', { hasText: 'rig screens: FAILED' })).toHaveCount(1);
	await expect(checks).toContainText('lift-station screens build: passed');
	await expect(checks).not.toContainText('screens: passed');
	await expect(checks).toContainText('<b>xxx');
	const notes = page.getByLabel('Decide').getByLabel('About the screens');
	await expect(notes).toHaveCount(3);
	await expect(notes.nth(0)).toContainText('booster These screens asked for another address');
	// nothing lies beside a phone's screen
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a no-change request cannot be approved, and says why', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-nochange');
	await expect(page.getByRole('button', { name: 'Approve' })).toBeDisabled();
	await expect(page.getByRole('status').filter({ hasText: 'changes nothing' })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Reject' })).toBeEnabled();
});

test('a unit page never shows the card or Approve', async ({ page }) => {
	await page.goto(fake.unit + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Request', exact: true })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Approve' })).toHaveCount(0);
	await expect(page.locator('article.card')).toHaveCount(0);
});

test('hostile agent text stays text: no img, script or extra links, controls stripped', async ({ page }) => {
	const dialogs: string[] = [];
	page.on('dialog', (d) => { dialogs.push(d.message()); void d.dismiss(); });
	await page.goto(fake.front + '/_cuttle/#/requests/r-hostile');
	const card = page.locator('article.card');
	await expect(card).toContainText('![i](http://evil/a.png)');
	await expect(card).toContainText('<img src=x onerror=alert(1)>');
	await expect(card).toContainText('<script>alert(2)</script>');
	await expect(card.locator('img, script, iframe, object, embed')).toHaveCount(0);
		const hrefs = await card.locator('a').evaluateAll((as) => as.map((a) => (a as HTMLAnchorElement).getAttribute('href')));
	// the only links: 2 twins and 2 attachment downloads (cookieless path)
	expect(hrefs.every((h) => h!.startsWith('http://127.0.0.1:181') || h!.startsWith('/_cuttle/files/'))).toBe(true);
	expect(hrefs).toHaveLength(4);
	expect(await card.evaluate((e) => e.textContent!.includes('\u202e'))).toBe(false);
	expect(await card.evaluate((e) => e.textContent!.includes('units/agnp.exe'))).toBe(true);
	expect(dialogs).toEqual([]);
});

test('a stale approve: one POST, a notice about the new round, and Approve guarded until it settles', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-stale');
	const approve = page.getByRole('button', { name: 'Approve' });
	await expect(approve).toBeEnabled();
	await approve.click();
	await expect(page.getByRole('alert')).toContainText('newer round arrived');
	await expect(page.getByRole('status').filter({ hasText: 'Updated to round 3' })).toBeVisible();
	await expect(approve).toBeDisabled();
	await expect(approve).toBeEnabled({ timeout: 3000 });
	expect(fake.state.decisions.filter((x: { id: string }) => x.id === 'r-stale')).toHaveLength(1);
});

test('a real questions file at phone width: three titles, three boxes, the rest shown without one', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const split = JSON.parse(readFileSync(new URL('../../internal/builder/testdata/questions-headings.json', import.meta.url), 'utf8'));
	const round = fake.state.details['r-qreal'].rounds[0];
	Object.assign(round, { questions: split.questions, questions_background: split.background, left_out: ['units/tank/programs/a-trial-with-a-long-name.st'] });
	await page.goto(fake.front + '/_cuttle/#/requests/r-qreal');
	const asked = page.locator('section[aria-label="Questions"]');
	await expect(asked.locator('textarea')).toHaveCount(3);
	for (const title of ['Q1. Should the low-tank alarm', 'Q2. What level', 'Q3. (Minor) How']) await expect(asked.locator('label b', { hasText: title })).toBeVisible();
	await expect(asked).toContainText('What I found');
	await expect(asked).toContainText('Stopping here until Q1 and Q2 are answered.');
	await expect(asked).toContainText('Cuttle left it out:');
	await expect(asked.locator('.notice', { hasText: 'a-trial-with' })).toHaveCount(0);
	await expect(asked.locator('.said', { hasText: 'a-trial-with' })).toHaveText('units/tank/programs/a-trial-with-a-long-name.st');
	if (process.env.SHOTS) await asked.screenshot({ path: `${process.env.SHOTS}/left-out-390.png` });
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	// "Use all proposals" answers all three
	await asked.locator('textarea').nth(1).fill('60 percent');
	await page.getByRole('button', { name: 'Use all proposals' }).click();
	await expect.poll(() => fake.state.decisions.filter((x: { id: string }) => x.id === 'r-qreal').length).toBe(1);
	const sent = JSON.parse(fake.state.decisions.find((x: { id: string }) => x.id === 'r-qreal').body);
	expect(sent.answers.map((a: { q: string }) => a.q)).toEqual(split.questions);
	expect(sent.answers.map((a: { a: string }) => a.a)).toEqual(['Use your proposal.', '60 percent', 'Use your proposal.']);
});

test('typed answers survive a reload with the same questions', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-q');
	const boxes = page.locator('section[aria-label="Questions"] textarea');
	await expect(boxes).toHaveCount(2);
	await boxes.nth(0).fill('Yes, latch it');
	const before = fake.state.gets['r-q'];
	await expect.poll(() => fake.state.gets['r-q'], { timeout: 6000 }).toBeGreaterThan(before); // the SSE event at ~2.5 s
	await page.waitForTimeout(400); // let the reloaded detail render
	await expect(boxes.nth(0)).toHaveValue('Yes, latch it');
});

test('the front page names a unit that was started without a copy of its saved values', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/');
	await expect(page.getByRole('status').filter({ hasText: 'no copy of its saved values' })).toHaveText(/^overview: It was started although/);
});

test('an open page says when naut has moved, on the front page and on a card, and stops saying it', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/');
	const said = page.getByRole('status').filter({ hasText: 'restarts the units too' });
	await expect(page.getByRole('link', { name: /Plant screens|lift-station/ }).first()).toBeVisible();
	await expect(said).toHaveCount(0);
	fake.state.moveNaut('repointed');
	await expect(said).toHaveText(/go on with the old one/);
	await page.goto(fake.front + '/_cuttle/#/requests/r-applyfail');
	await expect(page.getByRole('status', { name: 'naut' })).toHaveText(/go on with the old one/);
	await page.setViewportSize({ width: 390, height: 844 });
	await expect(page.getByRole('status', { name: 'naut' })).toBeVisible();
	fake.state.moveNaut(undefined);
	await expect(said).toHaveCount(0);
});

test('an open front page says when the saved values of a unit are not copied, and stops saying it', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/');
	const said = page.getByRole('status').filter({ hasText: 'lift-station: Its saved values' });
	await expect(page.getByRole('link', { name: /Plant screens|lift-station/ }).first()).toBeVisible();
	await expect(said).toHaveCount(0);
	fake.state.saved({ why: 'too_big', copy: '2026-10-05T12:00:00Z' });
	await expect(said).toHaveText(/over 16 MiB.*the copy written .*2026.*Write down what matters/);
	fake.state.saved({ why: 'failed' });
	await expect(said).toHaveText(/could not be copied.*its initial values, as there is no copy/);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	fake.state.saved(undefined);
	await expect(said).toHaveCount(0);
	const kept = page.getByRole('status').filter({ hasText: 'What it had saved is in' });
	fake.state.saved(undefined, [{ file: 'exports/c2-1/units/lift-station/retain.json', size: 16900000, at: '2026-10-05T12:00:05Z', started: true, copy: '2026-10-05T12:00:00Z' }]);
	await expect(kept).toHaveText(/next start was on the copy written .*exports\/c2-1\/units\/lift-station\/retain\.json in the state folder \(16\.9 MB\)\. It stays until somebody deletes it\. Delete the folder exports\/c2-1 once/);
	fake.state.saved(undefined, [{ file: 'exports/c2-2/units/lift-station/retain.json', size: 900, at: '2026-10-05T12:01:05Z', started: true, replaceable: true }]);
	await expect(kept).toHaveText(/on its initial values.*\(1 kB\)\. If this happens again, Cuttle may put the newer file in its place/);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	fake.state.saved(undefined);
	await expect(kept).toHaveCount(0);
});

test('an apply failure shows the per-unit outcome and offers a revert that files a request', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-applyfail');
	const res = page.locator('section[aria-label="Result"]');
	await expect(res).toContainText('Applying failed');
	await expect(res).toContainText('lift-station');
	await expect(res).toContainText('rolled back');
	await expect(res).toContainText('health check: programs not running');
	const saved = res.getByRole('note', { name: 'Saved values of lift-station' });
	await expect(saved.getByRole('listitem')).toHaveText([/^Substitute .*: PT-101$/, /^Phones .*: 1$/, /^Values .*: LevelSP$/]);
	await expect(saved.getByText('Pump1Starts')).toBeHidden();
	await saved.getByText('Other values that changed').click();
	await expect(saved.getByText('Pump1Starts')).toBeVisible();
	await page.getByRole('button', { name: 'Revert this change' }).click();
	await expect(page).toHaveURL(/#\/requests\/r-rev$/);
	expect(fake.state.decisions.some((x: { id: string; action: string }) => x.id === 'r-applyfail' && x.action === 'revert')).toBe(true);
});

test('an open card of a failed change follows what the units run, though nothing happens to the request', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-applyfail');
	const res = page.locator('section[aria-label="Result"]');
	await expect(res).toContainText('booster is down now.');
	const d = fake.details['r-applyfail'];
	d.apply_runs = d.apply_runs.map((u: { unit: string }) => (u.unit === 'booster' ? { ...u, commit: '1234567890abcdef', has: false } : u));
	fake.state.saved(undefined); // another request's apply: only the instance says something
	await expect(res).toContainText('booster runs 1234567890ab, without this change.');
});

test('and reads it again by itself, when nothing is heard at all', async ({ page }) => {
	const d = fake.details['r-applyfail'];
	d.apply_runs = d.apply_runs.map((u: { unit: string }) => (u.unit === 'booster' ? { unit: u.unit } : u));
	await page.clock.install();
	await page.goto(fake.front + '/_cuttle/#/requests/r-applyfail');
	const res = page.locator('section[aria-label="Result"]');
	await expect(res).toContainText('booster is down now.');
	d.apply_runs = d.apply_runs.map((u: { unit: string }) => (u.unit === 'booster' ? { ...u, commit: '1234567890abcdef', has: false } : u));
	await page.clock.runFor(21_000);
	await expect(res).toContainText('booster runs 1234567890ab, without this change.');
});

test('what an agent did is marked, with its person and its token', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-applied');
	const card = page.locator('article.card');
	await expect(card.getByLabel('Filed by')).toHaveText('Filed by admin, via agent (laptop)');
	const talk = card.getByLabel('Conversation');
	await expect(talk).toContainText('round 1 · answered by admin, via agent (laptop)');
	await expect(talk).toContainText('round 2 · admin, via agent (desk)');
	// the list says it too, before a request is opened
	const row = (id: string) => page.locator(`nav a[href="#/requests/${id}"]`);
	await expect(row('r-applied')).toContainText('· via agent');
	await expect(row('r-queued')).not.toContainText('via agent');
	// the longest name a token may have, with no place to break: the marks don't widen the page
	await page.goto(fake.front + '/_cuttle/#/requests/r-longvia');
	await expect(card.getByLabel('Filed by')).toContainText('w'.repeat(63));
	for (const l of ['Filed by', 'Conversation']) expect(await card.getByLabel(l).evaluate((e) => e.scrollWidth - e.clientWidth)).toBeLessThanOrEqual(0);
	// and one filed by hand says nothing of an agent
	await page.goto(fake.front + '/_cuttle/#/requests/r-queued');
	await expect(card.getByRole('heading', { name: 'Add a run-hours counter' })).toBeVisible();
	await expect(card).not.toContainText('via agent');
});

test('a request from another instance says what is known of where it came from', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-from');
	const card = page.locator('article.card'), by = card.getByLabel('Filed by');
	await expect(by).toHaveText("Filed on plc-2, at the page /pumps of well-1. Its token shows that it came from plc-2. That admin wrote it is only plc-2's word. Where it was filed limits nothing: the change can touch any unit.");
	expect(await by.evaluate((e) => e.scrollWidth - e.clientWidth)).toBeLessThanOrEqual(0);
	await expect(card).toContainText('waiting for a pool runner: it was filed on plc-2');
	await expect(page.locator('nav a[href="#/requests/r-from"]')).toContainText('· filed on plc-2');
	await expect(page.locator('nav a[href="#/requests/r-queued"]')).not.toContainText('filed on');
	await expect(card).toContainText('Show the run hours next to the pump.');
});

test('the whole text that was asked is on the card, and a fold says how much it hides', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const card = page.locator('article.card');
	const asked = card.getByLabel('What was asked');
	const fits = async () => {
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
		expect(await asked.evaluate((e) => e.scrollWidth - e.clientWidth)).toBeLessThanOrEqual(0);
	};
	const whole = () => asked.locator('p').evaluate((e) => e.textContent);
	expect([...fake.state.longText]).toHaveLength(20000);

	// filed via an agent: it starts open, every character of it, as text
	await page.goto(fake.front + '/_cuttle/#/requests/r-longagent');
	await expect(asked).toContainText('THE END');
	expect(await whole()).toBe(fake.state.longText);
	await expect(asked.getByRole('heading')).toHaveCount(1); // its "## " line is no heading
	const box = await asked.locator('p').evaluate((e) => ({ over: getComputedStyle(e).overflowY, cut: e.scrollHeight - e.clientHeight }));
	expect(box).toEqual({ over: 'visible', cut: 0 });
	await fits();
	const order = await card.locator('section').evaluateAll((s) => s.map((x) => x.getAttribute('aria-label')));
	expect(order.slice(0, 2)).toEqual(['What was asked', 'What the agent says']);
	await asked.getByRole('button', { name: 'Fold this text (20,000 characters)' }).click();
	await expect(asked).not.toContainText('THE END');

	// by hand: folded, and the fold says how much is hidden. The reader's choice outlives a reload.
	await page.goto(fake.front + '/_cuttle/#/requests/r-longhand');
	const show = asked.getByRole('button', { name: /^Show all: 19,400 of 20,000 characters are hidden$/ });
	await expect(show).toBeVisible();
	await expect(asked).not.toContainText('THE END');
	await fits();
	await show.click();
	expect(await whole()).toBe(fake.state.longText);
	await fits();
	await card.getByPlaceholder('Comment: another round').fill('again');
	await card.getByRole('button', { name: 'Comment', exact: true }).click(); // the card is made again from the answer
	await expect(card.getByPlaceholder('Comment: another round')).toHaveValue('');
	await expect(asked).toContainText('THE END');

	// a short one is whole, with its line breaks and no button; so is what a picker asked instead
	await page.goto(fake.front + '/_cuttle/#/requests/r-picked');
	await expect(asked.locator('p')).toHaveText('Shorten the ramp\nto 2 s', { useInnerText: true });
	await expect(asked.getByRole('button')).toHaveCount(0);
	await expect(card.getByLabel('What bob asked, picking it up')).toContainText('to 3 s, not 2');
});

// On a phone, what lies beside the screen is as good as hidden: nothing says it is there. So no
// word of the list or the card may make the page wider, or run out of its own box.
test('no text without a break puts words off a phone\'s screen', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const card = page.locator('article.card');
	const wide = () => page.evaluate(() => document.documentElement.scrollWidth);
	const past = () => card.evaluate((c) => [...c.querySelectorAll('*')].filter((e) => !e.closest('pre') && e.clientWidth > 0 && e.scrollWidth > e.clientWidth)
		.map((e) => `${e.tagName}.${e.className} ${e.textContent?.trim().slice(0, 20)}`));
	const open = async (id: string, has: string) => {
		await page.goto('about:blank');
		await page.goto(fake.front + '/_cuttle/#/requests/' + id);
		await expect(card).toContainText(has);
	};
	const inList = page.locator('nav a[href="#/requests/r-wide"]');
	try {
		// the card by itself: its request is not in the list
		fake.state.listed = (id: string) => id !== 'r-wide';
		await open('r-wide', 'TAIL-SIDE-ZZ15');
		await expect(page.locator('nav a').first()).toBeAttached(); // (a phone shows the list or the card)
		await expect(inList).toHaveCount(0);
		expect.soft(await wide(), 'the card of the wide title').toBeLessThanOrEqual(390);
		const tail = await card.getByLabel('What was asked').locator('p').evaluate((p) => {
			const r = document.createRange(), t = p.firstChild as Text, i = t.data.indexOf('Also set');
			r.setStart(t, i); r.setEnd(t, t.data.indexOf('ZZ15') + 4);
			return Math.max(...[...r.getClientRects()].map((x) => x.right));
		});
		expect.soft(tail, 'the words after the spaces').toBeLessThanOrEqual(390);
		// in the list, on the card of another request and on the list's own page
		fake.state.listed = () => true;
		await open('r-picked', 'Shorten the ramp');
		await expect(inList).toBeAttached();
		expect.soft(await wide(), 'another card').toBeLessThanOrEqual(390);
		await page.goto('about:blank');
		await page.goto(fake.front + '/_cuttle/');
		await expect(inList).toBeVisible();
		expect.soft(await wide(), 'the list').toBeLessThanOrEqual(390);
		// every other field, and the lines that scroll in their own box
		fake.state.listed = (id: string) => id !== 'r-wide';
		for (const [id, has] of [['r-words', 'comment_'], ['r-wordsq', 'question_'], ['r-wordsfail', 'error_'], ['r-lines', 'CONFLICT'], ['r-wordsci', 'cidetail_'], ['r-wordswait', 'label_']]) {
			await open(id, has);
			await expect(card.getByLabel('Activity')).toContainText(['r-lines', 'r-wordsci', 'r-wordswait'].includes(id) ? 'main.st' : 'event_');
			await expect(page.locator('nav a').first()).toBeAttached(); // (a phone shows the list or the card)
			expect.soft(await wide(), id).toBeLessThanOrEqual(390);
			expect.soft(await past(), id).toEqual([]);
		}
		// a tablet or a small window: the list and the card side by side
		await page.setViewportSize({ width: 800, height: 844 });
		expect.soft(await wide(), 'r-lines at 800').toBeLessThanOrEqual(800);
		// the panel on a unit's page
		await page.setViewportSize({ width: 390, height: 844 });
		fake.state.listed = () => true;
		await page.goto(fake.unit);
		await page.getByRole('button', { name: 'Requests', exact: true }).click();
		const list = page.getByRole('region', { name: 'Requests' }).locator('ul');
		await expect(list).toContainText('Apply_change_per_ticket');
		expect.soft(await wide(), 'the panel').toBeLessThanOrEqual(390);
		expect.soft(await list.evaluate((e) => e.scrollWidth - e.clientWidth), 'the list in the panel').toBeLessThanOrEqual(0);
	} finally { fake.state.listed = () => true; }
});

test('what moves: each case with where its answer is from, a missing one in amber, and no word that it is right', async ({ page }) => {
	const at = async (id: string) => {
		await page.goto(fake.front + '/_cuttle/#/requests/' + id);
		await expect(page.locator('article.card').getByRole('heading', { name: 'Trip P-2' })).toBeVisible();
		return page.getByLabel('What moves', { exact: true });
	};
	for (const size of [{ width: 390, height: 844 }, { width: 1280, height: 900 }]) {
		await page.setViewportSize(size);
		let s = await at('r-moves');
		await expect(s.getByRole('heading')).toHaveText('What the agent says about what moves');
		await expect(s.locator('.move').first()).toHaveText(/When a signal is lost\s+assumed by the agent\s*P-2 stops, and the trip stays latched\./);
		await expect(s).toContainText('said by the person, the agent says');
		await expect(s).toContainText('asked, the agent says');
		await expect(s.locator('.flag')).toHaveCount(1);
		await expect(s.locator('.flag.amber')).toHaveText('When more is needed than one machine can give: not said');
		await expect(s).toContainText('Cuttle checks only that each line is there, not whether an answer is right.');
		expect(await s.innerText()).not.toMatch(/✓|safe|\d of \d|complete/i);
		await expect(page.getByRole('button', { name: 'Approve' })).toBeEnabled();
		// It stands with the agent's words, before what Cuttle found.
		const order = await page.locator('article.card section').evaluateAll((x) => x.map((e) => e.getAttribute('aria-label')));
		expect(order.indexOf('What moves')).toBe(order.indexOf('What the agent says') + 1);
		expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
		if (process.env.SHOTS) await s.screenshot({ path: `${process.env.SHOTS}/moves-${size.width}.png` });
		s = await at('r-moves-none');
		await expect(s.locator('.flag.amber')).toHaveCount(5);
		if (process.env.SHOTS) await s.screenshot({ path: `${process.env.SHOTS}/moves-none-${size.width}.png` });
		s = await at('r-moves-nothing');
		await expect(s).toContainText('Only the text of a comment in the program changed.');
		await expect(s).toContainText("Cuttle can't tell whether something moves here.");
		await expect(s.locator('.flag')).toHaveCount(0);
		if (process.env.SHOTS) await s.screenshot({ path: `${process.env.SHOTS}/moves-nothing-${size.width}.png` });
		s = await at('r-moves-mute');
		await expect(s.locator('.flag.amber')).toHaveText("The agent didn't say whether something moves here, and Cuttle can't tell.");
		if (process.env.SHOTS) await s.screenshot({ path: `${process.env.SHOTS}/moves-mute-${size.width}.png` });
		s = await at('r-moves-bare');
		await expect(s.locator('.flag.amber')).toHaveText("The agent says that nothing moves, and gave no reason. Cuttle can't tell whether something moves here.");
		if (process.env.SHOTS) await s.screenshot({ path: `${process.env.SHOTS}/moves-bare-${size.width}.png` });
	}
	// a change that touches nothing that controls has none of it
	await expect(await at('r-20261209-0007')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Approve' })).toBeVisible();
});

test('an applied request can be reverted; a review request cannot', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-applied');
	await expect(page.locator('section[aria-label="Result"]')).toContainText('Applied to every unit');
	await expect(page.getByRole('button', { name: 'Revert this change' })).toBeVisible();
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.getByRole('button', { name: 'Approve' })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Revert this change' })).toHaveCount(0);
});

test('a queued request says why and shows the rebase conflict as text', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-queued');
	await expect(page.locator('section[aria-label="Queued"]')).toContainText('rebased');
	await expect(page.locator('section[aria-label="Queued"] pre')).toContainText('Merge conflict in units/lift-station/programs/main.st');
});

test('attachments are download links; the activity log merges fetched and live events', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const link = page.locator('section[aria-label="Attachments"] a').first();
	await expect(link).toHaveAttribute('download', '');
	await expect(link).toHaveAttribute('href', /^\/_cuttle\/files\//);
	await expect(page.locator('section[aria-label="Attachments"] img')).toHaveCount(0);
	const log = page.locator('section[aria-label="Activity"]');
	await expect(log).toContainText('Reading the interlocks.');
	await expect(log).toContainText('Edit main.st'); // ANSI escape stripped
	await expect(log).toContainText('Live line from the agent');
});

test('on a phone the front shows the list or the card, with a way back, and links the plant screens', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await page.goto(fake.front + '/_cuttle/');
	const list = page.getByRole('navigation', { name: 'Requests' });
	await expect(list).toBeVisible();
	await expect(page.locator('article.card')).toHaveCount(0);
	await expect(page.getByLabel('Plant screens').getByRole('link').first()).toBeVisible();
	await list.locator('a[href="#/requests/r-20261209-0007"]').first().click();
	await expect(page.locator('article.card')).toBeVisible();
	await expect(list).toBeHidden(); // not stacked above the card
	await page.getByRole('link', { name: 'All requests' }).first().click();
	await expect(list).toBeVisible();
	await expect(page.locator('article.card')).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	// a wide window still shows both
	await page.setViewportSize({ width: 1280, height: 800 });
	await list.locator('a[href="#/requests/r-20261209-0007"]').first().click();
	await expect(list).toBeVisible();
	await expect(page.locator('article.card')).toBeVisible();
});

test('unsent text survives going back to the list and in again, and is dropped once sent', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-q');
	const boxes = page.locator('section[aria-label="Questions"] textarea');
	await expect(boxes).toHaveCount(2);
	await boxes.nth(1).fill('Second answer');
	await page.getByRole('link', { name: 'All requests' }).last().click(); // the way back at the bottom
	await expect(page.locator('article.card')).toHaveCount(0);
	await page.goBack(); // the browser's Back returns to the card
	await expect(boxes).toHaveCount(2);
	await expect(boxes.nth(1)).toHaveValue('Second answer');
	// another request's card does not get it, and it is still there on return
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	await expect(page.locator('article.card')).toBeVisible();
	await page.goBack();
	await expect(boxes.nth(1)).toHaveValue('Second answer');
});

test('a comment typed, back, in again: still there; sent: gone', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await page.goto(fake.front + '/_cuttle/#/requests/r-20261209-0007');
	const box = page.getByPlaceholder('Comment: another round');
	await box.fill('Please latch it');
	await page.getByRole('link', { name: 'All requests' }).first().click();
	await page.locator('nav a[href="#/requests/r-20261209-0007"]').first().click();
	await expect(box).toHaveValue('Please latch it');
	await page.getByRole('button', { name: 'Comment', exact: true }).click();
	await expect(box).toHaveValue('');
	await page.getByRole('link', { name: 'All requests' }).first().click();
	await page.locator('nav a[href="#/requests/r-20261209-0007"]').first().click();
	await expect(page.getByPlaceholder('Comment: another round')).toHaveValue('');
});

test('a request that does not exist says so and leaves a way back', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 800 });
	await page.goto(fake.front + '/_cuttle/#/requests/nope');
	await expect(page.getByRole('link', { name: 'All requests' }).first()).toBeVisible();
	await expect(page.locator('article.card')).toHaveCount(0);
	await page.getByRole('link', { name: 'All requests' }).first().click();
	await expect(page.getByRole('navigation', { name: 'Requests' })).toBeVisible();
});

test('one tap answers every question with "Use your proposal"', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-q');
	const qs = page.locator('section[aria-label="Questions"]');
	await expect(qs.locator('textarea')).toHaveCount(2);
	await qs.locator('textarea').nth(0).fill('Yes, latch it');
	const posted = page.waitForRequest((r) => r.url().includes('/r-q/answer') && r.method() === 'POST');
	await qs.getByRole('button', { name: 'Use all proposals' }).click();
	const body = (await posted).postDataJSON();
	expect(body.answers.map((a: { a: string }) => a.a)).toEqual(['Yes, latch it', 'Use your proposal.']);
});

// Computed motion of the elements themselves (a spinner elsewhere on the page must not make this pass).
const motion = (page: import('@playwright/test').Page) => page.evaluate(() => {
	const cs = (e: Element | null, p?: string) => (e ? getComputedStyle(e, p) : null);
	const card = document.querySelector('article.card');
	const tappedBody = document.querySelector('details.tapped[open] > :not(summary)');
	const flash = cs(card, '::after');
	const chev = cs(document.querySelector('details > summary .icon'));
	return { card: cs(card)?.animationName, flash: flash?.animationName, chevron: chev?.transitionDuration, panel: tappedBody ? cs(tappedBody)?.animationName : 'no-panel',
		auto: Array.from(document.querySelectorAll('details[open]:not(.tapped) > :not(summary)')).map((e) => getComputedStyle(e).animationName) };
});

for (const reduce of [false, true]) {
	test(`motion (${reduce ? 'reduced' : 'normal'}): card, panel, flash and chevron ${reduce ? 'do not move' : 'animate; a panel the card opened itself does not'}`, async ({ page }) => {
		await page.emulateMedia({ reducedMotion: reduce ? 'reduce' : 'no-preference' });
		await page.goto(fake.front + '/_cuttle/#/requests/r-stale');
		await expect(page.locator('article.card')).toBeVisible();
		const first = await motion(page);
		await page.locator('details > summary').first().click();
		const mid = await motion(page);
		await page.locator('article.card').evaluate((e) => e.classList.add('fresh')); // the flash class, as a round change sets it (the stale-approve test above drives the real change)
		const after = await motion(page);
		if (reduce) {
			expect(first.card).toBe('none'); expect(after.flash).toBe('none'); expect(mid.panel).toMatch(/none|no-panel/); expect(after.chevron).toBe('0s');
		} else {
			expect(first.card).toMatch(/enter/); expect(after.card).toMatch(/enter/); expect(after.flash).toMatch(/flash/); expect(after.chevron).toBe('0.15s');
			expect(mid.panel).toMatch(/reveal/);
			expect(mid.auto.every((n: string) => n === 'none')).toBe(true); // never a fade on a panel that opened by itself
		}
	});
}

test('saved values that the new version did not take over: each with its old value, a long one folded', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-lost');
	const note = page.getByLabel("Saved values that lift-station didn't take over");
	await expect(note).toContainText('3 saved values were not taken over by lift-station.');
	await expect(note).toContainText('LevelSP: was 71.5, started at 62. Its type changed.');
	await expect(note).toContainText('OldName: was 8.5. This version no longer has it, or no longer saves it.');
	await expect(note).toContainText('The substitute on PT-101 was ended; PT-101 shows its live value again.');
	await expect(note.locator('pre')).toBeHidden();
	await note.getByText('The whole value').click();
	await expect(note.locator('pre')).toContainText('29.75]');
	for (const width of [390, 1280]) {
		await page.setViewportSize({ width, height: 900 });
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
	}
});

test('a revert says which values the change had lost, old and present, above Approve', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-revlost');
	const note = page.getByLabel('Lost by the reverted change: lift-station');
	await expect(note).toContainText("The change that this reverts lost 5 saved values of lift-station. They stay as they are now unless you tick them.");
	await expect(note).toContainText("OldName: nothing saved now, was 8.5. This revert doesn't take the old value.");
	await expect(note.getByRole('checkbox')).toHaveCount(2);
	await expect(note).toContainText('LevelSP: 62 saved now, was 71.5.');
	await expect(note).toContainText('OldName: nothing saved now, was 8.5.');
	await expect(note).toContainText("It may have lost others. Cuttle can't say which.");
	await expect(note.locator('pre').first()).toBeHidden();
	await note.getByText('The whole value').click();
	await expect(note.locator('pre').first()).toBeVisible();
	await expect(note).toContainText("Mode: was 3. Cuttle can't tell what is saved now");
	await expect(note.getByText('The beginning of the value')).toBeVisible();
	await expect(page.getByLabel('Saved values of lift-station')).toContainText('fit this change');
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	for (const width of [390, 1280]) {
		await page.setViewportSize({ width, height: 900 });
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
		expect((await note.boundingBox())!.y).toBeLessThan((await approve.boundingBox())!.y);
	}
	await page.route('**/requests/r-revlost/lost', (r) => r.abort());
	await page.reload();
	await expect(page.getByLabel('Lost by the reverted change', { exact: true })).toContainText("Cuttle couldn't look up which saved values the change that this reverts lost.");
	await expect(approve).toBeEnabled();
});

test('a ticked old value goes with the approval, and one that changed is unticked with a word on it', async ({ page }) => {
	const before = structuredClone(fake.state.revertedAnswer), sent = () => fake.state.decisions.filter((x: { id: string; action: string }) => x.id === 'r-revlost' && x.action === 'approve').map((x: { body: string }) => JSON.parse(x.body).put_back);
	const level = page.getByRole('checkbox', { name: 'Put the old value of LevelSP back' }), recipe = page.getByRole('checkbox', { name: 'Put the old value of Recipe back' });
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await page.goto(fake.front + '/_cuttle/#/requests/r-revlost');
	await expect(level).not.toBeChecked();
	for (const width of [390, 1280]) {
		await page.setViewportSize({ width, height: 900 });
		expect((await page.locator('label.back').first().boundingBox())!.height).toBeGreaterThanOrEqual(44);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
	}
	await page.getByText('Put 71.5 back').click();
	await recipe.check();
	// The ticks outlast a way back to the list, like anything typed.
	await page.goto(fake.front + '/_cuttle/#/');
	await page.goto(fake.front + '/_cuttle/#/requests/r-revlost');
	await expect(level).toBeChecked();
	const v = fake.state.revertedAnswer.reverted['lift-station'].values.find((x: { name: string }) => x.name === 'LevelSP');
	Object.assign(v, { now: '63', tick: 't-63' });
	await approve.click();
	await expect(page.getByText('Nothing was approved')).toBeVisible();
	const note = page.getByLabel('Lost by the reverted change: lift-station');
	await expect(note).toContainText('LevelSP: 63 saved now, was 71.5.');
	await expect(note).toContainText("This changed since you ticked it, so it isn't ticked any more. Look at it again.");
	await expect(level).not.toBeChecked();
	await expect(recipe).toBeChecked();
	await approve.click(); // never refused twice for the same reason
	await expect(page.getByLabel('To be put back: lift-station')).toContainText('lift-station starts with an old value of what the reverted change lost: Recipe.');
	expect(sent()).toEqual([['t-62', 't-recipe'], ['t-recipe']]);
	Object.assign(fake.details['r-revlost'], { state: 'review' });
	fake.state.revertedAnswer = before;
});

test('what approving would lose stands above Approve, and never holds it up', async ({ page }) => {
	await page.goto(fake.front + '/_cuttle/#/requests/r-losing');
	const lift = page.getByLabel('Saved values of lift-station');
	await expect(lift).toContainText('Approving this loses 3 saved values of lift-station.');
	await expect(lift).toContainText('LevelSP: 71.5 now, would start at 62. Its type changes.');
	await expect(lift).toContainText('OldName: 8.5 now. The change removes it, or no longer saves it.');
	await expect(lift).toContainText('A revert does not bring them back by itself');
	await expect(lift.getByText('Substitutes, shelved')).toBeHidden();
	await lift.getByText("What isn't checked").click();
	await expect(lift.getByText('Substitutes, shelved')).toBeVisible();
	await expect(page.getByLabel('Saved values of overview')).toContainText('The saved values of overview fit this change');
	await expect(page.getByLabel('Saved values of pump-house')).toContainText("Cuttle couldn't check what this does to the saved values of pump-house: this change was made on another version of the unit than the one that runs now, or main has a change to it that isn't running. Cuttle can check once the unit runs what main has and this change was made on that.");
	await expect(page.getByLabel('Saved values of spare')).toContainText("the saved values of spare: it isn't running. What it has saved is loaded when it starts.");
	await expect(page.getByLabel('Saved values of tank-farm')).toContainText("the saved values of tank-farm: approving this also applies another change to it, which main has and the unit doesn't run. That can be one that failed and was put back.");
	const approve = page.getByRole('button', { name: 'Approve', exact: true });
	await expect(approve).toBeEnabled();
	for (const width of [390, 1280]) {
		await page.setViewportSize({ width, height: 900 });
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
		expect((await lift.boundingBox())!.y).toBeLessThan((await approve.boundingBox())!.y);
	}
	await page.goto(fake.front + '/_cuttle/#/requests/r-unchecked');
	await expect(page.getByLabel('Saved values', { exact: true })).toContainText("Cuttle hasn't checked yet what this does to the saved values.");
	await expect(approve).toBeEnabled();
});

// Cuttle's own pages are dark to the window's edges: no browser margin, no white page behind.
test('the front\'s own pages have no white edge around them', async ({ page }) => {
	for (const scheme of ['light', 'dark'] as const) {
		await page.emulateMedia({ colorScheme: scheme });
		for (const path of ['/_cuttle/', '/_cuttle/login', '/_cuttle/#/requests/r-20261209-0007']) {
			await page.goto(fake.front + path);
			const main = page.locator('body > main');
			await expect(main).toBeVisible();
			const box = await main.evaluate((m) => { const r = m.getBoundingClientRect(); return [r.left, r.top + scrollY, innerWidth - document.documentElement.clientWidth, document.documentElement.clientWidth - r.right]; });
			expect([box[0], box[1], box[3]], path).toEqual([0, 0, 0]);
			expect(await page.evaluate(() => getComputedStyle(document.documentElement).backgroundColor), path).toBe('rgb(22, 22, 20)');
		}
	}
});

test('a ticked new initial value goes with the approval of a change', async ({ page }) => {
	const was = structuredClone(fake.details['r-stays']), values = fake.state.lostAnswer.units['lift-station'].values, v = values.find((x: { name: string }) => x.name === 'MinSpeedHz'), before = { ...v };
	const sent = () => fake.state.decisions.filter((x: { id: string; action: string }) => x.id === 'r-stays' && x.action === 'approve').map((x: { body: string }) => JSON.parse(x.body).put_back);
	const box = page.getByRole('checkbox', { name: 'Start MinSpeedHz with its new initial value' }), approve = page.getByRole('button', { name: 'Approve', exact: true });
	const note = page.getByRole('note', { name: 'Saved values that lift-station keeps' });
	await page.goto(fake.front + '/_cuttle/#/requests/r-stays');
	await expect(box).not.toBeChecked();
	for (const width of [390, 1280]) {
		await page.setViewportSize({ width, height: 900 });
		expect((await note.locator('label.back').boundingBox())!.height).toBeGreaterThanOrEqual(44);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
	}
	await page.getByText('Start with 30').click();
	Object.assign(v, { kind: 'stays', was: '26', tick: 't-26' }); // somebody writes it
	await approve.click();
	await expect(page.getByText('Nothing was approved')).toBeVisible();
	await expect(note).toContainText('MinSpeedHz stays at 26. The new initial value is 30.');
	await expect(note).toContainText("This changed since you ticked it, so it isn't ticked any more. Look at it again.");
	await expect(box).not.toBeChecked();
	await box.check();
	await approve.click();
	await expect(page.getByLabel('To start with new values: lift-station')).toContainText('lift-station starts with the new initial value of this change, not with the saved one: MinSpeedHz.');
	await expect(note).not.toContainText('MinSpeedHz');
	expect(sent()).toEqual([['t-30'], ['t-26']]);
	fake.details['r-stays'] = was;
	delete fake.state.staysAnswer;
	Object.assign(v, before);
});

test('a place in both lists of a revert says once why it is unticked', async ({ page }) => {
	const was = structuredClone(fake.details['r-revlost']), before = structuredClone(fake.state.revertedAnswer);
	Object.assign(fake.details['r-revlost'].saved[0], { stays: [{ kind: 'stays', names: ['LevelSP'] }] });
	fake.state.revertedAnswer.units = { 'lift-station': { values: [{ kind: 'stays', what: 'tag', name: 'LevelSP', was: '62', started: '50', tick: 't-50' }] } };
	await page.goto(fake.front + '/_cuttle/#/requests/r-revlost');
	await page.getByRole('checkbox', { name: 'Start LevelSP with its new initial value' }).check();
	Object.assign(fake.state.revertedAnswer.units['lift-station'].values[0], { was: '63', tick: 't-51' });
	Object.assign(fake.state.revertedAnswer.reverted['lift-station'].values.find((x: { name: string }) => x.name === 'LevelSP'), { now: '63', tick: 't-63' });
	await page.getByRole('button', { name: 'Approve', exact: true }).click();
	await expect(page.getByText('Nothing was approved')).toBeVisible();
	await expect(page.getByText("so it isn't ticked any more")).toHaveCount(1);
	fake.details['r-revlost'] = was;
	fake.state.revertedAnswer = before;
});

test('new initial values without effect are said before the approval and after it', async ({ page }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	const at = async (id: string) => {
		await page.goto(fake.front + '/_cuttle/#/requests/' + id);
		return page.getByRole('note', { name: 'Saved values that lift-station keeps' });
	};
	const box = await at('r-stays');
	await expect(box).toContainText("With this change, 6 new initial values won't take effect on lift-station: it starts with the saved values, except what you tick.");
	await expect(box.getByRole('checkbox')).toHaveCount(1);
	await expect(box).toContainText('MinSpeedHz stays at 25, still the old initial value. The new initial value is 30.');
	await expect(box).toContainText("StartDelay doesn't take its new initial value.");
	const unsure = await at('r-unsure');
	await expect(unsure).toContainText("LevelHigh starts at 61.5. The initial value is 55.");
	await expect(unsure).toContainText("Cuttle couldn't find out whether this initial value is new.");
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	const res = await at('r-stayed');
	await expect(res).toHaveCount(1); // not what was said before it as well
	await expect(res).toContainText('With this change, 6 new initial values did not take effect on lift-station: it started with the saved values.');
	await expect(res).toContainText('LevelHigh stayed at 61.5. The new initial value is 55.');
	const said = await at('r-staysaid');
	await expect(said).toContainText(/Said before the approval, .+: with this change, 6 new initial values/);
	await expect(said).toContainText('MinSpeedHz stays at the old initial value.');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('a unit that the change adds: nothing ran before', async ({ page }) => {
	for (const size of [{ width: 390, height: 844 }, { width: 1280, height: 900 }]) {
		await page.setViewportSize(size);
		for (const id of ['r-newunit', 'r-newfailed']) {
			await page.goto(fake.front + '/_cuttle/#/requests/' + id);
			await expect(page.getByLabel('Checks', { exact: true })).toContainText('"tank" is new. The same agent wrote the logic and the tests');
			if (id === 'r-newunit') await expect(page.getByLabel('Twins', { exact: true })).toContainText('"tank" is new: no unit of that name runs to compare its twin with. Judge it by itself.');
			else await expect(page.getByLabel('Result', { exact: true })).toContainText('"tank" is new, so there is no version to go back to.');
			expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
			if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${id}-${size.width}.png`, fullPage: true });
		}
	}
	// A revert that brings the unit back: it ran before.
	await page.goto(fake.front + '/_cuttle/#/requests/r-newback');
	await expect(page.getByLabel('Checks', { exact: true })).toBeVisible();
	await expect(page.getByLabel('Twins', { exact: true })).toBeVisible();
	await expect(page.locator('body')).not.toContainText('is new');
});

test('a round for the drawing: why there was one, and why it is not shown', async ({ page }) => {
	for (const size of [{ width: 390, height: 844 }, { width: 1280, height: 900 }]) {
		await page.setViewportSize(size);
		for (const [id, text] of [['r-drawn', 'Round 3 was for that. It also changed units/lift-station/programs/interlocks.st and 2 more.'], ['r-undrawn', 'Its checks failed. This is the change from before that round.']]) {
			await page.goto(fake.front + '/_cuttle/#/requests/' + id);
			const s = page.getByLabel('Round for the drawing', { exact: true });
			await expect(s).toContainText(text);
			await expect(page.getByRole('button', { name: 'Approve' })).toBeEnabled();
			if (id === 'r-undrawn') {
				const w = page.getByLabel('Warnings about the drawing', { exact: true });
				await expect(w).toContainText('1 warning about the drawing was like this before this request, and was not sent back to the agent.');
				await expect(w).toContainText('naut makes by itself');
				await expect(w.getByText('I moved the discharge pipe')).toBeHidden();
				for (const x of await w.locator('summary').all()) await x.click();
				await expect(w.getByText('I moved the discharge pipe')).toBeVisible();
				await expect(w.getByText('path.wall')).toBeVisible();
			}
			expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);
			if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${id}-${size.width}.png`, fullPage: true });
		}
	}
});
