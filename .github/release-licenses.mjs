// release-licenses.mjs <out> <binary>...: writes the license texts of every piece
// of third-party code in a release: the npm packages in the overlay's and the
// diagram viewer's bundles (overlay/.bundled, written by their builds), the Go
// modules in the binaries, Go itself, and Nautilus, which the viewer is built
// from. It fails, and writes nothing, for a package or module without a license
// text, for a license that isn't allowed, and for anything in a bundle that it
// can't place.
import { execFileSync } from 'node:child_process';
import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

export const ALLOWED = ['MIT', 'ISC', 'BSD-2-Clause', 'BSD-3-Clause', '0BSD', 'Apache-2.0'];

// A package that carries another's code in its own folders, rather than
// importing it: the folder, and the dependency that the code is a copy of.
const COPIES = {
	'monaco-editor': {
		'esm/vs/base/browser/dompurify/': 'dompurify',
		'esm/vs/base/common/marked/': 'marked',
		'esm/external/@vscode/diff/': '@vscode/diff',
	},
};

// A module whose license file also has terms that aren't allowed, for a part
// that isn't in a binary.
const EXCEPTIONS = {
	// Its documentation is under CC-BY-4.0; its code is Apache-2.0 and MIT.
	'github.com/modelcontextprotocol/go-sdk': ['Creative Commons'],
};

const LICENSE_FILE = /^(licen[sc]e|copying)/i;
const NOTICE_FILE = /^(notice|patents|third.?party)/i;

// The license and notice files directly in dir, by name.
export function texts(dir) {
	return readdirSync(dir, { withFileTypes: true })
		.filter((e) => e.isFile() && (LICENSE_FILE.test(e.name) || NOTICE_FILE.test(e.name)) && !/\.(go|js|ts|mjs|cjs)$/i.test(e.name))
		.map((e) => e.name)
		.sort()
		.map((name) => ({ name, license: LICENSE_FILE.test(name), text: readFileSync(join(dir, name), 'utf8') }));
}

// An SPDX expression of package.json: of "A OR B" one will do, of "A AND B" both.
export function allowedExpression(expression) {
	const e = String(expression).replace(/^\((.*)\)$/, '$1');
	if (e.includes('(')) return false;
	return e.split(' OR ').some((all) => all.split(' AND ').every((id) => ALLOWED.includes(id.trim())));
}

// What a Go module's license file grants, by its wording: a module says it no
// other way.
export function classify(text) {
	const t = text.replace(/\s+/g, ' ');
	const found = [];
	if (/Permission is hereby granted, free of charge/i.test(t)) found.push('MIT');
	if (/Permission to use, copy, modify, and\/or distribute this software/i.test(t)) found.push('ISC');
	if (/Apache License,? Version 2\.0/i.test(t)) found.push('Apache-2.0');
	if (/Redistribution and use in source and binary forms/i.test(t)) {
		found.push(/Neither the name|names? of (its|the) (contributors|authors)|may not be used to endorse/i.test(t) ? 'BSD-3-Clause' : 'BSD-2-Clause');
	}
	for (const [name, wording] of REFUSED) if (wording.test(t)) found.push(name);
	return found;
}

// Terms to know again, so that a file that grants one license and adds another
// isn't taken for the first alone.
const REFUSED = [
	['GNU General Public License', /GNU (Affero |Lesser |Library )?General Public License/i],
	['Mozilla Public License', /Mozilla Public License/i],
	['Eclipse Public License', /Eclipse Public License/i],
	['Server Side Public License', /Server Side Public License/i],
	['Business Source License', /Business Source License/i],
	['Commons Clause', /Commons Clause/i],
	['Creative Commons', /Creative Commons|\bCC[- ]BY\b/i],
	['BSD advertising clause', /All advertising materials/i],
	['Unlicense', /free and unencumbered software/i],
	['non-commercial terms', /non-?commercial/i],
];

// The licenses that the license files among these grant, each of them allowed.
export function granted(what, files, excepted = []) {
	const licenses = new Set();
	const licensed = files.filter((f) => f.license);
	if (!licensed.length) throw new Error(`${what} has no license text`);
	for (const f of licensed) {
		const found = classify(f.text).filter((l) => !excepted.includes(l));
		if (!found.length) throw new Error(`${what}: ${f.name} is no license that is known here`);
		for (const l of found) {
			if (!ALLOWED.includes(l)) throw new Error(`${what}: ${f.name} has ${l}, which isn't allowed (${ALLOWED.join(', ')})`);
			licenses.add(l);
		}
	}
	return [...licenses].sort().join(', ');
}

