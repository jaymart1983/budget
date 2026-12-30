<script lang="ts">
	import { onMount } from 'svelte';
	import { apiFetch, ApiError, fmtMoney, type Category } from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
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
		'Reimbursements',
		'Living'
	];

	interface Props {
		asModal?: boolean;
		onClose?: () => void;
		onChanged?: (activeCategories: Category[]) => void;
	}

	let { asModal = false, onClose, onChanged }: Props = $props();

	let allCategories = $state<Category[]>([]);
	let loading = $state(true);
	let errorMsg = $state('');
	let showArchived = $state(false);
	let searchQuery = $state('');

	// Add Category form state
	let newName = $state('');
	let newGroupChoice = $state('Daily Living');
	let newCustomGroup = $state('');
	let newKind = $state<Category['kind']>('expense');
	let newColor = $state('#38bdf8');
	let newMonthlyTarget = $state(0);
	let adding = $state(false);

	// Inline Edit state
	let editingId = $state<number | null>(null);
	let editName = $state('');
	let editGroupChoice = $state('Daily Living');
	let editCustomGroup = $state('');
	let editKind = $state<Category['kind']>('expense');
	let editColor = $state('#38bdf8');
	let editMonthlyTarget = $state(0);
	let busyId = $state<number | null>(null);

	function isSystemCategory(cat: Category): boolean {
		return cat.name.trim().toLowerCase() === 'uncategorized';
	}

	function kindLabel(kind: string): string {
		if (kind === 'income') return 'Income';
		if (kind === 'transfer') return 'Transfer';
		if (kind === 'savings') return 'Savings';
		if (kind === 'debt') return 'Debt';
		if (kind === 'reimbursement') return 'Reimbursement';
		return 'Expense';
	}

	let groupOptions = $derived.by(() => {
		const seen = new Map<string, string>();
		for (const c of allCategories) {
			const g = (c.group_name || '').trim();
			if (g && !seen.has(g.toLowerCase())) seen.set(g.toLowerCase(), g);
		}
		for (const g of DEFAULT_GROUPS) {
			if (!seen.has(g.toLowerCase())) seen.set(g.toLowerCase(), g);
		}
		return Array.from(seen.values()).sort((a, b) => a.localeCompare(b));
	});

	let archivedCount = $derived(allCategories.filter((c) => !c.is_active).length);
	let activeCount = $derived(allCategories.filter((c) => c.is_active).length);

	let groupedCategories = $derived.by(() => {
		const q = searchQuery.trim().toLowerCase();
		const filtered = allCategories.filter((c) => {
			if (!showArchived && !c.is_active) return false;
			if (!q) return true;
			return (
				c.name.toLowerCase().includes(q) ||
				(c.group_name || '').toLowerCase().includes(q) ||
				(c.kind || '').toLowerCase().includes(q)
			);
		});

		const byGroup = new Map<string, Category[]>();
		for (const cat of filtered) {
			const grp = (cat.group_name || 'Living').trim() || 'Living';
			const arr = byGroup.get(grp) ?? [];
			arr.push(cat);
			byGroup.set(grp, arr);
		}
		return Array.from(byGroup.entries())
			.sort(([a], [b]) => a.localeCompare(b))
			.map(([groupName, items]) => ({
				groupName,
				items: items.sort((a, b) => {
					if (a.is_active !== b.is_active) return a.is_active ? -1 : 1;
					return a.name.localeCompare(b.name);
				})
			}));
	});

	async function loadCategories(notifyParent = false) {
		loading = allCategories.length === 0;
		errorMsg = '';
		try {
			const res = await apiFetch<{ items?: Category[]; categories?: Category[] }>(
				'/api/categories?include_inactive=1'
			);
			allCategories = res.categories ?? res.items ?? [];
			if (notifyParent && onChanged) {
				onChanged(allCategories.filter((c) => c.is_active));
			}
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load categories.';
		} finally {
			loading = false;
		}
	}

	async function handleAddCategory(e: SubmitEvent) {
		e.preventDefault();
		const cleanName = newName.trim();
		if (!cleanName) return;
		const resolvedGroup = (newGroupChoice === '__custom__' ? newCustomGroup : newGroupChoice).trim() || 'Living';
		adding = true;
		errorMsg = '';
		try {
			const res = await apiFetch<{ category: Category; reactivated?: boolean }>('/api/categories', {
				method: 'POST',
				body: JSON.stringify({
					name: cleanName,
					group_name: resolvedGroup,
					kind: newKind,
					color: newColor,
					monthly_target: Math.max(0, Number(newMonthlyTarget || 0))
				})
			});
			newName = '';
			newCustomGroup = '';
			newMonthlyTarget = 0;
			appState.notify(
				res.reactivated
					? `Restored category "${res.category.name}"`
					: `Added category "${res.category.name}"`
			);
			appState.bumpDataVersion();
			await loadCategories(true);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to add category.';
		} finally {
			adding = false;
		}
	}

	function startEdit(cat: Category) {
		editingId = cat.id;
		editName = cat.name;
		if (groupOptions.includes(cat.group_name)) {
			editGroupChoice = cat.group_name;
			editCustomGroup = '';
		} else {
			editGroupChoice = '__custom__';
			editCustomGroup = cat.group_name;
		}
		editKind = cat.kind;
		editColor = cat.color || '#38bdf8';
		editMonthlyTarget = Number(cat.monthly_target ?? 0);
	}

	async function saveEdit(cat: Category) {
		const cleanName = editName.trim();
		if (!cleanName) return;
		const resolvedGroup = (editGroupChoice === '__custom__' ? editCustomGroup : editGroupChoice).trim() || 'Living';
		busyId = cat.id;
		errorMsg = '';
		try {
			const payload: Record<string, unknown> = {
				group_name: resolvedGroup,
				kind: editKind,
				color: editColor,
				monthly_target: Math.max(0, Number(editMonthlyTarget || 0))
			};
			if (!isSystemCategory(cat)) {
				payload.name = cleanName;
			}
			await apiFetch(`/api/categories/${cat.id}`, {
				method: 'PATCH',
				body: JSON.stringify(payload)
			});
			editingId = null;
			appState.notify(`Updated "${cleanName}"`);
			appState.bumpDataVersion();
			await loadCategories(true);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to update category.';
		} finally {
			busyId = null;
		}
	}

	async function archiveCategory(cat: Category) {
		if (isSystemCategory(cat)) return;
		if (!confirm(`Archive category "${cat.name}"? Existing transactions keep their history, and you can restore it anytime.`)) {
			return;
		}
		busyId = cat.id;
		errorMsg = '';
		try {
			await apiFetch(`/api/categories/${cat.id}`, { method: 'DELETE' });
			if (editingId === cat.id) editingId = null;
			appState.notify(`Archived "${cat.name}"`);
			appState.bumpDataVersion();
			await loadCategories(true);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to archive category.';
		} finally {
			busyId = null;
		}
	}

	async function restoreCategory(cat: Category) {
		busyId = cat.id;
		errorMsg = '';
		try {
			await apiFetch(`/api/categories/${cat.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_active: true })
			});
			appState.notify(`Restored "${cat.name}"`);
			appState.bumpDataVersion();
			await loadCategories(true);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to restore category.';
		} finally {
			busyId = null;
		}
	}

	async function hardDeleteCategory(cat: Category) {
		if (isSystemCategory(cat)) return;
		if (!confirm(`Permanently delete "${cat.name}"? Any transactions using it will become uncategorized.`)) {
			return;
		}
		busyId = cat.id;
		errorMsg = '';
		try {
			await apiFetch(`/api/categories/${cat.id}?hard=1`, { method: 'DELETE' });
			if (editingId === cat.id) editingId = null;
			appState.notify(`Deleted "${cat.name}"`);
			appState.bumpDataVersion();
			await loadCategories(true);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to delete category.';
		} finally {
			busyId = null;
		}
	}

	onMount(() => {
		void loadCategories(false);
	});
</script>

{#snippet managerBody()}
	<div class="stack" style="gap: 14px;">
		<div class="row-between" style="gap: 10px; align-items: flex-start;">
			<div>
				<h3 class="card-title" style="margin: 0;">
					Manage Categories
					<span class="badge num">{activeCount} active</span>
				</h3>
				<p class="card-subtitle" style="margin-top: 3px;">
					Organize transaction &amp; budget categories by group, kind, color, and optional monthly target
				</p>
			</div>
			{#if asModal && onClose}
				<button type="button" class="btn btn-ghost btn-xs" aria-label="Close" onclick={onClose}>
					✕
				</button>
			{/if}
		</div>

		{#if errorMsg}
			<div class="banner banner-red" role="alert">{errorMsg}</div>
		{/if}

		<!-- Add Category Form -->
		<form class="add-cat-box stack" onsubmit={handleAddCategory}>
			<strong style="font-size: 13px;">+ Add Category</strong>
			<div class="add-cat-grid">
				<div class="field">
					<label for="cat-add-name">Name</label>
					<input
						id="cat-add-name"
						type="text"
						required
						maxlength="100"
						placeholder="e.g. Pets, Home Improvement, Travel"
						bind:value={newName}
					/>
				</div>

				<div class="field">
					<label for="cat-add-group">Group</label>
					<select id="cat-add-group" bind:value={newGroupChoice}>
						{#each groupOptions as grp (grp)}
							<option value={grp}>{grp}</option>
						{/each}
						<option value="__custom__">+ Custom group…</option>
					</select>
				</div>

				{#if newGroupChoice === '__custom__'}
					<div class="field">
						<label for="cat-add-custom-grp">Custom Group</label>
						<input
							id="cat-add-custom-grp"
							type="text"
							required
							maxlength="80"
							placeholder="Group name"
							bind:value={newCustomGroup}
						/>
					</div>
				{/if}

				<div class="field">
					<label for="cat-add-kind">Kind</label>
					<select id="cat-add-kind" bind:value={newKind}>
						<option value="expense">Expense</option>
						<option value="income">Income</option>
						<option value="savings">Savings</option>
						<option value="debt">Debt</option>
						<option value="transfer">Transfer</option>
						<option value="reimbursement">Reimbursement</option>
					</select>
				</div>

				<div class="field">
					<label for="cat-add-target">Monthly Target (Optional)</label>
					<MoneyInput id="cat-add-target" bind:value={newMonthlyTarget} />
				</div>
			</div>

			<div class="row-between" style="gap: 10px; flex-wrap: wrap;">
				<div class="row" style="gap: 8px;">
					<span class="muted" style="font-size: 12px;">Color:</span>
					<div class="swatch-row">
						{#each CATEGORY_COLORS as swatch (swatch)}
							<button
								type="button"
								class="swatch-btn"
								class:selected={newColor === swatch}
								style:background={swatch}
								aria-label="Color {swatch}"
								aria-pressed={newColor === swatch}
								onclick={() => (newColor = swatch)}
							></button>
						{/each}
					</div>
				</div>
				<button type="submit" class="btn btn-primary btn-sm" disabled={adding || !newName.trim()}>
					{adding ? 'Adding…' : '+ Add Category'}
				</button>
			</div>
		</form>

		<!-- Filter & Archived Toggle -->
		<div class="row-between" style="gap: 10px; flex-wrap: wrap;">
			<input
				type="search"
				placeholder="Filter categories by name, group, or kind…"
				style="flex: 1; min-width: 200px;"
				bind:value={searchQuery}
			/>
			<label class="checkbox-row" style="font-size: 12.5px;">
				<input type="checkbox" bind:checked={showArchived} />
				<span>Show archived ({archivedCount})</span>
			</label>
		</div>

		<!-- Grouped Category List -->
		{#if loading}
			<p class="muted" style="margin: 0; font-size: 13px;">Loading categories…</p>
		{:else if groupedCategories.length === 0}
			<div class="empty-state" style="padding: 16px;">
				No matching categories found.
			</div>
		{:else}
			<div class="cat-groups">
				{#each groupedCategories as grp (grp.groupName)}
					<div class="cat-group-card">
						<div class="cat-group-head">
							<strong>{grp.groupName}</strong>
							<span class="dim num" style="font-size: 12px;">{grp.items.length}</span>
						</div>

						<div class="cat-rows">
							{#each grp.items as cat (cat.id)}
								{@const sys = isSystemCategory(cat)}
								{#if editingId === cat.id}
									<div class="cat-edit-row stack">
										<div class="add-cat-grid">
											<div class="field">
												<label for="ce-name-{cat.id}">Name</label>
												<input
													id="ce-name-{cat.id}"
													type="text"
													maxlength="100"
													disabled={sys}
													bind:value={editName}
												/>
											</div>
											<div class="field">
												<label for="ce-grp-{cat.id}">Group</label>
												<select id="ce-grp-{cat.id}" bind:value={editGroupChoice}>
													{#each groupOptions as opt (opt)}
														<option value={opt}>{opt}</option>
													{/each}
													<option value="__custom__">+ Custom group…</option>
												</select>
											</div>
											{#if editGroupChoice === '__custom__'}
												<div class="field">
													<label for="ce-cgrp-{cat.id}">Custom Group</label>
													<input id="ce-cgrp-{cat.id}" type="text" maxlength="80" bind:value={editCustomGroup} />
												</div>
											{/if}
											<div class="field">
												<label for="ce-kind-{cat.id}">Kind</label>
												<select id="ce-kind-{cat.id}" bind:value={editKind}>
													<option value="expense">Expense</option>
													<option value="income">Income</option>
													<option value="savings">Savings</option>
													<option value="debt">Debt</option>
													<option value="transfer">Transfer</option>
													<option value="reimbursement">Reimbursement</option>
												</select>
											</div>
											<div class="field">
												<label for="ce-target-{cat.id}">Monthly Target</label>
												<MoneyInput id="ce-target-{cat.id}" bind:value={editMonthlyTarget} />
											</div>
										</div>
										<div class="row-between" style="gap: 8px; flex-wrap: wrap;">
											<div class="swatch-row">
												{#each CATEGORY_COLORS as swatch (swatch)}
													<button
														type="button"
														class="swatch-btn"
														class:selected={editColor === swatch}
														style:background={swatch}
														aria-label="Color {swatch}"
														aria-pressed={editColor === swatch}
														onclick={() => (editColor = swatch)}
													></button>
												{/each}
											</div>
											<div class="row" style="gap: 6px;">
												<button
													type="button"
													class="btn btn-ghost btn-xs"
													disabled={busyId === cat.id}
													onclick={() => (editingId = null)}
												>
													Cancel
												</button>
												<button
													type="button"
													class="btn btn-primary btn-xs"
													disabled={busyId === cat.id || !editName.trim()}
													onclick={() => saveEdit(cat)}
												>
													{busyId === cat.id ? 'Saving…' : 'Save'}
												</button>
											</div>
										</div>
									</div>
								{:else}
									<div class="cat-row" class:archived={!cat.is_active}>
										<div class="row" style="gap: 8px; min-width: 0; flex: 1;">
											<span class="cat-dot" style:background={cat.color || '#38bdf8'}></span>
											<strong class="cat-name">{cat.name}</strong>
											<span class="badge">{kindLabel(cat.kind)}</span>
											{#if sys}
												<span class="badge badge-sky">System</span>
											{/if}
											{#if !cat.is_active}
												<span class="badge badge-amber">Archived</span>
											{/if}
											{#if Number(cat.monthly_target || 0) > 0}
												<span class="dim num" style="font-size: 12px;">
													Target {fmtMoney(cat.monthly_target)}/mo
												</span>
											{/if}
										</div>
										<div class="row" style="gap: 4px; flex-shrink: 0;">
											{#if cat.is_active}
												<button
													type="button"
													class="btn btn-ghost btn-xs"
													disabled={busyId === cat.id}
													onclick={() => startEdit(cat)}
												>
													Edit
												</button>
												{#if !sys}
													<button
														type="button"
														class="btn btn-ghost btn-xs neg"
														disabled={busyId === cat.id}
														onclick={() => archiveCategory(cat)}
													>
														Archive
													</button>
												{/if}
											{:else}
												<button
													type="button"
													class="btn btn-ghost btn-xs pos"
													disabled={busyId === cat.id}
													onclick={() => restoreCategory(cat)}
												>
													Restore
												</button>
												{#if !sys}
													<button
														type="button"
														class="btn btn-ghost btn-xs neg"
														disabled={busyId === cat.id}
														onclick={() => hardDeleteCategory(cat)}
													>
														Delete
													</button>
												{/if}
											{/if}
										</div>
									</div>
								{/if}
							{/each}
						</div>
					</div>
				{/each}
			</div>
		{/if}
	</div>
{/snippet}

{#if asModal}
	<div
		class="cat-modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Manage Categories"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget && onClose) onClose();
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape' && onClose) onClose();
		}}
	>
		<div class="cat-modal-panel">
			{@render managerBody()}
		</div>
	</div>
{:else}
	<section id="categories" class="card">
		{@render managerBody()}
	</section>
{/if}

<style>
	.cat-modal-backdrop {
		position: fixed;
		inset: 0;
		z-index: 80;
		background: rgba(2, 6, 23, 0.72);
		backdrop-filter: blur(4px);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		overflow-y: auto;
	}
	.cat-modal-panel {
		width: min(820px, 100%);
		max-height: 90dvh;
		overflow-y: auto;
		background: var(--surface-solid, var(--bg-elevated));
		border: 1px solid var(--border-strong, var(--border));
		border-radius: 16px;
		padding: 18px 20px;
	}
	.add-cat-box {
		padding: 12px 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		gap: 10px;
	}
	.add-cat-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
		gap: 10px;
	}
	.swatch-row {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
	}
	.swatch-btn {
		width: 20px;
		height: 20px;
		border-radius: 999px;
		border: 2px solid transparent;
		padding: 0;
		cursor: pointer;
	}
	.swatch-btn.selected {
		border-color: var(--text);
		transform: scale(1.14);
	}
	.cat-groups {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.cat-group-card {
		border: 1px solid var(--border);
		border-radius: 12px;
		background: var(--surface-2);
		overflow: hidden;
	}
	.cat-group-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 8px 12px;
		border-bottom: 1px solid var(--border);
		font-size: 13px;
		background: var(--surface);
	}
	.cat-rows {
		display: flex;
		flex-direction: column;
	}
	.cat-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 12px;
		border-bottom: 1px dashed var(--border);
		flex-wrap: wrap;
	}
	.cat-row:last-child {
		border-bottom: none;
	}
	.cat-row.archived {
		opacity: 0.65;
	}
	.cat-dot {
		width: 10px;
		height: 10px;
		border-radius: 999px;
		flex-shrink: 0;
	}
	.cat-name {
		font-size: 13.5px;
		min-width: 0;
		word-break: break-word;
	}
	.cat-edit-row {
		padding: 10px 12px;
		border-bottom: 1px dashed var(--border);
		background: var(--surface);
		gap: 8px;
	}
	@media (max-width: 640px) {
		.cat-modal-backdrop {
			align-items: flex-end;
			padding: 0;
		}
		.cat-modal-panel {
			width: 100%;
			max-height: 90dvh;
			border-radius: 18px 18px 0 0;
			padding: 16px 14px calc(18px + env(safe-area-inset-bottom, 0px));
		}
	}
</style>
