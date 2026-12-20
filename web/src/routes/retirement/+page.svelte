<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { apiFetch, ApiError, fmtDate, fmtDateTime, fmtMoney, fmtPct } from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import { appState } from '$lib/state.svelte';

	// -------------------------------------------------------------------------
	// Types matching budget/api/wealth_v2.py
	// -------------------------------------------------------------------------
	interface RealEstateProperty {
		id: string;
		name: string;
		current_equity: number;
		annual_growth_pct: number;
		monthly_net_income_at_retirement: number;
	}

	interface RetirementPlan {
		id: number;
		name: string;
		target_retirement_date: string;
		current_age: number;
		spouse_age: number;
		monthly_contribution_override: number | null;
		expected_annual_return: number;
		inflation_rate: number;
		safe_withdrawal_rate: number;
		target_monthly_income_today: number;
		ss_earner1_monthly: number;
		ss_earner1_claim_age: number;
		ss_earner2_monthly: number;
		ss_earner2_claim_age: number;
		real_estate_investments: Array<Record<string, unknown>>;
		goal_statement: string;
		updated_at?: string;
	}

	interface ProjectionPoint {
		year: number;
		years_from_now: number;
		age: number;
		portfolio_nominal: number;
		portfolio_real: number;
		real_estate_nominal: number;
		real_estate_real: number;
		total_nominal: number;
		total_real: number;
	}

	interface GoalHistoryEntry {
		id: number;
		retirement_plan_id: number;
		goal_statement: string;
		target_retirement_date: string | null;
		target_monthly_income_today: number | null;
		ai_alignment_score: number | null;
		ai_review_summary: string;
		ai_recommendations: string[];
		created_at: string;
	}

	interface InvestmentAccountRow {
		id: number;
		code: string;
		name: string;
		account_type: string;
		current_balance: number;
	}

	interface RetirementResponse {
		plan: RetirementPlan;
		live_investment_balance: number;
		live_monthly_contribution: number;
		effective_monthly_contribution: number;
		investment_accounts: InvestmentAccountRow[];
		projection: ProjectionPoint[];
		summary: {
			years_to_retirement: number;
			projected_nest_egg_nominal: number;
			projected_nest_egg_real: number;
			monthly_portfolio_income_real: number;
			monthly_ss_income_real: number;
			ss_earner1_scaled: number;
			ss_earner2_scaled: number;
			monthly_real_estate_income_real: number;
			total_monthly_income_real: number;
			total_monthly_income_nominal: number;
			target_monthly_income_real: number;
			monthly_gap_real: number;
			on_track_pct: number;
		};
		goal_history: GoalHistoryEntry[];
	}

	// -------------------------------------------------------------------------
	// UI State
	// -------------------------------------------------------------------------
	let activeTab = $state<'planner' | 'goals'>('planner');
	let dollarMode = $state<'real' | 'nominal'>('real');
	let loading = $state(true);
	let savingPlan = $state(false);
	let savingGoal = $state(false);
	let reviewingAi = $state(false);
	let errorMsg = $state('');

	// Live data from backend
	let livePortfolioBalance = $state(0);
	let liveMonthlyContribution = $state(0);
	let investmentAccounts = $state<InvestmentAccountRow[]>([]);
	let goalHistory = $state<GoalHistoryEntry[]>([]);

	// Editable Plan Fields
	let planName = $state('Primary Household Plan');
	let targetRetirementDate = $state('2044-06-01');
	let currentAge = $state(42);
	let spouseAge = $state(40);
	let useContribOverride = $state(false);
	let monthlyContribOverride = $state(0);
	let expectedReturnPct = $state(7.5);
	let inflationPct = $state(2.8);
	let swrPct = $state(4.0);
	let targetMonthlyIncomeToday = $state(8500);
	let ssEarner1Monthly = $state(2600);
	let ssEarner1ClaimAge = $state(67);
	let ssEarner2Monthly = $state(2100);
	let ssEarner2ClaimAge = $state(67);
	let realEstateItems = $state<RealEstateProperty[]>([]);
	let goalStatement = $state('');

	// Chart hover / selected point index
	let hoveredIdx = $state<number | null>(null);

	// -------------------------------------------------------------------------
	// Pure Math Helpers (matching budget/api/wealth_v2.py exactly)
	// -------------------------------------------------------------------------
	function ssClaimMultiplier(claimAge: number): number {
		const age = Math.max(62, Math.min(70, Math.round(claimAge)));
		if (age <= 67) {
			return 0.7 + ((age - 62) * 0.3) / 5;
		}
		return 1.0 + ((age - 67) * 0.24) / 3;
	}

	function toPct(raw: unknown, fallback: number): number {
		const n = Number(raw);
		if (!Number.isFinite(n)) return fallback;
		return n > 0 && n <= 1 ? Math.round(n * 10000) / 100 : n;
	}

	function parseRealEstateList(raw: unknown): RealEstateProperty[] {
		if (!Array.isArray(raw)) return [];
		return raw.map((item, idx) => {
			const o = (item ?? {}) as Record<string, unknown>;
			const equity = Number(o.current_equity ?? o.current_value ?? o.equity ?? 0) || 0;
			const mortgage = Number(o.mortgage_balance ?? 0) || 0;
			const netEq = o.current_equity != null ? equity : Math.max(0, equity - mortgage);
			const growthPct =
				o.annual_growth_pct != null
					? Number(o.annual_growth_pct) || 3
					: toPct(o.annual_appreciation, 3);
			const monthlyInc =
				Number(
					o.monthly_net_income_at_retirement ?? o.monthly_net_cashflow ?? o.monthly_income ?? 0
				) || 0;
			return {
				id: `re-${idx}-${Date.now()}`,
				name: String(o.name ?? `Property ${idx + 1}`),
				current_equity: netEq,
				annual_growth_pct: growthPct,
				monthly_net_income_at_retirement: monthlyInc
			};
		});
	}

	// -------------------------------------------------------------------------
	// Reactive Live Projection (instant feedback as sliders/inputs change)
	// -------------------------------------------------------------------------
	let yearsToRetirement = $derived.by(() => {
		const now = new Date();
		const target = new Date(`${targetRetirementDate}T00:00:00`);
		if (Number.isNaN(target.getTime())) return 20;
		const diffDays = (target.getTime() - now.getTime()) / (1000 * 60 * 60 * 24);
		return Math.max(0, Math.min(50, Math.round(diffDays / 365.25)));
	});

	let effectiveMonthlyContrib = $derived(
		useContribOverride ? Math.max(0, Number(monthlyContribOverride) || 0) : liveMonthlyContribution
	);

	let ss1Scaled = $derived(
		Math.round(Math.max(0, Number(ssEarner1Monthly) || 0) * ssClaimMultiplier(ssEarner1ClaimAge))
	);
	let ss2Scaled = $derived(
		Math.round(Math.max(0, Number(ssEarner2Monthly) || 0) * ssClaimMultiplier(ssEarner2ClaimAge))
	);
	let totalSsMonthlyReal = $derived(ss1Scaled + ss2Scaled);

	let liveProjection = $derived.by((): ProjectionPoint[] => {
		const yrs = yearsToRetirement;
		const todayYear = new Date().getFullYear();
		const rAnn = Math.max(0, Number(expectedReturnPct) || 0) / 100;
		const rMo = rAnn / 12;
		const inf = Math.max(0, Number(inflationPct) || 0) / 100;
		const pv = Math.max(0, Number(livePortfolioBalance) || 0);
		const pmt = Math.max(0, Number(effectiveMonthlyContrib) || 0);
		const age0 = Math.max(18, Math.round(Number(currentAge) || 40));

		const pts: ProjectionPoint[] = [];
		for (let yr = 0; yr <= yrs; yr++) {
			const n = yr * 12;
			let portNom = pv;
			if (n > 0) {
				if (rMo === 0) {
					portNom = pv + pmt * n;
				} else {
					const gf = Math.pow(1 + rMo, n);
					portNom = pv * gf + pmt * ((gf - 1) / rMo);
				}
			}
			const deflator = Math.pow(1 + inf, yr);
			const portReal = deflator > 0 ? portNom / deflator : portNom;

			let reNom = 0;
			for (const prop of realEstateItems) {
				const eq = Math.max(0, Number(prop.current_equity) || 0);
				const g = Math.max(0, Number(prop.annual_growth_pct) || 0) / 100;
				reNom += eq * Math.pow(1 + g, yr);
			}
			const reReal = deflator > 0 ? reNom / deflator : reNom;

			pts.push({
				year: todayYear + yr,
				years_from_now: yr,
				age: age0 + yr,
				portfolio_nominal: Math.round(portNom),
				portfolio_real: Math.round(portReal),
				real_estate_nominal: Math.round(reNom),
				real_estate_real: Math.round(reReal),
				total_nominal: Math.round(portNom + reNom),
				total_real: Math.round(portReal + reReal)
			});
		}
		return pts;
	});

	let retirementMetrics = $derived.by(() => {
		const last = liveProjection[liveProjection.length - 1] ?? {
			year: new Date().getFullYear(),
			years_from_now: 0,
			age: currentAge,
			portfolio_nominal: livePortfolioBalance,
			portfolio_real: livePortfolioBalance,
			real_estate_nominal: 0,
			real_estate_real: 0,
			total_nominal: livePortfolioBalance,
			total_real: livePortfolioBalance
		};
		const inf = Math.max(0, Number(inflationPct) || 0) / 100;
		const swr = Math.max(0, Number(swrPct) || 0) / 100;
		const finalDeflator = Math.pow(1 + inf, yearsToRetirement);

		const monthlyPortfolioReal = (last.portfolio_real * swr) / 12;
		const monthlyReReal = realEstateItems.reduce(
			(sum, p) => sum + (Number(p.monthly_net_income_at_retirement) || 0),
			0
		);
		const totalMonthlyReal = monthlyPortfolioReal + totalSsMonthlyReal + monthlyReReal;
		const totalMonthlyNominal = totalMonthlyReal * finalDeflator;

		const monthlyPortfolioNominal = monthlyPortfolioReal * finalDeflator;
		const monthlySsNominal = totalSsMonthlyReal * finalDeflator;
		const monthlyReNominal = monthlyReReal * finalDeflator;

		const targetReal = Math.max(0, Number(targetMonthlyIncomeToday) || 0);
		const targetNominal = targetReal * finalDeflator;
		const gapReal = totalMonthlyReal - targetReal;
		const gapNominal = totalMonthlyNominal - targetNominal;
		const onTrackPct = targetReal > 0 ? (totalMonthlyReal / targetReal) * 100 : 100;

		return {
			nestEggReal: last.portfolio_real,
			nestEggNominal: last.portfolio_nominal,
			reEquityReal: last.real_estate_real,
			reEquityNominal: last.real_estate_nominal,
			totalWealthReal: last.total_real,
			totalWealthNominal: last.total_nominal,
			monthlyPortfolioReal,
			monthlyPortfolioNominal,
			monthlySsReal: totalSsMonthlyReal,
			monthlySsNominal,
			monthlyReReal,
			monthlyReNominal,
			totalMonthlyReal,
			totalMonthlyNominal,
			targetReal,
			targetNominal,
			gapReal,
			gapNominal,
			onTrackPct,
			retirementAge: last.age,
			retirementYear: last.year
		};
	});

	// -------------------------------------------------------------------------
	// SVG Chart Geometry (pure Svelte SVG, zero external libraries)
	// -------------------------------------------------------------------------
	const CHART_W = 760;
	const CHART_H = 290;
	const PAD_L = 72;
	const PAD_R = 20;
	const PAD_T = 18;
	const PAD_B = 40;
	const PLOT_W = CHART_W - PAD_L - PAD_R;
	const PLOT_H = CHART_H - PAD_T - PAD_B;

	function fmtCompactMoney(val: number): string {
		const abs = Math.abs(val);
		if (abs >= 1_000_000) return `$${(val / 1_000_000).toFixed(1)}M`;
		if (abs >= 1_000) return `$${Math.round(val / 1_000)}k`;
		return `$${Math.round(val)}`;
	}

	let chartData = $derived.by(() => {
		const pts = liveProjection;
		if (pts.length === 0) {
			return {
				maxY: 100000,
				yTicks: [0, 50000, 100000],
				xTicks: [] as Array<{ x: number; label: string; sub: string }>,
				portLine: '',
				portArea: '',
				totalLine: '',
				totalArea: '',
				reLine: '',
				hasRealEstate: false,
				coords: [] as Array<{
					idx: number;
					x: number;
					yPort: number;
					yTotal: number;
					yRe: number;
					pt: ProjectionPoint;
					portVal: number;
					reVal: number;
					totalVal: number;
				}>
			};
		}

		const isReal = dollarMode === 'real';
		const rawMax = Math.max(
			10000,
			...pts.map((p) => (isReal ? p.total_real : p.total_nominal))
		);
		const niceStep = Math.pow(10, Math.floor(Math.log10(rawMax))) / 2;
		const maxY = Math.ceil((rawMax * 1.08) / niceStep) * niceStep;
		const yTicks = [0, 0.25, 0.5, 0.75, 1].map((f) => Math.round(maxY * f));

		const denom = Math.max(1, pts.length - 1);
		const coords = pts.map((pt, idx) => {
			const x = PAD_L + (idx / denom) * PLOT_W;
			const portVal = isReal ? pt.portfolio_real : pt.portfolio_nominal;
			const reVal = isReal ? pt.real_estate_real : pt.real_estate_nominal;
			const totalVal = isReal ? pt.total_real : pt.total_nominal;
			const yPort = PAD_T + PLOT_H - (portVal / maxY) * PLOT_H;
			const yRe = PAD_T + PLOT_H - (reVal / maxY) * PLOT_H;
			const yTotal = PAD_T + PLOT_H - (totalVal / maxY) * PLOT_H;
			return { idx, x, yPort, yRe, yTotal, pt, portVal, reVal, totalVal };
		});

		const baseY = PAD_T + PLOT_H;
		const portLine = coords.map((c, i) => `${i === 0 ? 'M' : 'L'}${c.x.toFixed(1)},${c.yPort.toFixed(1)}`).join(' ');
		const portArea = `${portLine} L${coords[coords.length - 1].x.toFixed(1)},${baseY} L${coords[0].x.toFixed(1)},${baseY} Z`;

		const totalLine = coords.map((c, i) => `${i === 0 ? 'M' : 'L'}${c.x.toFixed(1)},${c.yTotal.toFixed(1)}`).join(' ');
		const totalArea = `${totalLine} L${coords[coords.length - 1].x.toFixed(1)},${baseY} L${coords[0].x.toFixed(1)},${baseY} Z`;

		const reLine = coords.map((c, i) => `${i === 0 ? 'M' : 'L'}${c.x.toFixed(1)},${c.yRe.toFixed(1)}`).join(' ');
		const hasRealEstate = coords.some((c) => c.reVal > 0);

		const stepCount = Math.min(6, Math.max(1, pts.length - 1));
		const xTickIndices = new Set<number>([0, pts.length - 1]);
		for (let s = 1; s < stepCount; s++) {
			xTickIndices.add(Math.round((s / stepCount) * (pts.length - 1)));
		}
		const xTicks = Array.from(xTickIndices)
			.sort((a, b) => a - b)
			.map((idx) => ({
				x: coords[idx].x,
				label: String(coords[idx].pt.year),
				sub: `Age ${coords[idx].pt.age}`
			}));

		return {
			maxY,
			yTicks,
			xTicks,
			portLine,
			portArea,
			totalLine,
			totalArea,
			reLine,
			hasRealEstate,
			coords
		};
	});

	let activePoint = $derived.by(() => {
		if (chartData.coords.length === 0) return null;
		const idx =
			hoveredIdx != null && hoveredIdx >= 0 && hoveredIdx < chartData.coords.length
				? hoveredIdx
				: chartData.coords.length - 1;
		return chartData.coords[idx];
	});

	let latestAiReview = $derived(
		goalHistory.find((g) => g.ai_alignment_score != null || g.ai_review_summary) ?? null
	);

	// -------------------------------------------------------------------------
	// API Calls
	// -------------------------------------------------------------------------
	async function loadRetirement() {
		loading = true;
		errorMsg = '';
		try {
			const res = await apiFetch<RetirementResponse>('/api/retirement');
			const p = res.plan;
			planName = p.name || 'Primary Household Plan';
			targetRetirementDate = p.target_retirement_date
				? p.target_retirement_date.slice(0, 10)
				: '2044-06-01';
			currentAge = Number(p.current_age ?? 42);
			spouseAge = Number(p.spouse_age ?? 40);
			if (p.monthly_contribution_override != null) {
				useContribOverride = true;
				monthlyContribOverride = Number(p.monthly_contribution_override);
			} else {
				useContribOverride = false;
				monthlyContribOverride = Number(res.live_monthly_contribution ?? 0);
			}
			expectedReturnPct = toPct(p.expected_annual_return, 7.5);
			inflationPct = toPct(p.inflation_rate, 2.8);
			swrPct = toPct(p.safe_withdrawal_rate, 4.0);
			targetMonthlyIncomeToday = Number(p.target_monthly_income_today ?? 8500);
			ssEarner1Monthly = Number(p.ss_earner1_monthly ?? 2600);
			ssEarner1ClaimAge = Number(p.ss_earner1_claim_age ?? 67);
			ssEarner2Monthly = Number(p.ss_earner2_monthly ?? 2100);
			ssEarner2ClaimAge = Number(p.ss_earner2_claim_age ?? 67);
			realEstateItems = parseRealEstateList(p.real_estate_investments);
			goalStatement = p.goal_statement ?? '';

			livePortfolioBalance = Number(res.live_investment_balance ?? 0);
			liveMonthlyContribution = Number(res.live_monthly_contribution ?? 0);
			investmentAccounts = res.investment_accounts ?? [];
			goalHistory = res.goal_history ?? [];
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load retirement plan.';
		} finally {
			loading = false;
		}
	}

	function serializeRealEstatePayload() {
		return realEstateItems
			.filter((p) => p.name.trim() || p.current_equity > 0 || p.monthly_net_income_at_retirement > 0)
			.map((p) => ({
				name: p.name.trim() || 'Investment Property',
				current_value: Number(p.current_equity) || 0,
				equity: Number(p.current_equity) || 0,
				current_equity: Number(p.current_equity) || 0,
				mortgage_balance: 0,
				annual_appreciation: (Number(p.annual_growth_pct) || 0) / 100,
				annual_growth_pct: Number(p.annual_growth_pct) || 0,
				monthly_net_cashflow: Number(p.monthly_net_income_at_retirement) || 0,
				monthly_net_income_at_retirement: Number(p.monthly_net_income_at_retirement) || 0
			}));
	}

	async function savePlan(e?: SubmitEvent) {
		e?.preventDefault();
		savingPlan = true;
		try {
			await apiFetch('/api/retirement', {
				method: 'PUT',
				body: JSON.stringify({
					name: planName.trim() || 'Primary Household Plan',
					target_retirement_date: targetRetirementDate,
					current_age: Number(currentAge),
					spouse_age: Number(spouseAge),
					monthly_contribution_override: useContribOverride
						? Number(monthlyContribOverride)
						: null,
					expected_annual_return: Number(expectedReturnPct) / 100,
					inflation_rate: Number(inflationPct) / 100,
					safe_withdrawal_rate: Number(swrPct) / 100,
					target_monthly_income_today: Number(targetMonthlyIncomeToday),
					ss_earner1_monthly: Number(ssEarner1Monthly),
					ss_earner1_claim_age: Number(ssEarner1ClaimAge),
					ss_earner2_monthly: Number(ssEarner2Monthly),
					ss_earner2_claim_age: Number(ssEarner2ClaimAge),
					real_estate_investments: serializeRealEstatePayload()
				})
			});
			appState.notify('Retirement plan saved');
			await loadRetirement();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save retirement plan', 'err');
		} finally {
			savingPlan = false;
		}
	}

	async function saveGoalRevision(e?: SubmitEvent) {
		e?.preventDefault();
		if (!goalStatement.trim()) {
			appState.notify('Write a retirement goal statement first.', 'info');
			return;
		}
		savingGoal = true;
		try {
			const res = await apiFetch<{ goal_history_added?: boolean }>('/api/retirement', {
				method: 'PUT',
				body: JSON.stringify({
					goal_statement: goalStatement.trim(),
					target_retirement_date: targetRetirementDate,
					target_monthly_income_today: Number(targetMonthlyIncomeToday)
				})
			});
			appState.notify(
				res.goal_history_added
					? 'Goal revision saved to AI memory timeline'
					: 'Goal statement saved (unchanged from latest revision)'
			);
			await loadRetirement();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save goal statement', 'err');
		} finally {
			savingGoal = false;
		}
	}

	async function evaluateWithAi() {
		reviewingAi = true;
		try {
			// Save any edited goal text first so AI reviews the latest statement
			if (goalStatement.trim()) {
				await apiFetch('/api/retirement', {
					method: 'PUT',
					body: JSON.stringify({
						goal_statement: goalStatement.trim(),
						target_retirement_date: targetRetirementDate,
						target_monthly_income_today: Number(targetMonthlyIncomeToday)
					})
				});
			}
			const res = await apiFetch<{
				ok: boolean;
				message?: string;
				review?: { alignment_score?: number };
				goal_history?: GoalHistoryEntry[];
			}>('/api/retirement/ai-review', { method: 'POST' });

			if (!res.ok) {
				appState.notify(res.message || 'AI review worker is unavailable.', 'err');
				return;
			}
			if (res.goal_history) {
				goalHistory = res.goal_history;
			} else {
				await loadRetirement();
			}
			const score = res.review?.alignment_score;
			appState.notify(
				score != null
					? `AI Retirement Review complete — Alignment Score: ${score}/100`
					: 'AI Retirement Review complete'
			);
		} catch (err) {
			appState.notify(
				err instanceof ApiError
					? err.detail
					: 'AI review failed. Configure your Gemini API key in Settings -> AI & MCP.',
				'err'
			);
		} finally {
			reviewingAi = false;
		}
	}

	function addRealEstateProperty() {
		realEstateItems = [
			...realEstateItems,
			{
				id: `re-${Date.now()}`,
				name: 'Rental / Home Equity',
				current_equity: 150000,
				annual_growth_pct: 3.0,
				monthly_net_income_at_retirement: 0
			}
		];
	}

	function removeRealEstateProperty(id: string) {
		realEstateItems = realEstateItems.filter((p) => p.id !== id);
	}

	$effect(() => {
		const tabParam = $page.url.searchParams.get('tab');
		if (tabParam === 'goals') activeTab = 'goals';
		else if (tabParam === 'planner') activeTab = 'planner';
	});

	$effect(() => {
		const _v = appState.dataVersion;
		if (_v > 0) {
			void loadRetirement();
		}
	});

	onMount(() => {
		void loadRetirement();
	});
