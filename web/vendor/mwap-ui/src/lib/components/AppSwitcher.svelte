<script lang="ts">
	import type { SSOApp } from '../api.js';
	import { buildSsoLaunchHref } from '../api.js';

	interface Props {
		apps: SSOApp[];
		currentSlug?: string;
		label?: string;
		align?: 'left' | 'right';
	}

	let { apps, currentSlug = '', label = 'Apps', align = 'right' }: Props = $props();

	let open = $state(false);
	let wrapEl: HTMLDivElement | undefined = $state();
	let triggerEl: HTMLButtonElement | undefined = $state();
	let menuEl: HTMLDivElement | undefined = $state();

	const menuId = 'mwap-app-switcher-menu';
	const normalizedCurrent = $derived(currentSlug.trim().toLowerCase());

	function closeMenu(restoreFocus = false) {
		open = false;
		if (restoreFocus) {
			triggerEl?.focus();
		}
	}

	function toggleMenu() {
		open = !open;
	}

	function handleWindowClick(event: MouseEvent) {
		if (!open || !wrapEl) return;
		const target = event.target;
		if (target instanceof Node && !wrapEl.contains(target)) {
			closeMenu(false);
		}
	}

	function handleKeydown(event: KeyboardEvent) {
		if (!open) return;
		if (event.key === 'Escape') {
			event.preventDefault();
			closeMenu(true);
			return;
		}
		if (!menuEl) return;
		const items = Array.from(menuEl.querySelectorAll<HTMLAnchorElement>('a[role="menuitem"]'));
		if (items.length === 0) return;
		const activeIdx = items.indexOf(document.activeElement as HTMLAnchorElement);
		if (event.key === 'ArrowDown') {
			event.preventDefault();
			items[(activeIdx + 1) % items.length]?.focus();
		} else if (event.key === 'ArrowUp') {
			event.preventDefault();
			items[(activeIdx - 1 + items.length) % items.length]?.focus();
		} else if (event.key === 'Home') {
			event.preventDefault();
			items[0]?.focus();
		} else if (event.key === 'End') {
			event.preventDefault();
			items[items.length - 1]?.focus();
		}
	}

	function appInitials(app: SSOApp): string {
		const src = (app.name || app.slug || '?').trim();
		const parts = src.split(/\s+/).filter(Boolean);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

	function hostLabel(origin: string): string {
		try {
			return new URL(origin).host;
		} catch {
			return origin;
		}
	}

	$effect(() => {
		if (!open) return;
		const timer = setTimeout(() => {
			menuEl?.querySelector<HTMLAnchorElement>('a[role="menuitem"]')?.focus();
		}, 0);
		return () => clearTimeout(timer);
	});
</script>

<svelte:window onclick={handleWindowClick} onkeydown={handleKeydown} />

{#if apps.length > 0}
	<div class="switcher" bind:this={wrapEl}>
		<button
			bind:this={triggerEl}
			type="button"
			class="mwap-btn switcher-trigger"
			aria-haspopup="menu"
			aria-expanded={open}
			aria-controls={menuId}
			aria-label="Switch federated app"
			onclick={toggleMenu}
		>
			<svg width="18" height="18" viewBox="0 0 18 18" fill="currentColor" aria-hidden="true">
				<rect x="1.5" y="1.5" width="3.5" height="3.5" rx="0.8" />
				<rect x="7.25" y="1.5" width="3.5" height="3.5" rx="0.8" />
				<rect x="13" y="1.5" width="3.5" height="3.5" rx="0.8" />
				<rect x="1.5" y="7.25" width="3.5" height="3.5" rx="0.8" />
				<rect x="7.25" y="7.25" width="3.5" height="3.5" rx="0.8" />
				<rect x="13" y="7.25" width="3.5" height="3.5" rx="0.8" />
				<rect x="1.5" y="13" width="3.5" height="3.5" rx="0.8" />
				<rect x="7.25" y="13" width="3.5" height="3.5" rx="0.8" />
				<rect x="13" y="13" width="3.5" height="3.5" rx="0.8" />
			</svg>
			<span class="switcher-label">{label}</span>
		</button>

		{#if open}
			<div
				bind:this={menuEl}
				id={menuId}
				class="switcher-menu"
				class:align-left={align === 'left'}
				role="menu"
				aria-label="Federated apps"
			>
				<div class="switcher-head">Switch App</div>
				{#each apps as app (app.slug)}
					{@const isCurrent = normalizedCurrent !== '' && app.slug.toLowerCase() === normalizedCurrent}
					<a
						href={isCurrent ? '/' : buildSsoLaunchHref(app.slug)}
						class="switcher-item"
						class:current={isCurrent}
						role="menuitem"
						aria-current={isCurrent ? 'page' : undefined}
						onclick={() => closeMenu(false)}
					>
						<span class="switcher-badge" aria-hidden="true">{appInitials(app)}</span>
						<span class="switcher-meta">
							<strong>{app.name || app.slug}</strong>
							<small>{hostLabel(app.origin)}</small>
						</span>
						{#if isCurrent}
							<span class="mwap-pill ok switcher-current-pill">Current</span>
						{/if}
					</a>
				{/each}
			</div>
		{/if}
	</div>
{/if}

<style>
	.switcher {
		position: relative;
		display: inline-flex;
	}
	.switcher-trigger {
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		gap: var(--sp-2);
		font-size: var(--text-sm);
	}
	.switcher-menu {
		position: absolute;
		top: calc(100% + var(--sp-2));
		right: 0;
		z-index: 60;
		width: min(300px, calc(100vw - 2 * var(--sp-4)));
		max-height: min(70dvh, 420px);
		overflow-y: auto;
		padding: var(--sp-2);
		display: grid;
		gap: var(--sp-1);
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--r-lg);
		box-shadow: var(--shadow-md);
	}
	.switcher-menu.align-left {
		right: auto;
		left: 0;
	}
	.switcher-head {
		padding: var(--sp-1) var(--sp-2);
		font-size: var(--text-xs);
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}
	.switcher-item {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		min-height: var(--touch);
		padding: var(--sp-2);
		border-radius: var(--r-md);
		color: var(--text);
		text-decoration: none;
	}
	.switcher-item:hover,
	.switcher-item:focus-visible {
		background: var(--hover);
		outline-offset: -2px;
	}
	.switcher-item.current {
		background: var(--accent-soft);
		color: var(--accent);
	}
	.switcher-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		border-radius: var(--r-md);
		background: var(--accent-soft);
		color: var(--accent);
		font-size: var(--text-xs);
		font-weight: 700;
		flex-shrink: 0;
	}
	.switcher-meta {
		display: grid;
		min-width: 0;
		flex: 1;
	}
	.switcher-meta strong,
	.switcher-meta small {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.switcher-meta strong {
		font-size: var(--text-sm);
		color: var(--text);
	}
	.switcher-item.current .switcher-meta strong {
		color: var(--accent);
	}
	.switcher-meta small {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.switcher-current-pill {
		flex-shrink: 0;
	}
</style>
