<script lang="ts">
	import { apiFetch, ApiError, type Category } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	const CATEGORY_COLORS = [
		'#38bdf8',
		'#22c55e',
		'#6366f1',
		'#f59e0b',
		'#f97316',
		'#ec4899',
		'#14b8a6',
		'#a855f7',
		'#ef4444',
		'#64748b'
	];

	const DEFAULT_GROUPS = [
		'Daily Living',
		'Fixed Housing',
		'Transportation',
		'Family',
		'Health & Wellness',
		'Subscriptions',
		'Personal & Discretionary',
		'Savings & Goals',
		'Debt',
		'Income',
		'Transfers',
		'Living'
	];

	interface Props {
		categories: Category[];
		defaultKind?: Category['kind'];
		onCreated: (category: Category) => void;
		compact?: boolean;
	}

	let { categories, defaultKind = 'expense', onCreated, compact = false }: Props = $props();

	let open = $state(false);
	let name = $state('');
	let groupChoice = $state('Daily Living');
	let customGroup = $state('');
	let kind = $state<Category['kind']>('expense');
	let color = $state('#38bdf8');
	let saving = $state(false);
	let errorMsg = $state('');

	let groupOptions = $derived.by(() => {
		const seen = new Map<string, string>();
		for (const c of categories) {
			const g = (c.group_name || '').trim();
			if (g && !seen.has(g.toLowerCase())) seen.set(g.toLowerCase(), g);
		}
		for (const g of DEFAULT_GROUPS) {
			if (!seen.has(g.toLowerCase())) seen.set(g.toLowerCase(), g);
		}
		return Array.from(seen.values()).sort((a, b) => a.localeCompare(b));
	});

	function openForm() {
		name = '';
		kind = defaultKind;
		groupChoice = groupOptions.includes('Daily Living') ? 'Daily Living' : (groupOptions[0] ?? 'Living');
		customGroup = '';
		color = CATEGORY_COLORS[0];
		errorMsg = '';
		open = true;
	}

	async function createCategory() {
		const cleanName = name.trim();
		if (!cleanName) {
			errorMsg = 'Category name is required.';
			return;
		}
		const resolvedGroup = (groupChoice === '__custom__' ? customGroup : groupChoice).trim() || 'Living';
		saving = true;
		errorMsg = '';
		try {
			const res = await apiFetch<{ category: Category; reactivated?: boolean }>('/api/categories', {
				method: 'POST',
				body: JSON.stringify({
					name: cleanName,
					group_name: resolvedGroup,
					kind,
					color
				})
			});
			appState.notify(
				res.reactivated
					? `Restored category "${res.category.name}"`
					: `Created category "${res.category.name}"`
			);
			appState.bumpDataVersion();
			onCreated(res.category);
			open = false;
			name = '';
			customGroup = '';
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to create category.';
		} finally {
			saving = false;
		}
	}

	function handleKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			e.stopPropagation();
			void createCategory();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			open = false;
		}
	}
</script>

{#if !open}
	<button
		type="button"
		class="btn btn-ghost btn-xs quick-cat-trigger"
		class:compact
		onclick={openForm}
	>
		+ New Category
	</button>
{:else}
	<div class="quick-cat-panel stack" role="region" aria-label="Create New Category">
		<div class="row-between" style="gap: 8px;">
			<strong style="font-size: 12.5px;">New Category</strong>
			<button
				type="button"
				class="btn btn-ghost btn-xs"
				disabled={saving}
				onclick={() => (open = false)}
			>
				Cancel
			</button>
		</div>

		{#if errorMsg}
			<div class="neg" style="font-size: 12px;" role="alert">{errorMsg}</div>
		{/if}

		<div class="quick-cat-grid">
			<input
				type="text"
				class="input"
				placeholder="Category name (e.g. Pets, Lawn Care)"
				aria-label="New category name"
				maxlength="100"
				bind:value={name}
				onkeydown={handleKeydown}
			/>

			<select
				class="input"
				aria-label="Category group"
				bind:value={groupChoice}
			>
				{#each groupOptions as grp (grp)}
					<option value={grp}>{grp}</option>
				{/each}
				<option value="__custom__">+ Custom group…</option>
			</select>

			{#if groupChoice === '__custom__'}
				<input
					type="text"
					class="input"
					placeholder="Custom group name"
					aria-label="Custom group name"
					maxlength="80"
					bind:value={customGroup}
					onkeydown={handleKeydown}
				/>
			{/if}

			<select
				class="input"
				aria-label="Category kind"
				bind:value={kind}
			>
				<option value="expense">Expense</option>
				<option value="income">Income</option>
				<option value="savings">Savings</option>
				<option value="debt">Debt</option>
				<option value="transfer">Transfer</option>
				<option value="reimbursement">Reimbursement</option>
			</select>
		</div>

		<div class="row-between" style="gap: 8px; flex-wrap: wrap;">
			<div class="swatch-row" role="radiogroup" aria-label="Category color">
				{#each CATEGORY_COLORS as swatch (swatch)}
					<button
						type="button"
						class="swatch-btn"
						class:selected={color === swatch}
						style:background={swatch}
						title={swatch}
						aria-label="Select color {swatch}"
						aria-pressed={color === swatch}
						onclick={() => (color = swatch)}
					></button>
				{/each}
			</div>
			<button
				type="button"
				class="btn btn-primary btn-xs"
				disabled={saving || !name.trim()}
				onclick={createCategory}
			>
				{saving ? 'Adding…' : 'Add & Select'}
			</button>
		</div>
	</div>
{/if}

<style>
	.quick-cat-trigger {
		white-space: nowrap;
		font-size: 11.5px;
		padding: 2px 8px;
		color: var(--sky);
	}
	.quick-cat-trigger.compact {
		padding: 2px 6px;
	}
	.quick-cat-panel {
		margin-top: 6px;
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border-strong, var(--border));
		background: var(--surface-2, rgba(255, 255, 255, 0.03));
		gap: 8px;
	}
	.quick-cat-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
		gap: 8px;
	}
	.quick-cat-grid .input {
		font-size: 12.5px;
		padding: 6px 8px;
	}
	.swatch-row {
		display: flex;
		align-items: center;
		gap: 5px;
		flex-wrap: wrap;
	}
	.swatch-btn {
		width: 18px;
		height: 18px;
		border-radius: 999px;
		border: 2px solid transparent;
		padding: 0;
		cursor: pointer;
	}
	.swatch-btn.selected {
		border-color: var(--text);
		transform: scale(1.12);
	}
</style>