</script>

<!-- Page Header -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Retirement &amp; Long-Term Goals</h2>
		<p class="card-subtitle">
			Live portfolio compounding, Social Security claiming optimization, real estate equity, and AI goal-alignment memory
		</p>
	</div>
	<div class="row" style="gap: 10px;">
		<div class="date-chip">
			<label for="top-ret-date" class="dim">Target Date</label>
			<input id="top-ret-date" type="date" bind:value={targetRetirementDate} />
		</div>
		<span class="badge badge-amber num">Inflation {fmtPct(inflationPct, 1)}</span>
		<div class="segmented" role="group" aria-label="Dollar Basis">
			<button
				type="button"
				class="seg-btn"
				class:active={dollarMode === 'real'}
				onclick={() => (dollarMode = 'real')}
			>
				Today's Dollars (Real)
			</button>
			<button
				type="button"
				class="seg-btn"
				class:active={dollarMode === 'nominal'}
				onclick={() => (dollarMode = 'nominal')}
			>
				Future Dollars (Nominal)
			</button>
		</div>
	</div>
</div>

{#if errorMsg}
	<div class="banner banner-red">{errorMsg}</div>
{/if}

<!-- 2-Tab Navigation -->
<div class="tabs" role="tablist" aria-label="Retirement Sections">
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'planner'}
		class="tab-btn"
		class:active={activeTab === 'planner'}
		onclick={() => (activeTab = 'planner')}
	>
		Retirement Planner
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'goals'}
		class="tab-btn"
		class:active={activeTab === 'goals'}
		onclick={() => (activeTab = 'goals')}
	>
		Goal Statement &amp; AI Memory ({goalHistory.length})
	</button>
