<script lang="ts">
	import { parseMarkdownBlocks } from '../markdown.js';

	interface Props {
		content: string;
	}

	let { content }: Props = $props();
	const blocks = $derived(parseMarkdownBlocks(content));
</script>

<div class="mwap-md">
	{#each blocks as block}
		{#if block.kind === 'heading'}
			{#if block.level === 1}
				<h3>{block.text}</h3>
			{:else if block.level === 2}
				<h4>{block.text}</h4>
			{:else}
				<h5>{block.text}</h5>
			{/if}
		{:else if block.kind === 'code'}
			<pre class="mwap-md-code"><code>{block.text}</code></pre>
		{:else if block.kind === 'list'}
			<ul>
				{#each block.items as item}
					<li>{item}</li>
				{/each}
			</ul>
		{:else}
			<p>{block.text}</p>
		{/if}
	{/each}
</div>

<style>
	.mwap-md :where(p, ul, pre, h3, h4, h5) {
		margin-block: 0.5rem;
	}
	.mwap-md-code {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--code-bg);
		font-family: var(--font-mono);
		font-size: var(--text-sm);
		overflow-x: auto;
	}
</style>
