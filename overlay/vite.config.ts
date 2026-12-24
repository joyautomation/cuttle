import { defineConfig } from 'vitest/config';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import { bundledList } from './bundledList.ts';

// One self-contained ES module: /_cuttle/overlay.js (CSS is injected by the component's shadow root).
export default defineConfig({
	plugins: [svelte({ compilerOptions: { css: 'injected' } }), bundledList('.bundled/overlay.json')],
	// The same file: what a worker holds is in the bundle too.
	worker: { plugins: () => [bundledList('.bundled/overlay.json')] },
	build: {
		cssCodeSplit: false,
		outDir: 'dist',
		emptyOutDir: true,
		lib: { entry: 'src/main.ts', formats: ['es'], fileName: () => 'overlay.js', cssFileName: 'overlay' },
	},
	test: { environment: 'jsdom', include: ['src/**/*.test.ts'] },
});