</div>

{#if loading && livePortfolioBalance === 0 && goalHistory.length === 0}
	<div class="card"><p class="muted" style="margin: 0;">Loading retirement planner…</p></div>
{:else if activeTab === 'planner'}
	<!-- ===================================================================== -->
	<!-- TAB 1: RETIREMENT PLANNER                                             -->
	<!-- ===================================================================== -->

	<!-- 3 KPI Cards -->
	<section class="grid-3">
		<div class="kpi-card accent">
			<span class="kpi-label">
				Projected Nest Egg ({yearsToRetirement} yrs · Age {retirementMetrics.retirementAge})
			</span>
			<span class="kpi-value num">
				{fmtMoney(
					dollarMode === 'real' ? retirementMetrics.nestEggReal : retirementMetrics.nestEggNominal,
					true
				)}
			</span>
			<div class="kpi-meta num">
				<span>
					{dollarMode === 'real' ? 'Future Nominal:' : "Today's Real:"}
					<strong>
						{fmtMoney(
							dollarMode === 'real'
								? retirementMetrics.nestEggNominal
								: retirementMetrics.nestEggReal,
							true
						)}
					</strong>
				</span>
				{#if retirementMetrics.reEquityReal > 0}
					<span class="pos">
						+{fmtMoney(
							dollarMode === 'real'
								? retirementMetrics.reEquityReal
								: retirementMetrics.reEquityNominal,
							true
						)} RE
					</span>
				{/if}
			</div>
		</div>

		<div class="kpi-card">
			<span class="kpi-label">
				Est. Monthly Retirement Income ({dollarMode === 'real' ? "Today's $" : 'Nominal $'})
			</span>
			<span class="kpi-value num pos">
				{fmtMoney(
					dollarMode === 'real'
						? retirementMetrics.totalMonthlyReal
						: retirementMetrics.totalMonthlyNominal,
					true
				)}/mo
			</span>
			<div class="kpi-meta num" style="font-size: 11.5px;">
				<span>
					Portfolio {fmtMoney(
						dollarMode === 'real'
							? retirementMetrics.monthlyPortfolioReal
							: retirementMetrics.monthlyPortfolioNominal,
						true
					)}
				</span>
				<span>
					SS {fmtMoney(
						dollarMode === 'real'
							? retirementMetrics.monthlySsReal
							: retirementMetrics.monthlySsNominal,
						true
					)}
				</span>
				<span>
					Real Estate {fmtMoney(
						dollarMode === 'real'
							? retirementMetrics.monthlyReReal
							: retirementMetrics.monthlyReNominal,
						true
					)}
				</span>
			</div>
		</div>

		<div class="kpi-card">
			<span class="kpi-label">Goal Alignment vs. Target</span>
			<span
				class="kpi-value num"
				class:pos={retirementMetrics.onTrackPct >= 100}
				class:warn={retirementMetrics.onTrackPct >= 80 && retirementMetrics.onTrackPct < 100}
				class:neg={retirementMetrics.onTrackPct < 80}
			>
				{fmtPct(retirementMetrics.onTrackPct, 0)} On Track
			</span>
			<div class="kpi-meta num">
				{#if retirementMetrics.gapReal >= 0}
					<span class="pos">
						Surplus +{fmtMoney(
							dollarMode === 'real' ? retirementMetrics.gapReal : retirementMetrics.gapNominal,
							true
						)}/mo
					</span>
				{:else}
					<span class="neg">
						Gap {fmtMoney(
							dollarMode === 'real' ? retirementMetrics.gapReal : retirementMetrics.gapNominal,
							true
						)}/mo
					</span>
				{/if}
				<span class="muted">
					Target {fmtMoney(
						dollarMode === 'real' ? retirementMetrics.targetReal : retirementMetrics.targetNominal,
						true
					)}/mo
				</span>
			</div>
		</div>
	</section>

	<!-- Responsive SVG Area/Line Projection Chart -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">
					Wealth Trajectory Through {retirementMetrics.retirementYear}
					({dollarMode === 'real' ? "Today's Purchasing Power" : 'Nominal Future Dollars'})
				</h3>
				<p class="card-subtitle">
					Hover or tap any year on the curve to inspect Investment Portfolio + Real Estate Equity
				</p>
			</div>
			<div class="row" style="gap: 12px; font-size: 12px;">
				<span class="legend-item">
					<span class="legend-dot" style:background="var(--emerald)"></span>
					Investment Portfolio
				</span>
				{#if chartData.hasRealEstate}
					<span class="legend-item">
						<span class="legend-dot" style:background="var(--sky)"></span>
						Total w/ Real Estate
					</span>
				{/if}
			</div>
		</div>

		{#if activePoint}
			<div class="chart-readout num">
				<span>
					<strong>{activePoint.pt.year}</strong> (Age {activePoint.pt.age})
				</span>
				<span>
					Portfolio: <strong class="pos">{fmtMoney(activePoint.portVal, true)}</strong>
				</span>
				{#if chartData.hasRealEstate}
					<span>
						Real Estate Equity: <strong style="color: var(--sky);">{fmtMoney(activePoint.reVal, true)}</strong>
					</span>
					<span>
						Combined Wealth: <strong>{fmtMoney(activePoint.totalVal, true)}</strong>
					</span>
				{/if}
			</div>
		{/if}

		<div class="chart-wrap">
			<svg
				viewBox={`0 0 ${CHART_W} ${CHART_H}`}
				role="img"
				aria-label="Retirement wealth projection chart"
				class="proj-svg"
				onmouseleave={() => (hoveredIdx = null)}
			>
				<defs>
					<linearGradient id="portFillGrad" x1="0" y1="0" x2="0" y2="1">
						<stop offset="0%" stop-color="var(--emerald)" stop-opacity="0.34" />
						<stop offset="100%" stop-color="var(--emerald)" stop-opacity="0.02" />
					</linearGradient>
					<linearGradient id="totalFillGrad" x1="0" y1="0" x2="0" y2="1">
						<stop offset="0%" stop-color="var(--sky)" stop-opacity="0.22" />
						<stop offset="100%" stop-color="var(--sky)" stop-opacity="0.02" />
					</linearGradient>
				</defs>

				<!-- Horizontal Gridlines & Y Labels -->
				{#each chartData.yTicks as tick (tick)}
					{@const y = PAD_T + PLOT_H - (tick / chartData.maxY) * PLOT_H}
					<line
						x1={PAD_L}
						y1={y}
						x2={CHART_W - PAD_R}
						y2={y}
						stroke="var(--border)"
						stroke-dasharray="3 4"
					/>
					<text x={PAD_L - 8} y={y + 4} text-anchor="end" class="svg-label">
						{fmtCompactMoney(tick)}
					</text>
				{/each}

				<!-- Real Estate + Portfolio Combined Area/Line -->
				{#if chartData.hasRealEstate && chartData.totalArea}
					<path d={chartData.totalArea} fill="url(#totalFillGrad)" />
					<path
						d={chartData.totalLine}
						fill="none"
						stroke="var(--sky)"
						stroke-width="2.5"
						stroke-linecap="round"
						stroke-linejoin="round"
					/>
				{/if}

				<!-- Investment Portfolio Area/Line -->
				{#if chartData.portArea}
					<path d={chartData.portArea} fill="url(#portFillGrad)" />
					<path
						d={chartData.portLine}
						fill="none"
						stroke="var(--emerald)"
						stroke-width="2.8"
						stroke-linecap="round"
						stroke-linejoin="round"
					/>
				{/if}

				<!-- X Axis Labels -->
				{#each chartData.xTicks as xt (xt.label)}
					<text x={xt.x} y={CHART_H - 20} text-anchor="middle" class="svg-label">
						{xt.label}
					</text>
					<text x={xt.x} y={CHART_H - 6} text-anchor="middle" class="svg-sub">
						{xt.sub}
					</text>
				{/each}

				<!-- Active Point Marker -->
				{#if activePoint}
					<line
						x1={activePoint.x}
						y1={PAD_T}
						x2={activePoint.x}
						y2={PAD_T + PLOT_H}
						stroke="var(--border-strong)"
						stroke-width="1"
					/>
					{#if chartData.hasRealEstate}
						<circle
							cx={activePoint.x}
							cy={activePoint.yTotal}
							r="4.5"
							fill="var(--sky)"
							stroke="var(--bg-elevated)"
							stroke-width="2"
						/>
					{/if}
					<circle
						cx={activePoint.x}
						cy={activePoint.yPort}
						r="5"
						fill="var(--emerald)"
						stroke="var(--bg-elevated)"
						stroke-width="2"
					/>
				{/if}

				<!-- Invisible Hit Columns for Hover / Touch Selection -->
				{#each chartData.coords as c (c.idx)}
					{@const colW = Math.max(12, PLOT_W / Math.max(1, chartData.coords.length))}
					<rect
						x={c.x - colW / 2}
						y={PAD_T}
						width={colW}
						height={PLOT_H}
						fill="transparent"
						role="button"
						tabindex="0"
						aria-label={`Year ${c.pt.year}, Age ${c.pt.age}, Portfolio ${fmtMoney(c.portVal, true)}`}
						onmouseenter={() => (hoveredIdx = c.idx)}
						onfocus={() => (hoveredIdx = c.idx)}
						onclick={() => (hoveredIdx = c.idx)}
						onkeydown={(e) => {
							if (e.key === 'Enter' || e.key === ' ') hoveredIdx = c.idx;
						}}
					/>
				{/each}
			</svg>
		</div>
	</section>

	<!-- Plan Controls Form -->
	<form class="card stack" onsubmit={savePlan}>
		<div class="row-between">
			<div>
				<h3 class="card-title">Retirement Plan Assumptions</h3>
				<p class="card-subtitle">
					Live portfolio balance &amp; 401(k)/match flow are pulled automatically from your accounts and recent paystubs
				</p>
			</div>
			<button type="submit" class="btn btn-primary btn-sm" disabled={savingPlan}>
				{savingPlan ? 'Saving…' : 'Save Plan'}
			</button>
		</div>

		<!-- Live Portfolio & Monthly Contribution Strip -->
		<div class="live-strip">
			<div>
				<span class="dim" style="font-size: 11.5px;">LIVE INVESTMENT &amp; RETIREMENT PORTFOLIO</span>
				<strong class="num pos" style="font-size: 18px;">{fmtMoney(livePortfolioBalance, true)}</strong>
				{#if investmentAccounts.length > 0}
					<div class="row" style="gap: 5px; margin-top: 4px;">
						{#each investmentAccounts.slice(0, 5) as acct (acct.id)}
							<span class="badge num">{acct.code}: {fmtMoney(acct.current_balance, true)}</span>
						{/each}
					</div>
				{/if}
			</div>
			<div>
				<span class="dim" style="font-size: 11.5px;">DETECTED MONTHLY 401(k) + MATCH</span>
				<strong class="num" style="font-size: 18px;">{fmtMoney(liveMonthlyContribution)}/mo</strong>
				<label class="checkbox-row" style="margin-top: 6px; font-size: 12.5px;">
					<input type="checkbox" bind:checked={useContribOverride} />
					<span>Override monthly contribution</span>
				</label>
			</div>
		</div>

		<div class="form-row-3">
			<div class="field">
				<label for="ret-date">Target Retirement Date</label>
				<input id="ret-date" type="date" bind:value={targetRetirementDate} />
			</div>
			<div class="field">
				<label for="ret-age1">Your Current Age</label>
				<input id="ret-age1" type="number" min="18" max="100" bind:value={currentAge} />
			</div>
			<div class="field">
				<label for="ret-age2">Spouse / Partner Age</label>
				<input id="ret-age2" type="number" min="18" max="100" bind:value={spouseAge} />
			</div>
		</div>

		<div class="form-row-3">
			<div class="field">
				<label for="ret-target-inc">Target Monthly Income (Today's $)</label>
				<MoneyInput id="ret-target-inc" mode="currency" decimals={0} bind:value={targetMonthlyIncomeToday} />
			</div>
			<div class="field">
				<label for="ret-contrib">
					{useContribOverride ? 'Monthly Contribution Override' : 'Active Monthly Contribution (Live)'}
				</label>
				{#if useContribOverride}
					<MoneyInput id="ret-contrib" mode="currency" bind:value={monthlyContribOverride} />
				{:else}
					<MoneyInput id="ret-contrib" mode="currency" value={liveMonthlyContribution} disabled={true} />
				{/if}
			</div>
			<div class="field">
				<label for="ret-swr">Safe Withdrawal Rate</label>
				<MoneyInput id="ret-swr" mode="percent" bind:value={swrPct} />
			</div>
		</div>

		<div class="form-row">
			<div class="field">
				<label for="ret-return">Expected Annual Return (Nominal)</label>
				<MoneyInput id="ret-return" mode="percent" bind:value={expectedReturnPct} />
			</div>
			<div class="field">
				<label for="ret-inf">Long-Term Inflation Assumption</label>
				<MoneyInput id="ret-inf" mode="percent" bind:value={inflationPct} />
			</div>
		</div>

		<!-- Social Security Estimator -->
		<div class="sub-panel stack">
			<div class="row-between">
				<div>
					<strong style="font-size: 14px;">Social Security Claiming Strategy</strong>
					<div class="dim" style="font-size: 12px;">
						Enter estimated Full Retirement Age (67) monthly benefit — sliders scale from 70% (age 62) to 124% (age 70)
					</div>
				</div>
				<span class="badge badge-green num">Combined: {fmtMoney(totalSsMonthlyReal, true)}/mo</span>
			</div>

			<div class="grid-2">
				<div class="ss-card">
					<div class="row-between">
						<strong>Earner 1</strong>
						<span class="pos num" style="font-weight: 700;">
							{fmtMoney(ss1Scaled, true)}/mo
							<span class="dim" style="font-weight: 500;">
								({Math.round(ssClaimMultiplier(ssEarner1ClaimAge) * 100)}%)
							</span>
						</span>
					</div>
					<div class="field">
						<label for="ss1-fra">FRA (Age 67) Monthly Benefit</label>
						<MoneyInput id="ss1-fra" mode="currency" decimals={0} bind:value={ssEarner1Monthly} />
					</div>
					<div class="field">
						<div class="row-between">
							<label for="ss1-age">Claiming Age</label>
							<strong class="num">Age {ssEarner1ClaimAge}</strong>
						</div>
						<input
							id="ss1-age"
							type="range"
							min="62"
							max="70"
							step="1"
							bind:value={ssEarner1ClaimAge}
						/>
						<div class="row-between dim" style="font-size: 11px;">
							<span>62 (70%)</span>
							<span>67 (FRA 100%)</span>
							<span>70 (124%)</span>
						</div>
					</div>
				</div>

				<div class="ss-card">
					<div class="row-between">
						<strong>Earner 2</strong>
						<span class="pos num" style="font-weight: 700;">
							{fmtMoney(ss2Scaled, true)}/mo
							<span class="dim" style="font-weight: 500;">
								({Math.round(ssClaimMultiplier(ssEarner2ClaimAge) * 100)}%)
							</span>
						</span>
					</div>
					<div class="field">
						<label for="ss2-fra">FRA (Age 67) Monthly Benefit</label>
						<MoneyInput id="ss2-fra" mode="currency" decimals={0} bind:value={ssEarner2Monthly} />
					</div>
					<div class="field">
						<div class="row-between">
							<label for="ss2-age">Claiming Age</label>
							<strong class="num">Age {ssEarner2ClaimAge}</strong>
						</div>
						<input
							id="ss2-age"
							type="range"
							min="62"
							max="70"
							step="1"
							bind:value={ssEarner2ClaimAge}
						/>
						<div class="row-between dim" style="font-size: 11px;">
							<span>62 (70%)</span>
							<span>67 (FRA 100%)</span>
							<span>70 (124%)</span>
						</div>
					</div>
				</div>
			</div>
		</div>

		<!-- Real Estate Investments Editor -->
		<div class="sub-panel stack">
			<div class="row-between">
				<div>
					<strong style="font-size: 14px;">Real Estate Equity &amp; Rental Income Assumptions</strong>
					<div class="dim" style="font-size: 12px;">
						Model rental properties, land, or downsizing home equity alongside your investment portfolio
					</div>
				</div>
				<button type="button" class="btn btn-xs" onclick={addRealEstateProperty}>
					+ Add Property
				</button>
			</div>

			{#if realEstateItems.length === 0}
				<div class="dim" style="font-size: 12.5px;">
					No real estate investments modeled yet. Click <strong>+ Add Property</strong> to include rental cashflow or home equity growth.
				</div>
			{:else}
				<div class="stack" style="gap: 10px;">
					{#each realEstateItems as prop (prop.id)}
						<div class="re-row">
							<div class="field">
								<label for={`re-name-${prop.id}`}>Property Name</label>
								<input
									id={`re-name-${prop.id}`}
									type="text"
									placeholder="e.g. Boise Rental or Primary Home Equity"
									bind:value={prop.name}
								/>
							</div>
							<div class="field">
								<label for={`re-eq-${prop.id}`}>Current Equity</label>
								<MoneyInput id={`re-eq-${prop.id}`} mode="currency" decimals={0} bind:value={prop.current_equity} />
							</div>
							<div class="field">
								<label for={`re-gr-${prop.id}`}>Annual Growth</label>
								<MoneyInput id={`re-gr-${prop.id}`} mode="percent" bind:value={prop.annual_growth_pct} />
							</div>
							<div class="field">
								<label for={`re-cf-${prop.id}`}>Monthly Net Income at Ret.</label>
								<MoneyInput
									id={`re-cf-${prop.id}`}
									mode="currency"
									decimals={0}
									bind:value={prop.monthly_net_income_at_retirement}
								/>
							</div>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								title="Remove property"
								style="align-self: end; margin-bottom: 5px;"
								onclick={() => removeRealEstateProperty(prop.id)}
							>
								✕
							</button>
						</div>
					{/each}
				</div>
			{/if}
		</div>

		<div class="row" style="justify-content: flex-end;">
			<button type="submit" class="btn btn-primary" disabled={savingPlan}>
				{savingPlan ? 'Saving Plan…' : 'Save Retirement Plan'}
			</button>
		</div>
	</form>
{:else}
	<!-- ===================================================================== -->
	<!-- TAB 2: GOAL STATEMENT & AI MEMORY                                     -->
	<!-- ===================================================================== -->
	<div class="grid-2" style="align-items: start;">
		<form class="card stack" onsubmit={saveGoalRevision}>
			<div>
				<h3 class="card-title">Household Retirement Goal Statement</h3>
				<p class="card-subtitle">
					Describe the life you're retiring toward (travel, mortgage payoff, helping kids, target age). Every saved revision is preserved in AI memory so Gemini tracks how your priorities evolve.
				</p>
			</div>

			<div class="field">
				<label for="goal-text">Current Goal Statement</label>
				<textarea
					id="goal-text"
					rows="7"
					placeholder="Example: Retire debt-free by June 2044 with $8,500/month in today's purchasing power, house paid off, annual RV road trips, and Roth/Traditional tax diversification..."
					bind:value={goalStatement}
				></textarea>
			</div>

			<div class="row" style="gap: 8px;">
				<button type="submit" class="btn btn-sm" disabled={savingGoal || !goalStatement.trim()}>
					{savingGoal ? 'Saving Revision…' : 'Save Goal Revision'}
				</button>
				<button
					type="button"
					class="btn btn-primary btn-sm"
					disabled={reviewingAi}
					onclick={evaluateWithAi}
				>
					{reviewingAi ? 'Evaluating with Gemini…' : '✦ Evaluate Alignment with AI'}
				</button>
			</div>
		</form>

		<!-- Latest AI Evaluation Card -->
		<section class="card stack">
			<div class="row-between">
				<div>
					<h3 class="card-title">Latest AI Alignment Review</h3>
					<p class="card-subtitle">Evaluated against your live 401(k)/brokerage balances, paystubs, and prior goal history</p>
				</div>
				{#if latestAiReview && latestAiReview.ai_alignment_score != null}
					<span
						class="badge num"
						class:badge-green={latestAiReview.ai_alignment_score >= 80}
						class:badge-amber={latestAiReview.ai_alignment_score >= 55 && latestAiReview.ai_alignment_score < 80}
						class:badge-red={latestAiReview.ai_alignment_score < 55}
						style="font-size: 13px; padding: 4px 10px;"
					>
						Alignment: {latestAiReview.ai_alignment_score}/100
					</span>
				{/if}
			</div>

			{#if latestAiReview && (latestAiReview.ai_review_summary || latestAiReview.ai_alignment_score != null)}
				<div class="banner banner-sky">
					<p style="margin: 0; line-height: 1.55;">{latestAiReview.ai_review_summary}</p>
				</div>

				{#if Array.isArray(latestAiReview.ai_recommendations) && latestAiReview.ai_recommendations.length > 0}
					<div class="stack" style="gap: 6px;">
						<strong style="font-size: 13px;">Concrete Recommendations</strong>
						<ul class="rec-list">
							{#each latestAiReview.ai_recommendations as rec, idx (idx)}
								<li>{rec}</li>
							{/each}
						</ul>
					</div>
				{/if}
				<div class="dim" style="font-size: 11.5px;">
					Reviewed on {fmtDateTime(latestAiReview.created_at)}
				</div>
			{:else}
				<div class="empty-state">
					No AI alignment evaluation yet. Write your retirement goal on the left and click <strong>✦ Evaluate Alignment with AI</strong>.
				</div>
			{/if}
		</section>
	</div>

	<!-- Goal Revision Timeline -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Goal Revision Timeline (AI Memory)</h3>
			<p class="card-subtitle">
				Historical log of your retirement goal statements, target dates, and past AI reviews
			</p>
		</div>

		{#if goalHistory.length === 0}
			<div class="empty-state">
				No saved goal revisions yet. Click <strong>Save Goal Revision</strong> above to begin your timeline.
			</div>
		{:else}
			<div class="timeline">
				{#each goalHistory as entry (entry.id)}
					<article class="timeline-item">
						<div class="row-between">
							<div class="row" style="gap: 8px;">
								<strong style="font-size: 13px;">{fmtDateTime(entry.created_at)}</strong>
								{#if entry.target_retirement_date}
									<span class="badge badge-sky">Target: {fmtDate(entry.target_retirement_date)}</span>
								{/if}
								{#if entry.target_monthly_income_today != null}
									<span class="badge num">
										{fmtMoney(entry.target_monthly_income_today, true)}/mo (Today's $)
									</span>
								{/if}
							</div>
							{#if entry.ai_alignment_score != null}
								<span
									class="badge num"
									class:badge-green={entry.ai_alignment_score >= 80}
									class:badge-amber={entry.ai_alignment_score >= 55 && entry.ai_alignment_score < 80}
									class:badge-red={entry.ai_alignment_score < 55}
								>
									AI Score: {entry.ai_alignment_score}/100
								</span>
							{/if}
						</div>

						<p class="goal-quote">{entry.goal_statement}</p>

						{#if entry.ai_review_summary}
							<div class="past-ai-box">
								<strong style="font-size: 12px; color: var(--sky);">AI Review Summary</strong>
								<p style="margin: 4px 0 0; font-size: 12.5px; line-height: 1.5;">
									{entry.ai_review_summary}
								</p>
								{#if Array.isArray(entry.ai_recommendations) && entry.ai_recommendations.length > 0}
									<ul class="rec-list" style="margin-top: 6px; font-size: 12px;">
										{#each entry.ai_recommendations as r, rIdx (rIdx)}
											<li>{r}</li>
										{/each}
									</ul>
								{/if}
							</div>
						{/if}
					</article>
				{/each}
			</div>
		{/if}
	</section>
{/if}

<style>
	.date-chip {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 3px 10px;
		font-size: 12px;
	}

	.date-chip input[type='date'] {
		width: auto;
		background: transparent;
		border: none;
		padding: 3px 2px;
		font-size: 12.5px;
		font-weight: 600;
	}

	.segmented {
		display: inline-flex;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 3px;
		gap: 3px;
	}

	.seg-btn {
		background: transparent;
		border: none;
		color: var(--text-muted);
		font-family: var(--font-sans);
		font-size: 12.5px;
		font-weight: 600;
		padding: 6px 11px;
		border-radius: 8px;
		cursor: pointer;
	}

	.seg-btn.active {
		background: var(--emerald-bg);
		color: var(--emerald-bright);
	}

	.legend-item {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		color: var(--text-muted);
	}

	.legend-dot {
		width: 10px;
		height: 10px;
		border-radius: 999px;
	}

	.chart-readout {
		display: flex;
		flex-wrap: wrap;
		gap: 16px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 8px 12px;
		font-size: 13px;
	}

	.chart-wrap {
		width: 100%;
		overflow-x: auto;
	}

	.proj-svg {
		width: 100%;
		height: auto;
		min-height: 220px;
		display: block;
	}

	.svg-label {
		fill: var(--text-muted);
		font-size: 11px;
		font-family: var(--font-sans);
	}

	.svg-sub {
		fill: var(--text-dim);
		font-size: 10px;
		font-family: var(--font-sans);
	}

	.live-strip {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 14px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 12px 14px;
	}

	.live-strip > div {
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.sub-panel {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 14px 16px;
	}

	.ss-card {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 12px 14px;
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.ss-card input[type='range'] {
		width: 100%;
		accent-color: var(--emerald);
		cursor: pointer;
	}

	.re-row {
		display: grid;
		grid-template-columns: 1.6fr 1fr 0.8fr 1fr auto;
		gap: 10px;
		align-items: end;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 10px 12px;
	}

	.rec-list {
		margin: 0;
		padding-left: 18px;
		display: flex;
		flex-direction: column;
		gap: 5px;
		line-height: 1.45;
	}

	.timeline {
		display: flex;
		flex-direction: column;
		gap: 12px;
	}

	.timeline-item {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-left: 3px solid var(--emerald);
		border-radius: 11px;
		padding: 12px 14px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.goal-quote {
		margin: 0;
		font-size: 13.5px;
		line-height: 1.55;
		white-space: pre-wrap;
	}

	.past-ai-box {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 9px;
		padding: 9px 11px;
	}

	@media (max-width: 820px) {
		.live-strip {
			grid-template-columns: 1fr;
		}
		.re-row {
			grid-template-columns: 1fr 1fr;
		}
	}

	@media (max-width: 560px) {
		.re-row {
			grid-template-columns: 1fr;
		}
	}
</style>
