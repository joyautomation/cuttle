// @vitest-environment node
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { afterAll, expect, test } from 'vitest';
import { bundledList } from '../bundledList';

const top = mkdtempSync(join(tmpdir(), 'bundled-'));
afterAll(() => rmSync(top, { recursive: true, force: true }));
function write(name: string, text: string) {
	mkdirSync(dirname(join(top, name)), { recursive: true });
	writeFileSync(join(top, name), text);
	return join(top, name);
}
let n = 0;
function listed(ids: string[]): string[] {
	const out = join(top, `out/list${n++}.json`);
	bundledList(out).generateBundle(null, { chunk: { moduleIds: ids }, asset: {} });
	return JSON.parse(readFileSync(out, 'utf8'));
}

test('what a stylesheet @imports is listed with the modules', () => {
	const font = write('node_modules/@f/mono/400.css', '');
	const deep = write('node_modules/pkg/deep.css', '');
	const beside = write('src/beside.css', "@import 'pkg/deep.css';");
	const theme = write('src/theme.css', "/* @import 'gone' */\n@import './beside.css';\n@import url('@f/mono/400.css');");
	const widget = write('src/W.svelte', "<script>// @import 'gone'</script><style>@import './theme.css';</style>");
	expect(listed([widget, '\0virtual'])).toEqual(['\0virtual', beside, deep, font, theme, widget].sort());
});

test('a package that is a link into the source counts as that source', () => {
	const real = write('linked/p.css', '');
	mkdirSync(join(top, 'ui/node_modules'), { recursive: true });
	symlinkSync(join(top, 'linked'), join(top, 'ui/node_modules/own'));
	const main = write('ui/main.css', "@import 'own/p.css';");
	expect(listed([main])).toContain(real);
});

test("an @import that is nowhere fails the build", () => {
	const bad = write('src/bad.css', "@import 'nowhere/x.css';");
	expect(() => listed([bad])).toThrow(/imports nowhere\/x.css/);
});

// A build and its two workers each have a plugin of their own for one file.
test('workers add to the list of the build, and none overwrites another', () => {
	const out = join(top, 'out/workers.json');
	const build = (id: string) => bundledList(out).generateBundle(null, { chunk: { moduleIds: [id] } });
	build('\0first-worker');
	build('\0second-worker');
	build('\0the-build');
	expect(JSON.parse(readFileSync(out, 'utf8'))).toEqual(['\0first-worker', '\0second-worker', '\0the-build']);
});
