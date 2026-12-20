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

	let summary = $state<DashboardSummary | null>(null);
	let loading = $state(true);
	let errorMsg = $state('');

	// Category drill-down state
	let expandedCategoryId = $state<number | null>(null);
	let drillTransactions = $state<Transaction[]>([]);
	let drillCategories = $state<Category[]>([]);
	let drillLoading = $state(false);
	let drillError = $state('');
	let drillRequestSeq = 0;

	async function loadDashboard(month: string, silent = false) {
		if (!silent) loading = true;
		errorMsg = '';
		try {
			summary = await apiFetch<DashboardSummary>(
				`/api/dashboard/summary?month=${encodeURIComponent(month)}`
			);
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
		return `/transactions?${params.toString()}`;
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
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px; letter-spacing: -0.02em;">
			{monthLabel(appState.month)} Overview
		</h2>
		<p class="card-subtitle">Household cashflow, bills by account, targets &amp; net worth</p>
	</div>
	<div class="row">
		<a class="btn btn-sm" href="/bills">Check Off Bills</a>
		<a class="btn btn-sm" href="/transactions">Import Data</a>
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
		<p class="muted" style="margin: 0;">Loading financial overview…</p>
	</div>
{:else if summary}
	<!-- KPI Strip -->
	<section class="grid-kpi" aria-label="Key Financial Metrics">
		<div class="kpi-card accent">
			<span class="kpi-label">Net Worth</span>
			<span class="kpi-value num">{fmtMoney(summary.net_worth.net_worth, true)}</span>
			<div class="kpi-meta num">
				<span class="pos">Assets {fmtMoney(summary.net_worth.total_assets, true)}</span>
				<span class="neg">Debt {fmtMoney(summary.net_worth.total_liabilities, true)}</span>
			</div>
			{#if (summary.net_worth.property_and_vehicles ?? 0) > 0}
				<div class="kpi-meta num" style="margin-top: 2px;">
					<span class="muted">Includes {fmtMoney(summary.net_worth.property_and_vehicles ?? 0, true)} home &amp; vehicles</span>
				</div>
			{:else if (summary.net_worth.loans_and_mortgage ?? 0) > 0}
				<div style="margin-top: 4px; font-size: 12px;">
					<a href="/accounts?add=asset" style="color: var(--sky); font-weight: 600;">
						+ Add home &amp; vehicles to Net Worth →
					</a>
				</div>
			{/if}
		</div>

		<div class="kpi-card">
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

		<div class="kpi-card">
			<span class="kpi-label">Monthly Extra / Disposable</span>
			<span
				class="kpi-value num"
				class:pos={summary.cashflow.monthly_extra >= 0}
				class:neg={summary.cashflow.monthly_extra < 0}
			>
				{fmtSignedMoney(summary.cashflow.monthly_extra)}
			</span>
			<div class="kpi-meta num">
				<span>Net Income {fmtMoney(summary.cashflow.monthly_net_income)}</span>
				<span>Annual/12 {fmtMoney(summary.monthly_bills.annual_prorated_monthly)}</span>
			</div>
		</div>

		<div class="kpi-card">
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
		</div>
	</section>

	<!-- Per-Account Cash Needed Matrix -->
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Per-Account Cash Needed Matrix</h3>
				<p class="card-subtitle">
					Exact cash required per checking or credit account for {monthLabel(appState.month)}
				</p>
			</div>
			<a class="btn btn-sm" href="/bills">Open Bills Checklist →</a>
		</div>

		{#if summary.account_matrix.length === 0}
			<div class="empty-state">
				No recurring bills assigned to accounts yet. Add bills or import your Family Budget Excel sheet in
				<a href="/transactions">Ledger</a>.
			</div>
		{:else}
			<div class="grid-auto">
				{#each summary.account_matrix as acc (acc.account_label)}
					{@const pct = acc.expected_total > 0 ? Math.min(100, (acc.paid_total / acc.expected_total) * 100) : 0}
					<div class="acct-matrix-card">
						<div class="row-between">
							<span class="badge badge-sky">{acc.account_label || 'Unassigned'}</span>
							<span class="muted num" style="font-size: 12px;">
								{acc.paid_count}/{acc.bill_count} paid
							</span>
						</div>
						<div class="acct-remaining num">
							<span class="dim" style="font-size: 11.5px;">Remaining</span>
							<strong class:pos={acc.remaining_total <= 0} class:warn={acc.remaining_total > 0}>
								{fmtMoney(acc.remaining_total)}
							</strong>
						</div>
						<div class="progress progress-sm">
							<div
								class="progress-fill"
								class:amber={pct < 100 && pct > 0}
								style:width="{pct}%"
							></div>
						</div>
						<div class="row-between num" style="font-size: 12px; color: var(--text-muted);">
							<span>Exp {fmtMoney(acc.expected_total)}</span>
							<span class="pos">Paid {fmtMoney(acc.paid_total)}</span>
						</div>
					</div>
				{/each}
			</div>
		{/if}
	</section>

	<!-- MCP Insights Strip (populated by Gemini via 1-Click MCP) -->
	{#if summary.insights.length > 0}
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">AI Insights (via MCP)</h3>
					<p class="card-subtitle">Savings opportunities, bill creep alerts &amp; spending anomalies logged by Gemini over MCP</p>
				</div>
				<a class="btn btn-sm" href="/settings">MCP Settings →</a>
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
							<span class="dim" style="font-size: 11.5px;">Logged via MCP</span>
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
		<!-- Category Spending vs Monthly Target -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Category Spending vs Target</h3>
					<p class="card-subtitle">Tap any category to see transactions · Green &lt;80%, amber 80–99%, red over</p>
				</div>
				<a class="btn btn-ghost btn-sm" href="/transactions">View Ledger</a>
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
															{tx.merchant_name || tx.description}
														</div>
														<div class="drill-tx-meta">
															<span class="num">{fmtDate(tx.posted_date)}</span>
															{#if tx.account_code}
																<span>·</span>
																<span>{tx.account_code}</span>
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
				<a class="btn btn-ghost btn-sm" href="/transactions">All Transactions →</a>
			</div>

			{#if summary.recent_transactions.length === 0}
				<div class="empty-state">
					No transactions yet. Connect SimpleFIN in <a href="/settings">Settings</a> or import CSV/OFX in
					<a href="/transactions">Ledger</a>.
				</div>
			{:else}
				<div class="table-wrap">
					<table>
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
								<tr>
									<td class="muted num" style="white-space: nowrap;">{fmtDate(tx.posted_date)}</td>
									<td>
										<div style="font-weight: 600;">{tx.merchant_name || tx.description}</div>
										<div class="row" style="gap: 5px; margin-top: 2px;">
											{#if tx.account_code}
												<span class="dim" style="font-size: 11.5px;">{tx.account_code}</span>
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
										{#if tx.category_id}
											<a
												class="muted"
												href="/transactions?month={encodeURIComponent(appState.month)}&category_id={tx.category_id}"
											>
												{tx.category_name || 'Uncategorized'}
											</a>
										{:else}
											<a
												class="muted"
												href="/transactions?month={encodeURIComponent(appState.month)}&uncategorized=1"
											>
												Uncategorized
											</a>
										{/if}
									</td>
									<td
										class="right num"
										class:pos={tx.amount > 0}
										class:neg={tx.amount < 0}
										style="font-weight: 600; white-space: nowrap;"
									>
										{fmtSignedMoney(tx.amount)}
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>
	</div>
{/if}

<style>
	.acct-matrix-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 13px 14px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.acct-remaining {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		font-size: 19px;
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
		background: rgba(22, 32, 51, 0.55);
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
		background: rgba(148, 163, 184, 0.12);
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
</style>
