<script lang="ts">
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		fmtPct,
		fmtSignedMoney,
		monthLabel,
		progressColor,
		type Category,
		type CategoryProgress,
		type DashboardSummary,
		type Transaction
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';
	import TransactionEditModal from '$lib/components/TransactionEditModal.svelte';

	type DashboardTransaction = Transaction & {
		account_type?: string;
		is_cashflow_account?: boolean;
		is_reimbursement?: boolean;
	};

	interface ReimbursementSummary {
		outflow: number;
		inflow: number;
		net_pending: number;
	}

	type DashboardSummaryExt = Omit<DashboardSummary, 'recent_transactions'> & {
		reimbursement_summary?: ReimbursementSummary;
		recent_transactions: DashboardTransaction[];
	};

	interface MonthBudgetSnapshot {
		exists: boolean;
		month: string;
		checking_balance: number;
		remaining_this_month: number;
		expected_first_paychecks: number;
		next_month_budget_total: number;
		projected_surplus: number;
		paid_bills_total?: number;
		unpaid_bills_total?: number;
		bills_expected_total?: number;
		buckets_expected_total?: number;
		buckets_spent_total?: number;
		buckets_remaining_total?: number;
		sinking_funds_total?: number;
		discretionary_spending?: {
			total: number;
			count: number;
		};
	}

	let activeTab = $state<'overview' | 'analytics'>('overview');
	let summary = $state<DashboardSummaryExt | null>(null);
	let monthBudget = $state<MonthBudgetSnapshot | null>(null);
	let loading = $state(true);
	let errorMsg = $state('');

	// Category drill-down & in-place transaction edit modal state (Overview tab)
	let expandedCategoryId = $state<number | null>(null);
	let drillTransactions = $state<DashboardTransaction[]>([]);
	let drillCategories = $state<Category[]>([]);
	let drillLoading = $state(false);
	let drillError = $state('');
	let drillRequestSeq = 0;
	let editingTx = $state<DashboardTransaction | null>(null);

	async function openTxEditModal(tx: DashboardTransaction) {
		editingTx = tx;
		if (drillCategories.length === 0) {
			try {
				const res = await apiFetch<{ items?: Category[]; categories?: Category[] }>('/api/categories');
				drillCategories = res.items ?? res.categories ?? [];
			} catch {
				// Fallback gracefully if categories fail to load
			}
		}
	}

	async function handleTxSaved(updated: Transaction) {
		if (summary) {
			summary = {
				...summary,
				recent_transactions: summary.recent_transactions.map((row) =>
					row.id === updated.id ? { ...row, ...updated } : row
				)
			};
		}
		drillTransactions = drillTransactions.map((row) =>
			row.id === updated.id ? { ...row, ...updated } : row
		);
		await loadDashboard(appState.month, true);
	}

	async function loadDashboard(month: string, silent = false) {
		if (!silent) loading = true;
		errorMsg = '';
		try {
			const [dashRes, budgetRes] = await Promise.all([
				apiFetch<DashboardSummaryExt>(`/api/dashboard/summary?month=${encodeURIComponent(month)}`),
				apiFetch<MonthBudgetSnapshot>(`/api/budget/month?month=${encodeURIComponent(month)}`).catch(
					() => null
				)
			]);
			summary = dashRes;
			monthBudget = budgetRes;
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load dashboard summary.';
		} finally {
			if (!silent) loading = false;
		}
	}

	async function toggleCategoryDrilldown(cat: CategoryProgress) {
		if (expandedCategoryId === cat.category_id) {
			expandedCategoryId = null;
			drillTransactions = [];
			drillError = '';
			return;
		}
		expandedCategoryId = cat.category_id;
		await fetchCategoryTransactions(cat);
	}

	async function fetchCategoryTransactions(cat: CategoryProgress) {
		const seq = ++drillRequestSeq;
		drillLoading = true;
		drillError = '';
		drillTransactions = [];
		try {
			const params = new URLSearchParams({
				month: appState.month,
				exclude_transfers: 'true',
				limit: '200'
			});
			if (cat.is_uncategorized || cat.category_id === 0) {
				params.set('uncategorized', 'true');
			} else {
				params.set('category_id', String(cat.category_id));
			}
			const res = await apiFetch<{ items?: Transaction[]; categories?: Category[] }>(
				`/api/transactions?${params.toString()}`
			);
			if (seq !== drillRequestSeq) return;
			drillTransactions = res.items ?? [];
			if (Array.isArray(res.categories) && res.categories.length > 0) {
				drillCategories = res.categories;
			}
		} catch (err) {
			if (seq !== drillRequestSeq) return;
			drillError = err instanceof ApiError ? err.detail : 'Failed to load category transactions.';
		} finally {
			if (seq === drillRequestSeq) drillLoading = false;
		}
	}

	async function recategorizeDrillTx(tx: Transaction, newCatIdStr: string) {
		const newCatId = newCatIdStr ? Number(newCatIdStr) : null;
		try {
			await apiFetch(`/api/transactions/${tx.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ category_id: newCatId })
			});
			drillTransactions = drillTransactions.filter((row) => row.id !== tx.id);
			appState.notify('Category updated');
			await loadDashboard(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update category', 'err');
		}
	}

	function ledgerDrillHref(cat: CategoryProgress): string {
		const params = new URLSearchParams({ month: appState.month });
		if (cat.is_uncategorized || cat.category_id === 0) {
			params.set('uncategorized', '1');
		} else {
			params.set('category_id', String(cat.category_id));
		}
		return `/ledger?${params.toString()}`;
	}

	async function dismissInsight(id: number) {
		try {
			await apiFetch(`/api/ai/insights/${id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_dismissed: true, is_read: true })
			});
			if (summary) {
				summary = {
					...summary,
					insights: summary.insights.filter((i) => i.id !== id)
				};
			}
			appState.notify('Insight dismissed');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Could not update insight', 'err');
		}
	}

	function insightSourceLabel(source: string | undefined): string {
		if (!source) return 'AI Insight';
		if (source.toLowerCase().includes('mcp')) return 'Logged via MCP';
		if (source.toLowerCase().includes('gemini') || source.toLowerCase().includes('worker')) {
			return 'AI Background Review';
		}
		return source;
	}

	$effect(() => {
		const m = appState.month;
		void appState.dataVersion;
		expandedCategoryId = null;
		drillTransactions = [];
		drillError = '';
		void loadDashboard(m);
	});

	let billsPaidPct = $derived.by(() => {
		if (!summary || summary.monthly_bills.expected_total <= 0) return 0;
		return Math.min(
			100,
			(summary.monthly_bills.paid_total / summary.monthly_bills.expected_total) * 100
		);
	});

	// Analytics: Net Worth Composition
	let assetSlices = $derived.by(() => {
		if (!summary) return [];
		const nw = summary.net_worth;
		const liquid = Math.max(0, nw.liquid_cash ?? 0);
		const invest = Math.max(0, nw.investments ?? 0);
		const prop = Math.max(0, nw.property_and_vehicles ?? 0);
		const other = Math.max(0, nw.total_assets - (liquid + invest + prop));
		const total = Math.max(nw.total_assets, liquid + invest + prop + other);
		const raw = [
			{ key: 'liquid', label: 'Liquid Cash', amount: liquid, color: 'var(--emerald)' },
			{ key: 'invest', label: 'Investments & Retirement', amount: invest, color: 'var(--sky)' },
			{ key: 'prop', label: 'Property & Vehicles', amount: prop, color: 'var(--violet)' },
			...(other > 0.5
				? [{ key: 'other', label: 'Other Assets', amount: other, color: 'var(--amber)' }]
				: [])
		];
		return raw.map((item) => ({
			...item,
			pct: total > 0 ? (item.amount / total) * 100 : 0
		}));
	});

	let liabilitySlices = $derived.by(() => {
		if (!summary) return [];
		const nw = summary.net_worth;
		const cc = Math.max(0, nw.credit_card_debt ?? 0);
		const loans = Math.max(0, nw.loans_and_mortgage ?? 0);
		const total = Math.max(nw.total_liabilities, cc + loans);
		return [
			{ key: 'cc', label: 'Credit Cards', amount: cc, color: 'var(--amber)' },
			{ key: 'loans', label: 'Loans & Mortgage', amount: loans, color: 'var(--red)' }
		].map((item) => ({
			...item,
			pct: total > 0 ? (item.amount / total) * 100 : 0
		}));
	});

	// Analytics: Monthly Budgeted vs Variable vs Discretionary Breakdown
	let spendingSplit = $derived.by(() => {
		const paidBills = Math.max(0, monthBudget?.paid_bills_total ?? 0);
		const unpaidBills = Math.max(0, monthBudget?.unpaid_bills_total ?? 0);
		const fixedTotal = paidBills + unpaidBills;
		const varSpent = Math.max(0, monthBudget?.buckets_spent_total ?? 0);
		const varRem = Math.max(0, monthBudget?.buckets_remaining_total ?? 0);
		const disc = Math.max(0, monthBudget?.discretionary_spending?.total ?? 0);
		const sinking = Math.max(0, monthBudget?.sinking_funds_total ?? 0);

		const totalOutflowPlan = fixedTotal + varSpent + varRem + disc + sinking;
		const rows = [
			{
				key: 'fixed_paid',
				label: 'Budgeted Bills (Paid)',
				amount: paidBills,
				color: 'var(--emerald)',
				sub: 'Cleared recurring & one-off bills'
			},
			{
				key: 'fixed_unpaid',
				label: 'Budgeted Bills (Remaining)',
				amount: unpaidBills,
				color: 'var(--sky)',
				sub: 'Still due this month'
			},
			{
				key: 'var_spent',
				label: 'Variable Buckets (Spent)',
				amount: varSpent,
				color: 'var(--violet)',
				sub: `Remaining target: ${fmtMoney(varRem)}`
			},
			{
				key: 'disc',
				label: 'Discretionary / Unbudgeted',
				amount: disc,
				color: 'var(--amber)',
				sub: `${monthBudget?.discretionary_spending?.count ?? 0} unbudgeted transactions`
			},
			...(sinking > 0
				? [
						{
							key: 'sinking',
							label: 'Sinking Fund Reserves',
							amount: sinking,
							color: 'var(--text-muted)',
							sub: 'Monthly prorated annual obligations'
						}
					]
				: [])
		];

		return {
			total: totalOutflowPlan,
			rows: rows.map((r) => ({
				...r,
				pct: totalOutflowPlan > 0 ? (r.amount / totalOutflowPlan) * 100 : 0
			}))
		};
	});

	// Analytics: Top Spending Categories Share
	let topSpendingCategories = $derived.by(() => {
		const cats = (summary?.category_progress ?? []).filter((c) => c.spent > 0);
		const totalSpent = cats.reduce((acc, c) => acc + c.spent, 0);
		return {
			totalSpent,
			items: cats.slice(0, 12).map((c) => ({
				...c,
				sharePct: totalSpent > 0 ? (c.spent / totalSpent) * 100 : 0
			}))
		};
	});
