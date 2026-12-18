// Read-only, text-only: no editing, no clickable links in comments or strings.
export const EDITOR_OPTIONS = {
	readOnly: true, domReadOnly: true, links: false, minimap: { enabled: false }, scrollBeyondLastLine: false,
	automaticLayout: true, theme: 'vs-dark', lineNumbers: 'on', renderWhitespace: 'none', contextmenu: false,
} as const;
