<script lang="ts">
	import { ACCENT_PRESETS, themeStore, type SchemePref } from '../theme.svelte.js';

	const schemeOptions = $derived<Array<{ value: SchemePref; label: string }>>([
		{ value: 'system', label: `System (${themeStore.systemResolved})` },
		{ value: 'light', label: 'Light' },
		{ value: 'dark', label: 'Dark' }
	]);
</script>

<section class="mwap-card" aria-label="Appearance settings">
	<h2 style="margin-block-start:0;font-size:var(--text-lg);">Appearance</h2>

	<fieldset class="group">
		<legend>Color scheme</legend>
		<div class="seg">
			{#each schemeOptions as opt}
				<button
					type="button"
					class="mwap-btn"
					class:mwap-btn-primary={themeStore.scheme === opt.value}
					aria-pressed={themeStore.scheme === opt.value}
					onclick={() => themeStore.setScheme(opt.value)}
				>
					{opt.label}
				</button>
			{/each}
		</div>
	</fieldset>

	<fieldset class="group">
		<legend>Accent color (WCAG AA)</legend>
		<div class="swatches">
			{#each ACCENT_PRESETS as preset}
				<button
					type="button"
					class="swatch"
					class:active={themeStore.accent === preset.id}
					aria-pressed={themeStore.accent === preset.id}
					onclick={() => themeStore.setAccent(preset.id)}
				>
					<span class="dot" style={`background:${preset.light};`}></span>
					<span>{preset.label}</span>
				</button>
			{/each}
		</div>
	</fieldset>

	<div class="group">
		<label for="mwap-canvas-slider">
			Canvas tint intensity: <strong>{themeStore.canvasMix}%</strong>
		</label>
		<input
			id="mwap-canvas-slider"
			type="range"
			min="0"
			max="18"
			step="2"
			value={themeStore.canvasMix}
			oninput={(e) => themeStore.setCanvasMix(Number((e.currentTarget as HTMLInputElement).value))}
		/>
	</div>
</section>

<style>
	.group {
		border: 0;
		padding: 0;
		margin-block: var(--sp-4);
	}
	legend, label {
		display: block;
		font-weight: 600;
		font-size: var(--text-sm);
		margin-bottom: var(--sp-2);
	}
	.seg {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.swatches {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.swatch {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-height: var(--touch);
		padding-inline: 12px;
		border-radius: var(--r-pill);
		border: 1px solid var(--border);
		background: var(--surface-raised);
		cursor: pointer;
	}
	.swatch.active {
		border-color: var(--accent);
		background: var(--accent-soft);
		font-weight: 600;
	}
	.dot {
		width: 14px;
		height: 14px;
		border-radius: 999px;
		forced-color-adjust: none;
	}
</style>