</script>

<!-- Header + 2-Tab Bar -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px; letter-spacing: -0.02em;">
			{monthLabel(appState.month)} Dashboard
		</h2>
		<p class="card-subtitle">Household net worth, projected cash surplus, spending targets &amp; insights</p>
	</div>
	<div class="row">
		<div class="tabs" role="tablist" aria-label="Dashboard View">
			<button
				type="button"
				role="tab"
				aria-selected={activeTab === 'overview'}
				class="tab-btn"
				class:active={activeTab === 'overview'}
				onclick={() => (activeTab = 'overview')}
			>
				Overview
			</button>
			<button
				type="button"
				role="tab"
				aria-selected={activeTab === 'analytics'}
				class="tab-btn"
				class:active={activeTab === 'analytics'}
				onclick={() => (activeTab = 'analytics')}
			>
				Analytics
			</button>
		</div>
		<button type="button" class="btn btn-sm" onclick={() => loadDashboard(appState.month)}>
			Refresh
		</button>
	</div>
</div>

{#if errorMsg}
	<div class="banner banner-red">
		<span>{errorMsg}</span>
		<button type="button" class="btn btn-xs" onclick={() => loadDashboard(appState.month)}>
			Retry
		</button>
	</div>
{/if}

{#if loading && !summary}
	<div class="card">
		<p class="muted" style="margin: 0;">Loading financial dashboard…</p>
	</div>
{:else if summary && activeTab === 'overview'}
	<!-- =====================================================================
	     OVERVIEW TAB
	     ===================================================================== -->

	<!-- 4 KPI Cards -->
	<section class="grid-kpi" aria-label="Key Financial Metrics">
		<!-- 1. Net Worth -->
		<div class="kpi-tile accent">
			<span class="kpi-label">Net Worth</span>
			<span class="kpi-value num">{fmtMoney(summary.net_worth.net_worth, true)}</span>
			<div class="kpi-meta num">
				<span class="pos">Assets {fmtMoney(summary.net_worth.total_assets, true)}</span>
				<span class="neg">Debt {fmtMoney(summary.net_worth.total_liabilities, true)}</span>
			</div>
			{#if (summary.net_worth.property_and_vehicles ?? 0) > 0}
				<div class="kpi-meta num" style="margin-top: 2px;">
					<span class="muted">
						Includes {fmtMoney(summary.net_worth.property_and_vehicles ?? 0, true)} home &amp; vehicles
					</span>
					<a href="/net-worth" style="color: var(--sky); font-weight: 600;">Details →</a>
				</div>
			{:else}
				<div style="margin-top: 4px; font-size: 12px;">
					<a href="/net-worth" style="color: var(--sky); font-weight: 600;">
						+ Add home &amp; vehicles →
					</a>
				</div>
			{/if}
		</div>

		<!-- 2. End-of-Month Projected Surplus -->
		<a class="kpi-tile kpi-link" href="/budget">
			<div class="row-between" style="gap: 6px;">
				<span class="kpi-label">Projected EOM Surplus</span>
				<span class="dim" style="font-size: 11.5px; font-weight: 600;">Budget →</span>
			</div>
			{#if monthBudget}
				<span
					class="kpi-value num"
					class:pos={monthBudget.projected_surplus >= 0}
					class:neg={monthBudget.projected_surplus < 0}
				>
					{fmtSignedMoney(monthBudget.projected_surplus)}
				</span>
				<div class="kpi-meta num">
					<span>Checking {fmtMoney(monthBudget.checking_balance, true)}</span>
					<span>Left {fmtMoney(monthBudget.remaining_this_month, true)}</span>
				</div>
			{:else}
				<span
					class="kpi-value num"
					class:pos={summary.cashflow.monthly_extra >= 0}
					class:neg={summary.cashflow.monthly_extra < 0}
				>
					{fmtSignedMoney(summary.cashflow.monthly_extra)}
				</span>
				<div class="kpi-meta">
					<span>Open This Month working sheet</span>
				</div>
			{/if}
		</a>

		<!-- 3. Known Monthly Outgoing -->
		<div class="kpi-tile">
			<span class="kpi-label">Known Monthly Outgoing</span>
			<span class="kpi-value num">{fmtMoney(summary.monthly_bills.expected_total)}</span>
			<div class="progress progress-sm">
				<div class="progress-fill" style:width="{billsPaidPct}%"></div>
			</div>
			<div class="kpi-meta num">
				<span class="pos">Paid {fmtMoney(summary.monthly_bills.paid_total)}</span>
				<span class="warn">Left {fmtMoney(summary.monthly_bills.remaining_total)}</span>
			</div>
		</div>

		<!-- 4. Annual Savings Capability -->
		<div class="kpi-tile">
			<span class="kpi-label">Annual Savings Capability</span>
			<span
				class="kpi-value num"
				class:pos={summary.cashflow.annual_savings_capability >= 0}
				class:neg={summary.cashflow.annual_savings_capability < 0}
			>
				{fmtMoney(summary.cashflow.annual_savings_capability, true)}
			</span>
			<div class="kpi-meta num">
				<span>Spent MTD {fmtMoney(summary.cashflow.actual_spending)}</span>
				<span>Inflow {fmtMoney(summary.cashflow.actual_inflow)}</span>
			</div>
			{#if (summary.reimbursement_summary?.net_pending ?? 0) > 0}
				<div class="kpi-meta num" style="margin-top: 2px;">
					<span style="color: var(--sky); font-weight: 600;">
						Pending Employer Reimb: {fmtMoney(summary.reimbursement_summary?.net_pending ?? 0)}
					</span>
					<a
						href="/ledger?month={encodeURIComponent(appState.month)}"
						style="color: var(--sky); font-weight: 600;"
					>
						Ledger →
					</a>
				</div>
			{/if}
		</div>
	</section>

	<!-- AI Insights Strip (from MCP & background worker) -->
	{#if summary.insights.length > 0}
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">AI Insights</h3>
					<p class="card-subtitle">
						Savings opportunities, bill creep alerts &amp; reviews from Gemini MCP &amp; background worker
					</p>
				</div>
				<a class="btn btn-sm" href="/settings">AI &amp; MCP Settings →</a>
			</div>

			<div class="grid-3">
				{#each summary.insights.slice(0, 3) as insight (insight.id)}
					<div class="insight-card">
						<div class="row-between">
							<span
								class="badge"
								class:badge-red={insight.severity === 'alert'}
								class:badge-amber={insight.severity === 'warning'}
								class:badge-green={insight.severity === 'tip'}
								class:badge-sky={insight.severity === 'info'}
							>
								{insight.kind.replaceAll('_', ' ')}
							</span>
							{#if insight.estimated_monthly_savings && insight.estimated_monthly_savings > 0}
								<span class="badge badge-green num">
									Save {fmtMoney(insight.estimated_monthly_savings, true)}/mo
								</span>
							{/if}
						</div>
						<h4 style="margin: 6px 0 4px; font-size: 14px;">{insight.title}</h4>
						<p class="muted" style="margin: 0; font-size: 13px; flex: 1;">{insight.body}</p>
						<div class="row-between" style="margin-top: 10px;">
							<span class="dim" style="font-size: 11.5px;">{insightSourceLabel(insight.source)}</span>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={() => dismissInsight(insight.id)}
							>
								Dismiss
							</button>
						</div>
					</div>
				{/each}
			</div>
		</section>
	{/if}

	<div class="grid-2">
		<!-- Category Spending vs Target (with tap-to-drill-down + inline recategorize) -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Category Spending vs Target</h3>
					<p class="card-subtitle">Tap any category to see transactions · Green &lt;80%, amber 80–99%, red over</p>
				</div>
				<a class="btn btn-ghost btn-sm" href="/ledger?month={encodeURIComponent(appState.month)}">
					View Ledger
				</a>
			</div>

			{#if summary.category_progress.length === 0}
				<div class="empty-state">No category spending recorded for this month yet.</div>
			{:else}
				<div class="cat-list">
					{#each summary.category_progress as cat (cat.category_id)}
						{@const color = progressColor(cat.pct_used)}
						{@const isExpanded = expandedCategoryId === cat.category_id}
						<div class="cat-row" class:expanded={isExpanded}>
							<button
								type="button"
								class="cat-row-btn"
								aria-expanded={isExpanded}
								onclick={() => toggleCategoryDrilldown(cat)}
							>
								<div class="cat-row-main">
									<div class="row-between" style="gap: 8px;">
										<div class="row" style="gap: 7px; min-width: 0;">
											<span
												class="cat-dot"
												style:background={cat.color || 'var(--emerald)'}
											></span>
											<strong class="cat-name">{cat.category_name}</strong>
											{#if (cat.transaction_count ?? 0) > 0}
												<span class="cat-count num">{cat.transaction_count}</span>
											{/if}
											{#if cat.rollover_enabled}
												<span class="badge badge-violet num">
													Rollover {fmtMoney(cat.rollover_balance, true)}
												</span>
											{/if}
										</div>
										<div class="row num" style="gap: 6px; font-size: 13px; flex-shrink: 0;">
											<strong>{fmtMoney(cat.spent)}</strong>
											{#if cat.monthly_target > 0}
												<span class="muted"> / {fmtMoney(cat.monthly_target)}</span>
												<span
													class:pos={color === 'green'}
													class:warn={color === 'amber'}
													class:neg={color === 'red'}
												>
													{fmtPct(cat.pct_used, 0)}
												</span>
											{/if}
											<span class="cat-chevron" class:open={isExpanded} aria-hidden="true">›</span>
										</div>
									</div>
									{#if cat.monthly_target > 0}
										<div class="progress progress-sm" style="margin-top: 6px;">
											<div
												class="progress-fill"
												class:amber={color === 'amber'}
												class:red={color === 'red'}
												style:width="{Math.min(100, cat.pct_used)}%"
											></div>
										</div>
									{/if}
								</div>
							</button>

							{#if isExpanded}
								<div class="cat-drilldown">
									{#if drillLoading}
										<p class="muted" style="margin: 0; font-size: 12.5px;">Loading transactions…</p>
									{:else if drillError}
										<p class="neg" style="margin: 0; font-size: 12.5px;">{drillError}</p>
									{:else if drillTransactions.length === 0}
										<div class="row-between" style="gap: 8px;">
											<span class="muted" style="font-size: 12.5px;">
												No non-transfer transactions in {monthLabel(appState.month)}.
											</span>
											<a class="btn btn-ghost btn-xs" href={ledgerDrillHref(cat)}>
												Open in Ledger →
											</a>
										</div>
									{:else}
										<div class="drill-tx-list">
											{#each drillTransactions as tx (tx.id)}
												<div class="drill-tx-row">
													<div class="drill-tx-info">
														<div class="drill-tx-title">
															{#if tx.obfuscated}
																<span class="obfuscated-pill" title="Obfuscated by account owner">••••••••••</span>
															{:else}
																{tx.merchant_name || tx.description}
															{/if}
														</div>
														<div class="drill-tx-meta">
															<span class="num">{fmtDate(tx.posted_date)}</span>
															{#if tx.account_name || tx.account_code}
																<span>·</span>
																<span>{tx.account_name || tx.account_code}</span>
															{/if}
															{#if tx.is_pending}
																<span class="badge badge-amber" style="font-size: 10px; padding: 1px 5px;">Pending</span>
															{/if}
															{#if tx.has_receipt}
																<span class="badge badge-green" style="font-size: 10px; padding: 1px 5px;">Receipt</span>
															{/if}
														</div>
														{#if tx.description && tx.description !== tx.merchant_name}
															<div class="drill-tx-desc">{tx.description}</div>
														{/if}
													</div>
													<div class="drill-tx-right">
														<span
															class="num drill-tx-amt"
															class:pos={tx.amount > 0}
															class:neg={tx.amount < 0}
														>
															{fmtSignedMoney(tx.amount)}
														</span>
														{#if drillCategories.length > 0}
															<select
																class="drill-cat-select"
																aria-label="Reassign category for {tx.merchant_name || tx.description}"
																value={tx.category_id ? String(tx.category_id) : ''}
																onchange={(e) =>
																	recategorizeDrillTx(
																		tx,
																		(e.currentTarget as HTMLSelectElement).value
																	)}
															>
																<option value="">Uncategorized</option>
																{#each drillCategories as c (c.id)}
																	<option value={String(c.id)}>{c.name}</option>
																{/each}
															</select>
														{/if}
													</div>
												</div>
											{/each}
										</div>
										<div class="drill-footer">
											<span class="dim num" style="font-size: 12px;">
												{drillTransactions.length}
												{drillTransactions.length === 1 ? 'transaction' : 'transactions'}
												in {monthLabel(appState.month)}
											</span>
											<a class="btn btn-ghost btn-xs" href={ledgerDrillHref(cat)}>
												Open in Ledger →
											</a>
										</div>
									{/if}
								</div>
							{/if}
						</div>
					{/each}
				</div>
			{/if}
		</section>

		<!-- Recent Transactions -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Recent Transactions</h3>
					<p class="card-subtitle">Latest synced &amp; imported ledger activity</p>
				</div>
				<a class="btn btn-ghost btn-sm" href="/ledger">All Transactions →</a>
			</div>

			{#if summary.recent_transactions.length === 0}
				<div class="empty-state">
					No transactions yet. Connect SimpleFIN in <a href="/settings">Settings</a> or import CSV/OFX in
					<a href="/ledger">Ledger</a>.
				</div>
			{:else}
				<div class="table-wrap dash-tx-desktop">
					<table>
						<colgroup>
							<col style="width: 14%;" />
							<col style="width: 48%;" />
							<col style="width: 22%;" />
							<col style="width: 16%;" />
						</colgroup>
						<thead>
							<tr>
								<th>Date</th>
								<th>Merchant</th>
								<th>Category</th>
								<th class="right">Amount</th>
							</tr>
						</thead>
						<tbody>
							{#each summary.recent_transactions as tx (tx.id)}
								{@const isNonCashflow = tx.is_cashflow_account === false}
								<tr
									class="clickable-tx-row"
									role="button"
									tabindex="0"
									onclick={() => void openTxEditModal(tx)}
									onkeydown={(e) => {
										if (e.key === 'Enter' || e.key === ' ') {
											e.preventDefault();
											void openTxEditModal(tx);
										}
									}}
								>
									<td class="muted num" style="white-space: nowrap;">{fmtDate(tx.posted_date)}</td>
									<td>
										{#if tx.obfuscated}
											<div class="row" style="gap: 6px; align-items: center;">
												<span class="obfuscated-pill" title="Merchant hidden by account owner (Obfuscated mode)">
													••••••••••
												</span>
												<span class="badge badge-violet" style="font-size: 10px;">Obfuscated</span>
											</div>
										{:else}
											<div style="font-weight: 600;">{tx.merchant_name || tx.description}</div>
										{/if}
										<div class="row" style="gap: 5px; margin-top: 2px;">
											{#if tx.account_name || tx.account_code}
												<span class="dim" style="font-size: 11.5px;">
													{tx.account_name || tx.account_code}
												</span>
											{/if}
											{#if tx.budget_line_name}
												<span class="badge badge-sky">Budget: {tx.budget_line_name}</span>
											{/if}
											{#if isNonCashflow}
												<span class="badge">Non-Cashflow</span>
											{/if}
											{#if tx.is_reimbursement}
												<span class="badge badge-sky">Reimbursable</span>
											{/if}
											{#if tx.is_transfer}
												<span class="badge">Transfer</span>
											{/if}
											{#if tx.has_receipt}
												<span class="badge badge-green">Receipt</span>
											{/if}
										</div>
									</td>
									<td class="muted">
										<span class="badge">{tx.category_name || 'Uncategorized'}</span>
									</td>
									<td
										class="right num"
										class:dim={isNonCashflow}
										class:pos={!isNonCashflow && tx.amount > 0}
										class:neg={!isNonCashflow && tx.amount < 0}
										style="font-weight: 600; white-space: nowrap;"
									>
										{fmtSignedMoney(tx.amount)}
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>

				<!-- Mobile 2-line responsive transaction cards (Amount never clipped) -->
				<div class="dash-tx-mobile">
					{#each summary.recent_transactions as tx (tx.id)}
						{@const isNonCashflow = tx.is_cashflow_account === false}
						<button
							type="button"
							class="mobile-tx-card"
							onclick={() => void openTxEditModal(tx)}
						>
							<div class="mobile-tx-top">
								{#if tx.obfuscated}
									<span class="obfuscated-pill" title="Obfuscated by account owner">••••••••••</span>
								{:else}
									<span class="mobile-tx-merchant">{tx.merchant_name || tx.description}</span>
								{/if}
								<strong
									class="mobile-tx-amt num"
									class:dim={isNonCashflow}
									class:pos={!isNonCashflow && tx.amount > 0}
									class:neg={!isNonCashflow && tx.amount < 0}
								>
									{fmtSignedMoney(tx.amount)}
								</strong>
							</div>
							<div class="mobile-tx-meta">
								<span class="num">{fmtDate(tx.posted_date)}</span>
								{#if tx.account_code || tx.account_name}
									<span>· {tx.account_code || tx.account_name}</span>
								{/if}
								<span class="badge">{tx.category_name || 'Uncategorized'}</span>
								{#if tx.budget_line_name}
									<span class="badge badge-sky">{tx.budget_line_name}</span>
								{/if}
								{#if tx.is_transfer}
									<span class="badge">Transfer</span>
								{/if}
							</div>
						</button>
					{/each}
				</div>
			{/if}
		</section>
	</div>
{:else if summary && activeTab === 'analytics'}
	<!-- =====================================================================
	     ANALYTICS TAB
	     ===================================================================== -->
	<div class="grid-2">
		<!-- 1. Net Worth Composition -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Net Worth Composition</h3>
					<p class="card-subtitle">
						Assets <strong class="num pos">{fmtMoney(summary.net_worth.total_assets, true)}</strong> vs.
						Liabilities <strong class="num neg">{fmtMoney(summary.net_worth.total_liabilities, true)}</strong>
					</p>
				</div>
				<a class="btn btn-sm" href="/net-worth">Assets &amp; Debts →</a>
			</div>

			<div class="analytics-group">
				<div class="row-between" style="margin-bottom: 6px;">
					<span class="kpi-label">Assets Breakdown</span>
					<strong class="num pos">{fmtMoney(summary.net_worth.total_assets, true)}</strong>
				</div>

				{#if summary.net_worth.total_assets > 0}
					<div class="stacked-bar" aria-label="Asset allocation bar">
						{#each assetSlices as slice (slice.key)}
							{#if slice.pct > 0}
								<div
									class="stacked-seg"
									style:width="{slice.pct}%"
									style:background={slice.color}
									title="{slice.label}: {fmtMoney(slice.amount, true)} ({fmtPct(slice.pct, 1)})"
								></div>
							{/if}
						{/each}
					</div>
				{/if}

				<div class="share-list">
					{#each assetSlices as slice (slice.key)}
						<div class="share-row">
							<div class="row-between" style="font-size: 13px;">
								<div class="row" style="gap: 7px;">
									<span class="cat-dot" style:background={slice.color}></span>
									<span>{slice.label}</span>
								</div>
								<div class="row num" style="gap: 8px;">
									<strong>{fmtMoney(slice.amount, true)}</strong>
									<span class="dim" style="min-width: 42px; text-align: right;">
										{fmtPct(slice.pct, 0)}
									</span>
								</div>
							</div>
							<div class="progress progress-sm">
								<div
									class="progress-fill"
									style:width="{Math.min(100, slice.pct)}%"
									style:background={slice.color}
								></div>
							</div>
						</div>
					{/each}
				</div>
			</div>

			<div class="analytics-group" style="margin-top: 18px; padding-top: 16px; border-top: 1px solid var(--border);">
				<div class="row-between" style="margin-bottom: 6px;">
					<span class="kpi-label">Liabilities Breakdown</span>
					<strong class="num neg">{fmtMoney(summary.net_worth.total_liabilities, true)}</strong>
				</div>

				{#if summary.net_worth.total_liabilities > 0}
					<div class="stacked-bar" aria-label="Liabilities breakdown bar">
						{#each liabilitySlices as slice (slice.key)}
							{#if slice.pct > 0}
								<div
									class="stacked-seg"
									style:width="{slice.pct}%"
									style:background={slice.color}
									title="{slice.label}: {fmtMoney(slice.amount, true)} ({fmtPct(slice.pct, 1)})"
								></div>
							{/if}
						{/each}
					</div>
				{/if}

				<div class="share-list">
					{#each liabilitySlices as slice (slice.key)}
						<div class="share-row">
							<div class="row-between" style="font-size: 13px;">
								<div class="row" style="gap: 7px;">
									<span class="cat-dot" style:background={slice.color}></span>
									<span>{slice.label}</span>
								</div>
								<div class="row num" style="gap: 8px;">
									<strong>{fmtMoney(slice.amount, true)}</strong>
									<span class="dim" style="min-width: 42px; text-align: right;">
										{fmtPct(slice.pct, 0)}
									</span>
								</div>
							</div>
							<div class="progress progress-sm">
								<div
									class="progress-fill"
									style:width="{Math.min(100, slice.pct)}%"
									style:background={slice.color}
								></div>
							</div>
						</div>
					{/each}
				</div>
			</div>
		</section>

		<!-- 2. Monthly Budgeted vs Variable vs Discretionary Breakdown -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Budgeted vs. Variable vs. Discretionary</h3>
					<p class="card-subtitle">
						{monthLabel(appState.month)} cash allocation from your active monthly sheet
					</p>
				</div>
				<a class="btn btn-sm" href="/budget">Open Budget →</a>
			</div>

			{#if !monthBudget || spendingSplit.total <= 0}
				<div class="empty-state">
					No monthly sheet data recorded for {monthLabel(appState.month)} yet.
				</div>
			{:else}
				<div class="stacked-bar stacked-lg" aria-label="Monthly spending composition">
					{#each spendingSplit.rows as row (row.key)}
						{#if row.pct > 0}
							<div
								class="stacked-seg"
								style:width="{row.pct}%"
								style:background={row.color}
								title="{row.label}: {fmtMoney(row.amount)} ({fmtPct(row.pct, 1)})"
							></div>
						{/if}
					{/each}
				</div>

				<div class="share-list" style="margin-top: 14px;">
					{#each spendingSplit.rows as row (row.key)}
						<div class="share-row">
							<div class="row-between" style="font-size: 13.5px;">
								<div class="row" style="gap: 8px;">
									<span class="cat-dot" style:background={row.color}></span>
									<div>
										<div style="font-weight: 600;">{row.label}</div>
										<div class="dim" style="font-size: 11.5px;">{row.sub}</div>
									</div>
								</div>
								<div class="row num" style="gap: 8px;">
									<strong>{fmtMoney(row.amount)}</strong>
									<span class="dim" style="min-width: 42px; text-align: right;">
										{fmtPct(row.pct, 0)}
									</span>
								</div>
							</div>
							<div class="progress progress-sm">
								<div
									class="progress-fill"
									style:width="{Math.min(100, row.pct)}%"
									style:background={row.color}
								></div>
							</div>
						</div>
					{/each}
				</div>

				<div class="split-summary-bar">
					<span class="muted" style="font-size: 12.5px;">Total Tracked Monthly Outflow</span>
					<strong class="num" style="font-size: 15px;">{fmtMoney(spendingSplit.total)}</strong>
				</div>
			{/if}
		</section>
	</div>

	<!-- 3. Top Spending Categories Share Bars -->
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Top Spending Categories</h3>
				<p class="card-subtitle">
					Share of {fmtMoney(topSpendingCategories.totalSpent)} total spending in {monthLabel(appState.month)} ·
					Tap any category to open in Ledger
				</p>
			</div>
			<a class="btn btn-sm" href="/ledger?month={encodeURIComponent(appState.month)}">
				Open Ledger →
			</a>
		</div>

		{#if topSpendingCategories.items.length === 0}
			<div class="empty-state">
				No outgoing category spending recorded in {monthLabel(appState.month)} yet.
			</div>
		{:else}
			<div class="top-cat-grid">
				{#each topSpendingCategories.items as cat (cat.category_id)}
					<a class="top-cat-link" href={ledgerDrillHref(cat)}>
						<div class="row-between" style="gap: 8px;">
							<div class="row" style="gap: 7px; min-width: 0;">
								<span
									class="cat-dot"
									style:background={cat.color || 'var(--emerald)'}
								></span>
								<strong class="cat-name">{cat.category_name}</strong>
								{#if (cat.transaction_count ?? 0) > 0}
									<span class="cat-count num">{cat.transaction_count}</span>
								{/if}
							</div>
							<div class="row num" style="gap: 8px; flex-shrink: 0;">
								<strong>{fmtMoney(cat.spent)}</strong>
								<span class="badge num">{fmtPct(cat.sharePct, 1)}</span>
							</div>
						</div>
						<div class="progress progress-sm" style="margin-top: 7px;">
							<div
								class="progress-fill"
								style:width="{Math.min(100, cat.sharePct)}%"
								style:background={cat.color || 'var(--emerald)'}
							></div>
						</div>
					</a>
				{/each}
			</div>
		{/if}
	</section>
{/if}

<style>
	/* Theme-safe KPI Tiles */
	.kpi-tile {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--radius);
		padding: 16px 18px;
		display: flex;
		flex-direction: column;
		gap: 6px;
		box-shadow: var(--shadow);
	}

	.kpi-tile.accent {
		border-color: var(--emerald-border);
		background: linear-gradient(180deg, var(--emerald-bg), var(--surface) 75%);
	}

	.kpi-link {
		text-decoration: none;
		color: inherit;
		transition: border-color 0.14s ease, transform 0.1s ease;
	}

	.kpi-link:hover {
		text-decoration: none;
		border-color: var(--emerald-border);
		transform: translateY(-1px);
	}

	.insight-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 14px;
		display: flex;
		flex-direction: column;
	}

	.cat-list {
		display: flex;
		flex-direction: column;
	}

	.cat-row {
		border-bottom: 1px solid var(--border);
	}

	.cat-row:last-child {
		border-bottom: none;
	}

	.cat-row.expanded {
		background: var(--surface-2);
		border-radius: 10px;
		border-bottom-color: transparent;
		margin: 4px -6px;
		padding: 0 6px 8px;
	}

	.cat-row-btn {
		width: 100%;
		background: transparent;
		border: none;
		color: inherit;
		font: inherit;
		text-align: left;
		padding: 10px 6px;
		margin: 0 -6px;
		border-radius: 9px;
		cursor: pointer;
		display: block;
		transition: background 0.14s ease;
	}

	.cat-row-btn:hover {
		background: var(--surface-hover);
	}

	.cat-row.expanded .cat-row-btn {
		margin: 0;
		padding: 10px 4px;
	}

	.cat-row.expanded .cat-row-btn:hover {
		background: transparent;
	}

	.cat-row-main {
		width: 100%;
	}

	.cat-name {
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.cat-count {
		font-size: 11px;
		color: var(--text-dim);
		background: var(--surface-2);
		border: 1px solid var(--border);
		padding: 1px 6px;
		border-radius: 999px;
		flex-shrink: 0;
	}

	.cat-chevron {
		color: var(--text-dim);
		font-size: 16px;
		line-height: 1;
		display: inline-block;
		transition: transform 0.16s ease, color 0.16s ease;
	}

	.cat-chevron.open {
		transform: rotate(90deg);
		color: var(--emerald-bright);
	}

	.cat-dot {
		width: 9px;
		height: 9px;
		border-radius: 999px;
		flex-shrink: 0;
	}

	.cat-drilldown {
		margin-top: 2px;
		padding: 10px 10px 6px;
		background: var(--surface-solid);
		border: 1px solid var(--border);
		border-radius: 10px;
	}

	.drill-tx-list {
		display: flex;
		flex-direction: column;
	}

	.drill-tx-row {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 0;
		border-bottom: 1px solid var(--border);
	}

	.drill-tx-row:last-child {
		border-bottom: none;
	}

	.drill-tx-info {
		min-width: 0;
		flex: 1;
	}

	.drill-tx-title {
		font-weight: 600;
		font-size: 13.5px;
		word-break: break-word;
	}

	.drill-tx-meta {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 5px;
		font-size: 11.5px;
		color: var(--text-muted);
		margin-top: 2px;
	}

	.drill-tx-desc {
		font-size: 11.5px;
		color: var(--text-dim);
		margin-top: 2px;
		word-break: break-word;
	}

	.drill-tx-right {
		display: flex;
		flex-direction: column;
		align-items: flex-end;
		gap: 5px;
		flex-shrink: 0;
	}

	.drill-tx-amt {
		font-weight: 700;
		font-size: 13.5px;
		white-space: nowrap;
	}

	.drill-cat-select {
		width: auto;
		max-width: 155px;
		padding: 3px 6px;
		font-size: 11.5px;
		border-radius: 6px;
		background: var(--surface-2);
		color: var(--text-muted);
		border: 1px solid var(--border);
		color-scheme: inherit;
	}

	.drill-footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 8px;
		margin-top: 4px;
		border-top: 1px solid var(--border);
	}

	/* Analytics Tab Visuals */
	.analytics-group {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.stacked-bar {
		display: flex;
		width: 100%;
		height: 11px;
		border-radius: 999px;
		overflow: hidden;
		background: var(--surface-2);
		gap: 2px;
	}

	.stacked-bar.stacked-lg {
		height: 14px;
	}

	.stacked-seg {
		height: 100%;
		min-width: 4px;
		transition: width 0.25s ease;
	}

	.share-list {
		display: flex;
		flex-direction: column;
		gap: 11px;
		margin-top: 4px;
	}

	.share-row {
		display: flex;
		flex-direction: column;
		gap: 5px;
	}

	.split-summary-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		margin-top: 14px;
		padding-top: 12px;
		border-top: 1px solid var(--border);
	}

	.top-cat-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
		gap: 10px;
	}

	.top-cat-link {
		display: block;
		padding: 11px 13px;
		border-radius: 11px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		color: inherit;
		text-decoration: none;
		transition: border-color 0.14s ease, background 0.14s ease;
	}

	.top-cat-link:hover {
		text-decoration: none;
		border-color: var(--emerald-border);
		background: var(--surface-hover);
	}

	.clickable-tx-row {
		cursor: pointer;
	}
	.clickable-tx-row:hover {
		background: var(--surface-hover);
	}
	.dash-tx-mobile {
		display: none;
	}
	.mobile-tx-card {
		width: 100%;
		text-align: left;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 10px 12px;
		display: flex;
		flex-direction: column;
		gap: 5px;
		color: inherit;
		cursor: pointer;
		font: inherit;
	}
	.mobile-tx-card:active {
		background: var(--surface-hover);
	}
	.mobile-tx-top {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
	}
	.mobile-tx-merchant {
		font-weight: 600;
		font-size: 13.5px;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mobile-tx-amt {
		font-weight: 700;
		font-size: 14px;
		flex-shrink: 0;
		white-space: nowrap;
	}
	.mobile-tx-meta {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 5px;
		font-size: 11.5px;
		color: var(--text-muted);
	}
	@media (max-width: 720px) {
		.dash-tx-desktop {
			display: none;
		}
		.dash-tx-mobile {
			display: flex;
			flex-direction: column;
			gap: 8px;
		}
	}
</style>

<TransactionEditModal
	transaction={editingTx}
	categories={drillCategories}
	onClose={() => (editingTx = null)}
	onSaved={handleTxSaved}
	onCategoryCreated={(cat) => {
		if (!drillCategories.some((c) => c.id === cat.id)) {
			drillCategories = [...drillCategories, cat].sort((a, b) => a.name.localeCompare(b.name));
		}
	}}
/>
