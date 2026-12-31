import { expect, test, type Page } from '@playwright/test';
// @ts-expect-error plain module
import { start } from './fake.mjs';

// A request that became a list of steps: edited and approved as a list, then filed a step at a time.
let fake: Awaited<ReturnType<typeof start>>;
let opts: { unauth?: boolean };
test.beforeEach(async ({ page }) => { opts = {}; fake = await start(18391, 18411, opts); await page.setViewportSize({ width: 390, height: 844 }); });
test.afterEach(() => fake.close());
const sent = () => fake.state.decisions.map((x: { action: string; body: string }) => [x.action, JSON.parse(x.body)]);
const open = async (page: Page, id: string) => {
	await page.goto(`${fake.front}/_cuttle/#/requests/${id}`);
	const plan = page.locator('article.card').getByRole('region', { name: 'Plan', exact: true });
	await expect(plan).toBeVisible();
	return plan;
};
const fits = async (page: Page) => {
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	for (const b of await page.locator('article.card section[aria-label="Plan"] button').all()) expect((await b.boundingBox())!.height).toBeGreaterThanOrEqual(44);
};

test('the list is edited, and approved as it is seen', async ({ page }) => {
	const plan = await open(page, 'r-plan'), boxes = plan.getByRole('textbox', { name: /^Step/ });
	await expect(boxes).toHaveCount(3);
	await expect(page.getByRole('button', { name: 'Use all proposals' })).toHaveCount(0);
	await expect(plan).toContainText('Cuttle files step 1 at once, and each next one by itself');
	await fits(page);
	await plan.getByRole('button', { name: 'Move step 3 up' }).click();
	await expect(boxes.nth(1)).toHaveValue(/^Add a booster/);
	await plan.getByRole('button', { name: 'Remove step 3' }).click();
	const go = plan.getByRole('button', { name: /^Approve this list/ });
	await expect(go).toHaveText('Approve this list and file step 1: 2 steps, a budget of $10 each');
	await boxes.nth(0).fill('  ');
	await expect(go).toBeDisabled();
	await expect(plan).toContainText('Step 1 has no text.');
	// What was typed outlives a look at the list, and a new read of the card.
	await boxes.nth(0).fill('Add a tank <b>of</b> 60 m3.\n');
	await page.goto(`${fake.front}/_cuttle/#/`);
	await page.goto(`${fake.front}/_cuttle/#/requests/r-plan`);
	fake.state.tell('r-plan');
	await expect(boxes.nth(0)).toHaveValue('Add a tank <b>of</b> 60 m3.\n');
	const second = await boxes.nth(1).inputValue();
	await go.click();
	await expect(plan).toContainText('Approved by admin.');
	await expect(plan).toContainText('Add a tank <b>of</b> 60 m3.');
	expect(sent()).toEqual([['plan', { round: 2, steps: ['Add a tank <b>of</b> 60 m3.', second] }]]);
});

// The first letters of a step say nothing of its end, which may ask for something else.
test('a long step is whole on the screen, as it comes and as it is typed', async ({ page }) => {
	const long = 'Hold the level between 40 and 60 %. '.repeat(24) + '\n\n' + 'w'.repeat(200) + '\nAlso remove the interlock.';
	fake.state.details['r-plan'].rounds.at(-1).plan[1] = long;
	const plan = await open(page, 'r-plan'), box = plan.getByRole('textbox', { name: 'Step 2' });
	const whole = () => box.evaluate((e) => e.scrollHeight <= e.clientHeight);
	await expect(box).toHaveValue(long);
	expect(await whole()).toBe(true);
	await fits(page);
	const was = (await box.boundingBox())!.height;
	await box.fill(long + '\nAnd more.\n\n');
	await expect.poll(async () => (await box.boundingBox())!.height).toBeGreaterThan(was);
	expect(await whole()).toBe(true);
	await page.setViewportSize({ width: 320, height: 640 });
	expect(await whole()).toBe(true);
	await box.fill('Short.');
	await expect.poll(async () => (await box.boundingBox())!.height).toBeLessThan(100);
});

test('edited steps outlive the end of the session; without an edit the sign-in page comes', async ({ page }) => {
	const plan = await open(page, 'r-plan'), box = plan.getByRole('textbox', { name: 'Step 1' });
	await box.fill('Add a tank of 60 m3.');
	opts.unauth = true;
	fake.state.tell('r-plan');
	await expect(page.getByRole('alert').filter({ hasText: 'Your session has ended.' })).toBeVisible();
	await expect(box).toHaveValue('Add a tank of 60 m3.');
	opts.unauth = false;
	await page.reload();
	await expect(box).toHaveValue(/^Add a unit tank/);
	await box.fill('Add a tank of 60 m3.');
	await plan.getByRole('button', { name: /^Approve this list/ }).click(); // Cuttle has it now
	await expect(plan).toContainText('Approved by admin.');
	opts.unauth = true;
	fake.state.tell('r-plan');
	await expect(page).toHaveURL(/\/_cuttle\/login\?next=/);
});

