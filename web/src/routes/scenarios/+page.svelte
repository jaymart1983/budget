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

	// Mortgage P&I + Escrow Calculator
	let mortPrincipal = $state(420000);
	let mortAprPct = $state(6.25);
	let mortTermYears = $state(30);
	let mortTaxAnnual = $state(4800);
	let mortInsAnnual = $state(1800);
	let mortExtraMonthly = $state(0);
	let mortResult = $state<{
		monthly_pi: number;
		monthly_escrow: number;
		total_monthly_payment: number;
		total_interest: number;
		months_to_payoff?: number;
		interest_saved?: number;
	} | null>(null);
	let calcMortBusy = $state(false);

	// Debt Payoff (Avalanche vs Snowball)
	interface DebtEntry {
		name: string;
		balance: number;
		apr: number;
		min_payment: number;
	}
	let debts = $state<DebtEntry[]>([
		{ name: 'Student Loan A (SoFi)', balance: 24000, apr: 6.5, min_payment: 320 },
		{ name: 'Student Loan B (Aidvantage)', balance: 14500, apr: 4.9, min_payment: 185 },
		{ name: 'Auto Loan', balance: 16000, apr: 5.4, min_payment: 360 }
	]);
	let debtExtraMonthly = $state(400);
	let debtResult = $state<{
		avalanche: { months: number; total_interest: number; total_paid: number };
		snowball: { months: number; total_interest: number; total_paid: number };
		interest_savings_avalanche?: number;
	} | null>(null);
	let calcDebtBusy = $state(false);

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
					annual_interest_rate: Number(mortAprPct) / 100,
					annual_rate: Number(mortAprPct) / 100,
					term_months: Number(mortTermYears) * 12,
					term_years: Number(mortTermYears),
					monthly_escrow: monthlyEscrow,
					annual_property_tax: Number(mortTaxAnnual),
					annual_insurance: Number(mortInsAnnual),
					extra_monthly_principal: Number(mortExtraMonthly)
				})
			});
			mortResult = {
				monthly_pi: Number(raw.monthly_pi ?? 0),
				monthly_escrow: Number(raw.monthly_escrow ?? monthlyEscrow),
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
		calcDebtBusy = true;
		try {
			const raw = await apiFetch<Record<string, unknown>>('/api/calculators/debt-payoff', {
				method: 'POST',
				body: JSON.stringify({
					extra_monthly_budget: Number(debtExtraMonthly),
					extra_monthly_payment: Number(debtExtraMonthly),
					strategy: 'avalanche',
					debts: debts.map((d) => ({
						name: d.name,
						balance: Number(d.balance),
						apr: Number(d.apr) / 100,
						annual_rate: Number(d.apr) / 100,
						min_payment: Number(d.min_payment)
					}))
				})
			});
			const comp = (raw.comparison ?? {}) as Record<string, unknown>;
			const aval = (raw.avalanche ?? {}) as Record<string, unknown>;
			const snow = (raw.snowball ?? {}) as Record<string, unknown>;
			debtResult = {
				avalanche: {
					months: Number(comp.avalanche_months ?? aval.months ?? aval.months_to_debt_free ?? 0),
					total_interest: Number(comp.avalanche_interest ?? aval.total_interest ?? aval.total_interest_paid ?? 0),
					total_paid: Number(comp.avalanche_total_paid ?? aval.total_paid ?? 0)
				},
				snowball: {
					months: Number(comp.snowball_months ?? snow.months ?? snow.months_to_debt_free ?? 0),
					total_interest: Number(comp.snowball_interest ?? snow.total_interest ?? snow.total_interest_paid ?? 0),
					total_paid: Number(comp.snowball_total_paid ?? snow.total_paid ?? 0)
				},
				interest_savings_avalanche: Number(
					comp.interest_saved_by_avalanche ?? raw.interest_savings_avalanche ?? 0
				)
			};
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Debt payoff calc failed', 'err');
		} finally {
			calcDebtBusy = false;
		}
	}

	onMount(() => {
		void loadScenarios();
		void calcRetirement();
		void calcMortgage();
		void calcDebtPayoff();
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
		Mortgage P&amp;I / Escrow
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
					<label for="r-cur">Current Balance ($)</label>
					<input id="r-cur" type="number" step="100" bind:value={retCurrent} />
				</div>
				<div class="field">
					<label for="r-mo">Monthly Contribution + Match ($)</label>
					<input id="r-mo" type="number" step="50" bind:value={retMonthly} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="r-yr">Years to Grow</label>
					<input id="r-yr" type="number" min="1" max="50" bind:value={retYears} />
				</div>
				<div class="field">
					<label for="r-rate">Expected Return (%)</label>
					<input id="r-rate" type="number" step="0.1" bind:value={retRatePct} />
				</div>
				<div class="field">
					<label for="r-swr">Safe Withdrawal (%)</label>
					<input id="r-swr" type="number" step="0.1" bind:value={retSwrPct} />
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
			<h3 class="card-title">Mortgage P&amp;I + Escrow Calculator</h3>
			<div class="form-row">
				<div class="field">
					<label for="m-p">Loan Principal ($)</label>
					<input id="m-p" type="number" step="1000" bind:value={mortPrincipal} />
				</div>
				<div class="field">
					<label for="m-apr">Interest Rate (%)</label>
					<input id="m-apr" type="number" step="0.05" bind:value={mortAprPct} />
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="m-term">Term (Years)</label>
					<input id="m-term" type="number" min="5" max="40" bind:value={mortTermYears} />
				</div>
				<div class="field">
					<label for="m-tax">Property Tax / yr ($)</label>
					<input id="m-tax" type="number" step="100" bind:value={mortTaxAnnual} />
				</div>
				<div class="field">
					<label for="m-ins">Insurance / yr ($)</label>
					<input id="m-ins" type="number" step="100" bind:value={mortInsAnnual} />
				</div>
			</div>
			<div class="field">
				<label for="m-extra">Extra Monthly Principal Payment ($)</label>
				<input id="m-extra" type="number" step="25" bind:value={mortExtraMonthly} />
			</div>
			<button type="submit" class="btn btn-primary" disabled={calcMortBusy}>
				{calcMortBusy ? 'Calculating…' : 'Calculate Mortgage'}
			</button>
		</form>

		<div class="card stack">
			<h3 class="card-title">Monthly Payment &amp; Interest Summary</h3>
			{#if mortResult}
				<div class="kpi-card accent">
					<span class="kpi-label">Total Monthly Payment (PITI)</span>
					<span class="kpi-value num">{fmtMoney(mortResult.total_monthly_payment)}</span>
					<div class="kpi-meta num">
						<span>P&amp;I {fmtMoney(mortResult.monthly_pi)}</span>
						<span>Escrow {fmtMoney(mortResult.monthly_escrow)}</span>
					</div>
				</div>
				<div class="grid-2">
					<div class="kpi-card">
						<span class="kpi-label">Lifetime Interest</span>
						<span class="kpi-value num neg" style="font-size: 21px;">
							{fmtMoney(mortResult.total_interest, true)}
						</span>
					</div>
					<div class="kpi-card">
						<span class="kpi-label">Interest Saved (Extra)</span>
						<span class="kpi-value num pos" style="font-size: 21px;">
							{fmtMoney(mortResult.interest_saved ?? 0, true)}
						</span>
					</div>
				</div>
			{:else}
				<div class="empty-state">Run the mortgage calculator to preview PITI &amp; extra payment savings.</div>
			{/if}
		</div>
	</div>
{:else if activeTab === 'debt'}
	<div class="grid-2">
		<form class="card stack" onsubmit={calcDebtPayoff}>
			<div class="row-between">
				<h3 class="card-title">Household Debts</h3>
				<button
					type="button"
					class="btn btn-xs"
					onclick={() =>
						(debts = [...debts, { name: 'New Debt', balance: 5000, apr: 7.0, min_payment: 120 }])}
				>
					+ Add Debt
				</button>
			</div>

			{#each debts as d, idx (idx)}
				<div class="debt-row">
					<input type="text" placeholder="Loan name" bind:value={d.name} />
					<input type="number" step="100" placeholder="Balance" bind:value={d.balance} />
					<input type="number" step="0.1" placeholder="APR %" bind:value={d.apr} />
					<input type="number" step="10" placeholder="Min/mo" bind:value={d.min_payment} />
					<button
						type="button"
						class="btn btn-ghost btn-xs"
						onclick={() => (debts = debts.filter((_, i) => i !== idx))}
					>
						✕
					</button>
				</div>
			{/each}

			<div class="field">
				<label for="d-extra">Extra Monthly Snowball / Avalanche Budget ($)</label>
				<input id="d-extra" type="number" step="25" bind:value={debtExtraMonthly} />
			</div>
			<button type="submit" class="btn btn-primary" disabled={calcDebtBusy}>
				{calcDebtBusy ? 'Comparing…' : 'Compare Avalanche vs Snowball'}
			</button>
		</form>

		<div class="card stack">
			<h3 class="card-title">Avalanche vs Snowball Comparison</h3>
			{#if debtResult}
				<div class="grid-2">
					<div class="kpi-card accent">
						<span class="kpi-label">Avalanche (Highest APR First)</span>
						<span class="kpi-value num" style="font-size: 22px;">{debtResult.avalanche.months} mo</span>
						<div class="kpi-meta num">
							<span>Interest {fmtMoney(debtResult.avalanche.total_interest, true)}</span>
						</div>
					</div>
					<div class="kpi-card">
						<span class="kpi-label">Snowball (Smallest Bal First)</span>
						<span class="kpi-value num" style="font-size: 22px;">{debtResult.snowball.months} mo</span>
						<div class="kpi-meta num">
							<span>Interest {fmtMoney(debtResult.snowball.total_interest, true)}</span>
						</div>
					</div>
				</div>
				<div class="banner banner-green num">
					<span>
						Avalanche saves
						<strong>
							{fmtMoney(
								debtResult.interest_savings_avalanche ??
									Math.max(0, debtResult.snowball.total_interest - debtResult.avalanche.total_interest),
								true
							)}
						</strong>
						in interest compared to Snowball.
					</span>
				</div>
			{:else}
				<div class="empty-state">Run the comparison to see payoff months and total interest saved.</div>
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
					<input id="sc-rb" type="number" step="100" bind:value={scRetBal} />
				</div>
				<div class="field">
					<label for="sc-rc">401(k) Monthly ($)</label>
					<input id="sc-rc" type="number" step="50" bind:value={scRetContrib} />
				</div>
				<div class="field">
					<label for="sc-ry">Horizon (Yrs) / Return %</label>
					<div class="row" style="flex-wrap: nowrap;">
						<input id="sc-ry" type="number" bind:value={scRetYears} />
						<input type="number" step="0.1" bind:value={scRetRate} />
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
				{#each scItems as item, idx (idx)}
					<div class="debt-row">
						<input type="text" placeholder="Item name" bind:value={item.name} />
						<select bind:value={item.cadence}>
							<option value="monthly">Monthly</option>
							<option value="annual">Annual</option>
						</select>
						<input type="number" step="0.01" placeholder="Amount" bind:value={item.amount} />
						<input type="text" placeholder="Account" bind:value={item.account_label} />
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

	.debt-row {
		display: grid;
		grid-template-columns: 1.5fr 1fr 0.8fr 0.9fr auto;
		gap: 8px;
		align-items: center;
	}

	@media (max-width: 680px) {
		.debt-row {
			grid-template-columns: 1fr 1fr;
		}
	}
</style>
