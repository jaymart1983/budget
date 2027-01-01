<script lang="ts">
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		fmtSignedMoney,
		type Category,
		type Transaction
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';
	import CategoryQuickAdd from '$lib/components/CategoryQuickAdd.svelte';

	interface BudgetLineOption {
		id: number;
		name: string;
		item_kind: 'bill' | 'variable_bucket' | 'sinking_fund' | string;
		amount_type?: 'fixed' | 'variable' | string;
		expected_amount: number;
		actual_amount?: number | null;
		is_paid?: boolean;
	}

	interface Props {
		transaction: Transaction | null;
		categories: Category[];
		onClose: () => void;
		onSaved: (updated: Transaction) => void | Promise<void>;
		onCategoryCreated?: (category: Category) => void;
	}

	let { transaction, categories, onClose, onSaved, onCategoryCreated }: Props = $props();

	let createdCategories = $state<Category[]>([]);
	let allCategories = $derived.by(() => {
		const byId = new Map<number, Category>();
		for (const c of categories) byId.set(c.id, c);
		for (const c of createdCategories) byId.set(c.id, c);
		return Array.from(byId.values()).sort((a, b) => a.name.localeCompare(b.name));
	});

	function handleCategoryCreated(cat: Category) {
		createdCategories = [...createdCategories.filter((c) => c.id !== cat.id), cat];
		categoryId = String(cat.id);
		if (!userTouchedRuleToggle) {
			createRule = true;
		}
		onCategoryCreated?.(cat);
	}

	let merchantName = $state('');
	let initialCategoryId = $state('');
	let categoryId = $state('');
	let createRule = $state(false);
	let userTouchedRuleToggle = $state(false);
	let rulePattern = $state('');
	let budgetLineId = $state('');
	let notes = $state('');
	let isTransfer = $state(false);
	let isReimbursement = $state(false);

	let budgetLines = $state<BudgetLineOption[]>([]);
	let loadingBudgetLines = $state(false);
	let budgetMonth = $state('');
	let saving = $state(false);
	let errorMsg = $state('');

	async function loadBudgetLinesForMonth(monthStr: string) {
		loadingBudgetLines = true;
		try {
			const res = await apiFetch<{
				recurring_bills?: BudgetLineOption[];
				variable_buckets?: BudgetLineOption[];
				sinking_funds?: BudgetLineOption[];
				lines?: BudgetLineOption[];
			}>(`/api/budget/month?month=${encodeURIComponent(monthStr)}`);
			const merged: BudgetLineOption[] = [
				...(res.recurring_bills ?? []),
				...(res.variable_buckets ?? []),
				...(res.sinking_funds ?? [])
			];
			if (merged.length === 0 && Array.isArray(res.lines)) {
				budgetLines = res.lines;
			} else {
				budgetLines = merged;
			}
		} catch {
			budgetLines = [];
		} finally {
			loadingBudgetLines = false;
		}
	}

	$effect(() => {
		if (!transaction) {
			errorMsg = '';
			return;
		}
		merchantName = transaction.merchant_name || transaction.description || '';
		const initCat = transaction.category_id ? String(transaction.category_id) : '';
		initialCategoryId = initCat;
		categoryId = initCat;
		createRule = false;
		userTouchedRuleToggle = false;
		rulePattern = (transaction.merchant_name || transaction.description || '').trim();
		budgetLineId = transaction.budget_line_id ? String(transaction.budget_line_id) : '';
		notes = transaction.notes || '';
		isTransfer = Boolean(transaction.is_transfer);
		isReimbursement = Boolean(transaction.is_reimbursement);
		errorMsg = '';

		const txMonth =
			transaction.posted_date && transaction.posted_date.length >= 7
				? transaction.posted_date.slice(0, 7)
				: appState.month;
		budgetMonth = txMonth;
		void loadBudgetLinesForMonth(txMonth);
	});

	function itemKindLabel(kind: string): string {
		if (kind === 'variable_bucket') return 'Variable';
		if (kind === 'sinking_fund') return 'Sinking';
		return 'Fixed';
	}

	async function handleSubmit(e: SubmitEvent) {
		e.preventDefault();
		if (!transaction) return;
		saving = true;
		errorMsg = '';
		try {
			const payload: Record<string, unknown> = {
				merchant_name: merchantName.trim(),
				category_id: categoryId ? Number(categoryId) : null,
				budget_line_id: budgetLineId ? Number(budgetLineId) : null,
				notes: notes.trim(),
				is_transfer: isTransfer,
				is_reimbursement: isReimbursement,
				create_rule: createRule && Boolean(categoryId),
				rule_pattern: rulePattern.trim()
			};
			const res = await apiFetch<{ transaction?: Transaction; rule_created?: boolean }>(
				`/api/transactions/${transaction.id}`,
				{
					method: 'PATCH',
					body: JSON.stringify(payload)
				}
			);
			const updated: Transaction = res.transaction ?? {
				...transaction,
				merchant_name: merchantName.trim(),
				category_id: categoryId ? Number(categoryId) : null,
				category_name:
					allCategories.find((c) => String(c.id) === categoryId)?.name ?? 'Uncategorized',
				budget_line_id: budgetLineId ? Number(budgetLineId) : null,
				budget_line_name:
					budgetLines.find((b) => String(b.id) === budgetLineId)?.name ?? null,
				notes: notes.trim(),
				is_transfer: isTransfer,
				is_reimbursement: isReimbursement
			};

			appState.notify(
				res.rule_created
					? 'Transaction updated & categorization rule saved'
					: 'Transaction updated'
			);
			appState.bumpDataVersion();
			await onSaved(updated);
			onClose();
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to update transaction.';
		} finally {
			saving = false;
		}
	}