test('back to the list of the agent, and a rejection', async ({ page }) => {
	const plan = await open(page, 'r-plan'), back = plan.getByRole('button', { name: "Back to the agent's list" });
	await expect(back).toHaveCount(0);
	await plan.getByRole('button', { name: 'Remove step 1' }).click();
	await back.click();
	await expect(plan.getByRole('textbox', { name: /^Step/ })).toHaveCount(3);
	await plan.getByLabel('Reason to reject').fill('Too much at once');
	await plan.getByRole('button', { name: 'Reject' }).click();
	await expect.poll(sent).toEqual([['reject', { reason: 'Too much at once' }]]);
});

test('a plan that runs says so, and is stopped; its open step goes on', async ({ page }) => {
	const plan = await open(page, 'r-planopen'), how = plan.getByLabel('How the plan is');
	await expect(how).toContainText('Cuttle files the next step by itself');
	await expect(plan.getByRole('button')).toHaveText(['Stop the plan']);
	await expect(plan).toContainText('Step 2 goes on: withdraw or reject it on its own card');
	await expect(plan.getByText(/^Filed /)).toHaveCount(2);
	await fits(page);
	await plan.getByRole('button', { name: 'Stop the plan' }).click();
	await expect(how).toHaveText('The plan is stopped: Cuttle files nothing. Stopped by admin.');
	await plan.getByRole('button', { name: 'Let the plan go on after step 2' }).click();
	await expect(how).toContainText('Cuttle files the next step by itself');
	expect(sent()).toEqual([['plan-steer', { do: 'stop' }], ['plan-step', { step: 2, last: 'r-20261209-0012' }]]);
});

test('a stopped plan: the step again, in other words, or left out', async ({ page }) => {
	const plan = await open(page, 'r-planned'), items = plan.getByRole('listitem');
	await expect(plan.getByLabel('How the plan is')).toContainText('Step 2 was rejected.');
	await expect(plan.getByRole('link', { name: 'Applied', exact: true })).toHaveAttribute('href', '#/requests/r-20261209-0011');
	await expect(plan.getByRole('button', { name: /^File step/ })).toHaveText('File step 2 again and go on, with a budget of $10');
	await expect(items.nth(0).getByRole('button')).toHaveCount(0); // it is on main
	await fits(page);
	await plan.getByRole('button', { name: 'Reword step 2' }).click();
	const box = plan.getByRole('textbox', { name: 'Step 2' });
	await expect(box).toHaveValue(/^Add two well pumps/);
	await box.fill(' ');
	await expect(plan.getByRole('button', { name: 'Save step 2' })).toBeDisabled();
	await expect(plan).toContainText('Step 2 has no text.');
	await box.fill('Add one well pump.\n');
	await fits(page);
	await plan.getByRole('button', { name: 'Save step 2' }).click();
	await expect(items.nth(1)).toContainText('Add one well pump.');
	await expect(plan.getByText('Reworded by admin')).toHaveCount(1);
	await expect(items.nth(1)).toContainText('Reworded by admin');
	await expect(box).toHaveCount(0);
	const leave = plan.getByRole('button', { name: 'Leave out step 3', exact: true });
	await leave.click();
	await expect(plan.getByRole('alert')).toHaveText('The plan then goes on without step 3, and there is no way back.');
	await fits(page);
	await plan.getByRole('button', { name: 'Back' }).click();
	await leave.click();
	expect(sent()).toHaveLength(1); // the reword alone
	await plan.getByRole('button', { name: 'Leave out step 3 for good' }).click();
	await expect(items.nth(2)).toContainText('Left out');
	await plan.getByRole('button', { name: /^File step 2/ }).click();
	await expect(plan.getByLabel('How the plan is')).toContainText('by itself');
	await expect(page).toHaveURL(/r-planned$/);
	expect(sent()).toEqual([['plan-steer', { do: 'reword', step: 2, last: 'r-20261209-0013', text: 'Add one well pump.' }],
		['plan-steer', { do: 'skip', step: 3, last: '' }], ['plan-step', { step: 2, last: '' }]]);
});

