<script lang="ts">
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtSignedMoney,
		monthLabel
	} from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import AccountTotalTiles, {
		type AccountTotalTileItem
	} from '$lib/components/AccountTotalTiles.svelte';
	import { appState } from '$lib/state.svelte';

	export interface SettlementRecord {
		id: number;
		month: string;
		budget_month: string;
		status: 'pending' | 'settled' | 'dismissed' | string;
		checking_balance: number;
		remaining_this_month: number;
		expected_first_paychecks: number;
		next_month_budget_total: number;
		raw_surplus: number;
		cc_balance: number;
		cc_budget_total: number;
		cc_surplus_split_pct: number;
		est_cc_payment: number;
		snowball_surplus: number;
		locked_at: string;
		settled_at?: string | null;
		settled_by?: string;
		matched_transaction_id?: number | null;
		matched_transaction?: {
			id: number;
			posted_date: string;
			merchant_name: string;
			description: string;
			amount: number;
			account_name?: string;
		} | null;
		debit_threshold: number;
		notes?: string;
	}

	export interface BudgetHomePayload {
		month: string;
		pending_settlement: SettlementRecord | null;
		auto_cleared_settlement: SettlementRecord | null;
		recent_settlements: SettlementRecord[];
		debit_threshold: number;
		current_month: {
			exists: boolean;
			month: string;
			checking_balance: number;
			checking_balance_source: string;
			expected_first_paychecks: number;
			expected_first_paychecks_source: string;
			next_month_budget_total: number;
			next_month_source: string;
			remaining_this_month: number;
			raw_projected_surplus?: number;
			checking_cushion?: number;
			distributable_surplus?: number;
			projected_surplus: number;
			unpaid_bills_total?: number;
			buckets_remaining_total?: number;
			account_breakdown?: {
				account_id: number | null;
				account_name: string;
				account_code: string;
				account_type: string;
				is_credit_card: boolean;
				budgeted_total: number;
				paid_total: number;
				remaining_total: number;
				item_count: number;
				items: {
					id: number;
					name: string;
					item_kind: string;
					budgeted: number;
					paid: number;
					remaining: number;
					has_remaining_override: boolean;
				}[];
			}[];
			credit_card_plan?: {
				visible: boolean;
				total_cc_balance: number;
				cc_budget_total: number;
				raw_surplus: number;
				can_pay_in_full: boolean;
				cc_surplus_split_pct: number;
				surplus_to_cc: number;
				est_cc_payment: number;
				net_surplus: number;
				snowball_surplus: number;
			};
			discretionary_spending: {
				total: number;
				count: number;
				transactions: {
					id: number;
					posted_date: string;
					merchant_name: string;
					description: string;
					amount: number;
					account_name?: string;
					category_name?: string;
				}[];
			};
			latest_ai_review?: {
				id: number;
				kind: string;
				severity: string;
				title: string;
				body: string;
				estimated_monthly_savings?: number | null;
				created_at: string;
			} | null;
		};
	}

	interface Props {
		monthIso: string;
		onRefreshAll: () => void | Promise<void>;
		onCreateMonth: (month: string) => void | Promise<void>;
		onSwitchTab: (tab: string) => void;
	}

	let { monthIso, onRefreshAll, onCreateMonth, onSwitchTab }: Props = $props();

	let homeData = $state<BudgetHomePayload | null>(null);
	let loading = $state(true);
	let errorMsg = $state('');

	let editingChecking = $state(false);
	let checkingDraft = $state(0);
	let savingChecking = $state(false);

	let editingPaychecks = $state(false);
	let paychecksDraft = $state(0);
	let savingPaychecks = $state(false);

	let ccSplitDraft = $state(100);
	let savingCcSplit = $state(false);

	let expandedAccountKeys = $state<Record<string, boolean>>({});
	let discretionaryOpen = $state(false);
	let runningAiReview = $state(false);

	let settlingMonth = $state<string | null>(null);
	let lockingMonth = $state(false);
	let thresholdDraft = $state(1000);
	let editingThreshold = $state(false);
	let savingThreshold = $state(false);

	export async function loadHome(silent = false) {
		if (!silent) loading = true;
		errorMsg = '';
		try {
			const res = await apiFetch<BudgetHomePayload>(
				`/api/budget/home?month=${encodeURIComponent(monthIso)}`
			);
			homeData = res;
			if (res.current_month?.credit_card_plan) {
				ccSplitDraft = Number(res.current_month.credit_card_plan.cc_surplus_split_pct ?? 100);
			}
			thresholdDraft = Number(res.pending_settlement?.debit_threshold ?? res.debit_threshold ?? 1000);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load Budget Home.';
		} finally {
			if (!silent) loading = false;
		}
	}

	$effect(() => {
		void monthIso;
		void appState.dataVersion;
		void loadHome(homeData != null);
	});

	async function saveCheckingOverride(reset = false) {
		savingChecking = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(monthIso)}`, {
				method: 'PATCH',
				body: JSON.stringify({ checking_balance_override: reset ? null : checkingDraft })
			});
			editingChecking = false;
			appState.notify(reset ? 'Reset checking balance to live accounts' : 'Checking balance override saved');
			await Promise.all([loadHome(true), onRefreshAll()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save override', 'err');
		} finally {
			savingChecking = false;
		}
	}

	async function savePaychecksOverride(reset = false) {
		savingPaychecks = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(monthIso)}`, {
				method: 'PATCH',
				body: JSON.stringify({ expected_first_paychecks: reset ? null : paychecksDraft })
			});
			editingPaychecks = false;
			appState.notify(reset ? 'Reset 1st paychecks to income baseline' : '1st paychecks override saved');
			await Promise.all([loadHome(true), onRefreshAll()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save override', 'err');
		} finally {
			savingPaychecks = false;
		}
	}

	async function saveCcSplitPct(pct: number) {
		const clamped = Math.max(0, Math.min(100, Math.round(Number(pct) || 0)));
		ccSplitDraft = clamped;
		savingCcSplit = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(monthIso)}`, {
				method: 'PATCH',
				body: JSON.stringify({ cc_surplus_split_pct: clamped })
			});
			appState.notify(`CC surplus split set to ${clamped}%`);
			await Promise.all([loadHome(true), onRefreshAll()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save CC split', 'err');
		} finally {
			savingCcSplit = false;
		}
	}

	async function settleMonth(m: string, status: 'settled' | 'pending') {
		settlingMonth = m;
		try {
			await apiFetch(`/api/budget/settlements/${encodeURIComponent(m)}/settle`, {
				method: 'POST',
				body: JSON.stringify({ status })
			});
			appState.notify(
				status === 'settled'
					? `Marked ${monthLabel(m)} settlement as settled`
					: `Re-opened ${monthLabel(m)} pending settlement`
			);
			await loadHome(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update settlement', 'err');
		} finally {
			settlingMonth = null;
		}
	}

	async function lockCurrentSnapshot() {
		lockingMonth = true;
		try {
			await apiFetch(`/api/budget/settlements/${encodeURIComponent(monthIso)}/lock`, {
				method: 'POST'
			});
			appState.notify(`Locked ${monthLabel(monthIso)} settlement snapshot`);
			await loadHome(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to lock snapshot', 'err');
		} finally {
			lockingMonth = false;
		}
	}

	async function saveThreshold(m: string) {
		savingThreshold = true;
		try {
			await apiFetch(`/api/budget/settlements/${encodeURIComponent(m)}`, {
				method: 'PATCH',
				body: JSON.stringify({ debit_threshold: Math.max(0, Number(thresholdDraft || 0)) })
			});
			editingThreshold = false;
			appState.notify(`Auto-clear debit threshold set to ${fmtMoney(thresholdDraft)}`);
			await loadHome(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update threshold', 'err');
		} finally {
			savingThreshold = false;
		}
	}

	async function runAiReview() {
		runningAiReview = true;
		try {
			await apiFetch(`/api/ai/budget-review?month=${encodeURIComponent(monthIso)}`, {
				method: 'POST'
			});
			appState.notify('AI monthly budget review complete');
			await loadHome(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'AI review failed', 'err');
		} finally {
			runningAiReview = false;
		}
	}

	function toggleAccountBreakdown(key: string) {
		expandedAccountKeys = {
			...expandedAccountKeys,
			[key]: !expandedAccountKeys[key]
		};
	}

	function kindLabel(kind: string): string {
		if (kind === 'variable_bucket') return 'Variable';
		if (kind === 'sinking_fund') return 'Sinking';
		return 'Fixed';
	}
</script>

{#if errorMsg}
	<div class="banner banner-red">
		<span>{errorMsg}</span>
		<button type="button" class="btn btn-xs" onclick={() => loadHome()}>Retry</button>
	</div>
{/if}

{#if loading && !homeData}
	<div class="card"><p class="muted" style="margin: 0;">Loading Budget Home…</p></div>
{:else if homeData}
	<!-- 1. PENDING PRIOR-MONTH SETTLEMENT (LOCKED NUMBERS ACROSS ROLLOVER) -->
	{#if homeData.pending_settlement}
		{@const ps = homeData.pending_settlement}
		<section class="card settlement-card pending" aria-label="Pending Prior-Month Settlement">
			<div class="row-between" style="align-items: flex-start; gap: 10px;">
				<div>
					<div class="row" style="gap: 8px;">
						<span class="badge badge-amber">Action Needed · Locked Numbers</span>
						<span class="dim" style="font-size: 12px;">Locked {fmtDateTime(ps.locked_at)}</span>
					</div>
					<h3 class="card-title" style="margin: 6px 0 2px;">
						Pending Settlement ({monthLabel(ps.month)} — Locked Numbers)
					</h3>
					<p class="card-subtitle">
						Frozen using ONLY {monthLabel(ps.month)} balances &amp; bills (uncontaminated by {monthLabel(monthIso)} activity).
						Stays pinned until a primary Checking debit &ge; <strong class="num">{fmtMoney(ps.debit_threshold)}</strong> posts or you confirm manually.
					</p>
				</div>
				<div class="row" style="gap: 6px; flex-shrink: 0;">
					<button
						type="button"
						class="btn btn-primary btn-sm"
						disabled={settlingMonth === ps.month}
						onclick={() => settleMonth(ps.month, 'settled')}
					>
						{settlingMonth === ps.month ? 'Settling…' : 'Mark Settled'}
					</button>
				</div>
			</div>

			<div class="settlement-kpis num">
				<div class="settle-kpi">
					<span class="dim">Locked Surplus ({monthLabel(ps.month)})</span>
					<strong class:pos={ps.raw_surplus >= 0} class:neg={ps.raw_surplus < 0} style="font-size: 20px;">
						{fmtSignedMoney(ps.raw_surplus)}
					</strong>
				</div>
				<div class="settle-kpi">
					<span class="dim">Estimated CC Payment</span>
					<strong style="font-size: 20px; color: var(--sky);">{fmtMoney(ps.est_cc_payment)}</strong>
					<span class="dim" style="font-size: 11.5px;">CC Balance {fmtMoney(ps.cc_balance)}</span>
				</div>
				<div class="settle-kpi">
					<span class="dim">Snowball / Savings Allocation</span>
					<strong class="pos" style="font-size: 20px;">{fmtMoney(ps.snowball_surplus)}</strong>
				</div>
			</div>

			<div class="row-between" style="margin-top: 10px; padding-top: 8px; border-top: 1px solid var(--border); gap: 8px;">
				{#if editingThreshold}
					<div class="row" style="gap: 6px;">
						<span class="dim" style="font-size: 12px;">Auto-clear Checking debit &ge;</span>
						<div style="width: 115px;">
							<MoneyInput bind:value={thresholdDraft} ariaLabel="Auto-clear debit threshold" />
						</div>
						<button type="button" class="btn btn-primary btn-xs" disabled={savingThreshold} onclick={() => saveThreshold(ps.month)}>Save</button>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingThreshold = false)}>×</button>
					</div>
				{:else}
					<div class="row" style="gap: 8px;">
						<span class="dim" style="font-size: 12px;">
							Auto-clear trigger: Primary Checking debit &ge; <strong class="num">{fmtMoney(ps.debit_threshold)}</strong>
						</span>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingThreshold = true)}>
							Edit Threshold
						</button>
					</div>
				{/if}
				<a class="btn btn-ghost btn-xs" href="/ledger?month={encodeURIComponent(monthIso)}">
					Check Checking Debits →
				</a>
			</div>
		</section>
	{:else if homeData.auto_cleared_settlement}
		{@const ac = homeData.auto_cleared_settlement}
		<div class="banner banner-green" role="status">
			<div class="row-between" style="width: 100%; gap: 10px;">
				<div>
					<strong>{monthLabel(ac.month)} Settlement Auto-Cleared!</strong>
					{#if ac.matched_transaction}
						<span class="num">
							Matched primary Checking debit: {ac.matched_transaction.merchant_name || ac.matched_transaction.description}
							({fmtSignedMoney(ac.matched_transaction.amount)} on {fmtDate(ac.matched_transaction.posted_date)})
						</span>
					{/if}
				</div>
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					disabled={settlingMonth === ac.month}
					onclick={() => settleMonth(ac.month, 'pending')}
				>
					Re-open
				</button>
			</div>
		</div>
	{/if}

	<!-- 2. CURRENT MONTH LIVE PROJECTION -->
	{#if !homeData.current_month.exists}
		<section class="card">
			<div class="row-between" style="gap: 10px;">
				<div>
					<span class="badge badge-sky">Current Month Live Projection ({monthLabel(monthIso)})</span>
					<h3 class="card-title" style="margin: 6px 0 2px;">{monthLabel(monthIso)} Sheet Not Created Yet</h3>
					<p class="card-subtitle">
						Create {monthLabel(monthIso)} from your Main Budget template to track live surplus, CC payment, and account breakdown.
					</p>
				</div>
				<button type="button" class="btn btn-primary btn-sm" onclick={() => onCreateMonth(monthIso)}>
					Create {monthLabel(monthIso)} Sheet
				</button>
			</div>
		</section>
	{:else}
		{@const cm = homeData.current_month}
		{@const heroSurplus = cm.raw_projected_surplus ?? cm.projected_surplus}

		<section
			class="surplus-hero"
			class:positive={heroSurplus >= 0}
			class:negative={heroSurplus < 0}
			aria-label="Current Month Live Projection"
		>
			<div class="row-between" style="align-items: flex-start; gap: 10px;">
				<div>
					<div class="surplus-kicker">
						Current Month Live Projection · {monthLabel(monthIso)}
					</div>
					<div
						class="surplus-figure num"
						class:pos={heroSurplus >= 0}
						class:neg={heroSurplus < 0}
					>
						{fmtSignedMoney(heroSurplus)}
					</div>
					<p class="surplus-caption">
						Checking-only 1-month-ahead math: Checking balance minus remaining this month,
						plus expected 1st-of-month paychecks, minus next month&rsquo;s full budget.
					</p>
				</div>
				<div class="row" style="gap: 6px; flex-shrink: 0;">
					<button type="button" class="btn btn-sm" onclick={() => onSwitchTab('month')}>
						View {monthLabel(monthIso)} Items →
					</button>
					<button type="button" class="btn btn-ghost btn-sm" disabled={lockingMonth} onclick={lockCurrentSnapshot}>
						{lockingMonth ? 'Locking…' : 'Lock Snapshot'}
					</button>
				</div>
			</div>

			<div class="surplus-breakdown">
				<!-- Checking Balance -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">Checking Balance</span>
						<span class="badge" class:badge-amber={cm.checking_balance_source === 'override'}>
							{cm.checking_balance_source === 'override'
								? 'Manual Override'
								: cm.checking_balance_source === 'primary_checking_preference'
									? 'Primary Checking'
									: 'Live Checking'}
						</span>
					</div>
					<div class="breakdown-right">
						{#if editingChecking}
							<div class="row" style="gap: 6px;">
								<div style="width: 125px;">
									<MoneyInput bind:value={checkingDraft} ariaLabel="Checking balance override" />
								</div>
								<button type="button" class="btn btn-primary btn-xs" disabled={savingChecking} onclick={() => saveCheckingOverride(false)}>Save</button>
								{#if cm.checking_balance_source === 'override'}
									<button type="button" class="btn btn-ghost btn-xs" disabled={savingChecking} onclick={() => saveCheckingOverride(true)}>Reset</button>
								{/if}
								<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingChecking = false)}>×</button>
							</div>
						{:else}
							<strong class="num">{fmtMoney(cm.checking_balance)}</strong>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={() => {
									checkingDraft = cm.checking_balance;
									editingChecking = true;
								}}
							>
								Edit
							</button>
						{/if}
					</div>
				</div>

				<!-- Remaining This Month -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">− Remaining This Month</span>
						<span class="dim num" style="font-size: 12px;">
							Fixed unpaid {fmtMoney(cm.unpaid_bills_total ?? 0)} + Variable left {fmtMoney(cm.buckets_remaining_total ?? 0)}
						</span>
					</div>
					<div class="breakdown-right">
						<strong class="num neg">−{fmtMoney(cm.remaining_this_month)}</strong>
					</div>
				</div>

				<!-- + 1st Paychecks -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">+ 1st Paychecks</span>
						<span class="badge" class:badge-amber={cm.expected_first_paychecks_source === 'override'}>
							{cm.expected_first_paychecks_source === 'override' ? 'Manual Override' : 'Income Baseline'}
						</span>
					</div>
					<div class="breakdown-right">
						{#if editingPaychecks}
							<div class="row" style="gap: 6px;">
								<div style="width: 125px;">
									<MoneyInput bind:value={paychecksDraft} ariaLabel="Expected 1st paychecks override" />
								</div>
								<button type="button" class="btn btn-primary btn-xs" disabled={savingPaychecks} onclick={() => savePaychecksOverride(false)}>Save</button>
								{#if cm.expected_first_paychecks_source === 'override'}
									<button type="button" class="btn btn-ghost btn-xs" disabled={savingPaychecks} onclick={() => savePaychecksOverride(true)}>Reset</button>
								{/if}
								<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingPaychecks = false)}>×</button>
							</div>
						{:else}
							<strong class="num pos">+{fmtMoney(cm.expected_first_paychecks)}</strong>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={() => {
									paychecksDraft = cm.expected_first_paychecks;
									editingPaychecks = true;
								}}
							>
								Edit
							</button>
						{/if}
					</div>
				</div>

				<!-- - Next Month's Budget -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">− Next Month&rsquo;s Budget</span>
						<span class="dim" style="font-size: 12px;">
							{cm.next_month_source === 'next_month_sheet' ? 'From next month sheet' : 'From Main Budget'}
						</span>
					</div>
					<div class="breakdown-right">
						<strong class="num neg">−{fmtMoney(cm.next_month_budget_total)}</strong>
					</div>
				</div>

				{#if (cm.checking_cushion ?? 0) > 0}
					<div class="breakdown-row">
						<div class="breakdown-left">
							<span class="breakdown-label">− Checking Cushion / Reserve</span>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={() => onSwitchTab('flow')}
							>
								Edit in Flow &amp; Rules →
							</button>
						</div>
						<div class="breakdown-right">
							<strong class="num warn">−{fmtMoney(cm.checking_cushion ?? 0)}</strong>
						</div>
					</div>
				{/if}
			</div>
		</section>

		<!-- Dynamic Auto-Reflowing Account Total Tiles -->
		{#if (cm.account_breakdown?.length ?? 0) > 0}
			{@const homeAcctTiles: AccountTotalTileItem[] = (cm.account_breakdown ?? []).map((g) => ({
				key: `${g.account_id ?? 'unassigned'}-${g.account_name}`,
				accountName: g.account_name,
				accountType: g.account_type,
				isCreditCard: g.is_credit_card,
				budgeted: g.budgeted_total,
				paid: g.paid_total,
				remaining: g.remaining_total,
				itemCount: g.item_count
			}))}
			<AccountTotalTiles tiles={homeAcctTiles} showProgress={true} />
		{/if}

		<!-- Estimated Credit Card Payment & Snowball Allocation -->
		{#if cm.credit_card_plan?.visible}
			{@const cc = cm.credit_card_plan}
			<section class="card cc-plan-card" aria-label="Estimated Credit Card Payment">
				<div class="card-header">
					<div>
						<h3 class="card-title">
							Estimated Credit Card Payment
							<span class="badge" class:badge-green={cc.can_pay_in_full} class:badge-amber={!cc.can_pay_in_full}>
								{cc.can_pay_in_full
									? 'Can Pay in Full'
									: cc.cc_surplus_split_pct >= 100
										? '100% Surplus to CC'
										: `${cc.cc_surplus_split_pct}% Surplus to CC`}
							</span>
						</h3>
						<p class="card-subtitle">
							Projected surplus + Credit Card-funded budget items applied toward your CC balance (capped at balance)
						</p>
					</div>
					<a class="btn btn-ghost btn-xs" href="/net-worth">Debt Snowball →</a>
				</div>

				<div class="cc-plan-grid">
					<div class="cc-plan-stat primary">
						<span class="kpi-label">Estimated Credit Card Payment</span>
						<strong class="num" style="font-size: 24px; color: var(--sky);">{fmtMoney(cc.est_cc_payment)}</strong>
						<div class="dim num" style="font-size: 12px; margin-top: 4px;">
							Current CC Balance: {fmtMoney(cc.total_cc_balance)}
							{#if cc.total_cc_balance > cc.est_cc_payment}
								· Est. After Payment: {fmtMoney(cc.total_cc_balance - cc.est_cc_payment)}
							{/if}
						</div>
					</div>
					<div class="cc-plan-stat">
						<span class="kpi-label">Surplus Left for Debt Snowball</span>
						<strong class="num" class:pos={cc.net_surplus > 0} style="font-size: 24px;">
							{fmtMoney(Math.max(0, cc.net_surplus))}
						</strong>
						<div class="dim num" style="font-size: 12px; margin-top: 4px;">
							{cc.can_pay_in_full
								? 'Remaining surplus after paying Credit Card balance in full'
								: cc.cc_surplus_split_pct >= 100
									? 'All positive surplus goes to Credit Card first (adjust slider below to split)'
									: `${100 - cc.cc_surplus_split_pct}% of raw surplus (${fmtMoney(Math.max(0, cc.raw_surplus))})`}
						</div>
					</div>
				</div>

				<div class="cc-math-rows num">
					<div class="cc-math-row">
						<span>
							Projected Surplus
							<span class="dim">
								({cc.can_pay_in_full
									? `needed from ${fmtSignedMoney(cc.raw_surplus)}`
									: `${cc.cc_surplus_split_pct}% of ${fmtMoney(Math.max(0, cc.raw_surplus))}`})
							</span>
						</span>
						<strong class="pos">+{fmtMoney(cc.surplus_to_cc)}</strong>
					</div>
					<div class="cc-math-row">
						<span>+ Credit Card Budget Items <span class="dim">(budget lines funded by a Credit Card)</span></span>
						<strong class="pos">+{fmtMoney(cc.cc_budget_total)}</strong>
					</div>
					<div class="cc-math-row total">
						<span>= Estimated Credit Card Payment</span>
						<strong style="color: var(--sky);">{fmtMoney(cc.est_cc_payment)}</strong>
					</div>
					<div class="cc-math-row">
						<span>Surplus Left for Debt Snowball</span>
						<strong class:pos={cc.net_surplus > 0}>{fmtMoney(Math.max(0, cc.net_surplus))}</strong>
					</div>
				</div>

				{#if !cc.can_pay_in_full}
					<div class="cc-split-bar">
						<div class="row-between" style="gap: 10px; margin-bottom: 6px;">
							<label for="home-cc-split" style="font-size: 13px; font-weight: 600;">
								Optional Surplus Split: Credit Card vs. Debt Snowball
							</label>
							<span class="num" style="font-size: 12.5px;">
								<strong>{ccSplitDraft}%</strong> to CC · <strong>{100 - ccSplitDraft}%</strong> to Snowball
							</span>
						</div>
						<div class="row" style="gap: 10px;">
							<input
								id="home-cc-split"
								type="range"
								min="0"
								max="100"
								step="5"
								style="flex: 1;"
								bind:value={ccSplitDraft}
								onchange={() => saveCcSplitPct(ccSplitDraft)}
							/>
							<input
								type="number"
								aria-label="Credit card surplus split percentage"
								min="0"
								max="100"
								style="width: 72px;"
								bind:value={ccSplitDraft}
							/>
							<button type="button" class="btn btn-primary btn-xs" disabled={savingCcSplit} onclick={() => saveCcSplitPct(ccSplitDraft)}>
								{savingCcSplit ? 'Saving…' : 'Apply'}
							</button>
						</div>
					</div>
				{/if}
			</section>
		{/if}

		<!-- Per-Account Breakdown -->
		{#if (cm.account_breakdown?.length ?? 0) > 0}
			<section class="card" aria-label="Breakdown by Account">
				<div class="card-header">
					<div>
						<h3 class="card-title">Breakdown by Account</h3>
						<p class="card-subtitle">Monthly budget grouped by funding account — Checking vs. Credit Card obligations</p>
					</div>
				</div>
				<div class="acct-breakdown-list">
					{#each cm.account_breakdown ?? [] as grp (`${grp.account_id ?? 'unassigned'}-${grp.account_name}`)}
						{@const grpKey = `${grp.account_id ?? 'unassigned'}-${grp.account_name}`}
						{@const isOpen = Boolean(expandedAccountKeys[grpKey])}
						<div class="acct-breakdown-card">
							<button
								type="button"
								class="acct-breakdown-btn"
								aria-expanded={isOpen}
								onclick={() => toggleAccountBreakdown(grpKey)}
							>
								<div class="row" style="gap: 8px; min-width: 0;">
									<strong style="font-size: 14px;">{grp.account_name}</strong>
									<span class="badge" class:badge-amber={grp.is_credit_card} class:badge-green={!grp.is_credit_card}>
										{grp.is_credit_card ? 'Credit Card' : grp.account_type.replaceAll('_', ' ')}
									</span>
									<span class="dim num" style="font-size: 12px;">
										{grp.item_count} {grp.item_count === 1 ? 'item' : 'items'}
									</span>
								</div>
								<div class="acct-breakdown-totals num">
									<div><span class="dim">Budgeted</span><strong>{fmtMoney(grp.budgeted_total)}</strong></div>
									<div><span class="dim">Paid</span><strong class="pos">{fmtMoney(grp.paid_total)}</strong></div>
									<div><span class="dim">Remaining</span><strong class:warn={grp.remaining_total > 0}>{fmtMoney(grp.remaining_total)}</strong></div>
									<span class="chevron" class:open={isOpen} aria-hidden="true">›</span>
								</div>
							</button>
							{#if isOpen}
								<div class="acct-breakdown-items">
									{#each grp.items as item (item.id)}
										<div class="acct-breakdown-item-row">
											<div class="row" style="gap: 6px; min-width: 0;">
												<span>{item.name}</span>
												<span class="badge">{kindLabel(item.item_kind)}</span>
											</div>
											<div class="row num" style="gap: 12px; font-size: 12.5px; flex-shrink: 0;">
												<span class="muted">Bud {fmtMoney(item.budgeted)}</span>
												<span class="pos">Paid {fmtMoney(item.paid)}</span>
												<strong class:warn={item.remaining > 0}>Rem {fmtMoney(item.remaining)}</strong>
											</div>
										</div>
									{/each}
								</div>
							{/if}
						</div>
					{/each}
				</div>
			</section>
		{/if}

		<!-- Discretionary Spending & Monthly AI Review -->
		<div class="grid-2">
			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">Discretionary Spending</h3>
						<p class="card-subtitle">Unbudgeted spending outside fixed &amp; variable budget items</p>
					</div>
					<strong class="num neg" style="font-size: 18px;">{fmtMoney(cm.discretionary_spending.total)}</strong>
				</div>
				<div class="row-between" style="margin-bottom: 8px;">
					<span class="muted num" style="font-size: 12.5px;">
						{cm.discretionary_spending.count} {cm.discretionary_spending.count === 1 ? 'transaction' : 'transactions'}
					</span>
					<div class="row" style="gap: 6px;">
						{#if cm.discretionary_spending.transactions.length > 0}
							<button type="button" class="btn btn-ghost btn-xs" onclick={() => (discretionaryOpen = !discretionaryOpen)}>
								{discretionaryOpen ? 'Hide list' : 'Show transactions'}
							</button>
						{/if}
						<a class="btn btn-ghost btn-xs" href="/ledger?month={encodeURIComponent(monthIso)}">Ledger →</a>
					</div>
				</div>
				{#if discretionaryOpen && cm.discretionary_spending.transactions.length > 0}
					<div class="stack" style="gap: 6px;">
						{#each cm.discretionary_spending.transactions as tx (tx.id)}
							<div class="row-between" style="font-size: 12.5px; padding-bottom: 5px; border-bottom: 1px dashed var(--border);">
								<div style="min-width: 0; flex: 1;">
									<div style="font-weight: 600;">{tx.merchant_name || tx.description}</div>
									<span class="dim num" style="font-size: 11.5px;">{fmtDate(tx.posted_date)} · {tx.category_name || 'Uncategorized'}</span>
								</div>
								<strong class="num neg">{fmtMoney(Math.abs(tx.amount))}</strong>
							</div>
						{/each}
					</div>
				{/if}
			</section>

			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">Monthly AI Budget Review</h3>
						<p class="card-subtitle">Gemini review of pace, bill drift &amp; savings opportunities</p>
					</div>
					<button type="button" class="btn btn-primary btn-sm" disabled={runningAiReview} onclick={runAiReview}>
						{runningAiReview ? 'Analyzing…' : 'Run AI Review'}
					</button>
				</div>
				{#if cm.latest_ai_review}
					{@const review = cm.latest_ai_review}
					<div class="stack" style="gap: 6px;">
						<div class="row-between">
							<span class="badge badge-sky">{review.kind.replaceAll('_', ' ')}</span>
							<span class="dim" style="font-size: 11.5px;">{fmtDateTime(review.created_at)}</span>
						</div>
						<strong style="font-size: 14px;">{review.title}</strong>
						<p class="muted" style="margin: 0; font-size: 13px; white-space: pre-line;">{review.body}</p>
					</div>
				{:else}
					<div class="empty-state" style="padding: 16px;">
						Click <strong>Run AI Review</strong> to analyze {monthLabel(monthIso)}.
					</div>
				{/if}
			</section>
		</div>
	{/if}
{/if}

<style>
	.settlement-card.pending {
		border: 1px solid var(--amber-border);
		background: linear-gradient(180deg, var(--amber-bg), var(--surface));
	}
	.settlement-kpis {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: 10px;
		margin-top: 10px;
	}
	.settle-kpi {
		padding: 10px 12px;
		border-radius: 10px;
		background: var(--surface);
		border: 1px solid var(--border);
		display: flex;
		flex-direction: column;
		gap: 3px;
	}
	.surplus-hero {
		border-radius: var(--radius-lg);
		border: 1px solid var(--border-strong);
		background: var(--surface);
		padding: 18px 20px;
		display: flex;
		flex-direction: column;
		gap: 14px;
	}
	.surplus-hero.positive {
		border-color: var(--emerald-border);
	}
	.surplus-hero.negative {
		border-color: var(--red-border);
	}
	.surplus-kicker {
		font-size: 11.5px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.06em;
		color: var(--text-muted);
	}
	.surplus-figure {
		font-size: clamp(28px, 5vw, 38px);
		font-weight: 800;
		letter-spacing: -0.03em;
		line-height: 1.1;
		margin: 4px 0;
	}
	.surplus-caption {
		margin: 0;
		font-size: 12.5px;
		color: var(--text-muted);
	}
	.surplus-breakdown {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding-top: 10px;
		border-top: 1px solid var(--border);
	}
	.breakdown-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
	}
	.breakdown-left,
	.breakdown-right {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}
	.breakdown-label {
		font-weight: 600;
		font-size: 13.5px;
	}
	.cc-plan-card {
		border-color: var(--sky-border);
	}
	.cc-plan-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 12px;
	}
	.cc-plan-stat {
		padding: 12px 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		display: flex;
		flex-direction: column;
		gap: 4px;
	}
	.cc-plan-stat.primary {
		border-color: var(--sky-border);
	}
	.cc-math-rows {
		margin-top: 10px;
		padding: 10px 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		display: flex;
		flex-direction: column;
		gap: 6px;
		font-size: 13px;
	}
	.cc-math-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
	}
	.cc-math-row.total {
		padding-top: 6px;
		border-top: 1px solid var(--border);
		font-size: 14px;
	}
	.cc-split-bar {
		margin-top: 12px;
		padding: 12px 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}
	.acct-breakdown-list {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.acct-breakdown-card {
		border: 1px solid var(--border);
		border-radius: 12px;
		background: var(--surface-2);
		overflow: hidden;
	}
	.acct-breakdown-btn {
		width: 100%;
		padding: 12px 14px;
		background: transparent;
		border: none;
		color: inherit;
		font: inherit;
		cursor: pointer;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		flex-wrap: wrap;
		text-align: left;
	}
	.acct-breakdown-totals {
		display: flex;
		align-items: center;
		gap: 14px;
		font-size: 12.5px;
		flex-wrap: wrap;
	}
	.acct-breakdown-totals > div {
		display: flex;
		flex-direction: column;
		align-items: flex-end;
	}
	.acct-breakdown-items {
		border-top: 1px solid var(--border);
		padding: 8px 14px 12px;
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.acct-breakdown-item-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		font-size: 13px;
		padding: 4px 0;
		border-bottom: 1px dashed var(--border);
		flex-wrap: wrap;
	}
	.acct-breakdown-item-row:last-child {
		border-bottom: none;
	}
	.chevron {
		display: inline-block;
		transition: transform 0.15s ease;
	}
	.chevron.open {
		transform: rotate(90deg);
	}
	@media (max-width: 700px) {
		.settlement-kpis,
		.cc-plan-grid {
			grid-template-columns: 1fr;
		}
	}
</style>
