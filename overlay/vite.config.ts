import { defineConfig } from 'vitest/config';
import { svelte } from '@sveltejs/vite-plugin-svelte';

// One self-contained ES module: /_cuttle/overlay.js (CSS is injected by the component's shadow root).
export default defineConfig({
	plugins: [svelte({ compilerOptions: { css: 'injected' } })],
	build: {
		cssCodeSplit: false,
		outDir: 'dist',
		emptyOutDir: true,
		lib: { entry: 'src/main.ts', formats: ['es'], fileName: () => 'overlay.js', cssFileName: 'overlay' },
	},
	test: { environment: 'jsdom', include: ['src/**/*.test.ts'] },
});
