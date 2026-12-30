<script lang="ts">
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		fmtPct,
		fmtSignedMoney
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';
	import MoneyInput from '$lib/components/MoneyInput.svelte';

	// -------------------------------------------------------------------------
	// Types matching budget/api/income_taxes.py & budget/services/tax_engine.py
	// -------------------------------------------------------------------------

	type PayCadence =
		| 'weekly'
		| 'biweekly'
		| 'semi_monthly'
		| 'monthly'
		| 'quarterly'
		| 'annual'
		| 'annual_bonus';
	type BonusCadence = 'none' | 'quarterly' | 'semi_annual' | 'annual';
	type BonusMode = 'fixed' | 'percent_of_salary';

	interface BonusEstimate {
		bonus_cadence: BonusCadence;
		bonus_mode: BonusMode;
		payouts_per_year: number;
		perf_multiplier: number;
		est_tax_rate: number;
		contrib_401k_pct: number;
		annual_gross_est: number;
		gross_per_payout: number;
		est_401k_per_payout: number;
		est_taxes_per_payout: number;
		net_per_payout: number;
		est_401k_annual: number;
		est_taxes_annual: number;
		net_annual: number;
		actual_bonus_ytd: number;
		remaining_bonus_est: number;
	}

	interface IncomeSource {
		id: number;
		earner_name: string;
		source_name: string;
		employer_name: string;
		display_label?: string;
		pay_cadence: PayCadence;
		net_per_paycheck: number;
		gross_annual?: number | null;
		annual_bonus: number;
		bonus_cadence?: BonusCadence;
		bonus_mode?: BonusMode;
		bonus_fixed_amount?: number;
		bonus_target_pct?: number;
		bonus_perf_multiplier?: number;
		bonus_est_tax_rate?: number;
		bonus_contrib_401k_pct?: number;
		bonus_estimate?: BonusEstimate;
		retirement_contrib_per_paycheck: number;
		employer_match_per_paycheck: number;
		is_first_of_month: boolean;
		default_breakdown?: Record<string, unknown>;
		is_active: boolean;
		notes: string;
	}

	interface PaystubLine {
		id: number;
		paystub_id: number;
		section: 'earning' | 'pretax' | 'tax' | 'posttax' | 'employer';
		label: string;
		current_amount: number;
		ytd_amount?: number | null;
	}

	interface Paystub {
		id: number;
		income_source_id?: number | null;
		earner_name: string;
		employer_name: string;
		pay_date: string;
		period_start?: string | null;
		period_end?: string | null;
		gross_pay: number;
		pretax_deductions: number;
		federal_tax_withheld: number;
		state_tax_withheld: number;
		local_tax_withheld?: number;
		state_code: string;
		social_security_tax: number;
		medicare_tax: number;
		posttax_deductions: number;
		net_pay: number;
		trad_401k: number;
		roth_401k: number;
		employer_401k_match: number;
		hsa_employee: number;
		hsa_employer: number;
		fsa_dependent_care: number;
		health_insurance: number;
		bonus_pay: number;
		ytd_gross?: number | null;
		ytd_federal_tax?: number | null;
		ytd_state_tax?: number | null;
		matched_transaction_id?: number | null;
		matched_transaction?: {
			id: number;
			posted_date?: string | null;
			amount?: number | null;
			merchant_name: string;
			description: string;
			account_name: string;
		} | null;
		is_estimated: boolean;
		source: string;
		notes: string;
		lines: PaystubLine[];
	}

	interface IrsLimitTracker {
		key: string;
		label: string;
		ytd: number;
		projected_annual: number;
		cap: number;
		remaining: number;
		pct: number;
		projected_pct: number;
	}

	interface AnnualDistribution {
		key: string;
		label: string;
		category: 'tax' | 'contribution' | 'custom';
		ytd_amount: number;
		projected_amount: number;
		target_amount: number | null;
		remaining_amount: number | null;
		projected_variance: number | null;
		target_label: string;
		subtitle?: string | null;
		ytd_pct: number | null;
		projected_pct: number | null;
		employer_amount?: number;
		employer_projected_amount?: number;
		section?: string;
		line_count?: number;
	}

	interface IncomeSummaryResponse {
		year: number;
		income_sources: IncomeSource[];
		paystubs: Paystub[];
		ytd_summary: {
			gross: number;
			pretax: number;
			federal_tax: number;
			state_tax: number;
			local_tax?: number;
			social_security: number;
			medicare: number;
			posttax: number;
			net_pay: number;
			trad_401k: number;
			roth_401k: number;
			employer_401k_match: number;
			hsa_employee: number;
			hsa_employer: number;
			fsa_dependent_care: number;
			health_insurance: number;
			bonus_pay: number;
			paystub_count: number;
			state_tax_by_state: Record<string, number>;
		};
		irs_limits: IrsLimitTracker[];
		annual_distributions: AnnualDistribution[];
		projected_annual: {
			gross: number;
			pretax: number;
			federal_tax: number;
			state_tax: number;
			local_tax?: number;
			social_security: number;
			medicare: number;
			posttax: number;
			net_pay: number;
			trad_401k: number;
			roth_401k: number;
			employer_401k_match: number;
			hsa_employee: number;
			hsa_employer: number;
			fsa_dependent_care: number;
			health_insurance: number;
			bonus_pay: number;
			w2_taxable_wages: number;
			remaining_pay_periods: number;
			state_tax_by_state: Record<string, number>;
		};
	}

	interface DependentEntry {
		name: string;
		birth_year: number;
		is_other_dependent?: boolean;
	}

	interface StateResidencyEntry {
		state: string;
		start_date: string;
		end_date: string;
		income_share: number;
	}

	interface TaxProfile {
		tax_year: number;
		filing_status: 'mfj' | 'single' | 'hoh' | 'mfs';
		dependents: DependentEntry[];
		state_residency: StateResidencyEntry[];
		overrides: Record<string, unknown>;
		notes: string;
	}

	interface TaxBracketRow {
		rate: number;
		rate_pct: number;
		lower: number;
		upper: number | null;
		taxable_in_bracket: number;
		tax: number;
	}

	interface StateWorksheet {
		state: string;
		state_name: string;
		form_name: string;
		is_part_year: boolean;
		start_date: string;
		end_date: string;
		income_share: number;
		flat_rate: number;
		gross_agi: number;
		allocated_agi: number;
		standard_or_itemized_deduction: number;
		state_529_contribution: number;
		state_529_deduction: number;
		other_state_deductions: number;
		total_state_deductions: number;
		taxable_income: number;
		gross_tax: number;
		credits_breakdown: Record<string, number>;
		total_credits: number;
		net_tax: number;
		state_withheld: number;
		state_refund_or_owed: number;
		effective_rate: number;
	}

	interface TaxDocument {
		id: number;
		tax_year: number;
		form_type: string;
		issuer_name: string;
		recipient_name: string;
		state_code: string;
		extracted_fields: Record<string, unknown>;
		source: string;
		notes: string;
	}

	interface TaxAdjustment {
		id: number;
		tax_year: number;
		title: string;
		description: string;
		adjustment_type: string;
		amount: number;
		state_code: string;
		estimated_federal_savings: number;
		estimated_state_savings: number;
		is_applied: boolean;
		source: string;
	}

	interface DetectedLedgerBucket {
		bucket: string;
		label: string;
		suggested_adjustment_type: string;
		total_amount: number;
		tx_count: number;
		transactions: Array<{
			id: number;
			posted_date: string;
			merchant_name: string;
			description: string;
			category_name: string;
			amount: number;
		}>;
	}

	interface TaxEstimateResponse {
		year: number;
		profile: TaxProfile;
		estimate: {
			tax_year: number;
			rules_year: number;
			filing_status: string;
			qualifying_children_under_17: number;
			qualifying_children_under_13: number;
			other_dependents: number;
			total_dependents: number;
			federal: {
				line_1a_wages: number;
				line_2b_taxable_interest: number;
				line_3a_qualified_dividends: number;
				line_3b_ordinary_dividends: number;
				line_7_cap_gains: number;
				line_8_other_income: number;
				line_9_total_income: number;
				line_10_adjustments: number;
				adjustments_breakdown: {
					hsa_deduction: number;
					student_loan_interest: number;
					other_above_the_line: number;
				};
				line_11_agi: number;
				standard_deduction: number;
				itemized_deduction: number;
				deduction_winner: 'standard' | 'itemized';
				itemized_breakdown: {
					mortgage_interest: number;
					salt_raw: number;
					salt_cap: number;
					salt_capped: number;
					charitable: number;
					medical_raw: number;
					medical_deductible: number;
					other_itemized: number;
				};
				line_12_deduction: number;
				line_15_taxable_income: number;
				ordinary_tax: number;
				ltcg_tax: number;
				line_16_tax: number;
				bracket_breakdown: TaxBracketRow[];
				marginal_rate: number;
				effective_rate: number;
				child_tax_credit: number;
				dependent_care_credit_2441: number;
				other_credits: number;
				total_credits: number;
				line_24_total_tax: number;
				line_25_withheld: number;
				federal_refund_or_owed: number;
			};
			states: StateWorksheet[];
			combined: {
				total_federal_tax: number;
				total_state_tax: number;
				total_tax: number;
				total_withheld: number;
				total_state_withheld: number;
				state_refund_or_owed: number;
				combined_refund_or_owed: number;
				combined_effective_rate: number;
			};
			w4_tuner: {
				federal_gap: number;
				remaining_pay_periods: number;
				recommended_step4c_extra_per_paycheck: number;
				recommended_step3_credit_adjustment: number;
				status: 'on_target' | 'under_withheld' | 'over_withheld';
				guidance: string;
			};
			baseline: {
				federal_total_tax: number;
				federal_refund_or_owed: number;
				state_total_tax: number;
				state_refund_or_owed: number;
				combined_total_tax: number;
				combined_refund_or_owed: number;
			};
			strategy_impact: {
				federal_savings: number;
				state_savings: number;
				total_savings: number;
				applied_count: number;
				applied_titles: string[];
			};
		};
		data_sources: {
			using_w2_documents: boolean;
			paystub_count: number;
			remaining_pay_periods: number;
			debt_reconciliation_mortgage_interest: number;
			debt_reconciliation_student_loan_interest: number;
		};
		documents: TaxDocument[];
		adjustments: TaxAdjustment[];
		detected_ledger_items: DetectedLedgerBucket[];
		disclaimer: string;
	}

	type MainTab = 'income' | 'taxes';
	type TaxSubTab = 'form1040' | 'states' | 'forms' | 'ledger';

	const YEARS = [2025, 2026, 2027];
	const nowYear = new Date().getFullYear();
	const defaultYear = YEARS.includes(nowYear) ? nowYear : 2026;

	// Navigation & Year state
	let activeTab = $state<MainTab>('income');
	let selectedYear = $state<number>(defaultYear);
	let taxSubTab = $state<TaxSubTab>('form1040');
	let lastAppliedSearch = '';

	// Tab 1: Income & Paystubs state
	let incomeData = $state<IncomeSummaryResponse | null>(null);
	let loadingIncome = $state(true);
	let incomeError = $state('');
	let expandedPaystubs = $state<Record<number, boolean>>({});
	let deletingStubId = $state<number | null>(null);

	// Manual Paystub Modal state
	let showPaystubModal = $state(false);
	let savingStub = $state(false);
	let psSourceId = $state('');
	let psEarner = $state('');
	let psEmployer = $state('');
	let psDate = $state(new Date().toISOString().slice(0, 10));
	let psStateCode = $state('ID');
	let psGross = $state(0);
	let psTrad401k = $state(0);
	let psRoth401k = $state(0);
	let psEmployerMatch = $state(0);
	let psHsaEmployee = $state(0);
	let psHsaEmployer = $state(0);
	let psFsaDepCare = $state(0);
	let psHealthIns = $state(0);
	let psFedTax = $state(0);
	let psStateTax = $state(0);
	let psLocalTax = $state(0);
	let psSsTax = $state(0);
	let psMedTax = $state(0);
	let psNetPay = $state(0);
	let psNotes = $state('');

	// Income Source Modal (Create / Edit) state
	let showSourceModal = $state(false);
	let editingSourceId = $state<number | null>(null);
	let savingSource = $state(false);
	let srcEarner = $state('');
	let srcEmployer = $state('');
	let srcCadence = $state<PayCadence>('semi_monthly');
	let srcNetPerCheck = $state(0);
	let srcGrossAnnual = $state(0);
	let srcRetPerCheck = $state(0);
	let srcMatchPerCheck = $state(0);
	let srcFirstOfMonth = $state(true);
	let srcBonusCadence = $state<BonusCadence>('none');
	let srcBonusMode = $state<BonusMode>('fixed');
	let srcBonusFixedAmount = $state(0);
	let srcBonusTargetPct = $state(10);
	let srcBonusPerfPct = $state(100);
	let srcBonusTaxRatePct = $state(30);
	let srcBonus401kPct = $state(0);
	let srcNotes = $state('');

	// Live inline performance slider state per source card
	let perfSliderDraft = $state<Record<number, number>>({});
	let savingPerfSourceId = $state<number | null>(null);

	// Tab 2: Tax Estimator state
	let taxData = $state<TaxEstimateResponse | null>(null);
	let loadingTaxes = $state(false);
	let taxError = $state('');
	let runningAiAudit = $state(false);
	let togglingAdjId = $state<number | null>(null);
	let deletingAdjId = $state<number | null>(null);
	let deletingTaxDocId = $state<number | null>(null);

	// Edit Profile & Multi-State Modal state
	let showProfileModal = $state(false);
	let savingProfile = $state(false);
	let profFilingStatus = $state<TaxProfile['filing_status']>('mfj');
	let profDependents = $state<DependentEntry[]>([]);
	let profResidencies = $state<
		Array<{ state: string; start_date: string; end_date: string; sharePct: number }>
	>([]);
	let profNotes = $state('');
	let profOverrideWages = $state('');
	let profOverrideFedWithheld = $state('');
	let profOverrideMortgageInt = $state('');
	let profOverridePropTax = $state('');
	let profOverrideCharitable = $state('');
	let profOverrideDepCare = $state('');
	let profOverrideId529 = $state('');
	let profOverrideUt529 = $state('');
	let profForceDeduction = $state('');

	// Add Tax Form Modal state
	let showTaxDocModal = $state(false);
	let savingTaxDoc = $state(false);
	let tdFormType = $state('W-2');
	let tdIssuer = $state('');
	let tdRecipient = $state('');
	let tdStateCode = $state('ID');
	let tdNotes = $state('');
	let tdField1 = $state(0);
	let tdField2 = $state(0);
	let tdField3 = $state(0);
	let tdField4 = $state(0);

	// Add Custom Adjustment Modal state
	let showAdjModal = $state(false);
	let savingAdj = $state(false);
	let adjTitle = $state('');
	let adjType = $state('pretax_401k');
	let adjAmount = $state(0);
	let adjStateCode = $state('');
	let adjDescription = $state('');
	let adjApplyNow = $state(true);

	const CADENCE_LABELS: Record<PayCadence, string> = {
		weekly: 'Weekly (52/yr)',
		biweekly: 'Bi-Weekly (26/yr)',
		semi_monthly: 'Semi-Monthly (24/yr)',
		monthly: 'Monthly (12/yr)',
		quarterly: 'Quarterly (4/yr)',
		annual: 'Annual (1/yr)',
		annual_bonus: 'Annual Bonus'
	};

	const BONUS_CADENCE_LABELS: Record<BonusCadence, string> = {
		none: 'None',
		quarterly: 'Quarterly',
		semi_annual: 'Semi-Annual',
		annual: 'Annual'
	};

	const BONUS_CADENCE_PAYOUTS: Record<BonusCadence, number> = {
		none: 0,
		quarterly: 4,
		semi_annual: 2,
		annual: 1
	};

	const BONUS_UNIT_SUFFIX: Record<BonusCadence, string> = {
		none: '/yr',
		quarterly: '/qtr',
		semi_annual: '/semi-annual',
		annual: '/yr'
	};

	const ADJUSTMENT_TYPES = [
		{ value: 'pretax_401k', label: 'Pre-Tax 401(k) Contribution' },
		{ value: 'hsa_contrib', label: 'HSA Contribution' },
		{ value: 'state_529', label: '529 College Savings (IDeal / my529)' },
		{ value: 'dependent_care_2441', label: 'Dependent Care Expenses (Form 2441)' },
		{ value: 'charitable', label: 'Charitable Donation (Schedule A)' },
		{ value: 'mortgage_interest', label: 'Mortgage Interest (Schedule A)' },
		{ value: 'student_loan_interest', label: 'Student Loan Interest (Sched 1)' },
		{ value: 'other_deduction', label: 'Other Deduction' },
		{ value: 'other_credit', label: 'Other Tax Credit' },
		{ value: 'w4_extra_withholding', label: 'Extra W-4 Withholding' }
	];

	const TAX_FORM_TYPES = [
		'W-2',
		'1099-INT',
		'1099-DIV',
		'1099-B',
		'1099-NEC',
		'1099-MISC',
		'1098',
		'1098-E',
		'1098-T',
		'5498-SA',
		'other'
	];

	// -------------------------------------------------------------------------
	// Data loaders
	// -------------------------------------------------------------------------

	async function loadIncome() {
		loadingIncome = true;
		incomeError = '';
		try {
			incomeData = await apiFetch<IncomeSummaryResponse>(
				`/api/income/summary?year=${selectedYear}`
			);
		} catch (err) {
			incomeError = err instanceof ApiError ? err.detail : 'Failed to load income summary.';
		} finally {
			loadingIncome = false;
		}
	}

	async function loadTaxes() {
		loadingTaxes = true;
		taxError = '';
		try {
			taxData = await apiFetch<TaxEstimateResponse>(`/api/taxes/estimate?year=${selectedYear}`);
		} catch (err) {
			taxError = err instanceof ApiError ? err.detail : 'Failed to load tax estimate.';
		} finally {
			loadingTaxes = false;
		}
	}

	function switchTab(next: MainTab) {
		activeTab = next;
		const params = new URLSearchParams($page.url.searchParams);
		if (next === 'taxes') {
			params.set('tab', 'taxes');
		} else {
			params.delete('tab');
		}
		const qs = params.toString();
		const target = qs ? `/income-taxes?${qs}` : '/income-taxes';
		lastAppliedSearch = qs ? `?${qs}` : '';
		void goto(target, { replaceState: true, noScroll: true });
	}

	// Sync URL query params (?tab=taxes, optional ?year=2027)
	$effect(() => {
		const qs = $page.url.search;
		if (qs !== lastAppliedSearch) {
			lastAppliedSearch = qs;
			const sp = $page.url.searchParams;
			const tabParam = sp.get('tab');
			if (tabParam === 'taxes') {
				activeTab = 'taxes';
			} else if (tabParam === 'income') {
				activeTab = 'income';
			}
			const yrParam = Number(sp.get('year'));
			if (YEARS.includes(yrParam)) {
				selectedYear = yrParam;
			}
		}
	});

	// Reload on year or global dataVersion changes
	$effect(() => {
		const _y = selectedYear;
		const _v = appState.dataVersion;
		void _y;
		void _v;
		void loadIncome();
		void loadTaxes();
	});

	// -------------------------------------------------------------------------
	// Tab 1: Income Source, Bonus Forecast & Paystub CRUD
	// -------------------------------------------------------------------------

	function sourceDisplayLabel(src: Pick<IncomeSource, 'earner_name' | 'employer_name' | 'display_label'>): string {
		if (src.display_label && src.display_label.trim()) return src.display_label.trim();
		const earner = (src.earner_name || '').trim();
		const employer = (src.employer_name || '').trim();
		return employer ? `${earner} @ ${employer}` : earner;
	}

	function formatPerfDelta(pct: number): string {
		const rounded = Math.round(pct);
		if (rounded === 100) return 'Target';
		const diff = rounded - 100;
		return diff > 0 ? `+${diff}%` : `${diff}%`;
	}

	function round2(n: number): number {
		return Math.round((Number.isFinite(n) ? n : 0) * 100) / 100;
	}

	function computeBonusForecast(params: {
		bonus_cadence: BonusCadence;
		bonus_mode: BonusMode;
		gross_annual: number;
		bonus_fixed_amount: number;
		bonus_target_pct: number;
		perf_multiplier: number;
		tax_rate_decimal: number;
		contrib_401k_pct: number;
		fallback_annual_bonus?: number;
		actual_bonus_ytd?: number;
	}): BonusEstimate {
		const cadence = params.bonus_cadence;
		const mode = params.bonus_mode;
		const payouts = BONUS_CADENCE_PAYOUTS[cadence] ?? 0;
		const grossAnnual = Math.max(0, Number(params.gross_annual || 0));
		const fixedAmt = Math.max(0, Number(params.bonus_fixed_amount || 0));
		const targetPct = Math.max(0, Number(params.bonus_target_pct || 0));
		const perfMult = Math.max(0, Math.min(2, Number(params.perf_multiplier ?? 1)));
		let taxRate = Math.max(0, Number(params.tax_rate_decimal ?? 0.3));
		if (taxRate > 1) taxRate = taxRate / 100;
		taxRate = Math.min(1, taxRate);
		const contrib401kPct = Math.max(0, Math.min(100, Number(params.contrib_401k_pct || 0)));
		const actualYtd = round2(Math.max(0, Number(params.actual_bonus_ytd || 0)));

		if (cadence === 'none') {
			const annualGross = round2(Math.max(0, Number(params.fallback_annual_bonus || 0)));
			const est401kAnnual = round2(annualGross * (contrib401kPct / 100));
			const estTaxesAnnual = round2(Math.max(0, annualGross - est401kAnnual) * taxRate);
			const netAnnual = round2(Math.max(0, annualGross - est401kAnnual - estTaxesAnnual));
			return {
				bonus_cadence: cadence,
				bonus_mode: mode,
				payouts_per_year: 0,
				perf_multiplier: perfMult,
				est_tax_rate: taxRate,
				contrib_401k_pct: contrib401kPct,
				annual_gross_est: annualGross,
				gross_per_payout: 0,
				est_401k_per_payout: 0,
				est_taxes_per_payout: 0,
				net_per_payout: 0,
				est_401k_annual: est401kAnnual,
				est_taxes_annual: estTaxesAnnual,
				net_annual: netAnnual,
				actual_bonus_ytd: actualYtd,
				remaining_bonus_est: round2(Math.max(0, annualGross - actualYtd))
			};
		}

		const annualGross =
			mode === 'percent_of_salary'
				? round2(grossAnnual * (targetPct / 100) * perfMult)
				: round2(fixedAmt * payouts * perfMult);
		const grossPerPayout = payouts > 0 ? round2(annualGross / payouts) : 0;
		const est401kPerPayout = round2(grossPerPayout * (contrib401kPct / 100));
		const estTaxesPerPayout = round2(Math.max(0, grossPerPayout - est401kPerPayout) * taxRate);
		const netPerPayout = round2(Math.max(0, grossPerPayout - est401kPerPayout - estTaxesPerPayout));
		const est401kAnnual = round2(est401kPerPayout * payouts);
		const estTaxesAnnual = round2(estTaxesPerPayout * payouts);
		const netAnnual = round2(netPerPayout * payouts);

		return {
			bonus_cadence: cadence,
			bonus_mode: mode,
			payouts_per_year: payouts,
			perf_multiplier: perfMult,
			est_tax_rate: taxRate,
			contrib_401k_pct: contrib401kPct,
			annual_gross_est: annualGross,
			gross_per_payout: grossPerPayout,
			est_401k_per_payout: est401kPerPayout,
			est_taxes_per_payout: estTaxesPerPayout,
			net_per_payout: netPerPayout,
			est_401k_annual: est401kAnnual,
			est_taxes_annual: estTaxesAnnual,
			net_annual: netAnnual,
			actual_bonus_ytd: actualYtd,
			remaining_bonus_est: round2(Math.max(0, annualGross - actualYtd))
		};
	}

	function getSourcePerfPct(src: IncomeSource): number {
		if (perfSliderDraft[src.id] !== undefined) return perfSliderDraft[src.id];
		const raw = Number(src.bonus_perf_multiplier ?? src.bonus_estimate?.perf_multiplier ?? 1);
		return Math.max(0, Math.min(200, Math.round(raw * 100)));
	}

	function getLiveSourceBonusEstimate(src: IncomeSource): BonusEstimate {
		const draftPct = perfSliderDraft[src.id];
		if (draftPct === undefined && src.bonus_estimate) {
			return src.bonus_estimate;
		}
		const cadence = (src.bonus_cadence || src.bonus_estimate?.bonus_cadence || 'none') as BonusCadence;
		const mode = (src.bonus_mode || src.bonus_estimate?.bonus_mode || 'fixed') as BonusMode;
		return computeBonusForecast({
			bonus_cadence: cadence,
			bonus_mode: mode,
			gross_annual: Number(src.gross_annual || 0),
			bonus_fixed_amount: Number(src.bonus_fixed_amount || 0),
			bonus_target_pct: Number(src.bonus_target_pct || 0),
			perf_multiplier: (draftPct ?? Math.round(Number(src.bonus_perf_multiplier ?? 1) * 100)) / 100,
			tax_rate_decimal: Number(src.bonus_est_tax_rate ?? src.bonus_estimate?.est_tax_rate ?? 0.3),
			contrib_401k_pct: Number(src.bonus_contrib_401k_pct ?? src.bonus_estimate?.contrib_401k_pct ?? 0),
			fallback_annual_bonus: Number(src.annual_bonus || 0),
			actual_bonus_ytd: Number(src.bonus_estimate?.actual_bonus_ytd || 0)
		});
	}

	function handlePerfSliderInput(srcId: number, pct: number) {
		perfSliderDraft = { ...perfSliderDraft, [srcId]: pct };
	}

	async function commitSourcePerfMultiplier(src: IncomeSource, pct: number) {
		const mult = round2(Math.max(0, Math.min(2, pct / 100)));
		savingPerfSourceId = src.id;
		try {
			await apiFetch(`/api/income/sources/${src.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ bonus_perf_multiplier: mult })
			});
			const nextDraft = { ...perfSliderDraft };
			delete nextDraft[src.id];
			perfSliderDraft = nextDraft;
			appState.notify(`${sourceDisplayLabel(src)} performance set to ${Math.round(pct)}%`);
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to update bonus performance multiplier',
				'err'
			);
		} finally {
			savingPerfSourceId = null;
		}
	}

	let srcComputedLabel = $derived.by(() => {
		const earner = srcEarner.trim();
		const employer = srcEmployer.trim();
		if (!earner && !employer) return '';
		return employer ? `${earner} @ ${employer}` : earner;
	});

	let modalBonusPreview = $derived.by(() =>
		computeBonusForecast({
			bonus_cadence: srcBonusCadence,
			bonus_mode: srcBonusMode,
			gross_annual: srcGrossAnnual,
			bonus_fixed_amount: srcBonusFixedAmount,
			bonus_target_pct: srcBonusTargetPct,
			perf_multiplier: srcBonusPerfPct / 100,
			tax_rate_decimal: srcBonusTaxRatePct / 100,
			contrib_401k_pct: srcBonus401kPct
		})
	);

	function openCreateSourceModal() {
		editingSourceId = null;
		srcEarner = '';
		srcEmployer = '';
		srcCadence = 'semi_monthly';
		srcNetPerCheck = 0;
		srcGrossAnnual = 0;
		srcRetPerCheck = 0;
		srcMatchPerCheck = 0;
		srcFirstOfMonth = true;
		srcBonusCadence = 'none';
		srcBonusMode = 'fixed';
		srcBonusFixedAmount = 0;
		srcBonusTargetPct = 10;
		srcBonusPerfPct = 100;
		srcBonusTaxRatePct = 30;
		srcBonus401kPct = 0;
		srcNotes = '';
		showSourceModal = true;
	}

	function openEditSourceModal(src: IncomeSource) {
		editingSourceId = src.id;
		srcEarner = src.earner_name;
		srcEmployer = src.employer_name || '';
		srcCadence = src.pay_cadence;
		srcNetPerCheck = Number(src.net_per_paycheck || 0);
		srcGrossAnnual = Number(src.gross_annual || 0);
		srcRetPerCheck = Number(src.retirement_contrib_per_paycheck || 0);
		srcMatchPerCheck = Number(src.employer_match_per_paycheck || 0);
		srcFirstOfMonth = Boolean(src.is_first_of_month);

		const rawBonusCadence = (src.bonus_cadence || 'none') as BonusCadence;
		if (rawBonusCadence === 'none' && Number(src.annual_bonus || 0) > 0) {
			srcBonusCadence = 'annual';
			srcBonusMode = 'fixed';
			srcBonusFixedAmount = Number(src.annual_bonus || 0);
			srcBonusTargetPct = 10;
		} else {
			srcBonusCadence = rawBonusCadence;
			srcBonusMode = (src.bonus_mode || 'fixed') as BonusMode;
			srcBonusFixedAmount = Number(src.bonus_fixed_amount || 0);
			srcBonusTargetPct = Number(src.bonus_target_pct || 0);
		}
		srcBonusPerfPct = Math.max(
			0,
			Math.min(200, Math.round(Number(src.bonus_perf_multiplier ?? 1) * 100))
		);
		const rawTaxRate = Number(src.bonus_est_tax_rate ?? 0.3);
		srcBonusTaxRatePct = round2(rawTaxRate <= 1 ? rawTaxRate * 100 : rawTaxRate);
		srcBonus401kPct = round2(Number(src.bonus_contrib_401k_pct ?? 0));
		srcNotes = src.notes || '';
		showSourceModal = true;
	}

	async function saveIncomeSource(e: SubmitEvent) {
		e.preventDefault();
		savingSource = true;
		try {
			const earnerClean = srcEarner.trim();
			const employerClean = srcEmployer.trim();
			const autoLabel = employerClean ? `${earnerClean} @ ${employerClean}` : earnerClean;
			const payload = {
				earner_name: earnerClean,
				source_name: autoLabel,
				employer_name: employerClean,
				pay_cadence: srcCadence,
				net_per_paycheck: srcNetPerCheck,
				gross_annual: srcGrossAnnual > 0 ? srcGrossAnnual : null,
				annual_bonus: srcBonusCadence === 'none' ? 0 : modalBonusPreview.annual_gross_est,
				bonus_cadence: srcBonusCadence,
				bonus_mode: srcBonusMode,
				bonus_fixed_amount: srcBonusCadence !== 'none' && srcBonusMode === 'fixed' ? srcBonusFixedAmount : 0,
				bonus_target_pct:
					srcBonusCadence !== 'none' && srcBonusMode === 'percent_of_salary' ? srcBonusTargetPct : 0,
				bonus_perf_multiplier: round2(srcBonusPerfPct / 100),
				bonus_est_tax_rate: Number((Math.min(100, Math.max(0, srcBonusTaxRatePct)) / 100).toFixed(4)),
				bonus_contrib_401k_pct: round2(Math.min(99.99, Math.max(0, srcBonus401kPct))),
				retirement_contrib_per_paycheck: srcRetPerCheck,
				employer_match_per_paycheck: srcMatchPerCheck,
				is_first_of_month: srcFirstOfMonth,
				notes: srcNotes.trim()
			};
			if (editingSourceId !== null) {
				await apiFetch(`/api/income/sources/${editingSourceId}`, {
					method: 'PATCH',
					body: JSON.stringify(payload)
				});
				appState.notify('Income source updated');
			} else {
				await apiFetch('/api/income/sources', {
					method: 'POST',
					body: JSON.stringify(payload)
				});
				appState.notify('Income source added');
			}
			showSourceModal = false;
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save income source', 'err');
		} finally {
			savingSource = false;
		}
	}

	async function deleteIncomeSource(id: number) {
		try {
			await apiFetch(`/api/income/sources/${id}`, { method: 'DELETE' });
			appState.notify('Income source removed');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove income source', 'err');
		}
	}

	function openManualPaystubModal() {
		psSourceId = '';
		psEarner = incomeData?.income_sources[0]?.earner_name ?? '';
		psEmployer = incomeData?.income_sources[0]?.employer_name ?? '';
		const today = new Date();
		const iso =
			today.getFullYear() === selectedYear
				? today.toISOString().slice(0, 10)
				: `${selectedYear}-01-15`;
		psDate = iso;
		psStateCode = 'ID';
		psGross = 0;
		psTrad401k = 0;
		psRoth401k = 0;
		psEmployerMatch = 0;
		psHsaEmployee = 0;
		psHsaEmployer = 0;
		psFsaDepCare = 0;
		psHealthIns = 0;
		psFedTax = 0;
		psStateTax = 0;
		psLocalTax = 0;
		psSsTax = 0;
		psMedTax = 0;
		psNetPay = 0;
		psNotes = '';
		showPaystubModal = true;
	}

	function applySourceDefaultsToPaystub(sourceIdStr: string) {
		psSourceId = sourceIdStr;
		const src = incomeData?.income_sources.find((s) => String(s.id) === sourceIdStr);
		if (!src) return;
		psEarner = src.earner_name;
		psEmployer = src.employer_name || '';
		const bd = (src.default_breakdown ?? {}) as Record<string, unknown>;
		if (bd.gross_pay != null) psGross = Number(bd.gross_pay) || 0;
		if (bd.trad_401k != null) psTrad401k = Number(bd.trad_401k) || 0;
		else if (src.retirement_contrib_per_paycheck) psTrad401k = Number(src.retirement_contrib_per_paycheck);
		if (bd.roth_401k != null) psRoth401k = Number(bd.roth_401k) || 0;
		if (bd.employer_401k_match != null) psEmployerMatch = Number(bd.employer_401k_match) || 0;
		else if (src.employer_match_per_paycheck) psEmployerMatch = Number(src.employer_match_per_paycheck);
		if (bd.hsa_employee != null) psHsaEmployee = Number(bd.hsa_employee) || 0;
		if (bd.hsa_employer != null) psHsaEmployer = Number(bd.hsa_employer) || 0;
		if (bd.fsa_dependent_care != null) psFsaDepCare = Number(bd.fsa_dependent_care) || 0;
		if (bd.health_insurance != null) psHealthIns = Number(bd.health_insurance) || 0;
		if (bd.federal_tax_withheld != null) psFedTax = Number(bd.federal_tax_withheld) || 0;
		if (bd.state_tax_withheld != null) psStateTax = Number(bd.state_tax_withheld) || 0;
		if (bd.local_tax_withheld != null) psLocalTax = Number(bd.local_tax_withheld) || 0;
		if (bd.state_code) psStateCode = String(bd.state_code);
		if (bd.social_security_tax != null) psSsTax = Number(bd.social_security_tax) || 0;
		if (bd.medicare_tax != null) psMedTax = Number(bd.medicare_tax) || 0;
		if (bd.net_pay != null) psNetPay = Number(bd.net_pay) || 0;
		else if (src.net_per_paycheck) psNetPay = Number(src.net_per_paycheck);
	}

	function autoCalcPaystubNet() {
		const pretax = psTrad401k + psHsaEmployee + psFsaDepCare + psHealthIns;
		const taxes = psFedTax + psStateTax + psLocalTax + psSsTax + psMedTax;
		const posttax = psRoth401k;
		psNetPay = Math.max(0, Number((psGross - pretax - taxes - posttax).toFixed(2)));
	}

	async function saveManualPaystub(e: SubmitEvent) {
		e.preventDefault();
		savingStub = true;
		try {
			const pretax = Number((psTrad401k + psHsaEmployee + psFsaDepCare + psHealthIns).toFixed(2));
			const posttax = Number(psRoth401k.toFixed(2));
			await apiFetch('/api/income/paystubs', {
				method: 'POST',
				body: JSON.stringify({
					income_source_id: psSourceId ? Number(psSourceId) : null,
					earner_name: psEarner.trim(),
					employer_name: psEmployer.trim(),
					pay_date: psDate,
					gross_pay: psGross,
					pretax_deductions: pretax,
					federal_tax_withheld: psFedTax,
					state_tax_withheld: psStateTax,
					local_tax_withheld: psLocalTax,
					state_code: psStateCode.trim().toUpperCase() || 'ID',
					social_security_tax: psSsTax,
					medicare_tax: psMedTax,
					posttax_deductions: posttax,
					net_pay: psNetPay,
					trad_401k: psTrad401k,
					roth_401k: psRoth401k,
					employer_401k_match: psEmployerMatch,
					hsa_employee: psHsaEmployee,
					hsa_employer: psHsaEmployer,
					fsa_dependent_care: psFsaDepCare,
					health_insurance: psHealthIns,
					source: 'manual',
					notes: psNotes.trim()
				})
			});
			showPaystubModal = false;
			appState.notify('Paystub recorded and checked for bank match');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save paystub', 'err');
		} finally {
			savingStub = false;
		}
	}

	async function deletePaystub(id: number) {
		deletingStubId = id;
		try {
			await apiFetch(`/api/income/paystubs/${id}`, { method: 'DELETE' });
			appState.notify('Paystub deleted');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete paystub', 'err');
		} finally {
			deletingStubId = null;
		}
	}

	function togglePaystubExpand(id: number) {
		expandedPaystubs = { ...expandedPaystubs, [id]: !expandedPaystubs[id] };
	}

	// -------------------------------------------------------------------------
	// Tab 2: Tax Profile, Forms, Adjustments, AI Audit
	// -------------------------------------------------------------------------

	function openProfileModal() {
		const prof = taxData?.profile;
		profFilingStatus = prof?.filing_status ?? 'mfj';
		profDependents = (prof?.dependents ?? []).map((d) => ({
			name: d.name || 'Child',
			birth_year: Number(d.birth_year || 2021),
			is_other_dependent: Boolean(d.is_other_dependent)
		}));
		profResidencies = (prof?.state_residency ?? []).map((r) => ({
			state: r.state || 'ID',
			start_date: r.start_date || `${selectedYear}-01-01`,
			end_date: r.end_date || `${selectedYear}-12-31`,
			sharePct: Math.round(Number(r.income_share ?? 1) * 100)
		}));
		if (profResidencies.length === 0) {
			profResidencies = [
				{
					state: 'ID',
					start_date: `${selectedYear}-01-01`,
					end_date: `${selectedYear}-12-31`,
					sharePct: 100
				}
			];
		}
		profNotes = prof?.notes ?? '';
		const ov = (prof?.overrides ?? {}) as Record<string, unknown>;
		profOverrideWages = ov.wages != null ? String(ov.wages) : '';
		profOverrideFedWithheld = ov.federal_withheld != null ? String(ov.federal_withheld) : '';
		profOverrideMortgageInt = ov.mortgage_interest != null ? String(ov.mortgage_interest) : '';
		profOverridePropTax = ov.property_taxes != null ? String(ov.property_taxes) : '';
		profOverrideCharitable = ov.charitable != null ? String(ov.charitable) : '';
		profOverrideDepCare = ov.dependent_care_expenses != null ? String(ov.dependent_care_expenses) : '';
		profOverrideId529 = ov.idaho_529_contrib != null ? String(ov.idaho_529_contrib) : '';
		profOverrideUt529 = ov.utah_529_contrib != null ? String(ov.utah_529_contrib) : '';
		profForceDeduction = ov.force_deduction_method ? String(ov.force_deduction_method) : '';
		showProfileModal = true;
	}

	function apply2027MovePreset() {
		const yr = selectedYear;
		profResidencies = [
			{
				state: 'ID',
				start_date: `${yr}-01-01`,
				end_date: `${yr}-06-30`,
				sharePct: 50
			},
			{
				state: 'UT',
				start_date: `${yr}-07-01`,
				end_date: `${yr}-12-31`,
				sharePct: 50
			}
		];
	}

	function applyFullYearStatePreset(st: 'ID' | 'UT') {
		profResidencies = [
			{
				state: st,
				start_date: `${selectedYear}-01-01`,
				end_date: `${selectedYear}-12-31`,
				sharePct: 100
			}
		];
	}

	async function saveProfile(e: SubmitEvent) {
		e.preventDefault();
		savingProfile = true;
		try {
			const overrides: Record<string, unknown> = {};
			const optNum = (s: string, key: string) => {
				if (s.trim() !== '') {
					const n = Number(s);
					if (Number.isFinite(n)) overrides[key] = n;
				}
			};
			optNum(profOverrideWages, 'wages');
			optNum(profOverrideFedWithheld, 'federal_withheld');
			optNum(profOverrideMortgageInt, 'mortgage_interest');
			optNum(profOverridePropTax, 'property_taxes');
			optNum(profOverrideCharitable, 'charitable');
			optNum(profOverrideDepCare, 'dependent_care_expenses');
			optNum(profOverrideId529, 'idaho_529_contrib');
			optNum(profOverrideUt529, 'utah_529_contrib');
			if (profForceDeduction) overrides.force_deduction_method = profForceDeduction;

			await apiFetch(`/api/taxes/profile/${selectedYear}`, {
				method: 'PUT',
				body: JSON.stringify({
					filing_status: profFilingStatus,
					dependents: profDependents.map((d) => ({
						name: d.name.trim() || 'Dependent',
						birth_year: Number(d.birth_year),
						is_other_dependent: Boolean(d.is_other_dependent)
					})),
					state_residency: profResidencies.map((r) => ({
						state: r.state.trim().toUpperCase() || 'ID',
						start_date: r.start_date,
						end_date: r.end_date,
						income_share: Math.max(0, Math.min(1, Number(r.sharePct) / 100))
					})),
					overrides,
					notes: profNotes.trim()
				})
			});
			showProfileModal = false;
			appState.notify(`${selectedYear} tax profile & states saved`);
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save tax profile', 'err');
		} finally {
			savingProfile = false;
		}
	}

	function openAddTaxDocModal() {
		tdFormType = 'W-2';
		tdIssuer = '';
		tdRecipient = '';
		tdStateCode = taxData?.profile?.state_residency?.[0]?.state || 'ID';
		tdNotes = '';
		tdField1 = 0;
		tdField2 = 0;
		tdField3 = 0;
		tdField4 = 0;
		showTaxDocModal = true;
	}

	function buildTaxDocExtractedFields(): Record<string, number | string> {
		if (tdFormType === 'W-2') {
			return {
				box1_wages: tdField1,
				box2_fed_withheld: tdField2,
				box17_state_tax: tdField3,
				box10_dep_care: tdField4,
				state_code: tdStateCode.trim().toUpperCase()
			};
		}
		if (tdFormType === '1099-INT') {
			return { box1_interest: tdField1, box4_fed_withheld: tdField2 };
		}
		if (tdFormType === '1099-DIV') {
			return {
				box1a_ordinary_dividends: tdField1,
				box1b_qualified_dividends: tdField2,
				box2a_cap_gain_dist: tdField3,
				box4_fed_withheld: tdField4
			};
		}
		if (tdFormType === '1099-B') {
			return {
				short_term_gain_loss: tdField1,
				long_term_gain_loss: tdField2,
				federal_withheld: tdField3
			};
		}
		if (tdFormType === '1099-NEC' || tdFormType === '1099-MISC') {
			return {
				box1_nonemployee_comp: tdField1,
				box4_fed_withheld: tdField2,
				state_tax_withheld: tdField3
			};
		}
		if (tdFormType === '1098') {
			return { box1_mortgage_interest: tdField1, box10_property_taxes: tdField2 };
		}
		if (tdFormType === '1098-E') {
			return { box1_student_loan_interest: tdField1 };
		}
		if (tdFormType === '5498-SA') {
			return { box2_total_contributions: tdField1 };
		}
		if (tdFormType === '1098-T') {
			return { estimated_credit: tdField1 };
		}
		return { other_income: tdField1, federal_withheld: tdField2 };
	}

	async function saveTaxDocument(e: SubmitEvent) {
		e.preventDefault();
		savingTaxDoc = true;
		try {
			await apiFetch('/api/taxes/documents', {
				method: 'POST',
				body: JSON.stringify({
					tax_year: selectedYear,
					form_type: tdFormType,
					issuer_name: tdIssuer.trim(),
					recipient_name: tdRecipient.trim(),
					state_code: tdStateCode.trim().toUpperCase(),
					extracted_fields: buildTaxDocExtractedFields(),
					source: 'manual',
					notes: tdNotes.trim()
				})
			});
			showTaxDocModal = false;
			appState.notify(`${tdFormType} saved to ${selectedYear} estimate`);
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add tax document', 'err');
		} finally {
			savingTaxDoc = false;
		}
	}

	async function deleteTaxDoc(id: number) {
		deletingTaxDocId = id;
		try {
			await apiFetch(`/api/taxes/documents/${id}`, { method: 'DELETE' });
			appState.notify('Tax form removed');
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete tax form', 'err');
		} finally {
			deletingTaxDocId = null;
		}
	}

	async function runAiTaxAudit() {
		runningAiAudit = true;
		try {
			await apiFetch(`/api/taxes/ai-audit?year=${selectedYear}`, { method: 'POST' });
			appState.notify('AI Tax Audit complete — review new strategies on the right');
			await loadTaxes();
		} catch (err) {
			appState.notify(
				err instanceof ApiError
					? err.detail
					: 'AI Tax Audit failed. Check your Gemini API Key in Settings.',
				'err'
			);
		} finally {
			runningAiAudit = false;
		}
	}

	async function toggleAdjustment(adj: TaxAdjustment) {
		togglingAdjId = adj.id;
		try {
			await apiFetch(`/api/taxes/adjustments/${adj.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_applied: !adj.is_applied })
			});
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to toggle strategy', 'err');
		} finally {
			togglingAdjId = null;
		}
	}

	function openAddAdjustmentModal(prefill?: {
		title: string;
		type: string;
		amount: number;
		description: string;
	}) {
		adjTitle = prefill?.title ?? '';
		adjType = prefill?.type ?? 'pretax_401k';
		adjAmount = prefill?.amount ?? 0;
		adjStateCode = prefill?.type === 'state_529' ? (taxData?.profile?.state_residency?.[0]?.state || 'ID') : '';
		adjDescription = prefill?.description ?? '';
		adjApplyNow = true;
		showAdjModal = true;
	}

	async function saveCustomAdjustment(e: SubmitEvent) {
		e.preventDefault();
		savingAdj = true;
		try {
			await apiFetch('/api/taxes/adjustments', {
				method: 'POST',
				body: JSON.stringify({
					tax_year: selectedYear,
					title: adjTitle.trim(),
					description: adjDescription.trim(),
					adjustment_type: adjType,
					amount: adjAmount,
					state_code: adjStateCode.trim().toUpperCase(),
					is_applied: adjApplyNow,
					source: 'manual'
				})
			});
			showAdjModal = false;
			appState.notify('Tax strategy added and estimated');
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save adjustment', 'err');
		} finally {
			savingAdj = false;
		}
	}

	async function deleteAdjustment(id: number) {
		deletingAdjId = id;
		try {
			await apiFetch(`/api/taxes/adjustments/${id}`, { method: 'DELETE' });
			appState.notify('Strategy removed');
			await loadTaxes();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove strategy', 'err');
		} finally {
			deletingAdjId = null;
		}
	}

	// Helpers
	function formatCreditKey(key: string): string {
		const map: Record<string, string> = {
			idaho_child_tax_credit: 'Idaho Child Tax Credit',
			idaho_grocery_credit: 'Idaho Grocery Credit',
			utah_taxpayer_credit: 'Utah Taxpayer Tax Credit',
			utah_my529_credit: 'Utah my529 Tax Credit',
			other_state_credits: 'Other State Credits'
		};
		return map[key] || key.replaceAll('_', ' ');
	}

	function formatAdjTypeLabel(t: string): string {
		return ADJUSTMENT_TYPES.find((a) => a.value === t)?.label ?? t.replaceAll('_', ' ');
	}

	function w4StatusBadge(status: string): { label: string; cls: string } {
		if (status === 'on_target') return { label: 'On Target', cls: 'badge-green' };
		if (status === 'under_withheld') return { label: 'Under-Withheld', cls: 'badge-red' };
		return { label: 'Over-Withheld', cls: 'badge-amber' };
	}

	let totalTaxesWithheldYtd = $derived(
		incomeData
			? Number(incomeData.ytd_summary.federal_tax || 0) +
				Number(incomeData.ytd_summary.state_tax || 0) +
				Number(incomeData.ytd_summary.local_tax || 0) +
				Number(incomeData.ytd_summary.social_security || 0) +
				Number(incomeData.ytd_summary.medicare || 0)
			: 0
	);

	let totalEmployerContribYtd = $derived(
		incomeData
			? Number(incomeData.ytd_summary.employer_401k_match || 0) +
				Number(incomeData.ytd_summary.hsa_employer || 0)
			: 0
	);

	let annualDistributions = $derived<AnnualDistribution[]>(
		incomeData?.annual_distributions ?? []
	);
	let taxDistributions = $derived(annualDistributions.filter((d) => d.category === 'tax'));
	let contribDistributions = $derived(
		annualDistributions.filter((d) => d.category === 'contribution' || d.category === 'custom')
	);

	let deductionDelta = $derived.by(() => {
		if (!taxData) return 0;
		const f = taxData.estimate.federal;
		return Math.abs(Number(f.standard_deduction) - Number(f.itemized_deduction));
	});
