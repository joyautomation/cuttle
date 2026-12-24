// Writes down what a build put into its bundle: the ids of every chunk's
// modules, and what a stylesheet among them pulls in with a CSS @import, which
// makes no module. .github/release-licenses.mjs reads the list and collects the
// license of every package in it. It goes outside dist/, which is embedded.
// A build's workers are builds of their own, with plugins of their own
// (worker.plugins): each gets this one with the same file, and adds to it.
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';

// One set for each file, for all the plugins that write to it: the workers of a
// build and the build itself.
const lists = new Map<string, Set<string>>();

export function bundledList(file: string) {
	return {
		name: 'cuttle:bundled-list',
		apply: 'build' as const,
		generateBundle(_: unknown, bundle: Record<string, { moduleIds?: string[] }>) {
			const key = resolve(file);
			const ids = lists.get(key) ?? new Set<string>();
			lists.set(key, ids);
			for (const chunk of Object.values(bundle)) for (const id of chunk.moduleIds ?? []) add(ids, id);
			mkdirSync(dirname(file), { recursive: true });
			writeFileSync(file, JSON.stringify([...ids].sort(), null, 1) + '\n');
		},
	};
}

function add(ids: Set<string>, id: string) {
	if (ids.has(id)) return;
	ids.add(id);
	const path = id.split('?')[0];
	if (!/\.(css|svelte)$/.test(path) || !existsSync(path)) return;
	let css = readFileSync(path, 'utf8');
	if (path.endsWith('.svelte')) css = [...css.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)].map((m) => m[1]).join('\n');
	for (const m of css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/@import\s+(?:url\()?\s*['"]([^'"]+)['"]/g)) add(ids, imported(dirname(path), m[1]));
}

// The file that an @import names: beside the stylesheet, or in a package.
function imported(from: string, spec: string): string {
	const beside = resolve(from, spec);
	if (existsSync(beside)) return beside;
	const parts = spec.split('/');
	const name = parts.splice(0, spec.startsWith('@') ? 2 : 1).join('/');
	for (let dir = from; dir !== dirname(dir); dir = dirname(dir)) {
		const pkg = join(dir, 'node_modules', name);
		// A package that is a link into the source tree counts as that source.
		if (existsSync(pkg)) return join(realpathSync(pkg), ...parts);
	}
	throw new Error(`bundled-list: ${from} imports ${spec}, which is nowhere`);
}
