// Attachment rules: png, jpeg, pdf, svg, txt, csv; 20 MB each; at most 10.
export const MAX_FILES = 10;
export const MAX_BYTES = 20 * 1024 * 1024;
export const ALLOWED = new Set([
	'image/png', 'image/jpeg', 'application/pdf', 'image/svg+xml', 'text/plain', 'text/csv',
]);
const EXT: Record<string, string> = {
	png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', pdf: 'application/pdf',
	svg: 'image/svg+xml', txt: 'text/plain', csv: 'text/csv',
};

const mimeOf = (f: { name: string; type: string }) =>
	f.type || EXT[f.name.split('.').pop()?.toLowerCase() ?? ''] || '';

/** Split picked files into the ones to keep and a message per refused file.
 * UX pre-check only: `type` comes from the extension and can be spoofed. The
 * server must sniff the content (magic bytes) and enforce 20 MB and 10 files
 * while streaming (bad_type, too_large). */
export function accept(have: File[], picked: File[]): { files: File[]; errors: string[] } {
	const files = [...have];
	const errors: string[] = [];
	for (const f of picked) {
		if (!ALLOWED.has(mimeOf(f))) errors.push(`${f.name}: type not allowed (png, jpeg, pdf, svg, txt, csv)`);
		else if (f.size > MAX_BYTES) errors.push(`${f.name}: over 20 MB`);
		else if (files.length >= MAX_FILES) errors.push(`${f.name}: at most ${MAX_FILES} files`);
		else files.push(f);
	}
	return { files, errors };
}
