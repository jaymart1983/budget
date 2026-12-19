<script lang="ts">
	import { onMount } from 'svelte';
	import {
		apiFetch,
		ApiError,
		fmtMoney,
		fmtPct,
		fmtSignedMoney,
		type BudgetScenario,
		type ScenarioItem
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';
	import MoneyInput from '$lib/components/MoneyInput.svelte';

	let activeTab = $state<'scenarios' | 'retirement' | 'mortgage' | 'debt'>('scenarios');
	let scenarios = $state<BudgetScenario[]>([]);
	let loading = $state(true);

	// Scenario editor modal
	let showScenarioModal = $state(false);
	let editingScenarioId = $state<number | null>(null);
	let scName = $state('');
	let scDesc = $state('');
	let scNetIncome = $state('10000');
	let scBonuses = $state('0');
	let scPersonalDraws = $state('600');
	let scRetBal = $state('150000');
	let scRetContrib = $state('1800');
	let scRetYears = $state('20');
	let scRetRate = $state('8');
	let scItems = $state<ScenarioItem[]>([]);
	let savingScenario = $state(false);

	// 401(k) & Retirement Growth Calculator
	let retCurrent = $state(180000);
	let retMonthly = $state(2000);
	let retYears = $state(22);
	let retRatePct = $state(8.0);
	let retSwrPct = $state(4.0);
	let retResult = $state<{
		future_value: number;
		total_contributions: number;
		investment_growth: number;
		annual_safe_withdrawal: number;
		monthly_safe_withdrawal: number;
	} | null>(null);
	let calcRetBusy = $state(false);

	// Mortgage P&I + Escrow + PMI Calculator
	let mortHomePrice = $state(500000);
	let mortPrincipal = $state(420000);
	let mortAprPct = $state(6.25);
	let mortTermYears = $state(30);
	let mortTaxAnnual = $state(4800);
	let mortInsAnnual = $state(1800);
	let mortPmiMode = $state<'rate' | 'fixed' | 'none'>('rate');
	let mortPmiRatePct = $state(0.55);
	let mortPmiFixedMonthly = $state(0);
	let mortExtraMonthly = $state(0);
	let mortRates = $state<{
		source: string;
		as_of_date: string;
		rate_30yr_pct: number;
		rate_15yr_pct: number | null;
		live: boolean;
	} | null>(null);
	let mortResult = $state<{
		monthly_pi: number;
		monthly_escrow: number;
		monthly_pmi: number;
		total_pmi_paid: number;
		pmi_drop_month: number | null;
		ltv_pct: number;
		total_monthly_payment: number;
		total_interest: number;
		months_to_payoff?: number;
		interest_saved?: number;
	} | null>(null);
	let calcMortBusy = $state(false);

	// Debt Payoff (Avalanche vs Snowball) — directly backed by live liability accounts
	interface DebtEntry {
		key: string;
		account_id: number | null;
		account_code: string;
		account_type: string;
		name: string;
		balance: number;
		apr: number;
		saved_apr: number | null;
		min_payment: number;
		included: boolean;
	}

	interface PayoffOrderRow {
		name: string;
		starting_balance: number;
		apr: number;
		paid_off_month: number;
		paid_off_date: string;
		total_interest_paid: number;
	}

	let debts = $state<DebtEntry[]>([]);
	let debtExtraMonthly = $state(400);
	let loadingAccountDebts = $state(false);
	let savingAprAccountId = $state<number | null>(null);
	let orderView = $state<'avalanche' | 'snowball'>('avalanche');
	let debtResult = $state<{
		avalanche: {
			months: number;
			debt_free_date: string;
			total_interest: number;
			total_paid: number;
			capped: boolean;
			order: PayoffOrderRow[];
		};
		snowball: {
			months: number;
			debt_free_date: string;
			total_interest: number;
			total_paid: number;
			capped: boolean;
			order: PayoffOrderRow[];
		};
		interest_savings_avalanche: number;
		months_saved_by_avalanche: number;
	} | null>(null);
	let calcDebtBusy = $state(false);

	let includedDebts = $derived(debts.filter((d) => d.included && Number(d.balance) > 0));
	let totalSelectedDebt = $derived(includedDebts.reduce((s, d) => s + Number(d.balance), 0));
	let totalSelectedMin = $derived(includedDebts.reduce((s, d) => s + Number(d.min_payment), 0));
	let totalMonthlyDebtCommit = $derived(totalSelectedMin + Number(debtExtraMonthly || 0));

	function fmtMonthYear(isoDate: string): string {
		if (!isoDate) return '—';
		const parsed = new Date(`${isoDate}T00:00:00`);
		if (Number.isNaN(parsed.getTime())) return isoDate;
		return parsed.toLocaleDateString('en-US', { month: 'short', year: 'numeric' });
	}

	async function loadMortgageRates() {
		try {
			mortRates = await apiFetch<{
				source: string;
				as_of_date: string;
				rate_30yr_pct: number;
				rate_15yr_pct: number | null;
				live: boolean;
			}>('/api/calculators/mortgage-rates');
		} catch {
			mortRates = null;
		}
	}

	function applyMarketRate(ratePct: number, termYears: number) {
		mortAprPct = ratePct;
		mortTermYears = termYears;
		void calcMortgage();
	}

	async function loadDebtsFromAccounts(silent = false) {
		loadingAccountDebts = true;
		try {
			const res = await apiFetch<{ items?: Array<Record<string, unknown>> }>('/api/accounts');
			const list = res.items ?? [];
			const liabilities = list.filter(
				(a) =>
					(!a.is_asset || ['credit_card', 'loan', 'mortgage'].includes(String(a.account_type ?? ''))) &&
					['credit_card', 'loan', 'mortgage'].includes(String(a.account_type ?? '')) &&
					Math.abs(Number(a.current_balance ?? 0)) > 0
			);
			const existingById = new Map<number, DebtEntry>();
			for (const d of debts) {
				if (d.account_id != null) existingById.set(d.account_id, d);
			}
			const customRows = debts.filter((d) => d.account_id === null);

			const mapped: DebtEntry[] = liabilities.map((a) => {
				const accId = Number(a.id);
				const prev = existingById.get(accId);
				const accType = String(a.account_type ?? 'loan');
				const bal = Math.round(Math.abs(Number(a.current_balance ?? 0)) * 100) / 100;
				const rawApr = a.interest_rate != null && a.interest_rate !== '' ? Number(a.interest_rate) : null;
				const savedAprPct =
					rawApr != null && rawApr > 0
						? rawApr > 1
							? Math.round(rawApr * 100) / 100
							: Math.round(rawApr * 10000) / 100
						: null;
				const fallbackApr = accType === 'credit_card' ? 21.99 : accType === 'mortgage' ? 6.5 : 6.0;
				const estMin =
					accType === 'credit_card'
						? Math.max(25, Math.round(bal * 0.025 * 100) / 100)
						: accType === 'mortgage'
							? Math.max(100, Math.round(bal * 0.0063 * 100) / 100)
							: Math.max(25, Math.round(bal * 0.015 * 100) / 100);
				return {
					key: `acct-${accId}`,
					account_id: accId,
					account_code: String(a.code ?? ''),
					account_type: accType,
					name: String(a.name ?? a.code ?? 'Debt'),
					balance: bal,
					apr: savedAprPct ?? prev?.apr ?? fallbackApr,
					saved_apr: savedAprPct,
					min_payment: prev?.min_payment ?? estMin,
					included: prev ? prev.included : accType !== 'mortgage'
				};
			});

			// Sort: non-mortgage debts first (highest APR -> smallest balance), mortgage at the bottom
			mapped.sort((a, b) => {
				if ((a.account_type === 'mortgage') !== (b.account_type === 'mortgage')) {
					return a.account_type === 'mortgage' ? 1 : -1;
				}
				return b.apr - a.apr || a.balance - b.balance;
			});

			debts = [...mapped, ...customRows];
			if (!silent) {
				appState.notify(
					mapped.length > 0
						? `Synced ${mapped.length} live debt accounts from Accounts`
						: 'No active debt accounts with positive balances found.',
					mapped.length > 0 ? 'ok' : 'info'
				);
			}
			if (debts.some((d) => d.included && d.balance > 0)) {
				await calcDebtPayoff();
			} else {
				debtResult = null;
			}
		} catch (err) {
			if (!silent) {
				appState.notify(err instanceof ApiError ? err.detail : 'Failed to load accounts', 'err');
			}
		} finally {
			loadingAccountDebts = false;
		}
	}

	async function saveDebtAprToAccount(d: DebtEntry) {
		if (d.account_id == null) return;
		savingAprAccountId = d.account_id;
		try {
			await apiFetch(`/api/accounts/${d.account_id}`, {
				method: 'PATCH',
				body: JSON.stringify({ interest_rate: Number(d.apr) / 100 })
			});
			d.saved_apr = Number(d.apr);
			appState.notify(`Saved ${Number(d.apr).toFixed(2)}% APR to ${d.account_code || d.name}`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save APR', 'err');
		} finally {
			savingAprAccountId = null;
		}
	}

	function addCustomDebt() {
		debts = [
			...debts,
			{
				key: `custom-${Date.now()}`,
				account_id: null,
				account_code: 'CUSTOM',
				account_type: 'loan',
				name: 'Custom Debt',
				balance: 5000,
				apr: 7.25,
				saved_apr: null,
				min_payment: 125,
				included: true
			}
		];
	}

	async function loadScenarios() {
		loading = true;
		try {
			const res = await apiFetch<{ items?: BudgetScenario[] } | BudgetScenario[]>(
				'/api/scenarios'
			);
			scenarios = Array.isArray(res) ? res : (res.items ?? []);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load scenarios', 'err');
		} finally {
			loading = false;
		}
	}

	function computeLocalMetrics(s: BudgetScenario) {
		if (s.computed) return s.computed;
		const monthlyOutgoing = (s.items ?? [])
			.filter((i) => i.cadence === 'monthly')
			.reduce((sum, i) => sum + Number(i.amount), 0);
		const annualProrated =
			(s.items ?? [])
				.filter((i) => i.cadence === 'annual')
				.reduce((sum, i) => sum + Number(i.amount), 0) / 12;
		const gasMonthly =
			s.gas_mpg > 0 ? (s.gas_miles_per_month / s.gas_mpg) * s.gas_price_per_gallon : 0;
		const monthlyExtra =
			Number(s.monthly_net_income) -
			monthlyOutgoing -
			annualProrated -
			Number(s.personal_draws_monthly);
		const annualSavings = monthlyExtra * 12 + Number(s.annual_bonuses);
		return {
			monthly_outgoing: monthlyOutgoing,
			annual_prorated_monthly: annualProrated,
			gas_monthly: gasMonthly,
			monthly_extra: monthlyExtra,
			annual_savings_capability: annualSavings
		};
	}

	function openCreateScenario(cloneFrom?: BudgetScenario) {
		editingScenarioId = null;
		if (cloneFrom) {
			scName = `${cloneFrom.name} (Copy)`;
			scDesc = cloneFrom.description;
			scNetIncome = String(cloneFrom.monthly_net_income);
			scBonuses = String(cloneFrom.annual_bonuses);
			scPersonalDraws = String(cloneFrom.personal_draws_monthly);
			scRetBal = String(cloneFrom.retirement_current_balance);
			scRetContrib = String(cloneFrom.retirement_monthly_contrib);
			scRetYears = String(cloneFrom.retirement_years);
			scRetRate = String((Number(cloneFrom.retirement_return_rate) * 100).toFixed(2));
			scItems = (cloneFrom.items ?? []).map((i) => ({ ...i, id: undefined }));
		} else {
			scName = '';
			scDesc = '';
			scNetIncome = '10000';
			scBonuses = '0';
			scPersonalDraws = '600';
			scRetBal = '150000';
			scRetContrib = '1800';
			scRetYears = '20';
			scRetRate = '8';
			scItems = [
				{
					name: 'Mortgage & Escrow',
					cadence: 'monthly',
					amount: 2800,
					account_label: 'WF-J',
					category_name: 'Mortgage & Housing',
					notes: ''
				}
			];
		}
		showScenarioModal = true;
	}

	function openEditScenario(s: BudgetScenario) {
		editingScenarioId = s.id;
		scName = s.name;
		scDesc = s.description;
		scNetIncome = String(s.monthly_net_income);
		scBonuses = String(s.annual_bonuses);
		scPersonalDraws = String(s.personal_draws_monthly);
		scRetBal = String(s.retirement_current_balance);
		scRetContrib = String(s.retirement_monthly_contrib);
		scRetYears = String(s.retirement_years);
		scRetRate = String((Number(s.retirement_return_rate) * 100).toFixed(2));
		scItems = (s.items ?? []).map((i) => ({ ...i }));
		showScenarioModal = true;
	}

	async function saveScenario(e: SubmitEvent) {
		e.preventDefault();
		savingScenario = true;
		const payload = {
			name: scName.trim(),
			description: scDesc.trim(),
			monthly_net_income: Number(scNetIncome) || 0,
			annual_bonuses: Number(scBonuses) || 0,
			personal_draws_monthly: Number(scPersonalDraws) || 0,
			retirement_current_balance: Number(scRetBal) || 0,
			retirement_monthly_contrib: Number(scRetContrib) || 0,
			retirement_years: Number(scRetYears) || 20,
			retirement_return_rate: (Number(scRetRate) || 8) / 100,
			items: scItems
				.filter((i) => i.name.trim())
				.map((i) => ({ ...i, amount: Number(i.amount) || 0 }))
		};
		try {
			if (editingScenarioId) {
				await apiFetch(`/api/scenarios/${editingScenarioId}`, {
					method: 'PUT',
					body: JSON.stringify(payload)
				});
				appState.notify('Scenario updated');
			} else {
				await apiFetch('/api/scenarios', {
					method: 'POST',
					body: JSON.stringify(payload)
				});
				appState.notify('Scenario created');
			}
			showScenarioModal = false;
			await loadScenarios();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save scenario', 'err');
		} finally {
			savingScenario = false;
		}
	}

	async function deleteScenario(id: number, name: string) {
		try {
			await apiFetch(`/api/scenarios/${id}`, { method: 'DELETE' });
			appState.notify(`Deleted scenario "${name}"`);
			await loadScenarios();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete scenario', 'err');
		}
	}

	async function calcRetirement(e?: SubmitEvent) {
		e?.preventDefault();
		calcRetBusy = true;
		try {
			const raw = await apiFetch<Record<string, unknown>>('/api/calculators/retirement', {
				method: 'POST',
				body: JSON.stringify({
					current_balance: Number(retCurrent),
					contrib_per_period: Number(retMonthly),
					monthly_contribution: Number(retMonthly),
					periods_per_year: 12,
					years: Number(retYears),
					annual_return_rate: Number(retRatePct) / 100,
					safe_withdrawal_rate: Number(retSwrPct) / 100
				})
			});
			retResult = {
				future_value: Number(raw.future_value ?? 0),
				total_contributions: Number(raw.total_contributions ?? 0),
				investment_growth: Number(raw.total_growth ?? raw.investment_growth ?? 0),
				annual_safe_withdrawal: Number(raw.annual_withdrawal ?? raw.annual_safe_withdrawal ?? 0),
				monthly_safe_withdrawal: Number(raw.monthly_withdrawal ?? raw.monthly_safe_withdrawal ?? 0)
			};
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Retirement calc failed', 'err');
		} finally {
			calcRetBusy = false;
		}
	}

	async function calcMortgage(e?: SubmitEvent) {
		e?.preventDefault();
		calcMortBusy = true;
		try {
			const monthlyEscrow = (Number(mortTaxAnnual) + Number(mortInsAnnual)) / 12;
			const raw = await apiFetch<Record<string, unknown>>('/api/calculators/mortgage', {
				method: 'POST',
				body: JSON.stringify({
					principal: Number(mortPrincipal),
					home_price: Number(mortHomePrice) > 0 ? Number(mortHomePrice) : null,
					annual_interest_rate: Number(mortAprPct) / 100,
					term_months: Number(mortTermYears) * 12,
					monthly_escrow: monthlyEscrow,
					monthly_pmi: mortPmiMode === 'fixed' ? Number(mortPmiFixedMonthly) : 0,
					pmi_rate_annual: mortPmiMode === 'rate' ? Number(mortPmiRatePct) / 100 : 0,
					extra_monthly_principal: Number(mortExtraMonthly)
				})
			});
			mortResult = {
				monthly_pi: Number(raw.monthly_pi ?? 0),
				monthly_escrow: Number(raw.monthly_escrow ?? monthlyEscrow),
				monthly_pmi: Number(raw.monthly_pmi ?? 0),
				total_pmi_paid: Number(raw.total_pmi_paid ?? 0),
				pmi_drop_month: raw.pmi_drop_month != null ? Number(raw.pmi_drop_month) : null,
				ltv_pct: Number(raw.ltv_pct ?? 0),
				total_monthly_payment: Number(raw.total_monthly_payment ?? raw.total_monthly_piti ?? 0),
				total_interest: Number(
					raw.accelerated_total_interest_remaining ??
						raw.baseline_total_interest_remaining ??
						raw.total_interest ??
						0
				),
				months_to_payoff: Number(raw.accelerated_months_remaining ?? raw.months_to_payoff ?? 0),
				interest_saved: Number(raw.interest_saved ?? 0)
			};
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Mortgage calc failed', 'err');
		} finally {
			calcMortBusy = false;
		}
	}

	async function calcDebtPayoff(e?: SubmitEvent) {
		e?.preventDefault();
		const active = debts.filter((d) => d.included && Number(d.balance) > 0);
		if (active.length === 0) {
			debtResult = null;
			if (e) appState.notify('Select at least one debt with a balance above $0.', 'info');
			return;
		}
		calcDebtBusy = true;
		try {
			const raw = await apiFetch<Record<string, unknown>>('/api/calculators/debt-payoff', {
				method: 'POST',
				body: JSON.stringify({
					extra_monthly_budget: Number(debtExtraMonthly) || 0,
					strategy: 'avalanche',
					debts: active.map((d) => ({
						name: d.name.trim() || d.account_code || 'Debt',
						balance: Number(d.balance) || 0,
						apr: (Number(d.apr) || 0) / 100,
						min_payment: Number(d.min_payment) || 0
					}))
				})
			});
			const comp = (raw.comparison ?? {}) as Record<string, unknown>;
			const parseOrder = (arr: unknown): PayoffOrderRow[] =>
				Array.isArray(arr)
					? arr.map((r) => {
							const o = r as Record<string, unknown>;
							return {
								name: String(o.name ?? ''),
								starting_balance: Number(o.starting_balance ?? 0),
								apr: Number(o.apr ?? 0),
								paid_off_month: Number(o.paid_off_month ?? 0),
								paid_off_date: String(o.paid_off_date ?? ''),
								total_interest_paid: Number(o.total_interest_paid ?? 0)
							};
						})
					: [];
			debtResult = {
				avalanche: {
					months: Number(comp.avalanche_months ?? 0),
					debt_free_date: String(comp.avalanche_debt_free_date ?? ''),
					total_interest: Number(comp.avalanche_interest ?? 0),
					total_paid: Number(comp.avalanche_total_paid ?? 0),
					capped: Boolean(comp.avalanche_capped),
					order: parseOrder(raw.avalanche_payoff_order ?? raw.payoff_order)
				},
				snowball: {
					months: Number(comp.snowball_months ?? 0),
					debt_free_date: String(comp.snowball_debt_free_date ?? ''),
					total_interest: Number(comp.snowball_interest ?? 0),
					total_paid: Number(comp.snowball_total_paid ?? 0),
					capped: Boolean(comp.snowball_capped),
					order: parseOrder(raw.snowball_payoff_order)
				},
				interest_savings_avalanche: Number(comp.interest_saved_by_avalanche ?? 0),
				months_saved_by_avalanche: Number(comp.months_saved_by_avalanche ?? 0)
			};
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Debt payoff calc failed', 'err');
		} finally {
			calcDebtBusy = false;
		}
	}

	let mortLtvPreview = $derived(
		Number(mortHomePrice) > 0 ? (Number(mortPrincipal) / Number(mortHomePrice)) * 100 : 0
	);

	$effect(() => {
		const _v = appState.dataVersion;
		if (_v > 0) {
			void loadScenarios();
			void loadDebtsFromAccounts(true);
		}
	});

	onMount(() => {
		void loadScenarios();
		void loadMortgageRates();
		void calcRetirement();
		void calcMortgage();
		void loadDebtsFromAccounts(true);
	});
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">What-If Scenarios, 401(k) &amp; Debt Calculators</h2>
		<p class="card-subtitle">Compare household plans side-by-side and project retirement, mortgage, and payoff timelines</p>
	</div>
	<button type="button" class="btn btn-primary btn-sm" onclick={() => openCreateScenario()}>
		+ New Scenario
	</button>
</div>

<div class="tabs" role="tablist">
	<button type="button" class="tab-btn" class:active={activeTab === 'scenarios'} onclick={() => (activeTab = 'scenarios')}>
		Saved Scenarios ({scenarios.length})
	</button>
	<button type="button" class="tab-btn" class:active={activeTab === 'retirement'} onclick={() => (activeTab = 'retirement')}>
		401(k) &amp; Retirement
	</button>
	<button type="button" class="tab-btn" class:active={activeTab === 'mortgage'} onclick={() => (activeTab = 'mortgage')}>
		Mortgage PITI + PMI
	</button>
	<button type="button" class="tab-btn" class:active={activeTab === 'debt'} onclick={() => (activeTab = 'debt')}>
		Debt Avalanche vs Snowball
	</button>
</div>

{#if activeTab === 'scenarios'}
	{#if loading && scenarios.length === 0}
		<div class="card"><p class="muted">Loading scenarios…</p></div>
	{:else if scenarios.length === 0}
		<div class="card">
			<div class="empty-state">
				No scenarios saved yet. Create a baseline or import your Family Budget Excel workbook to model 2026/2027 plans!
			</div>
		</div>
	{:else}
		<div class="grid-3">
			{#each scenarios as s (s.id)}
				{@const m = computeLocalMetrics(s)}
				<article class="card stack">
					<div class="row-between">
						<div>
							<h3 class="card-title">{s.name}</h3>
							{#if s.description}
								<p class="card-subtitle">{s.description}</p>
							{/if}
						</div>
						{#if s.is_baseline}
							<span class="badge badge-green">Baseline</span>
						{/if}
					</div>

					<div class="scenario-metrics num">
						<div class="row-between">
							<span class="muted">Monthly Net Income</span>
							<strong>{fmtMoney(s.monthly_net_income)}</strong>
						</div>
						<div class="row-between">
							<span class="muted">Monthly Outgoing</span>
							<span>{fmtMoney(m.monthly_outgoing)}</span>
						</div>
						<div class="row-between">
							<span class="muted">Annual Sinking (÷12)</span>
							<span>{fmtMoney(m.annual_prorated_monthly)}</span>
						</div>
						<div class="row-between">
							<span class="muted">Personal Draws</span>
							<span>{fmtMoney(s.personal_draws_monthly)}</span>
						</div>
						<div class="row-between" style="padding-top: 8px; border-top: 1px solid var(--border);">
							<strong>Monthly Extra</strong>
							<strong class:pos={m.monthly_extra >= 0} class:neg={m.monthly_extra < 0}>
								{fmtSignedMoney(m.monthly_extra)}
							</strong>
						</div>
						<div class="row-between">
							<strong>Annual Savings Capability</strong>
							<strong class="pos">{fmtMoney(m.annual_savings_capability, true)}</strong>
						</div>
					</div>

					<div class="row" style="margin-top: auto;">
						<button type="button" class="btn btn-sm" onclick={() => openEditScenario(s)}>Edit</button>
						<button type="button" class="btn btn-sm" onclick={() => openCreateScenario(s)}>Clone</button>
						{#if !s.is_baseline}
							<button
								type="button"
								class="btn btn-ghost btn-sm"
								style="margin-left: auto;"
								onclick={() => deleteScenario(s.id, s.name)}
							>
								Delete
							</button>
						{/if}
					</div>
				</article>
			{/each}
		</div>
	{/if}
{:else if activeTab === 'retirement'}
	<div class="grid-2">
		<form class="card stack" onsubmit={calcRetirement}>
			<h3 class="card-title">401(k) &amp; Retirement Growth Inputs</h3>
			<div class="form-row">
				<div class="field">
					<label for="r-cur">Current Balance</label>
					<MoneyInput id="r-cur" mode="currency" bind:value={retCurrent} />
				</div>
				<div class="field">
					<label for="r-mo">Monthly Contribution + Match</label>
					<MoneyInput id="r-mo" mode="currency" bind:value={retMonthly} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="r-yr">Years to Grow</label>
					<input id="r-yr" type="number" min="1" max="50" bind:value={retYears} />
				</div>
				<div class="field">
					<label for="r-rate">Expected Return</label>
					<MoneyInput id="r-rate" mode="percent" bind:value={retRatePct} />
				</div>
				<div class="field">
					<label for="r-swr">Safe Withdrawal</label>
					<MoneyInput id="r-swr" mode="percent" bind:value={retSwrPct} />
				</div>
			</div>
			<button type="submit" class="btn btn-primary" disabled={calcRetBusy}>
				{calcRetBusy ? 'Calculating…' : 'Calculate Growth'}
			</button>
		</form>

		<div class="card stack">
			<h3 class="card-title">Projected Retirement Outcome</h3>
			{#if retResult}
				<div class="kpi-card accent">
					<span class="kpi-label">Future Portfolio Value ({retYears} yrs)</span>
					<span class="kpi-value num">{fmtMoney(retResult.future_value, true)}</span>
					<div class="kpi-meta num">
						<span>Contributions {fmtMoney(retResult.total_contributions, true)}</span>
						<span class="pos">Growth {fmtMoney(retResult.investment_growth, true)}</span>
					</div>
				</div>
				<div class="grid-2">
					<div class="kpi-card">
						<span class="kpi-label">{fmtPct(retSwrPct, 1)} Monthly Withdrawal</span>
						<span class="kpi-value num pos" style="font-size: 22px;">
							{fmtMoney(retResult.monthly_safe_withdrawal, true)}/mo
						</span>
					</div>
					<div class="kpi-card">
						<span class="kpi-label">Annual Safe Income</span>
						<span class="kpi-value num" style="font-size: 22px;">
							{fmtMoney(retResult.annual_safe_withdrawal, true)}/yr
						</span>
					</div>
				</div>
			{:else}
				<div class="empty-state">Run the calculator to see projections.</div>
			{/if}
		</div>
	</div>
{:else if activeTab === 'mortgage'}
	<div class="grid-2">
		<form class="card stack" onsubmit={calcMortgage}>
			<div class="row-between">
				<h3 class="card-title">Mortgage P&amp;I + Escrow + PMI</h3>
				{#if mortLtvPreview > 0}
					<span class="badge" class:badge-amber={mortLtvPreview > 80} class:badge-green={mortLtvPreview <= 80}>
						LTV {mortLtvPreview.toFixed(1)}%
					</span>
				{/if}
			</div>

			{#if mortRates}
				<div class="rate-bar">
					<span class="muted" style="font-size: 12px;">
						{mortRates.source}{mortRates.as_of_date ? ` (${mortRates.as_of_date})` : ''}:
					</span>
					<button
						type="button"
						class="chip num"
						onclick={() => applyMarketRate(mortRates!.rate_30yr_pct, 30)}
					>
						Use 30-Yr Avg: {mortRates.rate_30yr_pct.toFixed(2)}%
					</button>
					{#if mortRates.rate_15yr_pct != null}
						<button
							type="button"
							class="chip num"
							onclick={() => applyMarketRate(mortRates!.rate_15yr_pct!, 15)}
						>
							Use 15-Yr Avg: {mortRates.rate_15yr_pct.toFixed(2)}%
						</button>
					{/if}
				</div>
			{/if}

			<div class="form-row">
				<div class="field">
					<label for="m-hp">Home Price / Value</label>
					<MoneyInput id="m-hp" mode="currency" bind:value={mortHomePrice} />
				</div>
				<div class="field">
					<label for="m-p">Loan Principal</label>
					<MoneyInput id="m-p" mode="currency" bind:value={mortPrincipal} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="m-apr">Interest Rate</label>
					<MoneyInput id="m-apr" mode="percent" bind:value={mortAprPct} />
				</div>
				<div class="field">
					<label for="m-term">Term (Years)</label>
					<input id="m-term" type="number" min="5" max="40" bind:value={mortTermYears} />
				</div>
				<div class="field">
					<label for="m-extra">Extra Principal / mo</label>
					<MoneyInput id="m-extra" mode="currency" bind:value={mortExtraMonthly} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="m-tax">Property Tax / yr</label>
					<MoneyInput id="m-tax" mode="currency" bind:value={mortTaxAnnual} />
				</div>
				<div class="field">
					<label for="m-ins">Home Insurance / yr</label>
					<MoneyInput id="m-ins" mode="currency" bind:value={mortInsAnnual} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="m-pmi-mode">PMI Option (Auto-drops at 78% LTV)</label>
					<select id="m-pmi-mode" bind:value={mortPmiMode}>
						<option value="rate">Annual PMI % (when LTV &gt; 80%)</option>
						<option value="fixed">Fixed Monthly PMI ($)</option>
						<option value="none">No PMI (≥20% down / VA)</option>
					</select>
				</div>
				{#if mortPmiMode === 'rate'}
					<div class="field">
						<label for="m-pmi-rate">Annual PMI Rate</label>
						<MoneyInput id="m-pmi-rate" mode="percent" bind:value={mortPmiRatePct} />
					</div>
				{:else if mortPmiMode === 'fixed'}
					<div class="field">
						<label for="m-pmi-fix">Monthly PMI</label>
						<MoneyInput id="m-pmi-fix" mode="currency" bind:value={mortPmiFixedMonthly} />
					</div>
				{:else}
					<div class="field">
						<label for="m-pmi-off">PMI Status</label>
						<input id="m-pmi-off" type="text" value="$0.00/mo (disabled)" disabled />
					</div>
				{/if}
			</div>
			<button type="submit" class="btn btn-primary" disabled={calcMortBusy}>
				{calcMortBusy ? 'Calculating…' : 'Calculate Mortgage'}
			</button>
		</form>

		<div class="card stack">
			<h3 class="card-title">Monthly Payment, PMI &amp; Interest Summary</h3>
			{#if mortResult}
				<div class="kpi-card accent">
					<span class="kpi-label">Total Monthly Payment (PITI{mortResult.monthly_pmi > 0 ? ' + PMI' : ''})</span>
					<span class="kpi-value num">{fmtMoney(mortResult.total_monthly_payment)}</span>
					<div class="kpi-meta num">
						<span>P&amp;I {fmtMoney(mortResult.monthly_pi)}</span>
						<span>Escrow {fmtMoney(mortResult.monthly_escrow)}</span>
						{#if mortResult.monthly_pmi > 0}
							<span class="warn">PMI {fmtMoney(mortResult.monthly_pmi)}/mo</span>
						{/if}
					</div>
				</div>
				{#if mortResult.monthly_pmi > 0}
					<div class="banner banner-amber num">
						<span>
							PMI adds <strong>{fmtMoney(mortResult.monthly_pmi)}/mo</strong>
							({fmtMoney(mortResult.total_pmi_paid, true)} total)
							{#if mortResult.pmi_drop_month}
								and automatically drops off at <strong>month {mortResult.pmi_drop_month}</strong>
								(~{(mortResult.pmi_drop_month / 12).toFixed(1)} yrs) once balance reaches 78% LTV.
							{/if}
						</span>
					</div>
				{:else if mortResult.ltv_pct > 0 && mortResult.ltv_pct <= 80}
					<div class="banner banner-green num">
						<span>LTV is <strong>{mortResult.ltv_pct.toFixed(1)}%</strong> (≤80%) — no PMI required!</span>
					</div>
				{/if}
				<div class="grid-2">
					<div class="kpi-card">
						<span class="kpi-label">Lifetime Interest</span>
						<span class="kpi-value num neg" style="font-size: 21px;">
							{fmtMoney(mortResult.total_interest, true)}
						</span>
						{#if mortResult.months_to_payoff}
							<span class="kpi-meta muted num">
								Payoff in {mortResult.months_to_payoff} mo ({(mortResult.months_to_payoff / 12).toFixed(1)} yrs)
							</span>
						{/if}
					</div>
					<div class="kpi-card">
						<span class="kpi-label">Interest Saved (Extra)</span>
						<span class="kpi-value num pos" style="font-size: 21px;">
							{fmtMoney(mortResult.interest_saved ?? 0, true)}
						</span>
					</div>
				</div>
			{:else}
				<div class="empty-state">Run the mortgage calculator to preview PITI, PMI drop-off &amp; extra payment savings.</div>
			{/if}
		</div>
	</div>
{:else if activeTab === 'debt'}
	<div class="debt-layout">
		<form class="card stack" onsubmit={calcDebtPayoff}>
			<div class="row-between">
				<div>
					<h3 class="card-title">Live Household Debts (from Accounts)</h3>
					<p class="card-subtitle">
						Synced directly from your <strong>Accounts</strong> page — uncheck any debt (like your mortgage) to model consumer payoff only, or tweak exact balances, APRs &amp; minimums
					</p>
				</div>
				<div class="row" style="gap: 6px;">
					<button
						type="button"
						class="btn btn-xs"
						disabled={loadingAccountDebts}
						onclick={() => loadDebtsFromAccounts(false)}
					>
						{loadingAccountDebts ? 'Syncing…' : '↻ Refresh from Accounts'}
					</button>
					<button type="button" class="btn btn-xs" onclick={addCustomDebt}>
						+ Add Custom Debt
					</button>
				</div>
			</div>

			{#if loadingAccountDebts && debts.length === 0}
				<div class="empty-state">Loading your active debts from Accounts…</div>
			{:else if debts.length === 0}
				<div class="empty-state">
					No active debt accounts with a positive balance found yet. Add a loan/card on the <a href="/accounts">Accounts</a> page or click <strong>+ Add Custom Debt</strong>.
				</div>
			{:else}
				<div class="debt-list">
					{#each debts as d, idx (d.key)}
						{@const aprChanged =
							d.account_id != null &&
							(d.saved_apr === null || Math.abs(Number(d.apr) - Number(d.saved_apr)) > 0.004)}
						<div class="debt-item" class:excluded={!d.included}>
							<div class="row-between" style="gap: 8px;">
								<label class="debt-title-row">
									<input
										type="checkbox"
										bind:checked={d.included}
										onchange={() => void calcDebtPayoff()}
										style="width: auto;"
									/>
									{#if d.account_code}
										<span class="badge" class:badge-sky={d.account_id != null}>
											{d.account_code}
										</span>
									{/if}
									{#if d.account_id != null}
										<strong>{d.name}</strong>
									{:else}
										<input
											type="text"
											aria-label="Custom debt name"
											placeholder="Debt name"
											bind:value={d.name}
											style="max-width: 240px; padding: 5px 8px;"
										/>
									{/if}
									{#if d.account_type === 'mortgage'}
										<span class="dim" style="font-size: 11.5px;">(Mortgage)</span>
									{/if}
								</label>

								<div class="row" style="gap: 6px; flex-wrap: nowrap;">
									{#if aprChanged && d.account_id != null}
										<button
											type="button"
											class="btn btn-xs"
											title="Save this APR back to your Accounts page"
											disabled={savingAprAccountId === d.account_id}
											onclick={() => saveDebtAprToAccount(d)}
										>
											{savingAprAccountId === d.account_id ? 'Saving…' : 'Save APR'}
										</button>
									{/if}
									{#if d.account_id === null}
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											title="Remove custom debt"
											onclick={() => (debts = debts.filter((_, i) => i !== idx))}
										>
											✕
										</button>
									{/if}
								</div>
							</div>

							<div class="debt-inputs-grid">
								<div class="field">
									<label for={`db-bal-${d.key}`}>Balance</label>
									<MoneyInput
										id={`db-bal-${d.key}`}
										mode="currency"
										ariaLabel={`${d.name} remaining balance`}
										bind:value={d.balance}
									/>
								</div>
								<div class="field">
									<label for={`db-apr-${d.key}`}>Interest Rate (APR)</label>
									<MoneyInput
										id={`db-apr-${d.key}`}
										mode="percent"
										ariaLabel={`${d.name} APR percent`}
										bind:value={d.apr}
									/>
								</div>
								<div class="field">
									<label for={`db-min-${d.key}`}>Min Payment / mo</label>
									<MoneyInput
										id={`db-min-${d.key}`}
										mode="currency"
										ariaLabel={`${d.name} minimum monthly payment`}
										bind:value={d.min_payment}
									/>
								</div>
							</div>
						</div>
					{/each}
				</div>
			{/if}

			<div class="debt-summary-strip num">
				<div>
					<span class="dim">Selected Debt ({includedDebts.length})</span>
					<strong>{fmtMoney(totalSelectedDebt)}</strong>
				</div>
				<div>
					<span class="dim">Total Minimums / mo</span>
					<strong>{fmtMoney(totalSelectedMin)}</strong>
				</div>
				<div>
					<span class="dim">Total Payoff Budget / mo</span>
					<strong class="pos">{fmtMoney(totalMonthlyDebtCommit)}</strong>
				</div>
			</div>

			<div class="form-row" style="align-items: flex-end;">
				<div class="field">
					<label for="d-extra">Extra Monthly Snowball / Avalanche Payment</label>
					<MoneyInput id="d-extra" mode="currency" bind:value={debtExtraMonthly} />
				</div>
				<button type="submit" class="btn btn-primary" disabled={calcDebtBusy || includedDebts.length === 0}>
					{calcDebtBusy ? 'Comparing…' : 'Compare Avalanche vs Snowball'}
				</button>
			</div>
		</form>

		<div class="card stack">
			<h3 class="card-title">Avalanche vs Snowball Comparison</h3>
			<p class="card-subtitle" style="margin-top: -6px;">
				<strong>Avalanche</strong> attacks the highest APR first to minimize total interest.
				<strong>Snowball</strong> attacks the smallest balance first to clear individual bills sooner.
			</p>
			{#if debtResult}
				<div class="grid-2">
					<div class="kpi-card accent">
						<span class="kpi-label">Avalanche (Highest APR First)</span>
						<span class="kpi-value num" style="font-size: 22px;">
							{debtResult.avalanche.months} mo
							<span class="muted" style="font-size: 13px; font-weight: 500;">
								({(debtResult.avalanche.months / 12).toFixed(1)} yrs)
							</span>
						</span>
						<div class="kpi-meta num">
							<span>Debt-free: <strong>{fmtMonthYear(debtResult.avalanche.debt_free_date)}</strong></span>
							<span>Interest: <strong class="neg">{fmtMoney(debtResult.avalanche.total_interest)}</strong></span>
						</div>
					</div>
					<div class="kpi-card">
						<span class="kpi-label">Snowball (Smallest Bal First)</span>
						<span class="kpi-value num" style="font-size: 22px;">
							{debtResult.snowball.months} mo
							<span class="muted" style="font-size: 13px; font-weight: 500;">
								({(debtResult.snowball.months / 12).toFixed(1)} yrs)
							</span>
						</span>
						<div class="kpi-meta num">
							<span>Debt-free: <strong>{fmtMonthYear(debtResult.snowball.debt_free_date)}</strong></span>
							<span>Interest: <strong class="neg">{fmtMoney(debtResult.snowball.total_interest)}</strong></span>
						</div>
					</div>
				</div>

				{#if debtResult.avalanche.capped || debtResult.snowball.capped}
					<div class="banner banner-amber">
						<span>
							Warning: Total monthly payment is too low to cover monthly interest on one or more debts (capped at 50 years). Increase minimum payments or extra monthly budget.
						</span>
					</div>
				{:else if debtResult.interest_savings_avalanche > 0}
					<div class="banner banner-green num">
						<span>
							Avalanche saves <strong>{fmtMoney(debtResult.interest_savings_avalanche)}</strong> in interest
							{#if debtResult.months_saved_by_avalanche > 0}
								and finishes <strong>{debtResult.months_saved_by_avalanche} mo sooner</strong>
							{/if}
							compared to Snowball.
						</span>
					</div>
				{:else}
					<div class="banner banner-green num">
						<span>Both Avalanche and Snowball produce the exact same payoff timeline and total interest ({fmtMoney(debtResult.avalanche.total_interest)}).</span>
					</div>
				{/if}

				{@const activeOrder = orderView === 'avalanche' ? debtResult.avalanche.order : debtResult.snowball.order}
				{#if activeOrder.length > 0}
					<div class="stack" style="gap: 8px;">
						<div class="row-between">
							<strong style="font-size: 13.5px;">Payoff Order Breakdown</strong>
							<div class="row" style="gap: 4px;">
								<button
									type="button"
									class="btn btn-xs"
									class:btn-primary={orderView === 'avalanche'}
									onclick={() => (orderView = 'avalanche')}
								>
									Avalanche Order
								</button>
								<button
									type="button"
									class="btn btn-xs"
									class:btn-primary={orderView === 'snowball'}
									onclick={() => (orderView = 'snowball')}
								>
									Snowball Order
								</button>
							</div>
						</div>
						<div class="table-wrap">
							<table>
								<thead>
									<tr>
										<th>#</th>
										<th>Debt</th>
										<th class="right">Balance</th>
										<th class="right">APR</th>
										<th class="right">Paid Off</th>
										<th class="right">Interest</th>
									</tr>
								</thead>
								<tbody>
									{#each activeOrder as row, i (row.name + i)}
										<tr>
											<td class="num muted">{i + 1}</td>
											<td><strong>{row.name}</strong></td>
											<td class="right num">{fmtMoney(row.starting_balance)}</td>
											<td class="right num">{fmtPct(row.apr * 100, 2)}</td>
											<td class="right num">
												<strong>{fmtMonthYear(row.paid_off_date)}</strong>
												<span class="dim"> ({row.paid_off_month}m)</span>
											</td>
											<td class="right num neg">{fmtMoney(row.total_interest_paid)}</td>
										</tr>
									{/each}
								</tbody>
							</table>
						</div>
					</div>
				{/if}
			{:else}
				<div class="empty-state">Select your debts on the left and click <strong>Compare Avalanche vs Snowball</strong> to see exact payoff dates and total interest saved.</div>
			{/if}
		</div>
	</div>
{/if}

{#if showScenarioModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal modal-lg" onsubmit={saveScenario}>
			<div class="modal-header">
				<h3 class="modal-title">{editingScenarioId ? 'Edit Scenario' : 'Create What-If Scenario'}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showScenarioModal = false)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="sc-name">Scenario Name</label>
					<input id="sc-name" type="text" required placeholder="e.g. 2027 Payoff Plan" bind:value={scName} />
				</div>
				<div class="field">
					<label for="sc-desc">Description</label>
					<input id="sc-desc" type="text" bind:value={scDesc} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="sc-inc">Monthly Net Income ($)</label>
					<input id="sc-inc" type="number" step="0.01" required bind:value={scNetIncome} />
				</div>
				<div class="field">
					<label for="sc-bon">Annual Bonuses ($)</label>
					<input id="sc-bon" type="number" step="0.01" bind:value={scBonuses} />
				</div>
				<div class="field">
					<label for="sc-drw">Personal Draws / mo ($)</label>
					<input id="sc-drw" type="number" step="0.01" bind:value={scPersonalDraws} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="sc-rb">401(k) Current ($)</label>
					<input id="sc-rb" type="number" step="0.01" bind:value={scRetBal} />
				</div>
				<div class="field">
					<label for="sc-rc">401(k) Monthly ($)</label>
					<input id="sc-rc" type="number" step="0.01" bind:value={scRetContrib} />
				</div>
				<div class="field">
					<label for="sc-ry">Horizon (Yrs) / Return %</label>
					<div class="row" style="flex-wrap: nowrap;">
						<input id="sc-ry" type="number" bind:value={scRetYears} />
						<input type="number" step="0.01" bind:value={scRetRate} />
					</div>
				</div>
			</div>

			<div class="stack">
				<div class="row-between">
					<strong style="font-size: 13px;">Scenario Outgoing Line Items</strong>
					<button
						type="button"
						class="btn btn-xs"
						onclick={() =>
							(scItems = [
								...scItems,
								{ name: '', cadence: 'monthly', amount: 0, account_label: '', category_name: '', notes: '' }
							])}
					>
						+ Add Line
					</button>
				</div>
				<div class="debt-row debt-header" aria-hidden="true">
					<span>Item Name</span>
					<span>Cadence</span>
					<span>Amount ($)</span>
					<span>Account (WF-J / WF-CC)</span>
					<span></span>
				</div>
				{#each scItems as item, idx (idx)}
					<div class="debt-row">
						<input type="text" placeholder="Item name" bind:value={item.name} />
						<select bind:value={item.cadence}>
							<option value="monthly">Monthly</option>
							<option value="annual">Annual</option>
						</select>
						<input type="number" step="0.01" placeholder="Amount" bind:value={item.amount} />
						<input type="text" placeholder="WF-J / WF-CC" bind:value={item.account_label} />
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							onclick={() => (scItems = scItems.filter((_, i) => i !== idx))}
						>
							✕
						</button>
					</div>
				{/each}
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showScenarioModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingScenario}>
					{savingScenario ? 'Saving…' : 'Save Scenario'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.scenario-metrics {
		display: flex;
		flex-direction: column;
		gap: 7px;
		font-size: 13.5px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 12px 13px;
	}

	.rate-bar {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 8px;
		padding: 8px 10px;
		border-radius: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}

	.debt-layout {
		display: grid;
		grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr);
		gap: 18px;
		align-items: start;
	}

	.debt-list {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.debt-item {
		display: flex;
		flex-direction: column;
		gap: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 12px 13px;
		transition: opacity 0.14s ease, border-color 0.14s ease;
	}

	.debt-item.excluded {
		opacity: 0.52;
	}

	.debt-title-row {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
		cursor: pointer;
		font-size: 13.5px;
	}

	.debt-inputs-grid {
		display: grid;
		grid-template-columns: 1.25fr 0.9fr 1.05fr;
		gap: 10px;
	}

	.debt-summary-strip {
		display: grid;
		grid-template-columns: repeat(3, 1fr);
		gap: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 10px 12px;
		font-size: 13px;
	}

	.debt-summary-strip > div {
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.debt-row {
		display: grid;
		grid-template-columns: 1.5fr 1fr 0.8fr 0.9fr auto;
		gap: 8px;
		align-items: center;
	}

	.debt-header {
		font-size: 11.5px;
		font-weight: 600;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
		padding: 0 2px;
	}

	@media (max-width: 980px) {
		.debt-layout {
			grid-template-columns: 1fr;
		}
	}

	@media (max-width: 680px) {
		.debt-inputs-grid,
		.debt-summary-strip {
			grid-template-columns: 1fr;
		}
		.debt-row {
			grid-template-columns: 1fr 1fr;
		}
		.debt-header {
			display: none;
		}
	}
</style>