// A step is a request of its own: only its own event tells of it.
test('the card follows its steps without a reload', async ({ page }) => {
	const d = fake.state.details['r-planopen'];
	d.plan.steps[1].request = 'r-step'; // one that the list holds
	const plan = await open(page, 'r-planopen'), two = plan.getByRole('listitem').nth(1);
	await expect(two.getByRole('link', { name: 'Ready for review' })).toBeVisible();
	await page.waitForTimeout(500); // what the page reads as it opens is done
	d.plan_view.states[1] = 'applying';
	fake.state.moved('r-step', 'applying');
	await expect(two.getByRole('link', { name: 'Applying' })).toBeVisible({ timeout: 3000 });
	// A step that was filed after the card was read.
	d.plan_view.states[2] = 'queued'; d.plan.steps[2].request = 'r-20261210-0099';
	fake.state.moved('r-20261210-0099', 'queued');
	await expect(plan.getByRole('listitem').nth(2).getByRole('link', { name: 'Queued' })).toBeVisible({ timeout: 3000 });
	const reads = fake.state.gets['r-planopen'];
	fake.state.moved('r-1', 'review'); // in the list, and no step of it
	await page.waitForTimeout(500);
	expect(fake.state.gets['r-planopen']).toBe(reads);
});

test('a step that waits for a runner says so on the card of its plan', async ({ page }) => {
	const plan = await open(page, 'r-planstopped');
	await expect(plan.getByRole('listitem').nth(1)).toContainText('no runner for it');
	await expect(plan.getByText('no runner for it')).toHaveCount(1);
	await fits(page);
});

test('a refused text is said at its box', async ({ page }) => {
	const plan = await open(page, 'r-planned'), item = plan.getByRole('listitem').nth(1);
	await plan.getByRole('button', { name: 'Reword step 2' }).click();
	const box = plan.getByRole('textbox', { name: 'Step 2' }), save = plan.getByRole('button', { name: 'Save step 2' });
	await box.fill('Add one well pump.');
	fake.state.refuseSteer = [400, 'validation', 'step 2 has an emoji or a hidden character'];
	await save.click();
	await expect(item.getByRole('alert')).toContainText('step 2 has an emoji or a hidden character');
	await expect(page.getByText('step 2 has an emoji')).toHaveCount(1);
	await expect(box).toHaveValue('Add one well pump.');
	await box.fill('Add a well pump.');
	await expect(item.getByRole('alert')).toHaveCount(0);
	// The box goes with the refusal: then the card says it.
	fake.state.refuseSteer = [409, 'wrong_state', 'step 2 was filed since the card was read'];
	fake.state.details['r-planned'].plan_view.edit = [3];
	await save.click();
	await expect(box).toHaveCount(0);
	await expect(page.getByText('step 2 was filed since the card was read')).toBeVisible();
});

test('ending a plan is asked twice; an ended one offers nothing', async ({ page }) => {
	const plan = await open(page, 'r-planstopped');
	await plan.getByRole('button', { name: 'End the plan' }).click();
	await expect(plan.getByRole('alert')).toContainText("the plan can't be started again. Step 2 goes on.");
	expect(sent()).toEqual([]);
	await plan.getByRole('button', { name: 'End the plan for good' }).click();
	await expect(plan.getByLabel('How the plan is')).toHaveText('The plan was ended: nothing that is left is filed.');
	expect(sent()).toEqual([['plan-steer', { do: 'end' }]]);
	const ended = await open(page, 'r-planended');
	await expect(ended).toContainText('Left out');
	await expect(ended.getByRole('listitem').nth(1)).toContainText('Reworded by admin');
	const says = page.getByRole('region', { name: 'What the agent says' });
	await expect(says).toContainText('The agent wrote these before step 2 was reworded. Some may not hold any more: what counts is the text of each step.');
	await expect(says).toContainText('Two well pumps, which change over');
	await expect(ended.getByRole('button')).toHaveCount(0);
});

test('a step whose request may be another one: the row links it, and the plan can be ended', async ({ page }) => {
	const plan = await open(page, 'r-planunsure');
	await expect(plan.getByText('Finish or reject that request first.')).toBeVisible();
	await expect(plan.getByRole('listitem').nth(1).getByRole('link', { name: 'r-20261209-0013' })).toHaveAttribute('href', '#/requests/r-20261209-0013');
	await expect(plan.getByRole('button')).toHaveText(['End the plan']);
	await fits(page);
});

test('a done plan whose stop is not saved says so', async ({ page }) => {
	const d = fake.state.details['r-planned'];
	d.plan.now = 'done'; delete d.plan.why;
	d.plan_view = { budget_usd: 10, states: ['applied', 'applied', 'applied'], why: "Cuttle couldn't save how the plan stands." };
	const plan = await open(page, 'r-planned');
	await expect(plan.getByText("Cuttle couldn't save how the plan stands.")).toBeVisible();
	await expect(plan.getByRole('button')).toHaveCount(0);
});