// The npm packages in a bundle: ids are the build's modules (bundledList.ts),
// tool is the folder whose node_modules built it, own are the folders whose
// code is ours or comes with its own license (Nautilus).
export function npmPackages(ids, tool, own) {
	const found = new Set();
	const add = (dir) => found.add(dir);
	// The folders of COPIES that a module was in, of the packages that are here.
	const copied = new Map();
	for (const id of ids) {
		// Code that the build tools put into the bundle themselves.
		const virtual = id.match(/^\0?(rolldown|vite)\//);
		if (virtual) {
			add(join(tool, 'node_modules', virtual[1]));
			continue;
		}
		const path = id.split('?')[0];
		const parts = path.split('/node_modules/');
		if (parts.length === 1) {
			if (own.some((dir) => !relative(dir, path).startsWith('..' + sep))) continue;
			throw new Error(`in a bundle, and neither a package's nor ours: ${JSON.stringify(id)}`);
		}
		const rest = parts.pop().split('/');
		const name = rest.splice(0, rest[0].startsWith('@') ? 2 : 1).join('/');
		const modules = parts.join('/node_modules/') + '/node_modules';
		add(join(modules, name));
		if (!COPIES[name]) continue;
		const inside = rest.join('/');
		if (!copied.has(name)) copied.set(name, new Set());
		const external = inside.match(/^esm\/external\/((?:@[^/]+\/)?[^/]+)\//);
		if (external && !COPIES[name][external[0]]) throw new Error(`${name} carries ${external[1]}, which COPIES doesn't name`);
		for (const [folder, of] of Object.entries(COPIES[name])) {
			if (!inside.startsWith(folder)) continue;
			copied.get(name).add(folder);
			const nested = join(modules, name, 'node_modules', of);
			add(existsSync(nested) ? nested : join(modules, of));
		}
	}
	// A copy that has moved would leave the list without a word.
	for (const [name, seen] of copied) {
		const gone = Object.keys(COPIES[name]).find((folder) => !seen.has(folder));
		if (gone) throw new Error(`no module of ${name} is in ${gone}: look where the copy of ${COPIES[name][gone]} went`);
	}
	return [...found].map((dir) => {
		const pkg = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'));
		const what = `npm package ${pkg.name} ${pkg.version}`;
		// A new dependency of a package that copies code in may be copied too.
		for (const dep of COPIES[pkg.name] ? Object.keys(pkg.dependencies ?? {}) : []) {
			if (!Object.values(COPIES[pkg.name]).includes(dep)) throw new Error(`${what} depends on ${dep}: look whether it carries a copy, and add it to COPIES`);
		}
		if (!pkg.license) throw new Error(`${what} names no license`);
		if (!allowedExpression(pkg.license)) throw new Error(`${what}: license ${pkg.license} isn't allowed (${ALLOWED.join(', ')})`);
		const files = texts(dir);
		if (!files.some((f) => f.license)) throw new Error(`${what} has no license text in ${dir}`);
		return { what, license: pkg.license, files };
	});
}

// A Go module: root is its folder, dirs are those of its packages that are in a
// binary. A folder on the way to one may hold a license of its own.
export function goModule(path, version, root, dirs) {
	const what = `Go module ${path} ${version}`;
	const folders = new Set([root]);
	for (let dir of dirs) {
		for (; dir !== root && !relative(root, dir).startsWith('..'); dir = dirname(dir)) folders.add(dir);
	}
	const files = [...folders].sort().flatMap((dir) => texts(dir).map((f) => ({ ...f, name: join(relative(root, dir), f.name) })));
	if (!files.some((f) => f.license && !f.name.includes('/'))) throw new Error(`${what} has no license text`);
	return { what, license: granted(what, files, EXCEPTIONS[path]), files };
}

export function render(entries) {
	const sorted = [...new Map(entries.map((e) => [e.what, e])).values()].sort((a, b) => (a.what < b.what ? -1 : 1));
	const line = '='.repeat(72);
	return (
		'Third-party code in Cuttle and its license texts. This file covers every\n' +
		"archive of the release: cuttle-mcp's own holds less than is listed here.\n" +
		'Generated by .github/release-licenses.mjs.\n\n' +
		sorted.map((e) => `- ${e.what} (${e.license})\n`).join('') +
		sorted.map((e) => `\n${line}\n${e.what} (${e.license})\n${line}\n` + e.files.map((f) => `\n--- ${f.name} ---\n\n${f.text.trimEnd()}\n`).join('')).join('')
	);
}

const go = (args, env) => execFileSync('go', args, { encoding: 'utf8', env: { ...process.env, ...env }, maxBuffer: 64 << 20 });

// The modules that are in the built binaries, as the binaries themselves say.
export function goModules(binaries, run = go) {
	const modules = new Map();
	for (const binary of binaries) {
		const info = run(['version', '-m', binary]).split('\n').map((l) => l.trim().split(/\s+/));
		const setting = (name) => info.find((f) => f[0] === 'build' && f[1]?.startsWith(name + '='))?.[1].slice(name.length + 1);
		const main = info.find((f) => f[0] === 'path')?.[1];
		const env = { GOOS: setting('GOOS'), GOARCH: setting('GOARCH'), CGO_ENABLED: '0' };
		if (!main || !env.GOOS || !env.GOARCH) throw new Error(`${binary} doesn't say what it was built from`);
		if (info.some((f) => f[0] === '=>')) throw new Error(`${binary} holds a replaced module, which this can't place`);
		const linked = info.filter((f) => f[0] === 'dep').map((f) => `${f[1]} ${f[2]}`);
		const format = '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}\t{{end}}{{end}}{{.Dir}}';
		const seen = new Set();
		for (const l of run(['list', '-deps', '-f', format, main], env).split('\n')) {
			const [key, root, dir] = l.split('\t');
			if (!dir) continue;
			seen.add(key);
			if (!modules.has(key)) modules.set(key, { root, dirs: new Set() });
			modules.get(key).dirs.add(dir);
		}
		const missing = linked.filter((k) => !seen.has(k));
		if (missing.length) throw new Error(`${binary} holds modules that go list doesn't name: ${missing.join(', ')}`);
	}
	return [...modules].map(([key, m]) => goModule(...key.split(' '), m.root, [...m.dirs]));
}

function main(out, binaries) {
	if (!out || !binaries.length) throw new Error('usage: release-licenses.mjs <out> <binary>...');
	const repo = resolve(dirname(fileURLToPath(import.meta.url)), '..');
	const overlay = join(repo, 'overlay');
	const pin = readFileSync(join(overlay, 'diagram/NAUTILUS_PIN'), 'utf8').match(/^commit=([0-9a-f]{40})$/m)[1];
	const tree = join(overlay, '.diagram-cache', pin, 'tree');
	const list = (name) => {
		const ids = JSON.parse(readFileSync(join(overlay, '.bundled', name + '.json'), 'utf8'));
		if (!ids.length) throw new Error(`overlay/.bundled/${name}.json is empty`);
		return ids;
	};
	const entries = [
		...npmPackages(list('overlay'), overlay, [join(overlay, 'src')]),
		...npmPackages(list('diagram'), join(tree, 'tools/vscode-iec/webview-ui'), [tree]),
		...goModules(binaries),
	];

	const goroot = go(['env', 'GOROOT']).trim();
	const goFiles = texts(goroot);
	const goName = `Go ${go(['env', 'GOVERSION']).trim().slice(2)} (runtime and standard library)`;
	entries.push({ what: goName, license: granted(goName, goFiles), files: goFiles });

	const nautilus = texts(tree);
	const nautilusName = `Nautilus ${pin.slice(0, 9)} (the diagram viewer, and pages of its documentation)`;
	entries.push({ what: nautilusName, license: granted(nautilusName, nautilus), files: nautilus });

	// Code copied into our own source, each with its license beside it.
	for (const name of readdirSync(join(overlay, 'src')).filter((n) => n.endsWith('-LICENSE')).sort()) {
		const files = [{ name, license: true, text: readFileSync(join(overlay, 'src', name), 'utf8') }];
		const what = `${name.replace(/-LICENSE$/, '').toLowerCase()} (copied into the overlay)`;
		entries.push({ what, license: granted(what, files), files });
	}

	writeFileSync(out, render(entries));
	console.log(`release-licenses: ${new Set(entries.map((e) => e.what)).size} entries`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	try {
		main(process.argv[2], process.argv.slice(3));
	} catch (e) {
		console.error(`release-licenses: ${e.message}`);
		process.exit(1);
	}
}
