<script lang="ts">
	import type { Snippet } from 'svelte';

	interface Props {
		open: boolean;
		title: string;
		onClose?: () => void;
		children: Snippet;
		footer?: Snippet;
	}

	let { open = $bindable(false), title, onClose, children, footer }: Props = $props();
	let dlgEl = $state<HTMLDialogElement | null>(null);
	let lastTrigger: HTMLElement | null = null;
	const titleId = `mwap-dlg-title-${Math.random().toString(36).slice(2, 8)}`;

	$effect(() => {
		const el = dlgEl;
		if (!el) return;
		if (open && !el.open) {
			lastTrigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
			el.showModal();
		} else if (!open && el.open) {
			el.close();
		}
	});

	$effect(() => {
		const el = dlgEl;
		if (!el || typeof HTMLDialogElement === 'undefined') return;
		// Mandatory light-dismiss fallback for browsers without native dialog closedby="any" (Safari).
		if ('closedBy' in HTMLDialogElement.prototype) return;

		const onClick = (event: MouseEvent) => {
			if (event.target !== el) return;
			const rect = el.getBoundingClientRect();
			const inside =
				rect.top <= event.clientY &&
				event.clientY <= rect.top + rect.height &&
				rect.left <= event.clientX &&
				event.clientX <= rect.left + rect.width;
			if (!inside) {
				el.close();
			}
		};
		el.addEventListener('click', onClick);
		return () => el.removeEventListener('click', onClick);
	});

	function handleNativeClose() {
		open = false;
		onClose?.();
		lastTrigger?.focus?.();
		lastTrigger = null;
	}
</script>

<dialog
	bind:this={dlgEl}
	class="mwap-dlg"
	aria-labelledby={titleId}
	{...({ closedby: 'any' } as Record<string, unknown>)}
	onclose={handleNativeClose}
>
	<header class="mwap-dlg-head">
		<h2 id={titleId} style="margin:0;font-size:var(--text-lg);">{title}</h2>
		<button type="button" class="mwap-btn" onclick={() => dlgEl?.close()} aria-label="Close dialog">
			Close
		</button>
	</header>
	<div class="mwap-dlg-body">
		{@render children()}
	</div>
	{#if footer}
		<footer class="mwap-dlg-foot">
			{@render footer()}
		</footer>
	{/if}
</dialog>
