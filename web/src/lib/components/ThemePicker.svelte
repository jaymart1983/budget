<script lang="ts">
	import { appState, THEMES, type ThemeId } from '$lib/state.svelte';
	import { apiFetch } from '$lib/api';

	let { compact = false }: { compact?: boolean } = $props();
	let open = $state(false);

	let currentTheme = $derived(THEMES.find((t) => t.id === appState.theme) ?? THEMES[0]);

	async function selectTheme(id: ThemeId) {
		appState.applyTheme(id);
		open = false;
		try {
			await apiFetch('/api/settings/preferences', {
				method: 'PUT',
				body: JSON.stringify({ default_theme: id })
			});
		} catch {
			// Local storage already persisted theme
		}
	}
</script>

<div class="theme-picker" class:compact>
	<button
		type="button"
		class="btn btn-sm theme-trigger"
		aria-expanded={open}
		aria-label="Choose color theme"
		title="Switch color theme"
		onclick={() => (open = !open)}
	>
		<span
			class="swatch"
			style:background={currentTheme.swatchBg}
			style:border-color={currentTheme.swatchAccent}
		>
			<span class="swatch-dot" style:background={currentTheme.swatchAccent}></span>
		</span>
		{#if !compact}
			<span class="theme-label">{currentTheme.name}</span>
		{/if}
	</button>

	{#if open}
		<div class="theme-menu" role="menu" aria-label="Color Themes">
			<div class="theme-menu-title">Choose Theme</div>
			{#each THEMES as t (t.id)}
				<button
					type="button"
					role="menuitemradio"
					aria-checked={appState.theme === t.id}
					class="theme-option"
					class:selected={appState.theme === t.id}
					onclick={() => selectTheme(t.id)}
				>
					<span
						class="swatch"
						style:background={t.swatchBg}
						style:border-color={t.swatchAccent}
					>
						<span class="swatch-dot" style:background={t.swatchAccent}></span>
					</span>
					<span class="theme-opt-meta">
						<strong>{t.name}</strong>
						<span class="dim">{t.mode === 'light' ? 'Light' : 'Dark'}</span>
					</span>
					{#if appState.theme === t.id}
						<span class="pos">✓</span>
					{/if}
				</button>
			{/each}
		</div>
	{/if}
</div>

<style>
	.theme-picker {
		position: relative;
		display: inline-flex;
	}

	.theme-trigger {
		gap: 7px;
	}

	.swatch {
		width: 16px;
		height: 16px;
		border-radius: 999px;
		border: 2px solid var(--emerald);
		display: inline-grid;
		place-items: center;
		flex-shrink: 0;
	}

	.swatch-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
	}

	.theme-label {
		font-size: 12.5px;
	}

	.theme-menu {
		position: absolute;
		top: calc(100% + 6px);
		right: 0;
		z-index: 90;
		min-width: 215px;
		background: var(--bg-elevated);
		border: 1px solid var(--border-strong);
		border-radius: 12px;
		padding: 8px;
		box-shadow: var(--shadow);
		display: flex;
		flex-direction: column;
		gap: 3px;
	}

	.theme-menu-title {
		font-size: 11px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.06em;
		color: var(--text-dim);
		padding: 4px 8px;
	}

	.theme-option {
		display: flex;
		align-items: center;
		gap: 10px;
		width: 100%;
		background: transparent;
		border: 1px solid transparent;
		border-radius: 9px;
		padding: 8px;
		color: var(--text);
		cursor: pointer;
		text-align: left;
		font-family: var(--font-sans);
		font-size: 13px;
	}

	.theme-option:hover {
		background: var(--surface-hover);
	}

	.theme-option.selected {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}

	.theme-opt-meta {
		display: flex;
		flex-direction: column;
		flex: 1;
		line-height: 1.2;
	}

	.theme-opt-meta .dim {
		font-size: 11px;
	}
</style>
