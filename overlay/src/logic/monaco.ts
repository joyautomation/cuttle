// Monaco is large: it is imported only when "Show logic" opens (a lazy chunk next to overlay.js).
import * as monaco from 'monaco-editor/editor/editor.api.js';
import EditorWorker from 'monaco-editor/editor/editor.worker.js?worker&inline';

(self as unknown as { MonacoEnvironment: unknown }).MonacoEnvironment = { getWorker: () => new EditorWorker() };

// Structured Text: a small tokenizer, enough to read by.
monaco.languages.register({ id: 'st' });
monaco.languages.setMonarchTokensProvider('st', {
	ignoreCase: true,
	keywords: ['PROGRAM', 'END_PROGRAM', 'FUNCTION', 'END_FUNCTION', 'FUNCTION_BLOCK', 'END_FUNCTION_BLOCK', 'VAR', 'VAR_INPUT', 'VAR_OUTPUT', 'VAR_IN_OUT', 'VAR_GLOBAL', 'END_VAR', 'IF', 'THEN', 'ELSIF', 'ELSE', 'END_IF', 'CASE', 'OF', 'END_CASE', 'FOR', 'TO', 'BY', 'DO', 'END_FOR', 'WHILE', 'END_WHILE', 'REPEAT', 'UNTIL', 'END_REPEAT', 'RETURN', 'EXIT', 'AND', 'OR', 'XOR', 'NOT', 'MOD', 'TRUE', 'FALSE', 'BOOL', 'INT', 'DINT', 'REAL', 'LREAL', 'TIME', 'STRING', 'AT', 'CONSTANT', 'RETAIN'],
	tokenizer: {
		root: [
			[/\(\*/, 'comment', '@comment'],
			[/\/\/.*$/, 'comment'],
			[/'[^']*'/, 'string'],
			[/\b\d+(\.\d+)?\b/, 'number'],
			[/[A-Za-z_][A-Za-z0-9_]*/, { cases: { '@keywords': 'keyword', '@default': 'identifier' } }],
		],
		comment: [[/\*\)/, 'comment', '@pop'], [/./, 'comment']],
	},
});

export { monaco };
