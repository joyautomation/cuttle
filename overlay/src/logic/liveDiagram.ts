import { clean } from '../safe';
import type { LogicDiagramResponse, NotDrawnUnit } from '../types';
import type { ProgramInfo } from './program';
import { diffMessage } from '../diagramKeys';

// Show logic for LD, FBD and SFC: the diagram is drawn only when it is of the very text the
// controller runs. The server hashes `naut compose` of the unit's program at the commit the unit
// runs (libraries, then the file: what GET /api/program gives as source); the page hashes the
// source it got. Equal: the model is of what runs. Anything else (an edit made on the controller,
// an unsaved library, a newer apply, a different task) draws nothing and says why. The text is
// always shown, so a missing diagram is never a missing program.

export type Post =
	| { type: 'model' | 'ldModel'; model: unknown; title: string; readOnly: true }
	// A plain sfcModel is editable on screen (toolbar, drag, rename, Del). The viewer's diff mode is
	// read-only everywhere, so the model is posted as a diff of itself: nothing is marked, and no
	// gesture can change the picture.
	| { type: 'sfcDiff'; base: unknown; head: unknown; title: string };
export interface Draw { kind: 'draw'; post: Post; notDrawn: NotDrawnUnit[]; commit: string }
export interface TextOnly { kind: 'text'; why: string }

const MSG = { fbd: 'model', ld: 'ldModel', sfc: 'sfcDiff' } as const;
const isRec = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);

export function decide(info: Pick<ProgramInfo, 'task' | 'pou' | 'language' | 'sourceSha256' | 'sourceBytes'>, r: LogicDiagramResponse): Draw | TextOnly {
	if (!isRec(r) || !isRec(r.diagram) || typeof (r as { commit?: unknown }).commit !== 'string') return { kind: 'text', why: 'No diagram: the server sent an answer that was not understood.' };
	const short = clean(String(r.commit)).slice(0, 9);
	// An empty text is never drawn: nothing runs, and equal hashes of nothing prove nothing.
	if (!info.sourceBytes) return { kind: 'text', why: 'No diagram: the controller sent no program text.' };
	if (r.diagram.fallback) return { kind: 'text', why: `No diagram: ${clean(String(r.diagram.fallback))}.` };
	if (r.task !== info.task) return { kind: 'text', why: 'No diagram: the answer was for another program.' };
	const lang = r.lang;
	if (!lang || !(lang in MSG) || lang !== info.language.toLowerCase() || !isRec(r.diagram.model)) {
		return { kind: 'text', why: 'No diagram: the server sent no model for this program.' };
	}
	if (!r.source_sha256 || r.source_sha256 !== info.sourceSha256 || r.source_bytes !== info.sourceBytes) {
		return { kind: 'text', why: `The controller runs a version that isn't the one in commit ${short}: its program or a library was changed there, or the unit is being updated. The diagram is hidden because it would not show what runs. Read the text.` };
	}
	const title = clean(info.pou || info.task);
	const notDrawn = Array.isArray(r.diagram.notDrawn) ? r.diagram.notDrawn.filter(isNotDrawn) : [];
	// Outside a diff the viewer tells rungs apart by diffId, or else by name, and transitions by id, and
	// throws on a repeat. So each rung gets its key as diffId here, and the card's keying gives each
	// transition its own id; a model without keys is text only, with the reason, never an empty canvas.
	if (lang === 'fbd') return { kind: 'draw', commit: short, notDrawn, post: { type: 'model', model: r.diagram.model, title, readOnly: true } };
	const k = diffMessage(lang, r.diagram.model, r.diagram.model);
	if ('error' in k) return { kind: 'text', why: `No diagram: ${k.error}.` };
	return {
		kind: 'draw', commit: short, notDrawn,
		post: lang === 'sfc' ? { type: 'sfcDiff', base: k.base, head: k.head, title } : { type: 'ldModel', model: apart(k.base), title, readOnly: true },
	};
}
const apart = (m: unknown) => ({ ...(m as { rungs: { key: string }[] }), rungs: (m as { rungs: { key: string }[] }).rungs.map((r) => ({ ...r, diffId: r.key })) });
const isNotDrawn = (u: unknown): u is NotDrawnUnit => isRec(u) && typeof u.name === 'string' && typeof u.kind === 'string' && typeof u.line === 'number';
