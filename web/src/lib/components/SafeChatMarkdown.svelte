<script lang="ts">
	// XSS-safe Markdown renderer (headings, fenced code blocks, bullet/numbered lists,
	// paragraphs, inline **bold**, *italic*, and `code`) using pure Svelte DOM nodes.
	// Zero {@html} / innerHTML.

	interface InlineSpan {
		kind: 'text' | 'bold' | 'italic' | 'code';
		text: string;
	}

	type MdBlock =
		| { kind: 'heading'; level: 1 | 2 | 3; spans: InlineSpan[] }
		| { kind: 'code'; lang: string; text: string }
		| { kind: 'ul'; items: InlineSpan[][] }
		| { kind: 'ol'; items: InlineSpan[][] }
		| { kind: 'paragraph'; spans: InlineSpan[] };

	interface Props {
		content: string;
	}

	let { content }: Props = $props();

	function parseInline(text: string): InlineSpan[] {
		const spans: InlineSpan[] = [];
		// Tokenize inline `code`, **bold**, and *italic* without raw HTML
		const re = /(`[^`]+`|\*\*[^*\n]+?\*\*|\*[^*\n]+?\*)/g;
		let lastIndex = 0;
		let match: RegExpExecArray | null;

		while ((match = re.exec(text)) !== null) {
			if (match.index > lastIndex) {
				spans.push({ kind: 'text', text: text.slice(lastIndex, match.index) });
			}
			const tok = match[0];
			if (tok.startsWith('`') && tok.endsWith('`') && tok.length >= 2) {
				spans.push({ kind: 'code', text: tok.slice(1, -1) });
			} else if (tok.startsWith('**') && tok.endsWith('**') && tok.length >= 4) {
				spans.push({ kind: 'bold', text: tok.slice(2, -2) });
			} else if (tok.startsWith('*') && tok.endsWith('*') && tok.length >= 2) {
				spans.push({ kind: 'italic', text: tok.slice(1, -1) });
			} else {
				spans.push({ kind: 'text', text: tok });
			}
			lastIndex = re.lastIndex;
		}
		if (lastIndex < text.length) {
			spans.push({ kind: 'text', text: text.slice(lastIndex) });
		}
		return spans;
	}

	function parseBlocks(source: string): MdBlock[] {
		const lines = (source || '').replace(/\r\n/g, '\n').split('\n');
		const blocks: MdBlock[] = [];
		let i = 0;

		while (i < lines.length) {
			const line = lines[i];
			if (!line.trim()) {
				i++;
				continue;
			}
			if (line.trimStart().startsWith('```')) {
				const lang = line.trimStart().slice(3).trim();
				const buf: string[] = [];
				i++;
				while (i < lines.length && !lines[i].trimStart().startsWith('```')) {
					buf.push(lines[i]);
					i++;
				}
				if (i < lines.length) i++;
				blocks.push({ kind: 'code', lang, text: buf.join('\n') });
				continue;
			}
			const heading = line.match(/^\s*(#{1,3})\s+(.*)$/);
			if (heading) {
				blocks.push({
					kind: 'heading',
					level: heading[1].length as 1 | 2 | 3,
					spans: parseInline(heading[2].trim())
				});
				i++;
				continue;
			}
			if (/^\s*[-*•]\s+/.test(line)) {
				const items: InlineSpan[][] = [];
				while (i < lines.length && /^\s*[-*•]\s+/.test(lines[i])) {
					items.push(parseInline(lines[i].replace(/^\s*[-*•]\s+/, '').trim()));
					i++;
				}
				blocks.push({ kind: 'ul', items });
				continue;
			}
			if (/^\s*\d+\.\s+/.test(line)) {
				const items: InlineSpan[][] = [];
				while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
					items.push(parseInline(lines[i].replace(/^\s*\d+\.\s+/, '').trim()));
					i++;
				}
				blocks.push({ kind: 'ol', items });
				continue;
			}
			const para: string[] = [];
			while (
				i < lines.length &&
				lines[i].trim() !== '' &&
				!lines[i].trimStart().startsWith('```') &&
				!/^\s*(#{1,3})\s+/.test(lines[i]) &&
				!/^\s*[-*•]\s+/.test(lines[i]) &&
				!/^\s*\d+\.\s+/.test(lines[i])
			) {
				para.push(lines[i].trim());
				i++;
			}
			blocks.push({ kind: 'paragraph', spans: parseInline(para.join(' ')) });
		}

		return blocks;
	}

	const blocks = $derived(parseBlocks(content));
</script>

{#snippet renderSpans(spans: InlineSpan[])}
	{#each spans as sp, idx (idx)}
		{#if sp.kind === 'bold'}
			<strong>{sp.text}</strong>
		{:else if sp.kind === 'italic'}
			<em>{sp.text}</em>
		{:else if sp.kind === 'code'}
			<code class="md-inline-code">{sp.text}</code>
		{:else}
			{sp.text}
		{/if}
	{/each}
{/snippet}

<div class="safe-chat-md">
	{#each blocks as block, bIdx (bIdx)}
		{#if block.kind === 'heading'}
			{#if block.level === 1}
				<h4>{@render renderSpans(block.spans)}</h4>
			{:else if block.level === 2}
				<h5>{@render renderSpans(block.spans)}</h5>
			{:else}
				<h6>{@render renderSpans(block.spans)}</h6>
			{/if}
		{:else if block.kind === 'code'}
			<pre class="md-code"><code>{block.text}</code></pre>
		{:else if block.kind === 'ul'}
			<ul>
				{#each block.items as item, iIdx (iIdx)}
					<li>{@render renderSpans(item)}</li>
				{/each}
			</ul>
		{:else if block.kind === 'ol'}
			<ol>
				{#each block.items as item, iIdx (iIdx)}
					<li>{@render renderSpans(item)}</li>
				{/each}
			</ol>
		{:else}
			<p>{@render renderSpans(block.spans)}</p>
		{/if}
	{/each}
</div>

<style>
	.safe-chat-md {
		font-size: 13px;
		line-height: 1.5;
		word-break: break-word;
	}
	.safe-chat-md :where(p, ul, ol, pre, h4, h5, h6) {
		margin: 0.4em 0;
	}
	.safe-chat-md > :first-child {
		margin-top: 0;
	}
	.safe-chat-md > :last-child {
		margin-bottom: 0;
	}
	.safe-chat-md :where(h4, h5, h6) {
		font-weight: 700;
		line-height: 1.3;
	}
	.safe-chat-md h4 {
		font-size: 14px;
	}
	.safe-chat-md h5 {
		font-size: 13.5px;
	}
	.safe-chat-md h6 {
		font-size: 13px;
	}
	.safe-chat-md :where(ul, ol) {
		padding-left: 18px;
		display: flex;
		flex-direction: column;
		gap: 3px;
	}
	.md-inline-code {
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
		font-size: 0.9em;
		padding: 1px 5px;
		border-radius: 5px;
		background: color-mix(in srgb, var(--text) 9%, transparent);
	}
	.md-code {
		padding: 8px 10px;
		border-radius: 8px;
		background: color-mix(in srgb, var(--text) 7%, transparent);
		border: 1px solid var(--border);
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
		font-size: 12px;
		overflow-x: auto;
	}
</style>