</script>

{#if transaction}
	<div
		class="tx-modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Edit Transaction"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget && !saving) onClose();
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape' && !saving) onClose();
		}}
	>
		<form class="tx-modal-panel stack" onsubmit={handleSubmit}>
			<div class="row-between" style="align-items: flex-start; gap: 10px;">
				<div style="min-width: 0;">
					<h3 style="margin: 0; font-size: 17px;">Edit Transaction</h3>
					<div class="dim num" style="font-size: 12px; margin-top: 3px;">
						{fmtDate(transaction.posted_date)}
						{#if transaction.account_name || transaction.account_code}
							· {transaction.account_name || transaction.account_code}
						{/if}
					</div>
				</div>
				<div class="row" style="gap: 10px; flex-shrink: 0;">
					<strong
						class={Number(transaction.amount) > 0 ? 'num pos' : 'num neg'}
						style="font-size: 17px; white-space: nowrap;"
					>
						{fmtSignedMoney(transaction.amount)}
					</strong>
					<button
						type="button"
						class="btn btn-ghost btn-xs"
						aria-label="Close"
						onclick={onClose}
						disabled={saving}
					>
						✕
					</button>
				</div>
			</div>

			{#if transaction.description && transaction.description !== transaction.merchant_name}
				<div class="orig-desc dim">
					Bank description: {transaction.description}
				</div>
			{/if}

			{#if errorMsg}
				<div class="banner banner-red" role="alert">{errorMsg}</div>
			{/if}

			<div class="stack" style="gap: 10px;">
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px; font-weight: 600;">Merchant / Display Name</span>
					<input
						type="text"
						class="input"
						required
						placeholder="Merchant name"
						bind:value={merchantName}
					/>
				</label>

				<div class="stack" style="gap: 4px;">
					<div class="row-between" style="gap: 8px;">
						<label for="tx-edit-cat" class="muted" style="font-size: 12px; font-weight: 600;">Category</label>
						<CategoryQuickAdd
							categories={allCategories}
							compact={true}
							onCreated={handleCategoryCreated}
						/>
					</div>
					<select
						id="tx-edit-cat"
						class="input"
						bind:value={categoryId}
						onchange={() => {
							if (!userTouchedRuleToggle) {
								createRule = Boolean(categoryId && categoryId !== initialCategoryId);
							}
						}}
					>
						<option value="">Uncategorized</option>
						{#each allCategories as cat (cat.id)}
							<option value={String(cat.id)}>{cat.name} ({cat.group_name})</option>
						{/each}
					</select>
				</div>

				{#if categoryId}
					<div class="rule-box stack" style="gap: 6px;">
						<label class="row" style="gap: 8px; font-size: 12.5px; cursor: pointer;">
							<input
								type="checkbox"
								bind:checked={createRule}
								onchange={() => (userTouchedRuleToggle = true)}
							/>
							<span>Remember rule for future entries</span>
						</label>
						{#if createRule}
							<input
								type="text"
								class="input"
								style="font-size: 12.5px; padding: 6px 10px;"
								placeholder="Match text (e.g. Sample Grocer)"
								bind:value={rulePattern}
							/>
						{/if}
					</div>
				{/if}

				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px; font-weight: 600;">
						Attached Budget Item ({budgetMonth})
					</span>
					<select class="input" disabled={loadingBudgetLines} bind:value={budgetLineId}>
						<option value="">None / Unlinked</option>
						{#each budgetLines as line (line.id)}
							<option value={String(line.id)}>
								[{itemKindLabel(line.item_kind)}] {line.name} ({fmtMoney(line.expected_amount, true)})
							</option>
						{/each}
					</select>
				</label>

				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px; font-weight: 600;">Notes</span>
					<input
						type="text"
						class="input"
						placeholder="Optional memo or note…"
						bind:value={notes}
					/>
				</label>

				<div class="flags-row">
					<label class="row" style="gap: 8px; font-size: 12.5px; cursor: pointer;">
						<input type="checkbox" bind:checked={isTransfer} />
						<span>Transfer / Exclude from spending</span>
					</label>
					<label class="row" style="gap: 8px; font-size: 12.5px; cursor: pointer;">
						<input type="checkbox" bind:checked={isReimbursement} />
						<span>Employer Reimbursement</span>
					</label>
				</div>
			</div>

			<div class="row" style="justify-content: flex-end; gap: 8px; padding-top: 6px; border-top: 1px solid var(--border);">
				<button type="button" class="btn btn-ghost" onclick={onClose} disabled={saving}>
					Cancel
				</button>
				<button type="submit" class="btn btn-primary" disabled={saving}>
					{saving ? 'Saving…' : 'Save Changes'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.tx-modal-backdrop {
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
	.tx-modal-panel {
		width: min(520px, 100%);
		max-height: 90dvh;
		overflow-y: auto;
		background: var(--surface-solid, var(--surface));
		border: 1px solid var(--border-strong, var(--border));
		border-radius: 16px;
		padding: 18px 20px;
		gap: 12px;
	}
	.orig-desc {
		font-size: 12px;
		padding: 6px 10px;
		border-radius: 8px;
		background: var(--surface-2, rgba(255, 255, 255, 0.03));
		border: 1px solid var(--border);
		word-break: break-word;
	}
	.rule-box {
		padding: 8px 10px;
		border-radius: 8px;
		border: 1px solid var(--border);
		background: var(--surface-2, rgba(255, 255, 255, 0.03));
	}
	.flags-row {
		display: flex;
		flex-wrap: wrap;
		gap: 12px 18px;
		padding-top: 2px;
	}
	@media (max-width: 640px) {
		.tx-modal-backdrop {
			align-items: flex-end;
			padding: 0;
		}
		.tx-modal-panel {
			width: 100%;
			max-height: 88dvh;
			border-radius: 18px 18px 0 0;
			padding: 18px 16px calc(18px + env(safe-area-inset-bottom, 0px));
		}
	}
</style>