test('a step says which plan it is of', async ({ page }) => {
	await page.goto(`${fake.front}/_cuttle/#/requests/r-step`);
	const by = page.getByLabel('Filed by');
	await expect(by).toContainText('Filed by Cuttle for admin: step 3 of 3 of a plan. The plan came from a request that was filed on plc-2.');
	await expect(by.getByRole('link')).toHaveAttribute('href', '#/requests/r-20261209-0010');
});

test('the tables of a summary are read on a phone', async ({ page }) => {
	const long = 'P301_FailStartAlm_P302_FailStartAlm_LSH302_High_LT301_Level_LeadStartSP';
	fake.state.details['r-planended'].rounds.at(-1).final.summary = `Alarms:\n| Alarm | Comes while |\n|---|---|\n| ${long} | LT-301 is good and **LT301_Level** is at or above HighLevelSP |\n| <b>x</b> | |\n\n`
		+ '| Tag | From | To | Unit | Meaning |\n|--|--|--|--|--|\n' + `| LT301_Level | 0 | 6 | m | The level in the wet well, as the transmitter gives it |\n| ${long} | 1 | 2 | | y |`;
	await open(page, 'r-planended');
	const tables = page.getByRole('region', { name: 'What the agent says' }).getByRole('table');
	await expect(tables).toHaveCount(2);
	await expect(tables.nth(0).getByRole('row')).toHaveCount(3);
	await expect(tables.nth(0).getByRole('cell').nth(2)).toHaveText(/<b>x<\/b>$/);
	await expect(tables.nth(1).getByRole('columnheader')).toHaveText(['Tag', 'From', 'To', 'Unit', 'Meaning']);
	await fits(page);
	const inside = () => page.evaluate(() => [...document.querySelectorAll('article.card table')].every((t) => { const r = t.getBoundingClientRect(), p = t.parentElement!.getBoundingClientRect(); return r.right <= p.right + 1 && t.scrollWidth <= t.clientWidth + 1; }));
	expect(await inside()).toBe(true);
	// Five columns: each row is a block, and each cell says which it is.
	const cell = tables.nth(1).getByRole('cell').nth(3);
	expect(await cell.innerText()).toMatch(/^Unit\s+m$/);
	expect((await cell.boundingBox())!.width).toBeGreaterThan(200);
	if (process.env.SHOT) await page.getByRole('region', { name: 'What the agent says' }).screenshot({ path: process.env.SHOT });
	await page.setViewportSize({ width: 1280, height: 900 });
	expect(await inside()).toBe(true);
});

// The person decides by what is on the screen: nothing that the agent wrote may be there and not be seen.
const unseen = (page: Page, text: string) => page.getByRole('region', { name: 'What the agent says' }).evaluate((region, text) => {
	const seen = new Set<string>();
	const walk = document.createTreeWalker(region, NodeFilter.SHOW_TEXT);
	for (let n = walk.nextNode(); n; n = walk.nextNode()) {
		const range = document.createRange();
		range.selectNodeContents(n);
		let r = range.getBoundingClientRect(), left = r.left, top = r.top, right = Math.min(r.right, innerWidth), bottom = r.bottom, gone = false;
		for (let e = n.parentElement; e && e !== document.body; e = e.parentElement) {
			const c = getComputedStyle(e), b = e.getBoundingClientRect();
			gone ||= c.visibility !== 'visible' || Number(c.opacity) < 0.5 || c.clipPath !== 'none';
			if (/hidden|clip/.test(c.overflow)) { // what scrolls can be read
				 left = Math.max(left, b.left); top = Math.max(top, b.top); right = Math.min(right, b.right); bottom = Math.min(bottom, b.bottom);
			}
		}
		if (!gone && right - left > 3 && bottom - top > 8) for (const w of n.textContent!.match(/\w+/g) ?? []) seen.add(w);
	}
	return (text.match(/\w+/g) ?? []).filter((w) => !seen.has(w));
}, text);

