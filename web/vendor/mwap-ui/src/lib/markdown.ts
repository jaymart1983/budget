// Safe Markdown block tokenizer for rendering structured Svelte DOM without raw HTML injection.

export type MarkdownBlock =
	| { kind: 'heading'; level: 1 | 2 | 3; text: string }
	| { kind: 'code'; lang: string; text: string }
	| { kind: 'list'; items: string[] }
	| { kind: 'paragraph'; text: string };

export function parseMarkdownBlocks(source: string): MarkdownBlock[] {
	const lines = source.replace(/\r\n/g, '\n').split('\n');
	const blocks: MarkdownBlock[] = [];
	let i = 0;

	while (i < lines.length) {
		const line = lines[i];
		if (!line.trim()) {
			i++;
			continue;
		}
		if (line.startsWith('```')) {
			const lang = line.slice(3).trim();
			const buf: string[] = [];
			i++;
			while (i < lines.length && !lines[i].startsWith('```')) {
				buf.push(lines[i]);
				i++;
			}
			i++; // skip closing fence
			blocks.push({ kind: 'code', lang, text: buf.join('\n') });
			continue;
		}
		const heading = line.match(/^(#{1,3})\s+(.*)$/);
		if (heading) {
			blocks.push({
				kind: 'heading',
				level: heading[1].length as 1 | 2 | 3,
				text: heading[2].trim()
			});
			i++;
			continue;
		}
		if (/^[-*]\s+/.test(line)) {
			const items: string[] = [];
			while (i < lines.length && /^[-*]\s+/.test(lines[i])) {
				items.push(lines[i].replace(/^[-*]\s+/, '').trim());
				i++;
			}
			blocks.push({ kind: 'list', items });
			continue;
		}
		const para: string[] = [];
		while (
			i < lines.length &&
			lines[i].trim() !== '' &&
			!lines[i].startsWith('```') &&
			!/^(#{1,3})\s+/.test(lines[i]) &&
			!/^[-*]\s+/.test(lines[i])
		) {
			para.push(lines[i]);
			i++;
		}
		blocks.push({ kind: 'paragraph', text: para.join(' ') });
	}
	return blocks;
}
