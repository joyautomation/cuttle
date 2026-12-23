// Tests of release-licenses.mjs on made-up packages and modules; release.yml
// runs it on the real ones.
import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { after, test } from 'node:test';
import { allowedExpression, classify, goModule, goModules, granted, npmPackages, render } from './release-licenses.mjs';

const top = mkdtempSync(join(tmpdir(), 'licenses-'));
after(() => rmSync(top, { recursive: true, force: true }));
let n = 0;
// files makes a folder of its own with these files in it.
function files(tree) {
	const dir = join(top, String(n++));
	mkdirSync(dir, { recursive: true });
	for (const [name, text] of Object.entries(tree)) {
		mkdirSync(dirname(join(dir, name)), { recursive: true });
		writeFileSync(join(dir, name), typeof text === 'string' ? text : JSON.stringify(text));
	}
	return dir;
}
const MIT = 'Permission is hereby granted, free of charge, to any person';
const BSD = 'Redistribution and use in source and binary forms. Neither the name of X';
const pkg = (name, more = {}) => ({ [`node_modules/${name}/package.json`]: { name: name.split('/node_modules/').pop(), version: '1.0.0', license: 'MIT', ...more }, [`node_modules/${name}/LICENSE`]: `${name}: ${MIT}` });
const names = (entries) => entries.map((e) => e.what).sort();

test('the packages of the modules in a bundle, scoped, nested and of the build tool', () => {
	const tool = files({ ...pkg('a'), ...pkg('@s/b'), ...pkg('a/node_modules/c'), ...pkg('rolldown'), 'src/x.ts': '' });
	const ids = [`${tool}/node_modules/a/i.js`, `${tool}/node_modules/@s/b/d/i.css?x`, `${tool}/node_modules/a/node_modules/c/i.js`, '\0rolldown/runtime.js', `${tool}/src/x.ts`];
	assert.deepEqual(names(npmPackages(ids, tool, [join(tool, 'src')])), ['npm package @s/b 1.0.0', 'npm package a 1.0.0', 'npm package c 1.0.0', 'npm package rolldown 1.0.0'].sort());
});