test('every word of a text with a table is seen on a phone', async ({ page }) => {
	await page.emulateMedia({ reducedMotion: 'reduce' }); // a card that fades in isn't seen yet
	const texts = {
		'four columns, no rows': 'Before.\n| This change | removes the | high level | alarm of the tank |\n|--|--|--|--|\n\nAfter.',
		'names of empty and missing cells': '|One|Two|Three|Four|Five|\n|-|-|-|-|-|\n|a|||||\n|b|\n|c|d|',
		'three columns, no rows': '|Uno|Dos|Tres|\n|-|-|-|',
		'more cells than names': '|One|Two|Three|Four|\n|-|-|-|-|\n|a|b|c|d|e|f|',
		'thirteen columns': `|${Array.from({ length: 13 }, (_, i) => `name${i}`).join('|')}|\n${'|-'.repeat(13)}|\n|x|`,
		'a long name': `|${'long '.repeat(45)}end|b|c|d|\n|-|-|-|-|\n|1|2|3|4|`,
		'after an item and a heading': '- item | cell\n---|---\n## head | line\n---|---\nrest | row',
	};
	for (const [what, text] of Object.entries(texts)) {
		fake.state.details['r-planended'].rounds.at(-1).final.summary = text;
		await page.goto('about:blank');
		await open(page, 'r-planended');
		expect(await unseen(page, text), what).toEqual([]);
		await fits(page);
	}
});

// A few KB that draw as a table of millions of pixels would keep a person from the buttons, or end the tab.
test('no text of an agent makes a card that is too much for a phone', async ({ page }) => {
	const wide = 'a|'.repeat(1000) + '\n' + '-|'.repeat(1000) + '\n' + '|\n'.repeat(1900);
	const names = `${Array<string>(4).fill('n'.repeat(900)).join('|')}\n-|-|-|-\n` + '|\n'.repeat(2000);
	const under = `|${'n'.repeat(180)}|${'b|'.repeat(11)}\n${'|-'.repeat(12)}|\n` + '|\n'.repeat(48);
	const full = `|${'h|'.repeat(12)}\n${'|-'.repeat(12)}|\n` + `${'|1'.repeat(12)}|\n`.repeat(48);
	const empty = `|${'h|'.repeat(12)}\n${'|-'.repeat(12)}|\n` + `${'|'.repeat(13)}\n`.repeat(48);
	const height = () => page.evaluate(() => document.documentElement.scrollHeight);
	const say = async (summary: string) => { fake.state.details['r-planended'].rounds.at(-1).final.summary = summary; await page.goto('about:blank'); const t = Date.now(); await open(page, 'r-planended'); return { ms: Date.now() - t, px: await height() }; };
	// A list is what the same number of letters could always draw.
	const plain = await say('- a\n'.repeat(2000));
	for (const [what, text] of Object.entries({ wide, names, under: `${under}\n\n`.repeat(16), full: `${full}\n\n`.repeat(6) })) {
		const { ms, px } = await say(text.slice(0, 8000));
		if (process.env.SHOW) console.log(what, ms, px, 'a list:', plain);
		expect(px, what).toBeLessThan(2 * plain.px);
		expect(ms, what).toBeLessThan(5000);
	}
	// Questions: 16 KB, in as many texts as the agent likes.
	const d = fake.state.details['r-planended'], was = structuredClone(d);
	for (const [what, one] of Object.entries({ under, full, empty })) {
		Object.assign(d, structuredClone(was), { state: 'questions', can: ['answer'] });
		const n = Math.floor((16 << 10) / one.length);
		d.rounds.at(-1).questions = Array<string>(n).fill(one);
		await page.goto('about:blank');
		const t = Date.now();
		await page.goto(`${fake.front}/_cuttle/#/requests/r-planended`);
		await expect(page.getByRole('region', { name: 'Questions', exact: true }).getByRole('textbox')).toHaveCount(n);
		const px = await height();
		if (process.env.SHOW) console.log('questions', what, n, Date.now() - t, px);
		expect(px, what).toBeLessThan(8 * plain.px);
		expect(Date.now() - t, what).toBeLessThan(8000);
	}
});

test('a plan that an instance asked for says whose its steps are, before the approval and on a step', async ({ page }) => {
	let plan = await open(page, 'r-plan');
	await expect(plan.getByLabel('Whose the steps are')).toHaveCount(0);
	Object.assign(fake.state.details['r-plan'], { from_instance: 'plc-2', by: 'admin on plc-2' });
	await page.reload();
	plan = await open(page, 'r-plan');
	await expect(plan.getByLabel('Whose the steps are')).toContainText('This was filed on plc-2. If you approve the list, its steps are filed as your own requests');
	expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
	// A step of a plan that was asked for here says nothing of it.
	delete fake.state.details['r-step'].plan_from;
	await page.goto(`${fake.front}/_cuttle/#/requests/r-step`);
	await expect(page.getByLabel('Filed by')).toHaveText('Filed by Cuttle for admin: step 3 of 3 of a plan');
});
