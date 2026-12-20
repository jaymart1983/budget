<script lang="ts">
	interface Props {
		value: number;
		mode?: 'currency' | 'percent';
		id?: string;
		ariaLabel?: string;
		placeholder?: string;
		decimals?: number;
		disabled?: boolean;
		onchange?: (val: number) => void;
	}

	let {
		value = $bindable(0),
		mode = 'currency',
		id = undefined,
		ariaLabel = undefined,
		placeholder = '0.00',
		decimals = 2,
		disabled = false,
		onchange = undefined
	}: Props = $props();

	let focused = $state(false);
	let draft = $state('');

	function formatDisplay(num: number): string {
		if (!Number.isFinite(num)) return '';
		if (mode === 'currency') {
			return num.toLocaleString('en-US', {
				minimumFractionDigits: decimals,
				maximumFractionDigits: decimals
			});
		}
		// Percent: show up to 3 decimals, trim redundant trailing zeros while keeping at least 2 if fractional
		const fixed = num.toFixed(Math.max(2, decimals));
		return fixed.replace(/(\.\d*?[1-9])0+$/, '$1').replace(/\.00$/, '');
	}

	function formatEditable(num: number): string {
		if (!Number.isFinite(num)) return '';
		if (num === 0) return '0';
		return String(Number(num.toFixed(4)));
	}

	function parseRaw(raw: string): number {
		const cleaned = raw.replace(/[$,%\s]/g, '');
		if (!cleaned || cleaned === '.' || cleaned === '-') return 0;
		const parsed = Number(cleaned);
		return Number.isFinite(parsed) ? Math.max(0, parsed) : 0;
	}

	function handleFocus(e: FocusEvent) {
		focused = true;
		draft = formatEditable(value);
		const el = e.currentTarget as HTMLInputElement;
		requestAnimationFrame(() => el.select());
	}

	function handleInput(e: Event) {
		const el = e.currentTarget as HTMLInputElement;
		draft = el.value;
		const next = parseRaw(draft);
		value = next;
		onchange?.(next);
	}

	function handleBlur() {
		focused = false;
		const next = parseRaw(draft);
		value = next;
		onchange?.(next);
	}

	let shownValue = $derived(focused ? draft : formatDisplay(value));
</script>

<div class="money-field" class:percent={mode === 'percent'} class:disabled>
	{#if mode === 'currency'}
		<span class="affix prefix" aria-hidden="true">$</span>
	{/if}
	<input
		{id}
		type="text"
		inputmode="decimal"
		autocomplete="off"
		aria-label={ariaLabel}
		{placeholder}
		{disabled}
		class="num"
		value={shownValue}
		onfocus={handleFocus}
		oninput={handleInput}
		onblur={handleBlur}
	/>
	{#if mode === 'percent'}
		<span class="affix suffix" aria-hidden="true">%</span>
	{/if}
</div>

<style>
	.money-field {
		display: flex;
		align-items: center;
		width: 100%;
		background: var(--input-bg);
		border: 1px solid var(--border-strong);
		border-radius: 9px;
		overflow: hidden;
		transition: border-color 0.14s ease, box-shadow 0.14s ease;
	}

	.money-field:focus-within {
		border-color: var(--emerald);
		box-shadow: 0 0 0 2px rgba(16, 185, 129, 0.22);
	}

	.money-field.disabled {
		opacity: 0.6;
	}

	.affix {
		padding: 0 8px;
		color: var(--text-muted);
		font-size: 13px;
		font-weight: 600;
		user-select: none;
		flex-shrink: 0;
	}

	.affix.prefix {
		padding-right: 2px;
	}

	.affix.suffix {
		padding-left: 2px;
	}

	.money-field input {
		width: 100%;
		min-width: 0;
		border: none !important;
		background: transparent !important;
		box-shadow: none !important;
		padding: 8px 9px;
		color: var(--text);
		font-size: 13.5px;
		text-align: right;
	}

	.money-field:not(.percent) input {
		padding-left: 4px;
	}

	.money-field.percent input {
		padding-right: 4px;
	}
</style>