test('a module that is neither a package\'s nor ours', () => {
	const tool = files({ 'src/x.ts': '' });
	for (const id of ['/elsewhere/y.js', `${tool}/other.js`, '\0virtual:thing']) {
		assert.throws(() => npmPackages([id], tool, [join(tool, 'src')]), /neither a package's nor ours/, id);
	}
});

test('a package without a license text, without a license, or with one that is not allowed', () => {
	const cases = [
		[{ 'node_modules/a/package.json': { name: 'a', version: '1.0.0', license: 'MIT' }, 'node_modules/a/NOTICE': 'x' }, /has no license text/],
		[pkg('a', { license: undefined }), /names no license/],
		[pkg('a', { license: 'GPL-3.0-only' }), /isn't allowed/],
		[pkg('a', { license: '(MIT AND GPL-2.0)' }), /isn't allowed/],
	];
	for (const [tree, want] of cases) {
		const tool = files(tree);
		assert.throws(() => npmPackages([`${tool}/node_modules/a/i.js`], tool, []), want);
	}
});

test('a copy that a package carries is listed, and a dependency nobody looked at fails', () => {
	const tool = files({ ...pkg('monaco-editor', { dependencies: { marked: '1' } }), ...pkg('marked') });
	const id = `${tool}/node_modules/monaco-editor/esm/vs/base/common/marked/marked.js`;
	assert.deepEqual(names(npmPackages([id], tool, [])), ['npm package marked 1.0.0', 'npm package monaco-editor 1.0.0']);
	const other = files(pkg('monaco-editor', { dependencies: { fresh: '1' } }));
	assert.throws(() => npmPackages([`${other}/node_modules/monaco-editor/i.js`], other, []), /depends on fresh/);
});

test('a Go module: its license and notice files, those below it too', () => {
	const root = files({ LICENSE: MIT, NOTICE: 'note', 'in/LICENSE': BSD, 'in/pkg/p.go': '', 'out/LICENSE': 'GNU General Public License' });
	const m = goModule('m', 'v1', root, [join(root, 'in/pkg')]);
	assert.equal(m.license, 'BSD-3-Clause, MIT');
	assert.deepEqual(m.files.map((f) => f.name), ['LICENSE', 'NOTICE', 'in/LICENSE']);
});

test('a Go module without a license text, or with one that is not allowed or not known', () => {
	const cases = [
		[{ NOTICE: 'x' }, /no license text/],
		[{ 'in/LICENSE': MIT }, /no license text/],
		[{ LICENSE: 'GNU GENERAL PUBLIC LICENSE Version 3' }, /isn't allowed/],
		[{ LICENSE: `${MIT}. Commons Clause` }, /isn't allowed/],
		[{ LICENSE: 'All rights reserved.' }, /no license that is known/],
		[{ LICENSE: MIT, 'in/COPYING': 'Mozilla Public License' }, /isn't allowed/],
	];
	for (const [tree, want] of cases) {
		const root = files(tree);
		assert.throws(() => goModule('m', 'v1', root, [join(root, 'in')].filter(existsSync)), want, JSON.stringify(tree));
	}
});

test('terms beside an allowed license are not overlooked', () => {
	const added = ['Documentation is licensed under CC-BY-4.0.', 'All advertising materials mentioning X', 'for non-commercial use only', 'This is free and unencumbered software'];
	for (const more of added) {
		const root = files({ LICENSE: `${MIT}. ${more}` });
		assert.throws(() => goModule('m', 'v1', root, []), /isn't allowed/, more);
	}
	// The one module that may have Creative Commons, and nothing else with it.
	const sdk = files({ LICENSE: `${MIT}. Documentation: CC-BY-4.0.` });
	assert.equal(goModule('github.com/modelcontextprotocol/go-sdk', 'v1', sdk, []).license, 'MIT');
	const gpl = files({ LICENSE: `${MIT}. GNU General Public License` });
	assert.throws(() => goModule('github.com/modelcontextprotocol/go-sdk', 'v1', gpl, []), /isn't allowed/);
});

test("the modules that the binaries hold, as go tells them", () => {
	const root = files({ LICENSE: MIT, 'p/p.go': '' });
	const version = (...more) => ['x: go1.25', '\tpath\tex.com/c/cmd/c', '\tmod\tex.com/c\t(devel)', ...more, '\tbuild\tGOOS=linux', '\tbuild\tGOARCH=arm64'].join('\n');
	const run = (info, listed) => (args, env) => {
		if (args[0] === 'version') return info;
		assert.deepEqual([args.at(-1), env.GOOS, env.GOARCH, env.CGO_ENABLED], ['ex.com/c/cmd/c', 'linux', 'arm64', '0']);
		return listed;
	};
	const listed = `ex.com/m v1\t${root}\t${root}/p\n/usr/go/src/fmt\n`;
	const dep = '\tdep\tex.com/m\tv1\th1:x';
	assert.deepEqual(names(goModules(['b'], run(version(dep), listed))), ['Go module ex.com/m v1']);
	assert.throws(() => goModules(['b'], run(version(dep, '\tdep\tex.com/n\tv2\th1:y'), listed)), /go list doesn't name: ex.com\/n v2/);
	assert.throws(() => goModules(['b'], run(version(dep, '\t=>\t./n\t(devel)'), listed)), /replaced module/);
	assert.throws(() => goModules(['b'], run('x: go1.25', listed)), /doesn't say what it was built from/);
});

test('expressions and wordings', () => {
	assert.ok(allowedExpression('(MPL-2.0 OR Apache-2.0)'));
	assert.ok(!allowedExpression('MPL-2.0'));
	assert.ok(!allowedExpression('(MIT OR (Apache-2.0 AND GPL-2.0))'));
	assert.deepEqual(classify('Redistribution and\nuse in source and\nbinary forms'), ['BSD-2-Clause']);
});

test('the file lists every entry once, with its texts', () => {
	const e = { what: 'b', license: 'MIT', files: [{ name: 'LICENSE', text: 'text of b\n' }] };
	const out = render([e, { what: 'a', license: 'ISC', files: [{ name: 'COPYING', text: 'text of a' }] }, e]);
	assert.match(out, /- a \(ISC\)\n- b \(MIT\)\n\n/);
	assert.equal(out.split('text of b').length, 2);
	assert.ok(out.includes('--- COPYING ---\n\ntext of a\n'));
});

// What Go, Nautilus and copied code go through.
test('a notice alone is no license', () => {
	assert.throws(() => granted('Go', [{ name: 'PATENTS', license: false, text: MIT }]), /has no license text/);
});
