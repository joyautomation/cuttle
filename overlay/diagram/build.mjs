// Builds the diagram viewer from the pinned Nautilus commit into
// dist/diagram/. Run after `npm run build` (which empties dist/):
//   npm run build:diagram
// The source is the commit in NAUTILUS_PIN, taken with `git archive` from
// $NAUTILUS_SRC (a Nautilus checkout) if set, else fetched from the public
// repo named in the pin (needs no token). Only what webview-ui imports is
// unpacked; dependencies install with --ignore-scripts. Nothing here is
// committed: dist/ and .diagram-cache/ are ignored.
import { execFileSync } from 'node:child_process';
import { copyFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, '..');
const pin = Object.fromEntries(readFileSync(join(here, 'NAUTILUS_PIN'), 'utf8').split('\n')
	.filter((l) => l && !l.startsWith('#')).map((l) => l.split('=')));
if (!/^[0-9a-f]{40}$/.test(pin.commit ?? '') || !pin.repo) throw new Error('NAUTILUS_PIN needs repo= and a full commit=');

const sh = (cmd, args, opts = {}) => execFileSync(cmd, args, { stdio: ['ignore', 'inherit', 'inherit'], ...opts });
const out = (cmd, args, opts = {}) => execFileSync(cmd, args, { encoding: 'utf8', ...opts });

const cache = join(root, '.diagram-cache', pin.commit);
const tree = join(cache, 'tree');
const ui = join(tree, 'tools/vscode-iec/webview-ui');
const paths = ['tools/vscode-iec/webview-ui', 'tools/vscode-iec/src', 'hmi', 'hmi-3d'];
const built = join(tree, 'tools/vscode-iec/media/dist');
// What the viewer's build put into its bundle (../bundledList.ts).
const list = join(cache, 'bundled.json');

if (!existsSync(join(built, 'fbd-flow.js')) || !existsSync(list)) {
	rmSync(cache, { recursive: true, force: true });
	mkdirSync(tree, { recursive: true });
	let src = process.env.NAUTILUS_SRC;
	if (!src) {
		src = join(cache, 'git');
		mkdirSync(src, { recursive: true });
		sh('git', ['init', '-q', src]);
		sh('git', ['-C', src, 'fetch', '-q', '--depth', '1', pin.repo, pin.commit]);
	}
	// The license files of Nautilus go into the release's archives with it.
	const licenses = out('git', ['-C', src, 'ls-tree', '--name-only', pin.commit, 'LICENSE', 'NOTICE']).split('\n').filter(Boolean);
	const tar = out('git', ['-C', src, 'archive', pin.commit, ...paths, ...licenses], { encoding: 'buffer', maxBuffer: 256 << 20 });
	execFileSync('tar', ['-x', '-C', tree], { input: tar });
	sh('npm', ['ci', '--ignore-scripts', '--no-audit', '--no-fund'], { cwd: ui });
	// Nautilus's own build, with one plugin more.
	writeFileSync(join(ui, 'vite.cuttle.config.ts'), `import base from './vite.config';
import { bundledList } from ${JSON.stringify(join(root, 'bundledList.ts'))};
const list = ${JSON.stringify(list)};
export default {
	...base,
	plugins: [...(base.plugins ?? []), bundledList(list)],
	worker: { ...base.worker, plugins: () => [...(base.worker?.plugins?.() ?? []), bundledList(list)] },
};
`);
	sh('npx', ['vite', 'build', '--config', 'vite.cuttle.config.ts'], { cwd: ui });
}

mkdirSync(join(root, '.bundled'), { recursive: true });
copyFileSync(list, join(root, '.bundled', 'diagram.json'));

const dest = join(root, 'dist', 'diagram');
rmSync(dest, { recursive: true, force: true });
mkdirSync(dest, { recursive: true });
copyFileSync(join(built, 'fbd-flow.js'), join(dest, 'fbd-flow.js'));
copyFileSync(join(built, 'fbd-flow.css'), join(dest, 'fbd-flow.css'));
copyFileSync(join(here, 'host.html'), join(dest, 'host.html'));
copyFileSync(join(here, 'host.js'), join(dest, 'host.js'));
const sum = (f) => createHash('sha256').update(readFileSync(join(dest, f))).digest('hex').slice(0, 16);
writeFileSync(join(dest, 'BUILT_FROM'), `nautilus ${pin.commit}\nfbd-flow.js ${sum('fbd-flow.js')}\nfbd-flow.css ${sum('fbd-flow.css')}\n`);
console.log(`diagram viewer from nautilus ${pin.commit.slice(0, 9)} -> dist/diagram/`);