</script>

<!-- Top Header: Tabs + Shared Year Selector -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Income &amp; Taxes</h2>
		<p class="card-subtitle">
			{#if activeTab === 'income'}
				Paystub breakdowns, annual distributions, and household earner schedules for {selectedYear}
			{:else}
				Live Federal Form 1040 + Multi-State (ID &amp; UT) Tax Estimator &amp; W-4 Tuner for {selectedYear}
			{/if}
		</p>
	</div>

	<div class="row" style="gap: 10px;">
		<!-- Shared Year Selector -->
		<div class="tabs" role="group" aria-label="Tax and Income Year">
			{#each YEARS as yr (yr)}
				<button
					type="button"
					class="tab-btn num"
					class:active={selectedYear === yr}
					onclick={() => (selectedYear = yr)}
				>
					{yr}
				</button>
			{/each}
		</div>

		<!-- Main 2-Tab Switcher -->
		<div class="tabs" role="tablist" aria-label="Income and Taxes sections">
			<button
				type="button"
				role="tab"
				aria-selected={activeTab === 'income'}
				class="tab-btn"
				class:active={activeTab === 'income'}
				onclick={() => switchTab('income')}
			>
				Income &amp; Paystubs
			</button>
			<button
				type="button"
				role="tab"
				aria-selected={activeTab === 'taxes'}
				class="tab-btn"
				class:active={activeTab === 'taxes'}
				onclick={() => switchTab('taxes')}
			>
				Tax Estimator
			</button>
		</div>
	</div>
</div>

<!-- ======================================================================= -->
<!-- TAB 1: INCOME & PAYSTUBS                                                -->
<!-- ======================================================================= -->
{#if activeTab === 'income'}
	<!-- Action Bar -->
	<div class="row-between">
		<div class="row" style="gap: 8px;">
			<button
				type="button"
				class="btn btn-primary btn-sm"
				onclick={() => appState.openIntake('paystub')}
			>
				+ Import Paystub (Camera / PDF)
			</button>
			<button type="button" class="btn btn-sm" onclick={openManualPaystubModal}>
				+ Add Manual Paystub
			</button>
		</div>
		<button type="button" class="btn btn-sm" onclick={openCreateSourceModal}>
			+ Add Income Source
		</button>
	</div>

	{#if incomeError}
		<div class="banner banner-red">{incomeError}</div>
	{/if}

	{#if loadingIncome && !incomeData}
		<section class="card">
			<p class="muted" style="margin: 0;">Loading {selectedYear} income &amp; paystubs…</p>
		</section>
	{:else if incomeData}
		{@const ytd = incomeData.ytd_summary}
		{@const proj = incomeData.projected_annual}

		<!-- YTD Rollup Strip (4 KPI Cards) -->
		<section class="grid-kpi">
			<div class="v2-kpi">
				<span class="kpi-label">Gross Pay YTD</span>
				<span class="kpi-value num">{fmtMoney(ytd.gross)}</span>
				<div class="kpi-meta num">
					<span>{ytd.paystub_count} paystub{ytd.paystub_count === 1 ? '' : 's'}</span>
					<span>Proj {fmtMoney(proj.gross, true)}</span>
				</div>
			</div>

			<div class="v2-kpi">
				<span class="kpi-label">Pre-Tax Deductions</span>
				<span class="kpi-value num">{fmtMoney(ytd.pretax)}</span>
				<div class="kpi-meta num">
					<span>401k {fmtMoney(ytd.trad_401k, true)} · HSA {fmtMoney(ytd.hsa_employee, true)}</span>
					<span>Health {fmtMoney(ytd.health_insurance, true)}</span>
				</div>
			</div>

			<div class="v2-kpi">
				<span class="kpi-label">Taxes Withheld</span>
				<span class="kpi-value num neg">{fmtMoney(totalTaxesWithheldYtd)}</span>
				<div class="kpi-meta num">
					<span>
						Fed {fmtMoney(ytd.federal_tax, true)} · St {fmtMoney(ytd.state_tax, true)}
						{#if Number(ytd.local_tax || 0) > 0}
							· Loc {fmtMoney(ytd.local_tax, true)}
						{/if}
					</span>
					<span>FICA {fmtMoney(ytd.social_security + ytd.medicare, true)}</span>
				</div>
			</div>

			<div class="v2-kpi accent">
				<span class="kpi-label">Net Take-Home + Match</span>
				<span class="kpi-value num pos">{fmtMoney(ytd.net_pay)}</span>
				<div class="kpi-meta num">
					<span class="pos">+{fmtMoney(totalEmployerContribYtd)} Er 401k/HSA</span>
					<span>Proj {fmtMoney(proj.net_pay, true)}</span>
				</div>
			</div>
		</section>

		<!-- Annual Distributions -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">{selectedYear} Annual Distributions</h3>
					<p class="card-subtitle">
						Live tax withholdings vs. estimated liability, active contributions, benefits, and AI-discovered paystub items
					</p>
				</div>
			</div>

			{#if annualDistributions.length === 0}
				<div class="empty-state dist-empty">
					<p style="margin: 0;">
						No {selectedYear} distributions recorded yet. Tap
						<strong>+ Import Paystub (Camera / PDF)</strong> to scan your first paystub and track
						withholdings, 401(k), benefits, and deductions automatically.
					</p>
					<button
						type="button"
						class="btn btn-primary btn-xs"
						style="margin-top: 10px;"
						onclick={() => appState.openIntake('paystub')}
					>
						+ Import Paystub (Camera / PDF)
					</button>
				</div>
			{:else}
				<div class="stack" style="gap: 16px;">
					<!-- Sub-group 1: Tax Withholding vs. Estimated Required -->
					{#if taxDistributions.length > 0}
						<div class="dist-group">
							<div class="dist-group-header">
								<span class="dist-group-title">Tax Withholding vs. Estimated Required</span>
								<span class="dim" style="font-size: 11.5px;">
									Targets synced from {selectedYear} Tax Estimator
								</span>
							</div>

							<div class="grid-2">
								{#each taxDistributions as dist (dist.key)}
									{#if dist.target_amount != null && dist.target_amount > 0}
										{@const ytdPct = Math.min(100, Math.max(0, Number(dist.ytd_pct ?? 0)))}
										{@const projPct = Math.min(100, Math.max(0, Number(dist.projected_pct ?? 0)))}
										{@const variance = Number(dist.projected_variance ?? 0)}
										{@const isSurplus = variance >= 0}
										{@const isMildShortage = !isSurplus && Number(dist.projected_pct ?? 0) >= 85}
										<div class="cap-card">
											<div class="row-between" style="gap: 8px; align-items: baseline;">
												<strong style="font-size: 13.5px;">{dist.label}</strong>
												<span class="num muted" style="font-size: 12px; text-align: right;">
													Paid <strong style="color: var(--text);">{fmtMoney(dist.ytd_amount)}</strong>
													/ {fmtMoney(dist.target_amount)} Est. Required
												</span>
											</div>
											{#if dist.subtitle}
												<div class="dim num" style="font-size: 11.5px; line-height: 1.35;">
													{dist.subtitle}
												</div>
											{/if}

											<div
												class="cap-bar-track tax-bar-track"
												role="progressbar"
												aria-label="{dist.label} paid vs estimated required"
												aria-valuenow={Math.round(ytdPct)}
												aria-valuemin={0}
												aria-valuemax={100}
											>
												{#if projPct > ytdPct}
													<div class="cap-bar-proj" style="width: {projPct}%;"></div>
												{/if}
												<div
													class="cap-bar-ytd"
													class:warn-fill={isMildShortage}
													class:danger-fill={!isSurplus && !isMildShortage}
													style="width: {ytdPct}%;"
												></div>
											</div>

											<div class="row-between num" style="font-size: 12px; gap: 8px;">
												<span class="muted">
													Remaining:
													<strong style="color: var(--text);">
														{fmtMoney(dist.remaining_amount ?? 0)}
													</strong>
												</span>
												{#if isSurplus}
													<span class="badge badge-green num">
														Projected Surplus +{fmtMoney(variance)}
													</span>
												{:else}
													<span
														class="badge num"
														class:badge-amber={isMildShortage}
														class:badge-red={!isMildShortage}
													>
														Projected Shortage -{fmtMoney(Math.abs(variance))}
													</span>
												{/if}
											</div>
										</div>
									{:else}
										<div class="cap-card compact-dist-card">
											<div class="row-between" style="gap: 8px;">
												<strong style="font-size: 13.5px;">{dist.label}</strong>
												<span class="badge badge-sky">Withheld</span>
											</div>
											<div class="row-between num" style="font-size: 12.5px;">
												<span class="muted">
													YTD Paid <strong style="color: var(--text);">{fmtMoney(dist.ytd_amount)}</strong>
												</span>
												<span class="dim">
													Proj {fmtMoney(dist.projected_amount, true)}/yr
												</span>
											</div>
										</div>
									{/if}
								{/each}
							</div>
						</div>
					{/if}

					<!-- Sub-group 2: Contributions, Benefits & AI-Discovered Distributions -->
					{#if contribDistributions.length > 0}
						<div class="dist-group">
							<div class="dist-group-header">
								<span class="dist-group-title">
									Contributions, Benefits &amp; AI-Discovered Distributions
								</span>
								<span class="dim" style="font-size: 11.5px;">
									Showing active {selectedYear} items only
								</span>
							</div>

							<div class="grid-2">
								{#each contribDistributions as dist (dist.key)}
									{#if dist.target_amount != null && dist.target_amount > 0}
										{@const rawYtdPct = Number(dist.ytd_pct ?? 0)}
										{@const rawProjPct = Number(dist.projected_pct ?? 0)}
										{@const clampedPct = Math.min(100, Math.max(0, rawYtdPct))}
										{@const clampedProjPct = Math.min(100, Math.max(0, rawProjPct))}
										{@const remainingRoom = Number(dist.remaining_amount ?? 0)}
										{@const empYtd = Number(dist.employer_amount ?? 0)}
										{@const empProj = Number(dist.employer_projected_amount ?? 0)}
										<div class="cap-card">
											<div class="row-between" style="gap: 8px;">
												<strong style="font-size: 13.5px;">{dist.label}</strong>
												<span
													class="badge num"
													class:badge-green={rawYtdPct >= 90 && rawYtdPct <= 100}
													class:badge-amber={rawProjPct > 100}
													class:badge-sky={rawYtdPct < 90 && rawProjPct <= 100}
												>
													{fmtPct(rawYtdPct)} of cap
												</span>
											</div>

											<div class="cap-bar-track" aria-label="{dist.label} progress">
												{#if clampedProjPct > clampedPct}
													<div class="cap-bar-proj" style="width: {clampedProjPct}%;"></div>
												{/if}
												<div
													class="cap-bar-ytd"
													class:warn-fill={rawProjPct > 100}
													style="width: {clampedPct}%;"
												></div>
											</div>

											<div class="row-between num" style="font-size: 12px;">
												<span class="muted">
													YTD <strong style="color: var(--text);">{fmtMoney(dist.ytd_amount)}</strong>
													/ {fmtMoney(dist.target_amount, true)}
												</span>
												<span class="muted">
													{#if remainingRoom > 0}
														Room: <strong class="pos">{fmtMoney(remainingRoom)}</strong>
													{:else}
														<strong class="pos">Maxed!</strong>
													{/if}
												</span>
											</div>

											{#if dist.projected_amount > dist.ytd_amount}
												<div class="dim num" style="font-size: 11.5px;">
													Projected full-year pace: {fmtMoney(dist.projected_amount, true)}
													({fmtPct(rawProjPct, 0)})
												</div>
											{/if}

											{#if empYtd > 0 || empProj > 0}
												<div class="employer-subtext num">
													Employer match:
													<strong class="pos">+{fmtMoney(empYtd)}</strong> YTD
													{#if empProj > empYtd}
														<span class="dim">· Proj +{fmtMoney(empProj, true)}/yr</span>
													{/if}
												</div>
											{/if}
										</div>
									{:else}
										<div class="cap-card compact-dist-card">
											<div class="row-between" style="gap: 8px;">
												<strong style="font-size: 13.5px;">{dist.label}</strong>
												{#if dist.category === 'custom'}
													<span class="badge badge-violet">AI / Paystub</span>
												{:else}
													<span class="badge">Active</span>
												{/if}
											</div>
											<div class="row-between num" style="font-size: 12.5px;">
												<span class="muted">
													YTD <strong style="color: var(--text);">{fmtMoney(dist.ytd_amount)}</strong>
												</span>
												<span class="dim">
													Proj {fmtMoney(dist.projected_amount, true)}/yr
												</span>
											</div>
										</div>
									{/if}
								{/each}
							</div>
						</div>
					{/if}
				</div>
			{/if}
		</section>

		<!-- Two-column section: Paystubs List + Income Sources Panel -->
		<div class="income-split">
			<!-- Paystubs List -->
			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">
							{selectedYear} Paystubs
							<span class="badge">{incomeData.paystubs.length}</span>
						</h3>
						<p class="card-subtitle">
							Click any paystub to inspect the full Gross → Pre-Tax → Tax → Post-Tax → Net waterfall
						</p>
					</div>
				</div>

				{#if incomeData.paystubs.length === 0}
					<div class="empty-state">
						No paystubs recorded for {selectedYear}. Tap
						<strong>+ Import Paystub (Camera / PDF)</strong> to scan a UKG/Workday stub or add one
						manually.
					</div>
				{:else}
					<div class="stack" style="gap: 10px;">
						{#each incomeData.paystubs as stub (stub.id)}
							{@const isOpen = Boolean(expandedPaystubs[stub.id])}
							{@const stubTaxes =
								Number(stub.federal_tax_withheld || 0) +
								Number(stub.state_tax_withheld || 0) +
								Number(stub.local_tax_withheld || 0) +
								Number(stub.social_security_tax || 0) +
								Number(stub.medicare_tax || 0)}
							{@const stubEmployer =
								Number(stub.employer_401k_match || 0) + Number(stub.hsa_employer || 0)}
							<div class="expand-card" class:expanded={isOpen}>
								<div class="expand-card-top">
									<button
										type="button"
										class="expand-toggle"
										aria-expanded={isOpen}
										onclick={() => togglePaystubExpand(stub.id)}
									>
										<span class="chevron" class:open={isOpen}>▸</span>
										<div style="min-width: 0; text-align: left;">
											<div class="row" style="gap: 7px;">
												<strong>{stub.earner_name}</strong>
												{#if stub.employer_name}
													<span class="muted">· {stub.employer_name}</span>
												{/if}
												<span class="badge badge-sky">{stub.state_code || 'ID'}</span>
												{#if stub.matched_transaction_id}
													<span class="badge badge-green">Matched to Checking</span>
												{/if}
											</div>
											<div class="muted num" style="font-size: 12px; margin-top: 2px;">
												{fmtDate(stub.pay_date)} · Gross {fmtMoney(stub.gross_pay)} · Taxes {fmtMoney(stubTaxes)}
												{#if stubEmployer > 0}
													· Match +{fmtMoney(stubEmployer)}
												{/if}
											</div>
										</div>
									</button>

									<div class="row" style="gap: 10px; flex-shrink: 0;">
										<div style="text-align: right;">
											<div class="dim" style="font-size: 10.5px; text-transform: uppercase;">Net Pay</div>
											<strong class="num pos" style="font-size: 15.5px;">
												{fmtMoney(stub.net_pay)}
											</strong>
										</div>
										<button
											type="button"
											class="btn btn-danger btn-xs"
											disabled={deletingStubId === stub.id}
											onclick={() => deletePaystub(stub.id)}
										>
											Delete
										</button>
									</div>
								</div>

								{#if isOpen}
									<div class="expand-body">
										{#if stub.matched_transaction}
											<div
												class="banner banner-green"
												style="margin-bottom: 10px; padding: 8px 12px; font-size: 12.5px;"
											>
												<span>
													Matched Checking Deposit:
													<strong>{stub.matched_transaction.account_name || 'Checking'}</strong>
													— {stub.matched_transaction.merchant_name || stub.matched_transaction.description}
													{#if stub.matched_transaction.posted_date}
														({fmtDate(stub.matched_transaction.posted_date)})
													{/if}
												</span>
												<strong class="num">{fmtMoney(stub.matched_transaction.amount)}</strong>
											</div>
										{/if}

										{#if stub.ytd_gross != null || stub.ytd_federal_tax != null || stub.ytd_state_tax != null}
											<div
												class="banner banner-sky num"
												style="margin-bottom: 10px; padding: 8px 12px; font-size: 12.5px; display: flex; flex-wrap: wrap; gap: 14px;"
											>
												<span>Stub YTD:</span>
												{#if stub.ytd_gross != null}
													<span>Gross <strong>{fmtMoney(stub.ytd_gross)}</strong></span>
												{/if}
												{#if stub.ytd_federal_tax != null}
													<span>Federal <strong class="neg">{fmtMoney(stub.ytd_federal_tax)}</strong></span>
												{/if}
												{#if stub.ytd_state_tax != null}
													<span>State ({stub.state_code || 'ID'}) <strong class="neg">{fmtMoney(stub.ytd_state_tax)}</strong></span>
												{/if}
											</div>
										{/if}

										<div class="waterfall-grid num">
											<div class="wf-group">
												<div class="wf-heading">Earnings</div>
												<div class="wf-row">
													<span>Gross Pay</span>
													<strong>{fmtMoney(stub.gross_pay)}</strong>
												</div>
												{#if Number(stub.bonus_pay) > 0}
													<div class="wf-row">
														<span>Bonus Pay</span>
														<span>{fmtMoney(stub.bonus_pay)}</span>
													</div>
												{/if}
											</div>

											<div class="wf-group">
												<div class="wf-heading">Pre-Tax Deductions</div>
												<div class="wf-row">
													<span>Traditional 401(k)</span>
													<span>{fmtMoney(stub.trad_401k)}</span>
												</div>
												<div class="wf-row">
													<span>Employee HSA</span>
													<span>{fmtMoney(stub.hsa_employee)}</span>
												</div>
												<div class="wf-row">
													<span>Health / Dental / Vision</span>
													<span>{fmtMoney(stub.health_insurance)}</span>
												</div>
												<div class="wf-row">
													<span>Dependent Care FSA</span>
													<span>{fmtMoney(stub.fsa_dependent_care)}</span>
												</div>
											</div>

											<div class="wf-group">
												<div class="wf-heading">Taxes Withheld</div>
												<div class="wf-row">
													<span>Federal Income Tax</span>
													<span class="neg">{fmtMoney(stub.federal_tax_withheld)}</span>
												</div>
												<div class="wf-row">
													<span>State Tax ({stub.state_code || 'ID'})</span>
													<span class="neg">{fmtMoney(stub.state_tax_withheld)}</span>
												</div>
												{#if Number(stub.local_tax_withheld || 0) > 0}
													<div class="wf-row">
														<span>Local Tax</span>
														<span class="neg">{fmtMoney(stub.local_tax_withheld)}</span>
													</div>
												{/if}
												<div class="wf-row">
													<span>Social Security</span>
													<span class="neg">{fmtMoney(stub.social_security_tax)}</span>
												</div>
												<div class="wf-row">
													<span>Medicare</span>
													<span class="neg">{fmtMoney(stub.medicare_tax)}</span>
												</div>
											</div>

											<div class="wf-group">
												<div class="wf-heading">Post-Tax &amp; Employer</div>
												<div class="wf-row">
													<span>Roth 401(k)</span>
													<span>{fmtMoney(stub.roth_401k)}</span>
												</div>
												<div class="wf-row">
													<span>Employer 401(k) Match</span>
													<span class="pos">+{fmtMoney(stub.employer_401k_match)}</span>
												</div>
												<div class="wf-row">
													<span>Employer HSA</span>
													<span class="pos">+{fmtMoney(stub.hsa_employer)}</span>
												</div>
												<div class="wf-row wf-net">
													<strong>Net Take-Home</strong>
													<strong class="pos">{fmtMoney(stub.net_pay)}</strong>
												</div>
											</div>
										</div>

										{#if stub.lines && stub.lines.length > 0}
											<details style="margin-top: 10px;">
												<summary class="dim" style="font-size: 12px; cursor: pointer;">
													View {stub.lines.length} extracted paystub line items
												</summary>
												<div class="table-wrap" style="margin-top: 6px;">
													<table>
														<thead>
															<tr>
																<th>Section</th>
																<th>Line</th>
																<th class="right">Current</th>
																<th class="right">YTD</th>
															</tr>
														</thead>
														<tbody>
															{#each stub.lines as ln (ln.id)}
																<tr>
																	<td><span class="badge">{ln.section}</span></td>
																	<td>{ln.label}</td>
																	<td class="right num">{fmtMoney(ln.current_amount)}</td>
																	<td class="right num">
																		{ln.ytd_amount != null ? fmtMoney(ln.ytd_amount) : '—'}
																	</td>
																</tr>
															{/each}
														</tbody>
													</table>
												</div>
											</details>
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</div>
				{/if}
			</section>

			<!-- Income Sources / Earners Panel -->
			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">
							Income Sources &amp; Earners
							<span class="badge">{incomeData.income_sources.length}</span>
						</h3>
						<p class="card-subtitle">
							Income sources automatically match or create <code>Person @ Company</code> profiles when
							you upload a paystub or bonus stub.
						</p>
					</div>
				</div>

				{#if incomeData.income_sources.length === 0}
					<div class="empty-state">
						No active income sources configured yet. Add an earner or upload a paystub to auto-create
						a <strong>Person @ Company</strong> profile.
					</div>
				{:else}
					<div class="stack" style="gap: 10px;">
						{#each incomeData.income_sources as src (src.id)}
							{@const bonusCadence = (src.bonus_cadence || src.bonus_estimate?.bonus_cadence || 'none') as BonusCadence}
							{@const bonusMode = (src.bonus_mode || src.bonus_estimate?.bonus_mode || 'fixed') as BonusMode}
							{@const liveBonus = getLiveSourceBonusEstimate(src)}
							{@const hasBonus = bonusCadence !== 'none' || liveBonus.annual_gross_est > 0}
							{@const perfPct = getSourcePerfPct(src)}
							<div class="source-card">
								<div class="row-between" style="align-items: flex-start; gap: 8px;">
									<div style="min-width: 0;">
										<strong style="font-size: 14px;">{sourceDisplayLabel(src)}</strong>
										<div class="row" style="gap: 6px; margin-top: 5px;">
											<span class="badge badge-sky">
												{CADENCE_LABELS[src.pay_cadence] || src.pay_cadence}
											</span>
											{#if src.is_first_of_month}
												<span
													class="badge badge-green"
													title="Counts toward Budget 1st-of-month EOM Surplus baseline"
												>
													1st-of-month
												</span>
											{/if}
										</div>
									</div>
									<div style="text-align: right; flex-shrink: 0;">
										<strong class="num pos" style="font-size: 15px;">
											{fmtMoney(src.net_per_paycheck)}
										</strong>
										<div class="dim" style="font-size: 10.5px;">net / check</div>
									</div>
								</div>

								<div class="row-between num muted" style="font-size: 12px; margin-top: 8px;">
									<span>
										{#if src.gross_annual}
											Gross {fmtMoney(src.gross_annual, true)}/yr
										{:else}
											Regular paycheck schedule
										{/if}
									</span>
									<div class="row" style="gap: 6px;">
										<button
											type="button"
											class="btn btn-xs"
											onclick={() => openEditSourceModal(src)}
										>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => deleteIncomeSource(src.id)}
										>
											Remove
										</button>
									</div>
								</div>

								{#if hasBonus}
									<div class="bonus-panel">
										<div class="row-between" style="gap: 6px;">
											<div class="row" style="gap: 6px;">
												<span class="bonus-title">Dynamic Bonus Forecast</span>
												{#if bonusCadence !== 'none'}
													<span class="badge badge-violet">
														{BONUS_CADENCE_LABELS[bonusCadence]}
													</span>
												{/if}
											</div>
											<span class="badge badge-sky num">
												{#if bonusCadence === 'none'}
													Fixed {fmtMoney(liveBonus.annual_gross_est, true)}/yr
												{:else if bonusMode === 'percent_of_salary'}
													{Number(src.bonus_target_pct || 0)}% of Salary
												{:else}
													Fixed {fmtMoney(src.bonus_fixed_amount || 0, true)}{BONUS_UNIT_SUFFIX[bonusCadence]}
												{/if}
											</span>
										</div>

										{#if bonusCadence !== 'none'}
											<div class="row-between" style="font-size: 11.5px;">
												<span class="muted">Performance Multiplier</span>
												<span class="num" style="font-weight: 700; color: var(--text);">
													{perfPct}%
													<span class="dim">({formatPerfDelta(perfPct)})</span>
													{#if savingPerfSourceId === src.id}
														<span class="dim">· Saving…</span>
													{/if}
												</span>
											</div>

											{#if bonusMode === 'percent_of_salary'}
												<div class="perf-slider-wrap">
													<input
														type="range"
														class="perf-slider"
														min="0"
														max="200"
														step="1"
														aria-label="{sourceDisplayLabel(src)} bonus performance multiplier"
														disabled={savingPerfSourceId === src.id}
														value={perfPct}
														oninput={(e) =>
															handlePerfSliderInput(
																src.id,
																Number((e.currentTarget as HTMLInputElement).value)
															)}
														onchange={(e) =>
															commitSourcePerfMultiplier(
																src,
																Number((e.currentTarget as HTMLInputElement).value)
															)}
													/>
													<div class="perf-slider-scale num dim">
														<span>0% (-100%)</span>
														<span>100% (Target)</span>
														<span>200% (+100%)</span>
													</div>
												</div>
											{/if}
										{/if}

										<div class="bonus-flow num">
											<div class="bonus-step">
												<span class="bonus-step-label">Est. Gross</span>
												<strong>
													{liveBonus.payouts_per_year > 0
														? fmtMoney(liveBonus.gross_per_payout, true)
														: fmtMoney(liveBonus.annual_gross_est, true)}
												</strong>
												{#if liveBonus.payouts_per_year > 0}
													<span class="dim">{fmtMoney(liveBonus.annual_gross_est, true)}/yr</span>
												{/if}
											</div>
											<div class="bonus-step">
												<span class="bonus-step-label">Est. 401(k)</span>
												<span>
													-{liveBonus.payouts_per_year > 0
														? fmtMoney(liveBonus.est_401k_per_payout, true)
														: fmtMoney(liveBonus.est_401k_annual, true)}
												</span>
												{#if liveBonus.payouts_per_year > 0}
													<span class="dim">-{fmtMoney(liveBonus.est_401k_annual, true)}/yr</span>
												{/if}
											</div>
											<div class="bonus-step">
												<span class="bonus-step-label">Est. Taxes</span>
												<span class="neg">
													-{liveBonus.payouts_per_year > 0
														? fmtMoney(liveBonus.est_taxes_per_payout, true)
														: fmtMoney(liveBonus.est_taxes_annual, true)}
												</span>
												{#if liveBonus.payouts_per_year > 0}
													<span class="dim">-{fmtMoney(liveBonus.est_taxes_annual, true)}/yr</span>
												{/if}
											</div>
											<div class="bonus-step net">
												<span class="bonus-step-label">Est. Net</span>
												<strong class="pos">
													{liveBonus.payouts_per_year > 0
														? fmtMoney(liveBonus.net_per_payout, true)
														: fmtMoney(liveBonus.net_annual, true)}
												</strong>
												{#if liveBonus.payouts_per_year > 0}
													<span class="pos">{fmtMoney(liveBonus.net_annual, true)}/yr</span>
												{/if}
											</div>
										</div>

										{#if liveBonus.actual_bonus_ytd > 0}
											<div class="bonus-ytd-bar row-between num">
												<span class="muted">
													Actual Bonus YTD:
													<strong class="pos">{fmtMoney(liveBonus.actual_bonus_ytd)}</strong>
												</span>
												<span class="dim">
													Rem. Est: {fmtMoney(liveBonus.remaining_bonus_est, true)}
												</span>
											</div>
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</div>
				{/if}
			</section>
		</div>
	{/if}
{:else}
	<!-- ======================================================================= -->
	<!-- TAB 2: TAX ESTIMATOR (FORM 1040 + ID/UT)                                -->
	<!-- ======================================================================= -->
	{#if taxError}
		<div class="banner banner-red">{taxError}</div>
	{/if}

	{#if loadingTaxes && !taxData}
		<section class="card">
			<p class="muted" style="margin: 0;">Calculating {selectedYear} Federal Form 1040 &amp; State estimates…</p>
		</section>
	{:else if taxData}
		{@const est = taxData.estimate}
		{@const fed = est.federal}
		{@const comb = est.combined}
		{@const w4 = est.w4_tuner}
		{@const strat = est.strategy_impact}
		{@const w4Badge = w4StatusBadge(w4.status)}

		<!-- Top Bar: Filing Summary Pills + Actions -->
		<section class="card card-compact">
			<div class="row-between">
				<div class="row" style="gap: 7px;">
					<span class="badge badge-violet">{est.filing_status.toUpperCase()}</span>
					<span class="badge badge-sky">
						{est.total_dependents} Dependent{est.total_dependents === 1 ? '' : 's'}
						{#if est.qualifying_children_under_17 > 0}
							({est.qualifying_children_under_17} &lt;17)
						{/if}
					</span>
					<span class="badge badge-green num">
						{est.states
							.map((s) => `${s.state} ${Math.round(Number(s.income_share) * 100)}%`)
							.join(' · ')}
					</span>
					<span class="badge">
						{taxData.data_sources.using_w2_documents
							? 'Source: W-2 Forms'
							: `Source: ${taxData.data_sources.paystub_count} Paystubs + Proj`}
					</span>
				</div>

				<div class="row" style="gap: 8px;">
					<button type="button" class="btn btn-sm" onclick={openProfileModal}>
						Edit Profile &amp; States
					</button>
					<button
						type="button"
						class="btn btn-sm"
						onclick={() => appState.openIntake('tax_form')}
					>
						+ Scan W-2 / 1099
					</button>
					<button
						type="button"
						class="btn btn-primary btn-sm"
						disabled={runningAiAudit}
						onclick={runAiTaxAudit}
					>
						{runningAiAudit ? 'Auditing…' : 'Run AI Tax Audit'}
					</button>
					<a
						class="btn btn-sm"
						href={`/api/taxes/export?year=${selectedYear}`}
						download={`tax-estimate-${selectedYear}.csv`}
					>
						Export 1040 CSV
					</a>
				</div>
			</div>
		</section>

		<!-- 4 KPI Cards -->
		<section class="grid-kpi">
			<!-- 1. Federal Estimate -->
			<div class="v2-kpi" class:accent={fed.federal_refund_or_owed >= 0}>
				<span class="kpi-label">
					Federal {fed.federal_refund_or_owed >= 0 ? 'Refund' : 'Owed'}
				</span>
				<span
					class="kpi-value num"
					class:pos={fed.federal_refund_or_owed >= 0}
					class:neg={fed.federal_refund_or_owed < 0}
				>
					{fmtSignedMoney(fed.federal_refund_or_owed)}
				</span>
				<div class="kpi-meta num">
					<span>Baseline {fmtSignedMoney(est.baseline.federal_refund_or_owed)}</span>
					{#if strat.federal_savings > 0}
						<span class="pos">Saved {fmtMoney(strat.federal_savings, true)}</span>
					{:else}
						<span>Tax {fmtMoney(fed.line_24_total_tax, true)}</span>
					{/if}
				</div>
			</div>

			<!-- 2. State Estimate -->
			<div class="v2-kpi">
				<span class="kpi-label">
					State {comb.state_refund_or_owed >= 0 ? 'Refund' : 'Owed'}
				</span>
				<span
					class="kpi-value num"
					class:pos={comb.state_refund_or_owed >= 0}
					class:neg={comb.state_refund_or_owed < 0}
				>
					{fmtSignedMoney(comb.state_refund_or_owed)}
				</span>
				<div class="kpi-meta num">
					{#each est.states as st (st.state)}
						<span class:pos={st.state_refund_or_owed >= 0} class:neg={st.state_refund_or_owed < 0}>
							{st.state}: {fmtSignedMoney(st.state_refund_or_owed)}
						</span>
					{/each}
				</div>
			</div>

			<!-- 3. Effective / Marginal Rate -->
			<div class="v2-kpi">
				<span class="kpi-label">Effective / Marginal Rate</span>
				<span class="kpi-value num">
					{fmtPct(Number(fed.effective_rate) * 100)}
					<span class="muted" style="font-size: 16px; font-weight: 600;">
						/ {fmtPct(Number(fed.marginal_rate) * 100, 0)}
					</span>
				</span>
				<div class="kpi-meta num">
					<span>Combined Eff: {fmtPct(Number(comb.combined_effective_rate) * 100)}</span>
					<span>Total Tax {fmtMoney(comb.total_tax, true)}</span>
				</div>
			</div>

			<!-- 4. W-4 Withholding Tuner -->
			<div class="v2-kpi">
				<div class="row-between">
					<span class="kpi-label">W-4 Withholding Tuner</span>
					<span class={`badge ${w4Badge.cls}`}>{w4Badge.label}</span>
				</div>
				<div class="num" style="font-size: 18px; font-weight: 800; line-height: 1.2;">
					{#if w4.status === 'under_withheld'}
						<span class="neg">+{fmtMoney(w4.recommended_step4c_extra_per_paycheck)}/check</span>
					{:else if w4.status === 'over_withheld'}
						<span class="warn">Step 3 +{fmtMoney(w4.recommended_step3_credit_adjustment, true)}/yr</span>
					{:else}
						<span class="pos">No W-4 Change Needed</span>
					{/if}
				</div>
				<div class="kpi-meta" style="font-size: 11.5px; line-height: 1.35;">
					<span>
						{#if w4.status === 'under_withheld'}
							Step 4(c) extra across {w4.remaining_pay_periods} remaining pay periods
						{:else if w4.status === 'over_withheld'}
							Over-withheld by {fmtMoney(Math.abs(w4.federal_gap), true)} across year
						{:else}
							Within ±$250 break-even target
						{/if}
					</span>
				</div>
			</div>
		</section>

		<!-- Two-Column Tax Workspace -->
		<div class="tax-workspace">
			<!-- LEFT COLUMN: Live Form 1040, State Worksheets, Tax Forms, Ledger Deductions -->
			<div class="stack" style="gap: 14px; min-width: 0;">
				<div class="tabs" role="tablist" aria-label="Tax Worksheets">
					<button
						type="button"
						role="tab"
						aria-selected={taxSubTab === 'form1040'}
						class="tab-btn"
						class:active={taxSubTab === 'form1040'}
						onclick={() => (taxSubTab = 'form1040')}
					>
						Form 1040
					</button>
					<button
						type="button"
						role="tab"
						aria-selected={taxSubTab === 'states'}
						class="tab-btn"
						class:active={taxSubTab === 'states'}
						onclick={() => (taxSubTab = 'states')}
					>
						State ({est.states.map((s) => s.state).join(' & ')})
					</button>
					<button
						type="button"
						role="tab"
						aria-selected={taxSubTab === 'forms'}
						class="tab-btn"
						class:active={taxSubTab === 'forms'}
						onclick={() => (taxSubTab = 'forms')}
					>
						Tax Forms ({taxData.documents.length})
					</button>
					<button
						type="button"
						role="tab"
						aria-selected={taxSubTab === 'ledger'}
						class="tab-btn"
						class:active={taxSubTab === 'ledger'}
						onclick={() => (taxSubTab = 'ledger')}
					>
						Ledger Deductions ({taxData.detected_ledger_items.length})
					</button>
				</div>

				<!-- SUB-TAB 1: FORM 1040 -->
				{#if taxSubTab === 'form1040'}
					<section class="card">
						<div class="card-header">
							<div>
								<h3 class="card-title">Federal Form 1040 Worksheet ({selectedYear})</h3>
								<p class="card-subtitle">
									Rules Year {est.rules_year} · Filing {est.filing_status.toUpperCase()}
								</p>
							</div>
							<span
								class="badge"
								class:badge-green={fed.federal_refund_or_owed >= 0}
								class:badge-red={fed.federal_refund_or_owed < 0}
							>
								{fed.federal_refund_or_owed >= 0 ? 'Refund' : 'Owed'} {fmtMoney(Math.abs(fed.federal_refund_or_owed))}
							</span>
						</div>

						<!-- Income Lines 1a - 11 -->
						<div class="table-wrap">
							<table class="worksheet-table">
								<tbody>
									<tr>
										<td class="line-no mono">1a</td>
										<td>Wages, salaries, tips (W-2 Box 1)</td>
										<td class="right num">{fmtMoney(fed.line_1a_wages)}</td>
									</tr>
									<tr>
										<td class="line-no mono">2b</td>
										<td>Taxable interest</td>
										<td class="right num">{fmtMoney(fed.line_2b_taxable_interest)}</td>
									</tr>
									<tr>
										<td class="line-no mono">3b</td>
										<td>
											Ordinary dividends
											{#if fed.line_3a_qualified_dividends > 0}
												<span class="dim num" style="font-size: 12px;">
													(3a Qualified: {fmtMoney(fed.line_3a_qualified_dividends)})
												</span>
											{/if}
										</td>
										<td class="right num">{fmtMoney(fed.line_3b_ordinary_dividends)}</td>
									</tr>
									<tr>
										<td class="line-no mono">7</td>
										<td>Capital gain or (loss)</td>
										<td class="right num">{fmtMoney(fed.line_7_cap_gains)}</td>
									</tr>
									<tr>
										<td class="line-no mono">8</td>
										<td>Other income</td>
										<td class="right num">{fmtMoney(fed.line_8_other_income)}</td>
									</tr>
									<tr class="subtotal-row">
										<td class="line-no mono">9</td>
										<td><strong>Total Income</strong></td>
										<td class="right num"><strong>{fmtMoney(fed.line_9_total_income)}</strong></td>
									</tr>
									<tr>
										<td class="line-no mono">10</td>
										<td>
											Adjustments to income (Schedule 1)
											<div class="dim num" style="font-size: 11.5px;">
												HSA {fmtMoney(fed.adjustments_breakdown.hsa_deduction)} · Student Loan Int {fmtMoney(fed.adjustments_breakdown.student_loan_interest)}
												{#if fed.adjustments_breakdown.other_above_the_line > 0}
													· Other {fmtMoney(fed.adjustments_breakdown.other_above_the_line)}
												{/if}
											</div>
										</td>
										<td class="right num">-{fmtMoney(fed.line_10_adjustments)}</td>
									</tr>
									<tr class="subtotal-row">
										<td class="line-no mono">11</td>
										<td><strong>Adjusted Gross Income (AGI)</strong></td>
										<td class="right num"><strong>{fmtMoney(fed.line_11_agi)}</strong></td>
									</tr>
								</tbody>
							</table>
						</div>

						<!-- Standard vs Itemized Side-by-Side Comparison -->
						<div class="deduction-compare">
							<div
								class="deduction-box"
								class:winner={fed.deduction_winner === 'standard'}
							>
								<div class="row-between">
									<strong>Standard Deduction</strong>
									{#if fed.deduction_winner === 'standard'}
										<span class="badge badge-green">
											Wins by {fmtMoney(deductionDelta, true)}
										</span>
									{/if}
								</div>
								<div class="deduction-amt num">{fmtMoney(fed.standard_deduction)}</div>
								<div class="dim" style="font-size: 12px;">
									Automatic {selectedYear} {est.filing_status.toUpperCase()} standard deduction
								</div>
							</div>

							<div
								class="deduction-box"
								class:winner={fed.deduction_winner === 'itemized'}
							>
								<div class="row-between">
									<strong>Itemized (Schedule A)</strong>
									{#if fed.deduction_winner === 'itemized'}
										<span class="badge badge-green">
											Wins by {fmtMoney(deductionDelta, true)}
										</span>
									{/if}
								</div>
								<div class="deduction-amt num">{fmtMoney(fed.itemized_deduction)}</div>
								<div class="itemized-mini num">
									<span>Mortgage Int: {fmtMoney(fed.itemized_breakdown.mortgage_interest, true)}</span>
									<span>
										SALT: {fmtMoney(fed.itemized_breakdown.salt_capped, true)}
										<span class="dim">(cap {fmtMoney(fed.itemized_breakdown.salt_cap, true)})</span>
									</span>
									<span>Charitable: {fmtMoney(fed.itemized_breakdown.charitable, true)}</span>
									<span>Medical (&gt;7.5%): {fmtMoney(fed.itemized_breakdown.medical_deductible, true)}</span>
								</div>
							</div>
						</div>

						<!-- Lines 12 - 37 -->
						<div class="table-wrap" style="margin-top: 10px;">
							<table class="worksheet-table">
								<tbody>
									<tr>
										<td class="line-no mono">12</td>
										<td>
											Deduction claimed
											<span class="badge badge-sky" style="margin-left: 6px;">
												{fed.deduction_winner === 'itemized' ? 'Itemized' : 'Standard'}
											</span>
										</td>
										<td class="right num">-{fmtMoney(fed.line_12_deduction)}</td>
									</tr>
									<tr class="subtotal-row">
										<td class="line-no mono">15</td>
										<td><strong>Taxable Income</strong></td>
										<td class="right num"><strong>{fmtMoney(fed.line_15_taxable_income)}</strong></td>
									</tr>
									<tr>
										<td class="line-no mono">16</td>
										<td>
											Tax (Ordinary {fmtMoney(fed.ordinary_tax)} + LTCG {fmtMoney(fed.ltcg_tax)})
										</td>
										<td class="right num">{fmtMoney(fed.line_16_tax)}</td>
									</tr>
									<tr>
										<td class="line-no mono">19</td>
										<td>Child Tax Credit &amp; Other Dependent Credit</td>
										<td class="right num pos">-{fmtMoney(fed.child_tax_credit)}</td>
									</tr>
									<tr>
										<td class="line-no mono">20</td>
										<td>
											Form 2441 Dependent Care Credit
											{#if fed.other_credits > 0}
												<span class="dim">+ Other Credits ({fmtMoney(fed.other_credits)})</span>
											{/if}
										</td>
										<td class="right num pos">
											-{fmtMoney(fed.dependent_care_credit_2441 + fed.other_credits)}
										</td>
									</tr>
									<tr class="subtotal-row">
										<td class="line-no mono">24</td>
										<td><strong>Total Federal Tax</strong></td>
										<td class="right num"><strong>{fmtMoney(fed.line_24_total_tax)}</strong></td>
									</tr>
									<tr>
										<td class="line-no mono">25</td>
										<td>Federal Income Tax Withheld</td>
										<td class="right num">{fmtMoney(fed.line_25_withheld)}</td>
									</tr>
									<tr class="final-row">
										<td class="line-no mono">34/37</td>
										<td>
											<strong>
												{fed.federal_refund_or_owed >= 0
													? 'Estimated Federal Refund'
													: 'Estimated Federal Amount Owed'}
											</strong>
										</td>
										<td
											class="right num"
											class:pos={fed.federal_refund_or_owed >= 0}
											class:neg={fed.federal_refund_or_owed < 0}
										>
											<strong style="font-size: 16px;">
												{fmtSignedMoney(fed.federal_refund_or_owed)}
											</strong>
										</td>
									</tr>
								</tbody>
							</table>
						</div>

						<!-- Federal Tax Bracket Waterfall -->
						{#if fed.bracket_breakdown && fed.bracket_breakdown.length > 0}
							<div style="margin-top: 16px;">
								<div class="wf-heading" style="margin-bottom: 8px;">
									Ordinary Tax Bracket Waterfall
								</div>
								<div class="stack" style="gap: 6px;">
									{#each fed.bracket_breakdown.filter((b) => Number(b.taxable_in_bracket) > 0) as b (b.rate_pct)}
										{@const span = b.upper != null ? Math.max(1, b.upper - b.lower) : Math.max(1, b.taxable_in_bracket)}
										{@const fillPct = Math.min(100, Math.max(4, (Number(b.taxable_in_bracket) / span) * 100))}
										<div class="bracket-row num">
											<span class="badge badge-sky" style="min-width: 48px; justify-content: center;">
												{b.rate_pct}%
											</span>
											<div style="flex: 1; min-width: 0;">
												<div class="row-between" style="font-size: 12px; margin-bottom: 3px;">
													<span class="muted">
														{fmtMoney(b.lower, true)} – {b.upper != null ? fmtMoney(b.upper, true) : '∞'}
													</span>
													<span>
														{fmtMoney(b.taxable_in_bracket, true)} × {b.rate_pct}% =
														<strong>{fmtMoney(b.tax)}</strong>
													</span>
												</div>
												<div class="progress progress-sm">
													<div class="progress-fill sky" style="width: {fillPct}%;"></div>
												</div>
											</div>
										</div>
									{/each}
								</div>
							</div>
						{/if}

						<!-- W-4 Guidance Banner -->
						<div
							class="banner"
							class:banner-green={w4.status === 'on_target'}
							class:banner-red={w4.status === 'under_withheld'}
							class:banner-amber={w4.status === 'over_withheld'}
							style="margin-top: 14px;"
						>
							<div>
								<strong>W-4 Withholding Guidance:</strong>
								{w4.guidance}
							</div>
						</div>
					</section>

				<!-- SUB-TAB 2: STATE WORKSHEETS (ID & UT) -->
				{:else if taxSubTab === 'states'}
					<div class="stack" style="gap: 14px;">
						{#each est.states as st (st.state)}
							<section class="card">
								<div class="card-header">
									<div>
										<h3 class="card-title">
											{st.state_name} — {st.form_name}
											<span class="badge badge-sky num">
												{fmtPct(Number(st.flat_rate) * 100, 1)} flat
											</span>
											{#if st.is_part_year}
												<span class="badge badge-violet num">
													Part-Year · {Math.round(Number(st.income_share) * 100)}% Income Share
												</span>
											{:else}
												<span class="badge badge-green">Full-Year (100%)</span>
											{/if}
										</h3>
										<p class="card-subtitle num">
											Residency: {fmtDate(st.start_date)} – {fmtDate(st.end_date)} · Effective Rate
											{fmtPct(Number(st.effective_rate) * 100)}
										</p>
									</div>
									<strong
										class="num"
										class:pos={st.state_refund_or_owed >= 0}
										class:neg={st.state_refund_or_owed < 0}
										style="font-size: 18px;"
									>
										{st.state_refund_or_owed >= 0 ? 'Refund ' : 'Owed '}
										{fmtMoney(Math.abs(st.state_refund_or_owed))}
									</strong>
								</div>

								<div class="table-wrap">
									<table class="worksheet-table">
										<tbody>
											<tr>
												<td>Federal AGI</td>
												<td class="right num muted">{fmtMoney(st.gross_agi)}</td>
											</tr>
											<tr>
												<td>
													Allocated {st.state_name} AGI
													<span class="dim num">({Math.round(Number(st.income_share) * 100)}%)</span>
												</td>
												<td class="right num"><strong>{fmtMoney(st.allocated_agi)}</strong></td>
											</tr>
											{#if st.standard_or_itemized_deduction > 0}
												<tr>
													<td>State Standard / Itemized Deduction</td>
													<td class="right num">-{fmtMoney(st.standard_or_itemized_deduction)}</td>
												</tr>
											{/if}
											{#if st.state === 'ID' || st.state_529_deduction > 0 || st.state_529_contribution > 0}
												<tr>
													<td>
														{st.state === 'ID' ? 'IDeal 529 Deduction' : 'my529 Contribution'}
														{#if st.state_529_contribution > 0}
															<span class="dim num">
																(Contributed {fmtMoney(st.state_529_contribution)})
															</span>
														{/if}
													</td>
													<td class="right num">
														{#if st.state_529_deduction > 0}
															-{fmtMoney(st.state_529_deduction)}
														{:else}
															<span class="dim">Credit below</span>
														{/if}
													</td>
												</tr>
											{/if}
											{#if st.other_state_deductions > 0}
												<tr>
													<td>Other State Deductions</td>
													<td class="right num">-{fmtMoney(st.other_state_deductions)}</td>
												</tr>
											{/if}
											<tr class="subtotal-row">
												<td><strong>{st.state_name} Taxable Income</strong></td>
												<td class="right num"><strong>{fmtMoney(st.taxable_income)}</strong></td>
											</tr>
											<tr>
												<td>
													Gross State Tax ({fmtPct(Number(st.flat_rate) * 100, 1)})
												</td>
												<td class="right num">{fmtMoney(st.gross_tax)}</td>
											</tr>
											{#each Object.entries(st.credits_breakdown || {}) as [ck, cv] (ck)}
												{#if Number(cv) > 0 || ck !== 'other_state_credits'}
													<tr>
														<td>{formatCreditKey(ck)}</td>
														<td class="right num pos">-{fmtMoney(cv)}</td>
													</tr>
												{/if}
											{/each}
											<tr class="subtotal-row">
												<td><strong>Net {st.state_name} Tax</strong></td>
												<td class="right num"><strong>{fmtMoney(st.net_tax)}</strong></td>
											</tr>
											<tr>
												<td>{st.state_name} Tax Withheld</td>
												<td class="right num">{fmtMoney(st.state_withheld)}</td>
											</tr>
											<tr class="final-row">
												<td>
													<strong>
														{st.state_refund_or_owed >= 0
															? `${st.state_name} Refund`
															: `${st.state_name} Amount Owed`}
													</strong>
												</td>
												<td
													class="right num"
													class:pos={st.state_refund_or_owed >= 0}
													class:neg={st.state_refund_or_owed < 0}
												>
													<strong style="font-size: 16px;">
														{fmtSignedMoney(st.state_refund_or_owed)}
													</strong>
												</td>
											</tr>
										</tbody>
									</table>
								</div>
							</section>
						{/each}
					</div>

				<!-- SUB-TAB 3: TAX FORMS -->
				{:else if taxSubTab === 'forms'}
					<section class="card">
						<div class="card-header">
							<div>
								<h3 class="card-title">{selectedYear} Tax Forms (W-2, 1099, 1098, 5498-SA)</h3>
								<p class="card-subtitle">
									Authoritative W-2 forms automatically override paystub projections when present
								</p>
							</div>
							<button type="button" class="btn btn-primary btn-sm" onclick={openAddTaxDocModal}>
								+ Add Tax Form
							</button>
						</div>

						{#if taxData.documents.length === 0}
							<div class="empty-state">
								No {selectedYear} tax forms recorded yet. Scan a W-2/1099 with AI or click
								<strong>+ Add Tax Form</strong>.
							</div>
						{:else}
							<div class="stack" style="gap: 10px;">
								{#each taxData.documents as doc (doc.id)}
									<div class="source-card">
										<div class="row-between">
											<div class="row" style="gap: 7px;">
												<span class="badge badge-violet">{doc.form_type}</span>
												<strong>{doc.issuer_name || 'Issuer'}</strong>
												{#if doc.recipient_name}
													<span class="muted">({doc.recipient_name})</span>
												{/if}
												{#if doc.state_code}
													<span class="badge badge-sky">{doc.state_code}</span>
												{/if}
												<span class="badge">{doc.source}</span>
											</div>
											<button
												type="button"
												class="btn btn-danger btn-xs"
												disabled={deletingTaxDocId === doc.id}
												onclick={() => deleteTaxDoc(doc.id)}
											>
												Delete
											</button>
										</div>

										<div class="row" style="gap: 6px; margin-top: 6px;">
											{#each Object.entries(doc.extracted_fields || {}) as [fk, fv] (fk)}
												{#if fv !== '' && fv !== null && fv !== undefined && Number(fv) !== 0}
													<span class="badge num">
														{fk.replaceAll('_', ' ')}:
														{typeof fv === 'number' || !Number.isNaN(Number(fv))
															? fmtMoney(Number(fv))
															: String(fv)}
													</span>
												{/if}
											{/each}
										</div>
										{#if doc.notes}
											<div class="dim" style="font-size: 12px; margin-top: 4px;">{doc.notes}</div>
										{/if}
									</div>
								{/each}
							</div>
						{/if}
					</section>

				<!-- SUB-TAB 4: LEDGER DEDUCTIONS -->
				{:else}
					<section class="card">
						<div class="card-header">
							<div>
								<h3 class="card-title">Ledger Deduction Candidates ({selectedYear})</h3>
								<p class="card-subtitle">
									Automatically scanned from your transactions (childcare, charity, property taxes,
									529, medical)
								</p>
							</div>
						</div>

						{#if taxData.detected_ledger_items.length === 0}
							<div class="empty-state">
								No potential tax-deductible transactions detected in {selectedYear} yet.
							</div>
						{:else}
							<div class="stack" style="gap: 12px;">
								{#each taxData.detected_ledger_items as bucket (bucket.bucket)}
									<div class="source-card">
										<div class="row-between">
											<div>
												<strong>{bucket.label}</strong>
												<div class="muted num" style="font-size: 12px;">
													{bucket.tx_count} transaction{bucket.tx_count === 1 ? '' : 's'} detected
												</div>
											</div>
											<div class="row" style="gap: 8px;">
												<strong class="num" style="font-size: 15.5px;">
													{fmtMoney(bucket.total_amount)}
												</strong>
												<button
													type="button"
													class="btn btn-primary btn-xs"
													onclick={() =>
														openAddAdjustmentModal({
															title: bucket.label.split('(')[0].trim(),
															type: bucket.suggested_adjustment_type,
															amount: bucket.total_amount,
															description: `Detected from ${bucket.tx_count} ledger transactions in ${selectedYear}`
														})}
												>
													+ Add to Estimator
												</button>
											</div>
										</div>

										{#if bucket.transactions.length > 0}
											<div class="table-wrap" style="margin-top: 8px;">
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
														{#each bucket.transactions as tx (tx.id)}
															<tr>
																<td class="num muted" style="white-space: nowrap;">
																	{fmtDate(tx.posted_date)}
																</td>
																<td>{tx.merchant_name || tx.description}</td>
																<td>
																	<span class="badge">{tx.category_name || 'Uncategorized'}</span>
																</td>
																<td class="right num">{fmtMoney(tx.amount)}</td>
															</tr>
														{/each}
													</tbody>
												</table>
											</div>
										{/if}
									</div>
								{/each}
							</div>
						{/if}
					</section>
				{/if}
			</div>

			<!-- RIGHT COLUMN: AI TAX ASSISTANT ("AGREE & APPLY") -->
			<aside class="card ai-rail">
				<div class="card-header">
					<div>
						<h3 class="card-title">AI Tax Assistant</h3>
						<p class="card-subtitle">
							Toggle strategies to see instant Form 1040, State &amp; W-4 impact
						</p>
					</div>
					<button
						type="button"
						class="btn btn-xs"
						onclick={() => openAddAdjustmentModal()}
					>
						+ Custom
					</button>
				</div>

				{#if taxData.adjustments.length === 0}
					<div class="empty-state">
						No strategies yet. Click <strong>Run AI Tax Audit</strong> above or add a custom
						what-if adjustment (e.g. extra 401k, HSA, or IDeal/my529 contribution).
					</div>
				{:else}
					<div class="stack" style="gap: 10px;">
						{#each taxData.adjustments as adj (adj.id)}
							{@const fedSave = Number(adj.estimated_federal_savings || 0)}
							{@const stSave = Number(adj.estimated_state_savings || 0)}
							<div class="strategy-card" class:applied={adj.is_applied}>
								<div class="row-between" style="align-items: flex-start;">
									<div style="min-width: 0; flex: 1;">
										<div class="row" style="gap: 6px;">
											<strong style="font-size: 13.5px;">{adj.title}</strong>
											{#if adj.source === 'ai'}
												<span class="badge badge-violet">AI</span>
											{/if}
											{#if adj.state_code}
												<span class="badge badge-sky">{adj.state_code}</span>
											{/if}
										</div>
										<div class="dim" style="font-size: 11.5px; margin-top: 2px;">
											{formatAdjTypeLabel(adj.adjustment_type)} ·
											<span class="num">{fmtMoney(adj.amount)}</span>
										</div>
									</div>

									<button
										type="button"
										class="btn btn-ghost btn-xs"
										title="Remove strategy"
										disabled={deletingAdjId === adj.id}
										onclick={() => deleteAdjustment(adj.id)}
									>
										✕
									</button>
								</div>

								{#if adj.description}
									<p class="muted" style="margin: 4px 0 0; font-size: 12.5px; line-height: 1.4;">
										{adj.description}
									</p>
								{/if}

								<div class="row-between" style="margin-top: 8px; padding-top: 8px; border-top: 1px solid var(--border);">
									<span class="badge badge-green num">
										Save {fmtMoney(fedSave, true)} Fed + {fmtMoney(stSave, true)} State
									</span>

									<label class="switch-wrap">
										<span class="dim" style="font-size: 11.5px; font-weight: 600;">
											{adj.is_applied ? 'Applied' : 'Apply'}
										</span>
										<button
											type="button"
											role="switch"
											aria-checked={adj.is_applied}
											aria-label="Apply {adj.title} to Estimate"
											class="switch-btn"
											class:on={adj.is_applied}
											disabled={togglingAdjId === adj.id}
											onclick={() => toggleAdjustment(adj)}
										>
											<span class="switch-thumb"></span>
										</button>
									</label>
								</div>
							</div>
						{/each}
					</div>
				{/if}

				<!-- Total Net Savings Applied Footer Banner -->
				<div class="banner banner-green" style="margin-top: 14px;">
					<div>
						<div style="font-size: 11.5px; text-transform: uppercase; letter-spacing: 0.04em; opacity: 0.9;">
							Total Net Savings Applied ({strat.applied_count})
						</div>
						<div class="num" style="font-size: 20px; font-weight: 800; margin-top: 2px;">
							{fmtMoney(strat.total_savings)}
						</div>
						<div class="num" style="font-size: 12px; opacity: 0.9;">
							Federal: {fmtMoney(strat.federal_savings)} · State: {fmtMoney(strat.state_savings)}
						</div>
					</div>
				</div>
			</aside>
		</div>

		<!-- Non-intrusive Planning Disclaimer -->
		<p class="disclaimer">{taxData.disclaimer}</p>
	{/if}
{/if}

<!-- ======================================================================= -->
<!-- MODAL: ADD MANUAL PAYSTUB                                               -->
<!-- ======================================================================= -->
{#if showPaystubModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add Manual Paystub">
		<form class="modal modal-lg themed-form" onsubmit={saveManualPaystub}>
			<div class="modal-header">
				<h3 class="modal-title">Add Manual Paystub</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showPaystubModal = false)}>
					✕
				</button>
			</div>

			<div class="field">
				<label for="ps-src">Income Source (Optional)</label>
				<select
					id="ps-src"
					value={psSourceId}
					onchange={(e) => applySourceDefaultsToPaystub((e.currentTarget as HTMLSelectElement).value)}
				>
					<option value="">— Leave blank to auto-match / create —</option>
					{#each incomeData?.income_sources ?? [] as src (src.id)}
						<option value={String(src.id)}>
							{sourceDisplayLabel(src)} ({fmtMoney(src.net_per_paycheck)}/check)
						</option>
					{/each}
				</select>
				<small class="field-hint">Auto-matches or creates Person @ Company if blank</small>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-earner">Earner Name</label>
					<input id="ps-earner" type="text" required placeholder="e.g. Jason" bind:value={psEarner} />
				</div>
				<div class="field">
					<label for="ps-emp">Employer</label>
					<input id="ps-emp" type="text" placeholder="Company name" bind:value={psEmployer} />
				</div>
				<div class="field">
					<label for="ps-date">Pay Date</label>
					<input id="ps-date" type="date" required bind:value={psDate} />
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-gross">Gross Pay</label>
					<MoneyInput id="ps-gross" bind:value={psGross} />
				</div>
				<div class="field">
					<label for="ps-trad">Trad 401(k)</label>
					<MoneyInput id="ps-trad" bind:value={psTrad401k} />
				</div>
				<div class="field">
					<label for="ps-roth">Roth 401(k)</label>
					<MoneyInput id="ps-roth" bind:value={psRoth401k} />
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-match">Employer 401(k) Match</label>
					<MoneyInput id="ps-match" bind:value={psEmployerMatch} />
				</div>
				<div class="field">
					<label for="ps-hsa">Employee HSA</label>
					<MoneyInput id="ps-hsa" bind:value={psHsaEmployee} />
				</div>
				<div class="field">
					<label for="ps-hsa-er">Employer HSA</label>
					<MoneyInput id="ps-hsa-er" bind:value={psHsaEmployer} />
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-health">Health Insurance</label>
					<MoneyInput id="ps-health" bind:value={psHealthIns} />
				</div>
				<div class="field">
					<label for="ps-fsa">Dependent Care FSA</label>
					<MoneyInput id="ps-fsa" bind:value={psFsaDepCare} />
				</div>
				<div class="field">
					<label for="ps-state-code">Withholding State</label>
					<select id="ps-state-code" bind:value={psStateCode}>
						<option value="ID">Idaho (ID)</option>
						<option value="UT">Utah (UT)</option>
					</select>
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-fed">Federal Tax</label>
					<MoneyInput id="ps-fed" bind:value={psFedTax} />
				</div>
				<div class="field">
					<label for="ps-st">State Tax ({psStateCode})</label>
					<MoneyInput id="ps-st" bind:value={psStateTax} />
				</div>
				<div class="field">
					<label for="ps-local">Local Tax Withheld</label>
					<MoneyInput id="ps-local" bind:value={psLocalTax} />
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ps-ss">Social Security</label>
					<MoneyInput id="ps-ss" bind:value={psSsTax} />
				</div>
				<div class="field">
					<label for="ps-med">Medicare</label>
					<MoneyInput id="ps-med" bind:value={psMedTax} />
				</div>
				<div class="field">
					<label for="ps-net">Net Pay</label>
					<MoneyInput id="ps-net" bind:value={psNetPay} />
				</div>
			</div>

			<div class="row-between" style="gap: 10px;">
				<div class="field" style="flex: 1;">
					<label for="ps-notes">Notes</label>
					<input id="ps-notes" type="text" placeholder="Optional note" bind:value={psNotes} />
				</div>
				<div class="field" style="justify-content: flex-end; flex-shrink: 0;">
					<button type="button" class="btn btn-sm" onclick={autoCalcPaystubNet}>
						Auto-Calc Net
					</button>
				</div>
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showPaystubModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingStub}>
					{savingStub ? 'Saving…' : 'Save Paystub'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- ======================================================================= -->
<!-- MODAL: ADD / EDIT INCOME SOURCE                                         -->
<!-- ======================================================================= -->
{#if showSourceModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Income Source">
		<form class="modal modal-lg themed-form" onsubmit={saveIncomeSource}>
			<div class="modal-header">
				<div>
					<h3 class="modal-title">
						{editingSourceId !== null ? 'Edit Income Source' : 'Add Income Source'}
					</h3>
					<p class="dim" style="margin: 2px 0 0; font-size: 12px;">
						Profile label:
						<strong style="color: var(--text);">
							{srcComputedLabel || 'Person @ Company'}
						</strong>
					</p>
				</div>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showSourceModal = false)}>
					✕
				</button>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="src-earner">Earner Name</label>
					<input id="src-earner" type="text" required placeholder="e.g. Jason" bind:value={srcEarner} />
				</div>
				<div class="field">
					<label for="src-emp">Company / Employer</label>
					<input
						id="src-emp"
						type="text"
						placeholder="e.g. Acme Corp"
						bind:value={srcEmployer}
					/>
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="src-cad">Pay Cadence</label>
					<select id="src-cad" bind:value={srcCadence}>
						<option value="weekly">Weekly (52/yr)</option>
						<option value="biweekly">Biweekly (26/yr)</option>
						<option value="semi_monthly">Semi-Monthly (24/yr)</option>
						<option value="monthly">Monthly (12/yr)</option>
						<option value="quarterly">Quarterly (4/yr)</option>
						<option value="annual">Annual (1/yr)</option>
					</select>
				</div>
				<div class="field">
					<label for="src-net">Net per Paycheck</label>
					<MoneyInput id="src-net" bind:value={srcNetPerCheck} />
				</div>
				<div class="field">
					<label for="src-gross">Gross Annual Salary</label>
					<MoneyInput id="src-gross" bind:value={srcGrossAnnual} />
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="src-ret">401(k) / Check (Optional)</label>
					<MoneyInput id="src-ret" bind:value={srcRetPerCheck} />
				</div>
				<div class="field">
					<label for="src-match">Employer Match / Check (Optional)</label>
					<MoneyInput id="src-match" bind:value={srcMatchPerCheck} />
				</div>
			</div>

			<label class="checkbox-row">
				<input type="checkbox" bind:checked={srcFirstOfMonth} />
				<span>1st of Month Paycheck (feeds Budget 1st-of-month EOM Surplus baseline)</span>
			</label>

			<!-- Integrated Bonus Plan (Optional) -->
			<div class="modal-section stack" style="gap: 10px;">
				<div class="row-between">
					<div>
						<strong style="font-size: 13.5px;">Bonus Plan (Optional)</strong>
						<div class="dim" style="font-size: 11.5px;">
							Models quarterly, semi-annual, or annual bonuses under this Person @ Company profile
						</div>
					</div>
					{#if srcBonusCadence !== 'none'}
						<span class="badge badge-violet">{BONUS_CADENCE_LABELS[srcBonusCadence]}</span>
					{/if}
				</div>

				<div class="form-row">
					<div class="field">
						<label for="src-b-cad">Bonus Cadence</label>
						<select id="src-b-cad" bind:value={srcBonusCadence}>
							<option value="none">None</option>
							<option value="quarterly">Quarterly (4/yr)</option>
							<option value="semi_annual">Semi-Annual (2/yr)</option>
							<option value="annual">Annual (1/yr)</option>
						</select>
					</div>

					{#if srcBonusCadence !== 'none'}
						<div class="field">
							<label for="src-b-mode">Bonus Structure</label>
							<select id="src-b-mode" bind:value={srcBonusMode}>
								<option value="fixed">Fixed Dollar per Payout</option>
								<option value="percent_of_salary">Percentage of Annual Salary</option>
							</select>
						</div>
					{/if}
				</div>

				{#if srcBonusCadence !== 'none'}
					<div class="form-row-3">
						{#if srcBonusMode === 'fixed'}
							<div class="field">
								<label for="src-b-fixed">Fixed Gross per Payout</label>
								<MoneyInput id="src-b-fixed" placeholder="2500.00" bind:value={srcBonusFixedAmount} />
							</div>
						{:else}
							<div class="field">
								<label for="src-b-pct">Target Bonus % of Salary</label>
								<MoneyInput
									id="src-b-pct"
									mode="percent"
									placeholder="10"
									decimals={2}
									bind:value={srcBonusTargetPct}
								/>
							</div>
						{/if}

						<div class="field">
							<label for="src-b-tax">Est. Bonus Tax Rate (%)</label>
							<MoneyInput
								id="src-b-tax"
								mode="percent"
								placeholder="30"
								decimals={2}
								bind:value={srcBonusTaxRatePct}
							/>
						</div>

						<div class="field">
							<label for="src-b-401k">Bonus 401(k) Contribution (%)</label>
							<MoneyInput
								id="src-b-401k"
								mode="percent"
								placeholder="0"
								decimals={2}
								bind:value={srcBonus401kPct}
							/>
						</div>
					</div>

					<div class="field">
						<div class="row-between">
							<label for="src-b-perf" style="margin: 0;">Performance Factor</label>
							<span class="num" style="font-size: 12.5px; font-weight: 700; color: var(--text);">
								{srcBonusPerfPct}%
								<span class="dim">({formatPerfDelta(srcBonusPerfPct)})</span>
							</span>
						</div>
						<input
							id="src-b-perf"
							type="range"
							class="perf-slider"
							min="0"
							max="200"
							step="1"
							bind:value={srcBonusPerfPct}
						/>
						<div class="perf-slider-scale num dim">
							<span>0% (-100%)</span>
							<span>100% (Target)</span>
							<span>200% (+100%)</span>
						</div>
					</div>

					{#if srcBonusMode === 'percent_of_salary' && srcGrossAnnual <= 0}
						<div class="banner banner-amber" style="padding: 8px 11px; font-size: 12px;">
							Enter a <strong>Gross Annual Salary</strong> above to calculate your percentage-based bonus preview.
						</div>
					{/if}

					<div class="bonus-preview-banner num">
						<span>
							Est. Gross <strong>{fmtMoney(modalBonusPreview.gross_per_payout)}</strong>/payout
						</span>
						<span class="dim">→</span>
						<span>
							401(k) <strong>-{fmtMoney(modalBonusPreview.est_401k_per_payout)}</strong>
						</span>
						<span class="dim">→</span>
						<span>
							Taxes <strong class="neg">-{fmtMoney(modalBonusPreview.est_taxes_per_payout)}</strong>
						</span>
						<span class="dim">→</span>
						<span>
							Est. Net <strong class="pos">{fmtMoney(modalBonusPreview.net_per_payout)}</strong>/payout
							<span class="pos">({fmtMoney(modalBonusPreview.net_annual)}/yr)</span>
						</span>
					</div>
				{/if}
			</div>

			<div class="field">
				<label for="src-notes">Notes</label>
				<input id="src-notes" type="text" placeholder="Optional note" bind:value={srcNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showSourceModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingSource}>
					{savingSource ? 'Saving…' : 'Save Source'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- ======================================================================= -->
<!-- MODAL: EDIT TAX PROFILE & MULTI-STATE RESIDENCY                         -->
<!-- ======================================================================= -->
{#if showProfileModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Edit Tax Profile and States">
		<form class="modal modal-lg themed-form" onsubmit={saveProfile}>
			<div class="modal-header">
				<h3 class="modal-title">{selectedYear} Tax Profile &amp; Multi-State Splits</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showProfileModal = false)}>
					✕
				</button>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="tp-status">Filing Status</label>
					<select id="tp-status" bind:value={profFilingStatus}>
						<option value="mfj">Married Filing Jointly (MFJ)</option>
						<option value="single">Single</option>
						<option value="hoh">Head of Household (HOH)</option>
						<option value="mfs">Married Filing Separately (MFS)</option>
					</select>
				</div>
				<div class="field">
					<label for="tp-notes">Profile Notes</label>
					<input id="tp-notes" type="text" placeholder="e.g. Moving Boise -> SLC mid-2027" bind:value={profNotes} />
				</div>
			</div>

			<!-- Dependents -->
			<div class="modal-section">
				<div class="row-between" style="margin-bottom: 8px;">
					<strong style="font-size: 13.5px;">Dependents</strong>
					<button
						type="button"
						class="btn btn-xs"
						onclick={() => {
							profDependents = [
								...profDependents,
								{ name: `Child ${profDependents.length + 1}`, birth_year: 2022, is_other_dependent: false }
							];
						}}
					>
						+ Add Dependent
					</button>
				</div>

				{#if profDependents.length === 0}
					<p class="dim" style="margin: 0; font-size: 12.5px;">No dependents listed.</p>
				{:else}
					<div class="stack" style="gap: 8px;">
						{#each profDependents as dep, idx (idx)}
							<div class="dep-row">
								<input type="text" placeholder="Name" bind:value={dep.name} />
								<input
									type="number"
									min="1920"
									max="2035"
									placeholder="Birth Year"
									bind:value={dep.birth_year}
								/>
								<label class="checkbox-row" style="font-size: 12px;">
									<input type="checkbox" bind:checked={dep.is_other_dependent} />
									<span>Other Dep</span>
								</label>
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									onclick={() => {
										profDependents = profDependents.filter((_, i) => i !== idx);
									}}
								>
									✕
								</button>
							</div>
						{/each}
					</div>
				{/if}
			</div>

			<!-- State Residency Splits -->
			<div class="modal-section">
				<div class="row-between" style="margin-bottom: 8px;">
					<strong style="font-size: 13.5px;">State Residency Splits (Part-Year Support)</strong>
					<button
						type="button"
						class="btn btn-xs"
						onclick={() => {
							profResidencies = [
								...profResidencies,
								{
									state: 'UT',
									start_date: `${selectedYear}-07-01`,
									end_date: `${selectedYear}-12-31`,
									sharePct: 50
								}
							];
						}}
					>
						+ Add State Row
					</button>
				</div>

				<div class="row" style="gap: 6px; margin-bottom: 10px;">
					<button type="button" class="chip" onclick={apply2027MovePreset}>
						2027 Move: ID (Jan–Jun) + UT (Jul–Dec)
					</button>
					<button type="button" class="chip" onclick={() => applyFullYearStatePreset('ID')}>
						Full-Year ID (100%)
					</button>
					<button type="button" class="chip" onclick={() => applyFullYearStatePreset('UT')}>
						Full-Year UT (100%)
					</button>
				</div>

				<div class="stack" style="gap: 8px;">
					{#each profResidencies as row, idx (idx)}
						<div class="residency-row">
							<select bind:value={row.state} aria-label="State">
								<option value="ID">ID — Idaho</option>
								<option value="UT">UT — Utah</option>
								<option value="WA">WA — Washington</option>
								<option value="TX">TX — Texas</option>
								<option value="NV">NV — Nevada</option>
								<option value="WY">WY — Wyoming</option>
							</select>
							<input type="date" aria-label="Start Date" bind:value={row.start_date} />
							<input type="date" aria-label="End Date" bind:value={row.end_date} />
							<div class="row" style="gap: 4px; flex-wrap: nowrap;">
								<input
									type="number"
									min="0"
									max="100"
									step="1"
									aria-label="Income share percent"
									bind:value={row.sharePct}
									style="width: 72px;"
								/>
								<span class="dim">%</span>
							</div>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								disabled={profResidencies.length <= 1}
								onclick={() => {
									profResidencies = profResidencies.filter((_, i) => i !== idx);
								}}
							>
								✕
							</button>
						</div>
					{/each}
				</div>
			</div>

			<!-- Optional Line Overrides -->
			<details class="modal-section">
				<summary style="cursor: pointer; font-weight: 600; font-size: 13px;">
					Optional Form 1040 Line Overrides (leave blank for automatic)
				</summary>
				<div class="form-row-3" style="margin-top: 10px;">
					<div class="field">
						<label for="ov-wages">Wages Override</label>
						<input id="ov-wages" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideWages} />
					</div>
					<div class="field">
						<label for="ov-fed">Fed Withheld Override</label>
						<input id="ov-fed" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideFedWithheld} />
					</div>
					<div class="field">
						<label for="ov-method">Deduction Method</label>
						<select id="ov-method" bind:value={profForceDeduction}>
							<option value="">Auto (Higher Wins)</option>
							<option value="standard">Force Standard</option>
							<option value="itemized">Force Itemized</option>
						</select>
					</div>
					<div class="field">
						<label for="ov-mort">Mortgage Interest</label>
						<input id="ov-mort" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideMortgageInt} />
					</div>
					<div class="field">
						<label for="ov-prop">Property Taxes</label>
						<input id="ov-prop" type="number" step="0.01" placeholder="Auto" bind:value={profOverridePropTax} />
					</div>
					<div class="field">
						<label for="ov-char">Charitable Donations</label>
						<input id="ov-char" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideCharitable} />
					</div>
					<div class="field">
						<label for="ov-care">Dependent Care (2441)</label>
						<input id="ov-care" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideDepCare} />
					</div>
					<div class="field">
						<label for="ov-id529">Idaho IDeal 529</label>
						<input id="ov-id529" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideId529} />
					</div>
					<div class="field">
						<label for="ov-ut529">Utah my529</label>
						<input id="ov-ut529" type="number" step="0.01" placeholder="Auto" bind:value={profOverrideUt529} />
					</div>
				</div>
			</details>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showProfileModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingProfile}>
					{savingProfile ? 'Saving…' : 'Save Profile & Recalculate'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- ======================================================================= -->
<!-- MODAL: ADD TAX FORM (W-2 / 1099 / 1098 / 5498-SA)                       -->
<!-- ======================================================================= -->
{#if showTaxDocModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add Tax Form">
		<form class="modal themed-form" onsubmit={saveTaxDocument}>
			<div class="modal-header">
				<h3 class="modal-title">Add {selectedYear} Tax Form</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showTaxDocModal = false)}>
					✕
				</button>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="td-type">Form Type</label>
					<select id="td-type" bind:value={tdFormType}>
						{#each TAX_FORM_TYPES as ft (ft)}
							<option value={ft}>{ft}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="td-issuer">Issuer / Payer</label>
					<input id="td-issuer" type="text" required placeholder="e.g. Employer / Fidelity" bind:value={tdIssuer} />
				</div>
				<div class="field">
					<label for="td-state">State</label>
					<input id="td-state" type="text" maxlength="2" placeholder="ID" bind:value={tdStateCode} />
				</div>
			</div>

			<div class="field">
				<label for="td-recip">Recipient (Optional)</label>
				<input id="td-recip" type="text" placeholder="Earner or Household" bind:value={tdRecipient} />
			</div>

			{#if tdFormType === 'W-2'}
				<div class="form-row">
					<div class="field">
						<label for="td-f1">Box 1 Wages</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Box 2 Federal Withheld</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
					<div class="field">
						<label for="td-f3">Box 17 State Tax Withheld</label>
						<MoneyInput id="td-f3" bind:value={tdField3} />
					</div>
					<div class="field">
						<label for="td-f4">Box 10 Dependent Care FSA</label>
						<MoneyInput id="td-f4" bind:value={tdField4} />
					</div>
				</div>
			{:else if tdFormType === '1099-INT'}
				<div class="form-row">
					<div class="field">
						<label for="td-f1">Box 1 Taxable Interest</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Box 4 Federal Withheld</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
				</div>
			{:else if tdFormType === '1099-DIV'}
				<div class="form-row">
					<div class="field">
						<label for="td-f1">Box 1a Ordinary Dividends</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Box 1b Qualified Dividends</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
					<div class="field">
						<label for="td-f3">Box 2a Cap Gain Dist</label>
						<MoneyInput id="td-f3" bind:value={tdField3} />
					</div>
					<div class="field">
						<label for="td-f4">Box 4 Federal Withheld</label>
						<MoneyInput id="td-f4" bind:value={tdField4} />
					</div>
				</div>
			{:else if tdFormType === '1099-B'}
				<div class="form-row-3">
					<div class="field">
						<label for="td-f1">Short-Term Gain</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Long-Term Gain</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
					<div class="field">
						<label for="td-f3">Federal Withheld</label>
						<MoneyInput id="td-f3" bind:value={tdField3} />
					</div>
				</div>
			{:else if tdFormType === '1098'}
				<div class="form-row">
					<div class="field">
						<label for="td-f1">Box 1 Mortgage Interest</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Box 10 Property Taxes</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
				</div>
			{:else if tdFormType === '1098-E'}
				<div class="field">
					<label for="td-f1">Box 1 Student Loan Interest</label>
					<MoneyInput id="td-f1" bind:value={tdField1} />
				</div>
			{:else if tdFormType === '5498-SA'}
				<div class="field">
					<label for="td-f1">Box 2 Direct HSA Contributions</label>
					<MoneyInput id="td-f1" bind:value={tdField1} />
				</div>
			{:else if tdFormType === '1098-T'}
				<div class="field">
					<label for="td-f1">Estimated Education Credit</label>
					<MoneyInput id="td-f1" bind:value={tdField1} />
				</div>
			{:else}
				<div class="form-row-3">
					<div class="field">
						<label for="td-f1">Box 1 Amount / Comp</label>
						<MoneyInput id="td-f1" bind:value={tdField1} />
					</div>
					<div class="field">
						<label for="td-f2">Federal Withheld</label>
						<MoneyInput id="td-f2" bind:value={tdField2} />
					</div>
					<div class="field">
						<label for="td-f3">State Withheld</label>
						<MoneyInput id="td-f3" bind:value={tdField3} />
					</div>
				</div>
			{/if}

			<div class="field">
				<label for="td-notes">Notes</label>
				<input id="td-notes" type="text" bind:value={tdNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showTaxDocModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingTaxDoc}>
					{savingTaxDoc ? 'Saving…' : 'Save Tax Form'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- ======================================================================= -->
<!-- MODAL: ADD CUSTOM TAX ADJUSTMENT                                        -->
<!-- ======================================================================= -->
{#if showAdjModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add Custom Tax Adjustment">
		<form class="modal themed-form" onsubmit={saveCustomAdjustment}>
			<div class="modal-header">
				<h3 class="modal-title">Add Custom Tax Strategy ({selectedYear})</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAdjModal = false)}>
					✕
				</button>
			</div>

			<div class="field">
				<label for="adj-title">Strategy Title</label>
				<input
					id="adj-title"
					type="text"
					required
					placeholder="e.g. Max Idaho IDeal 529 Contribution"
					bind:value={adjTitle}
				/>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="adj-type">Adjustment Type</label>
					<select id="adj-type" bind:value={adjType}>
						{#each ADJUSTMENT_TYPES as at (at.value)}
							<option value={at.value}>{at.label}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="adj-amt">Amount</label>
					<MoneyInput id="adj-amt" bind:value={adjAmount} />
				</div>
			</div>

			<div class="field">
				<label for="adj-st">Target State (Optional — leave blank for Federal)</label>
				<select id="adj-st" bind:value={adjStateCode}>
					<option value="">Federal / Auto-Primary State</option>
					<option value="ID">Idaho (ID)</option>
					<option value="UT">Utah (UT)</option>
				</select>
			</div>

			<div class="field">
				<label for="adj-desc">Description</label>
				<textarea
					id="adj-desc"
					rows="2"
					placeholder="Notes on eligibility or how to execute before Dec 31"
					bind:value={adjDescription}
				></textarea>
			</div>

			<label class="checkbox-row">
				<input type="checkbox" bind:checked={adjApplyNow} />
				<span>Apply to {selectedYear} Estimate immediately</span>
			</label>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAdjModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingAdj}>
					{savingAdj ? 'Computing…' : 'Save & Estimate Savings'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.themed-form :global(input[type='text']),
	.themed-form :global(input[type='number']),
	.themed-form :global(input[type='date']),
	.themed-form :global(input[type='search']),
	.themed-form :global(select),
	.themed-form :global(textarea) {
		background: var(--input-bg);
		color: var(--text);
		border-color: var(--border-strong);
		color-scheme: inherit;
	}

	.field-hint {
		display: block;
		margin-top: 2px;
		font-size: 11.5px;
		color: var(--text-dim);
	}

	.v2-kpi {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--radius);
		padding: 15px 17px;
		box-shadow: var(--shadow);
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.v2-kpi.accent {
		border-color: var(--emerald-border);
		background: linear-gradient(180deg, var(--emerald-bg), var(--surface));
	}

	/* Annual Distributions */
	.dist-empty {
		display: flex;
		flex-direction: column;
		align-items: center;
		text-align: center;
		padding: 18px 16px;
	}

	.dist-group {
		display: flex;
		flex-direction: column;
		gap: 9px;
	}

	.dist-group-header {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
		padding-bottom: 4px;
		border-bottom: 1px solid var(--border);
	}

	.dist-group-title {
		font-size: 12px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-muted);
	}

	.cap-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 13px 14px;
		display: flex;
		flex-direction: column;
		gap: 7px;
	}

	.compact-dist-card {
		padding: 11px 13px;
		gap: 6px;
	}

	.employer-subtext {
		font-size: 11.5px;
		color: var(--text-muted);
		padding-top: 4px;
		border-top: 1px dashed var(--border);
	}

	.cap-bar-track {
		position: relative;
		width: 100%;
		height: 9px;
		border-radius: 999px;
		background: var(--surface-solid);
		border: 1px solid var(--border);
		overflow: hidden;
	}

	.tax-bar-track {
		height: 10px;
		background: var(--surface);
		border-color: var(--border-strong);
	}

	.cap-bar-proj {
		position: absolute;
		inset: 0 auto 0 0;
		background: var(--sky-border);
		border-radius: 999px;
	}

	.cap-bar-ytd {
		position: relative;
		height: 100%;
		background: var(--emerald);
		border-radius: 999px;
		transition: width 0.25s ease;
	}

	.cap-bar-ytd.warn-fill {
		background: var(--amber);
	}

	.cap-bar-ytd.danger-fill {
		background: var(--red);
	}

	/* Dynamic Bonus Forecast Sub-Panel & Modal Preview */
	.bonus-panel {
		margin-top: 10px;
		padding: 10px 11px;
		background: var(--surface);
		border: 1px solid var(--border-strong);
		border-radius: 10px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.bonus-title {
		font-size: 11.5px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}

	.perf-slider-wrap {
		display: flex;
		flex-direction: column;
		gap: 3px;
	}

	.perf-slider {
		width: 100%;
		margin: 2px 0;
		accent-color: var(--emerald);
		cursor: pointer;
	}

	.perf-slider-scale {
		display: flex;
		justify-content: space-between;
		font-size: 10.5px;
	}

	.bonus-flow {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 6px;
	}

	@media (max-width: 560px) {
		.bonus-flow {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}

	.bonus-step {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 6px 8px;
		display: flex;
		flex-direction: column;
		gap: 1px;
		font-size: 12px;
	}

	.bonus-step.net {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}

	.bonus-step-label {
		font-size: 10px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}

	.bonus-ytd-bar {
		padding-top: 6px;
		border-top: 1px dashed var(--border);
		font-size: 11.5px;
	}

	.bonus-preview-banner {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px 8px;
		padding: 9px 12px;
		border-radius: 9px;
		background: var(--surface);
		border: 1px solid var(--emerald-border);
		color: var(--text);
		font-size: 12.5px;
	}

	/* Income Split Layout */
	.income-split {
		display: grid;
		grid-template-columns: 1.55fr 1fr;
		gap: 16px;
		align-items: start;
	}

	@media (max-width: 1020px) {
		.income-split {
			grid-template-columns: 1fr;
		}
	}

	/* Expandable Paystub Cards */
	.expand-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		overflow: hidden;
		transition: border-color 0.14s ease;
	}

	.expand-card.expanded {
		border-color: var(--emerald-border);
	}

	.expand-card-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 12px 14px;
	}

	.expand-toggle {
		flex: 1;
		min-width: 0;
		display: flex;
		align-items: center;
		gap: 10px;
		background: transparent;
		border: none;
		padding: 0;
		color: var(--text);
		font-family: var(--font-sans);
		cursor: pointer;
	}

	.chevron {
		display: inline-block;
		color: var(--text-muted);
		font-size: 14px;
		transition: transform 0.14s ease;
		flex-shrink: 0;
	}

	.chevron.open {
		transform: rotate(90deg);
		color: var(--emerald-bright);
	}

	.expand-body {
		padding: 12px 14px 14px;
		border-top: 1px solid var(--border);
		background: var(--surface-solid);
	}

	.waterfall-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 10px;
	}

	@media (max-width: 640px) {
		.waterfall-grid {
			grid-template-columns: 1fr;
		}
		.expand-card-top {
			flex-direction: column;
			align-items: stretch;
		}
	}

	.wf-group {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 10px 12px;
		display: flex;
		flex-direction: column;
		gap: 5px;
	}

	.wf-heading {
		font-size: 11px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-muted);
		margin-bottom: 2px;
	}

	.wf-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		font-size: 12.5px;
	}

	.wf-net {
		margin-top: 4px;
		padding-top: 6px;
		border-top: 1px solid var(--border-strong);
		font-size: 13.5px;
	}

	.source-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 12px 13px;
	}

	/* Tax Estimator Workspace */
	.tax-workspace {
		display: grid;
		grid-template-columns: 1.55fr 1fr;
		gap: 16px;
		align-items: start;
	}

	@media (max-width: 1080px) {
		.tax-workspace {
			grid-template-columns: 1fr;
		}
	}

	.ai-rail {
		position: sticky;
		top: calc(var(--topbar-h) + 14px);
	}

	@media (max-width: 1080px) {
		.ai-rail {
			position: static;
		}
	}

	.worksheet-table td {
		padding: 8px 10px;
	}

	.line-no {
		width: 58px;
		color: var(--text-dim);
		font-size: 12px;
		font-weight: 600;
	}

	.subtotal-row {
		background: var(--surface-2);
	}

	.final-row {
		background: var(--emerald-bg);
	}

	.deduction-compare {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 10px;
		margin-top: 12px;
	}

	@media (max-width: 680px) {
		.deduction-compare {
			grid-template-columns: 1fr;
		}
	}

	.deduction-box {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 12px 14px;
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.deduction-box.winner {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}

	.deduction-amt {
		font-size: 20px;
		font-weight: 800;
		letter-spacing: -0.02em;
	}

	.itemized-mini {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 4px 8px;
		font-size: 11.5px;
		color: var(--text-muted);
	}

	.bracket-row {
		display: flex;
		align-items: center;
		gap: 10px;
	}

	/* Strategy Cards & Toggle Switch */
	.strategy-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 12px 13px;
		transition: border-color 0.14s ease, background 0.14s ease;
	}

	.strategy-card.applied {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}

	.switch-wrap {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		cursor: pointer;
	}

	.switch-btn {
		position: relative;
		width: 40px;
		height: 22px;
		border-radius: 999px;
		border: 1px solid var(--border-strong);
		background: var(--surface-solid);
		cursor: pointer;
		padding: 0;
		transition: background 0.15s ease, border-color 0.15s ease;
	}

	.switch-btn.on {
		background: var(--emerald);
		border-color: var(--emerald);
	}

	.switch-thumb {
		position: absolute;
		top: 2px;
		left: 2px;
		width: 16px;
		height: 16px;
		border-radius: 999px;
		background: var(--text);
		transition: transform 0.15s ease;
	}

	.switch-btn.on .switch-thumb {
		transform: translateX(18px);
		background: #ffffff;
	}

	.modal-section {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 12px 14px;
	}

	.dep-row {
		display: grid;
		grid-template-columns: 1.4fr 110px auto auto;
		gap: 8px;
		align-items: center;
	}

	.residency-row {
		display: grid;
		grid-template-columns: 1.1fr 1fr 1fr auto auto;
		gap: 8px;
		align-items: center;
	}

	@media (max-width: 680px) {
		.dep-row,
		.residency-row {
			grid-template-columns: 1fr 1fr;
		}
	}

	.disclaimer {
		margin: 4px 0 0;
		font-size: 11.5px;
		color: var(--text-dim);
		text-align: center;
		line-height: 1.45;
	}
</style>
