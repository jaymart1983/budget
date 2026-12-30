<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtPct,
		type Account,
		type Holding,
		type LinkedAssetSummary,
		type LinkedLoanSummary,
		type LoanPIEstimate
	} from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import { appState } from '$lib/state.svelte';

	// -------------------------------------------------------------------------
	// Types matching budget/api/wealth_v2.py & calculators.py
	// -------------------------------------------------------------------------
	interface AssetProfile {
		id?: number;
		account_id: number;
		asset_class: 'real_estate' | 'vehicle' | 'rv_trailer' | 'other';
		address: string;
		zip_code: string;
		bedrooms: number | null;
		bathrooms: number | null;
		sqft: number | null;
		vin: string;
		year: number | null;
		make: string;
		model: string;
		trim: string;
		mileage: number | null;
		condition: string;
		auto_valuate: boolean;
		last_valuated_at?: string | null;
		notes: string;
	}

	interface ValuationCitation {
		title?: string;
		url?: string;
		uri?: string;
	}

	interface AssetValuation {
		id: number;
		account_id: number;
		valuation_date: string;
		estimated_value: number;
		low_value?: number | null;
		high_value?: number | null;
		source: 'gemini_search' | 'manual' | 'nhtsa_vin' | string;
		status: 'applied' | 'needs_review' | 'rejected' | string;
		summary: string;
		citations?: Array<ValuationCitation | string>;
		created_at?: string;
	}

	interface WealthAssetAccount extends Account {
		asset_profile?: AssetProfile | null;
		asset_valuations?: AssetValuation[];
		linked_loans?: LinkedLoanSummary[];
		linked_debt_total?: number;
		net_equity?: number;
	}

	interface AvailableLoanOption {
		id: number;
		code: string;
		name: string;
		account_type: string;
		institution_name: string;
		balance_abs: number;
		linked_asset_id?: number | null;
	}

	interface NetWorthSummary {
		total_assets: number;
		total_liabilities: number;
		net_worth: number;
		liquid_cash: number;
		investments: number;
		physical_assets: number;
	}

	interface DebtProfile {
		id?: number;
		account_id: number;
		apr: number;
		scheduled_payment: number;
		escrow_monthly?: number;
		pmi_monthly?: number;
		escrow_balance?: number | null;
		property_tax_monthly?: number;
		insurance_monthly?: number;
		payoff_date: string | null;
		payment_match_pattern: string;
		auto_amortize: boolean;
		last_amortized_tx_id?: number | null;
		last_amortized_date?: string | null;
		last_reconciled_at?: string | null;
		tax_interest_category: 'none' | 'mortgage_1098' | 'student_loan_1098e' | 'heloc';
		notes: string;
	}

	interface DebtReconciliation {
		id: number;
		account_id: number;
		reconcile_date: string;
		kind: 'auto_payment' | 'manual_reconcile' | 'statement_upload' | string;
		previous_balance: number;
		new_balance: number;
		payment_amount?: number | null;
		principal_paid?: number | null;
		interest_paid?: number | null;
		escrow_paid?: number | null;
		transaction_id?: number | null;
		notes: string;
		created_at?: string;
	}

	interface WealthDebtAccount extends Account {
		debt_profile?: DebtProfile | null;
		reconciliations?: DebtReconciliation[];
		balance_abs: number;
		effective_apr_pct: number;
		monthly_interest_est: number;
		linked_asset?: LinkedAssetSummary | null;
		loan_estimate?: LoanPIEstimate | null;
	}

	interface DebtSummary {
		total_debt: number;
		monthly_interest_est: number;
		weighted_apr: number;
		debt_count: number;
	}

	interface PlannerDebtEntry {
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

	interface StrategyResult {
		months: number;
		debt_free_date: string;
		total_interest: number;
		total_paid: number;
		capped: boolean;
		order: PayoffOrderRow[];
	}

	// -------------------------------------------------------------------------
	// Main Tab & Core Data State
	// -------------------------------------------------------------------------
	let activeTab = $state<'assets' | 'debts' | 'planning'>('assets');
	let assets = $state<WealthAssetAccount[]>([]);
	let availableLoanAccounts = $state<AvailableLoanOption[]>([]);
	let linkingAssetId = $state<number | null>(null);
	let hiddenAccounts = $state<Account[]>([]);
	let nwSummary = $state<NetWorthSummary>({
		total_assets: 0,
		total_liabilities: 0,
		net_worth: 0,
		liquid_cash: 0,
		investments: 0,
		physical_assets: 0
	});
	let debts = $state<WealthDebtAccount[]>([]);
	let debtSummary = $state<DebtSummary>({
		total_debt: 0,
		monthly_interest_est: 0,
		weighted_apr: 0,
		debt_count: 0
	});

	let loading = $state(true);
	let syncing = $state(false);
	let errorMsg = $state('');

	// Hidden drawer & holdings / reconciliation expansions
	let showHidden = $state(false);
	let hidingId = $state<number | null>(null);
	let restoringId = $state<number | null>(null);
	let holdingsByAccount = $state<Record<number, Holding[]>>({});
	let expandedHoldings = $state<Record<number, boolean>>({});
	let expandedRecHistory = $state<Record<number, boolean>>({});

	// Valuation & Amortization busy states
	let valuatingId = $state<number | null>(null);
	let applyingValId = $state<number | null>(null);
	let amortizingId = $state<number | null>(null);

	// Inline balance edit
	let editingBalanceId = $state<number | null>(null);
	let editBalanceNum = $state(0);
	let savingBalance = $state(false);

	// Add Asset / Account Modal
	let showAddModal = $state(false);
	let addPresetPhysical = $state(false);
	let accCode = $state('');
	let accName = $state('');
	let accType = $state<Account['account_type']>('checking');
	let addAssetClass = $state<'real_estate' | 'vehicle' | 'rv_trailer' | 'other'>('real_estate');
	let accBalance = $state(0);
	let accCreditLimit = $state(0);
	let accApr = $state(0);
	let accNotes = $state('');
	let addAddress = $state('');
	let addZip = $state('');
	let addSqft = $state('');
	let addVin = $state('');
	let addYear = $state('');
	let addMake = $state('');
	let addModel = $state('');
	let addTrim = $state('');
	let addMileage = $state('');
	let decodingAddVin = $state(false);
	let savingAcc = $state(false);

	// Rename / Edit Account Modal
	let editModalAcc = $state<Account | null>(null);
	let editCode = $state('');
	let editName = $state('');
	let editType = $state<Account['account_type']>('checking');
	let editBal = $state(0);
	let editLimit = $state(0);
	let editApr = $state(0);
	let editIncludeNw = $state(true);
	let editNotes = $state('');
	let savingEdit = $state(false);
	let archivingAcc = $state(false);

	// Edit Physical Asset Specs & VIN Modal
	let specsModalAcc = $state<WealthAssetAccount | null>(null);
	let specClass = $state<'real_estate' | 'vehicle' | 'rv_trailer' | 'other'>('real_estate');
	let specAddress = $state('');
	let specZip = $state('');
	let specBeds = $state('');
	let specBaths = $state('');
	let specSqft = $state('');
	let specVin = $state('');
	let specYear = $state('');
	let specMake = $state('');
	let specModel = $state('');
	let specTrim = $state('');
	let specMileage = $state('');
	let specCondition = $state('good');
	let specAutoValuate = $state(true);
	let specNotes = $state('');
	let decodingVin = $state(false);
	let savingSpecs = $state(false);

	// Configure Debt Auto-Amortize Profile Modal
	let debtProfileModalAcc = $state<WealthDebtAccount | null>(null);
	let dpAprPct = $state(0);
	let dpScheduledPayment = $state(0);
	let dpEscrowMonthly = $state(0);
	let dpPmiMonthly = $state(0);
	let dpEscrowBalance = $state<number | null>(null);
	let dpPayoffDate = $state('');
	let dpPattern = $state('');
	let dpAutoAmortize = $state(false);
	let dpTaxCat = $state<'none' | 'mortgage_1098' | 'student_loan_1098e' | 'heloc'>('none');
	let dpNotes = $state('');
	let savingDebtProfile = $state(false);

	// Reconcile Debt Exact Balance Modal
	let reconcileModalAcc = $state<WealthDebtAccount | null>(null);
	let recNewBalance = $state(0);
	let recDate = $state(new Date().toISOString().slice(0, 10));
	let recNotes = $state('');
	let savingReconcile = $state(false);

	// -------------------------------------------------------------------------
	// Planning Tab: Debt Snowball/Avalanche + Mortgage PITI/PMI
	// -------------------------------------------------------------------------
	let plannerDebts = $state<PlannerDebtEntry[]>([]);
	let debtStartingSnowball = $state(0);
	let budgetSnowballSurplus = $state<number | null>(null);
	let budgetEstCcPayment = $state(0);
	let budgetSurplusSeeded = $state(false);
	let debtExtraMonthly = $state(400);
	let debtLumpSum = $state(0);
	let savingAprAccountId = $state<number | null>(null);
	let orderView = $state<'avalanche' | 'snowball'>('avalanche');
	let calcDebtBusy = $state(false);
	let debtResult = $state<{
		avalanche: StrategyResult;
		snowball: StrategyResult;
		interest_savings_avalanche: number;
		months_saved_by_avalanche: number;
	} | null>(null);

	let mortHomePrice = $state(500000);
	let mortPrincipal = $state(400000);
	let mortAprPct = $state(6.5);
	let mortTermYears = $state(30);
	let mortTaxAnnual = $state(4800);
	let mortInsAnnual = $state(1800);
	let mortPmiMode = $state<'rate' | 'fixed' | 'none'>('rate');
	let mortPmiRatePct = $state(0.55);
	let mortPmiFixedMonthly = $state(0);
	let mortExtraMonthly = $state(0);
	let loadingMortRates = $state(false);
	let mortRates = $state<{
		source: string;
		as_of_date: string;
		rate_30yr_pct: number;
		rate_15yr_pct: number | null;
		live: boolean;
	} | null>(null);
	let calcMortBusy = $state(false);
	let mortResult = $state<{
		monthly_pi: number;
		monthly_escrow: number;
		monthly_pmi: number;
		total_pmi_paid: number;
		pmi_drop_month: number | null;
		ltv_pct: number;
		total_monthly_payment: number;
		total_interest: number;
		months_to_payoff: number;
		interest_saved: number;
		estimated_payoff_date: string;
	} | null>(null);

	// -------------------------------------------------------------------------
	// Derived views
	// -------------------------------------------------------------------------
	function isPhysicalAccount(a: WealthAssetAccount): boolean {
		if (a.account_type === 'real_estate' || a.account_type === 'vehicle') return true;
		const cls = a.asset_profile?.asset_class;
		return cls === 'real_estate' || cls === 'vehicle' || cls === 'rv_trailer';
	}

	let physicalAssets = $derived(assets.filter((a) => isPhysicalAccount(a)));
	let cashAssets = $derived(
		assets.filter(
			(a) => !isPhysicalAccount(a) && ['checking', 'savings', 'cash'].includes(a.account_type)
		)
	);
	let investmentAssets = $derived(
		assets.filter(
			(a) =>
				!isPhysicalAccount(a) &&
				['investment', 'retirement', 'other'].includes(a.account_type)
		)
	);

	let isAddPhysical = $derived(
		addPresetPhysical || accType === 'real_estate' || accType === 'vehicle'
	);
	let isEditPhysical = $derived(editType === 'real_estate' || editType === 'vehicle');

	let includedPlannerDebts = $derived(
		plannerDebts.filter((d) => d.included && Number(d.balance) > 0)
	);
	let totalSelectedDebt = $derived(
		includedPlannerDebts.reduce((s, d) => s + Number(d.balance), 0)
	);
	let totalSelectedMin = $derived(
		includedPlannerDebts.reduce((s, d) => s + Number(d.min_payment), 0)
	);
	let totalExtraPool = $derived(
		Math.max(0, Number(debtStartingSnowball || 0) + Number(debtExtraMonthly || 0))
	);
	let totalMonthlyDebtCommit = $derived(totalSelectedMin + totalExtraPool);

	let mortLtvPreview = $derived(
		Number(mortHomePrice) > 0 ? (Number(mortPrincipal) / Number(mortHomePrice)) * 100 : 0
	);

	// -------------------------------------------------------------------------
	// Formatting helpers
	// -------------------------------------------------------------------------
	function fmtMonthYear(isoDate: string | null | undefined): string {
		if (!isoDate) return '—';
		const part = isoDate.slice(0, 10);
		const parsed = new Date(`${part}T00:00:00`);
		if (Number.isNaN(parsed.getTime())) return isoDate;
		return parsed.toLocaleDateString('en-US', { month: 'short', year: 'numeric' });
	}

	function assetClassLabel(a: WealthAssetAccount): string {
		const cls = a.asset_profile?.asset_class ?? a.account_type;
		if (cls === 'real_estate') return 'Real Estate';
		if (cls === 'rv_trailer') return 'RV / Trailer';
		if (cls === 'vehicle') return 'Vehicle';
		return 'Physical Asset';
	}

	function taxCatLabel(cat: string | undefined): string {
		if (cat === 'mortgage_1098') return 'Mortgage 1098';
		if (cat === 'student_loan_1098e') return 'Student Loan 1098-E';
		if (cat === 'heloc') return 'HELOC';
		return '';
	}

	function normalizeCitation(c: ValuationCitation | string): { title: string; url: string } | null {
		if (typeof c === 'string') {
			const clean = c.trim();
			if (!clean) return null;
			return { title: clean, url: clean.startsWith('http') ? clean : '' };
		}
		const url = String(c.url ?? c.uri ?? '').trim();
		const title = String(c.title ?? url).trim();
		if (!title && !url) return null;
		return { title: title || url, url };
	}

	// -------------------------------------------------------------------------
	// Data Loading
	// -------------------------------------------------------------------------
	async function loadAllWealth(refreshPlanner = false) {
		loading = true;
		errorMsg = '';
		try {
			const [assetsRes, debtsRes, budgetRes] = await Promise.all([
				apiFetch<{
					items?: WealthAssetAccount[];
					hidden_accounts?: Account[];
					available_loan_accounts?: AvailableLoanOption[];
					net_worth_summary?: NetWorthSummary;
				}>('/api/wealth/assets'),
				apiFetch<{
					items?: WealthDebtAccount[];
					summary?: DebtSummary;
				}>('/api/wealth/debts'),
				apiFetch<{
					projected_surplus?: number;
					net_surplus?: number;
					credit_card_plan?: {
						visible?: boolean;
						est_cc_payment?: number;
						net_surplus?: number;
						snowball_surplus?: number;
					};
				}>(`/api/budget/month?month=${encodeURIComponent(appState.month)}`).catch(() => null)
			]);

			if (budgetRes) {
				const rawSnowball =
					budgetRes.credit_card_plan?.snowball_surplus ??
					Math.max(0, Number(budgetRes.net_surplus ?? budgetRes.projected_surplus ?? 0));
				const roundedSnowball = Math.max(0, Math.round(Number(rawSnowball || 0) * 100) / 100);
				budgetSnowballSurplus = roundedSnowball;
				budgetEstCcPayment = Math.max(
					0,
					Math.round(Number(budgetRes.credit_card_plan?.est_cc_payment ?? 0) * 100) / 100
				);
				if (!budgetSurplusSeeded && roundedSnowball > 0 && debtStartingSnowball === 0) {
					debtStartingSnowball = roundedSnowball;
					budgetSurplusSeeded = true;
				}
			}

			assets = assetsRes.items ?? [];
			availableLoanAccounts = assetsRes.available_loan_accounts ?? [];
			hiddenAccounts = assetsRes.hidden_accounts ?? [];
			if (assetsRes.net_worth_summary) {
				nwSummary = assetsRes.net_worth_summary;
			}

			const hMap: Record<number, Holding[]> = {};
			for (const a of assets) {
				if (a.holdings && a.holdings.length > 0) {
					hMap[a.id] = a.holdings;
				}
			}
			holdingsByAccount = hMap;

			debts = debtsRes.items ?? [];
			if (debtsRes.summary) {
				debtSummary = debtsRes.summary;
			}

			// Seed Mortgage calculator from primary mortgage if available & untouched
			if (refreshPlanner || plannerDebts.length === 0) {
				syncPlannerFromDebts(debts);
				const primaryMortgage = debts.find((d) => d.account_type === 'mortgage' && d.balance_abs > 0);
				if (primaryMortgage && refreshPlanner === false) {
					mortPrincipal = Math.round(primaryMortgage.balance_abs);
					if (primaryMortgage.effective_apr_pct > 0) {
						mortAprPct = primaryMortgage.effective_apr_pct;
					}
					const primaryHome = physicalAssets.find(
						(a) =>
							a.account_type === 'real_estate' || a.asset_profile?.asset_class === 'real_estate'
					);
					if (primaryHome && Number(primaryHome.current_balance) > 0) {
						mortHomePrice = Math.round(Number(primaryHome.current_balance));
					}
				}
			}
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load wealth data.';
		} finally {
			loading = false;
		}
	}

	function syncPlannerFromDebts(sourceDebts: WealthDebtAccount[]) {
		const existingById = new Map<number, PlannerDebtEntry>();
		for (const d of plannerDebts) {
			if (d.account_id != null) existingById.set(d.account_id, d);
		}
		const customRows = plannerDebts.filter((d) => d.account_id === null);

		const mapped: PlannerDebtEntry[] = sourceDebts
			.filter((d) => d.balance_abs > 0)
			.map((d) => {
				const prev = existingById.get(d.id);
				const accType = d.account_type;
				const bal = Math.round(d.balance_abs * 100) / 100;
				const savedApr = d.effective_apr_pct > 0 ? d.effective_apr_pct : null;
				const fallbackApr = accType === 'credit_card' ? 21.99 : accType === 'mortgage' ? 6.5 : 6.0;
				const schedPmt = Number(d.debt_profile?.scheduled_payment ?? 0);
				const estMin =
					schedPmt > 0
						? schedPmt
						: accType === 'credit_card'
							? Math.max(25, Math.round(bal * 0.025 * 100) / 100)
							: accType === 'mortgage'
								? Math.max(100, Math.round(bal * 0.0063 * 100) / 100)
								: Math.max(25, Math.round(bal * 0.015 * 100) / 100);
				return {
					key: `acct-${d.id}`,
					account_id: d.id,
					account_code: d.code,
					account_type: accType,
					name: d.name,
					balance: bal,
					apr: savedApr ?? prev?.apr ?? fallbackApr,
					saved_apr: savedApr,
					min_payment: prev?.min_payment ?? estMin,
					included: prev ? prev.included : accType !== 'mortgage'
				};
			});

		mapped.sort((a, b) => {
			if ((a.account_type === 'mortgage') !== (b.account_type === 'mortgage')) {
				return a.account_type === 'mortgage' ? 1 : -1;
			}
			return b.apr - a.apr || a.balance - b.balance;
		});

		plannerDebts = [...mapped, ...customRows];
	}

	async function syncSimpleFin() {
		syncing = true;
		try {
			const res = await apiFetch<{ accounts_synced?: number; accounts_hidden_skipped?: number }>(
				'/api/sync/simplefin',
				{ method: 'POST' }
			);
			const skipped = res?.accounts_hidden_skipped ?? 0;
			appState.notify(
				skipped > 0
					? `SimpleFIN sync complete (${skipped} hidden account${skipped === 1 ? '' : 's'} skipped)`
					: 'SimpleFIN bank sync complete'
			);
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(
				err instanceof ApiError
					? err.detail
					: 'SimpleFIN sync failed. Configure access token in Settings.',
				'err'
			);
		} finally {
			syncing = false;
		}
	}

	// -------------------------------------------------------------------------
	// Asset Actions (Add, Edit, Balance, Hide/Restore, Holdings, Specs/VIN, AI Valuate)
	// -------------------------------------------------------------------------
	function openAddModal(preset: 'account' | 'real_estate' | 'vehicle' | 'rv_trailer' = 'account') {
		accBalance = 0;
		accCreditLimit = 0;
		accApr = 0;
		accNotes = '';
		addAddress = '';
		addZip = '';
		addSqft = '';
		addVin = '';
		addYear = '';
		addMake = '';
		addModel = '';
		addTrim = '';
		addMileage = '';

		if (preset === 'real_estate') {
			addPresetPhysical = true;
			accType = 'real_estate';
			addAssetClass = 'real_estate';
			accCode = 'HOME';
			accName = 'Primary Residence';
			accNotes = 'Estimated market value';
		} else if (preset === 'vehicle') {
			addPresetPhysical = true;
			accType = 'vehicle';
			addAssetClass = 'vehicle';
			const carNum = physicalAssets.filter((a) => a.account_type === 'vehicle').length + 1;
			accCode = `CAR-${carNum}`;
			accName = '';
			accNotes = 'Estimated market value';
		} else if (preset === 'rv_trailer') {
			addPresetPhysical = true;
			accType = 'vehicle';
			addAssetClass = 'rv_trailer';
			accCode = 'RV-1';
			accName = '';
			accNotes = 'RV / Travel Trailer';
		} else {
			addPresetPhysical = false;
			accType = 'checking';
			addAssetClass = 'other';
			accCode = '';
			accName = '';
		}
		showAddModal = true;
	}

	async function decodeAddModalVin() {
		const vin = addVin.trim();
		if (vin.length < 11) {
			appState.notify('Enter an 11–17 character VIN first.', 'info');
			return;
		}
		decodingAddVin = true;
		try {
			const res = await apiFetch<{
				vin: string;
				year: number | null;
				make: string;
				model: string;
				trim: string;
				vehicle_type: string;
			}>('/api/wealth/assets/decode-vin', {
				method: 'POST',
				body: JSON.stringify({ vin })
			});
			addVin = res.vin;
			if (res.year) addYear = String(res.year);
			if (res.make) addMake = res.make;
			if (res.model) addModel = res.model;
			if (res.trim) addTrim = res.trim;
			if (!accName.trim() && (res.year || res.make || res.model)) {
				accName = [res.year, res.make, res.model, res.trim].filter(Boolean).join(' ');
			}
			appState.notify(`VIN decoded: ${[res.year, res.make, res.model].filter(Boolean).join(' ')}`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'VIN decode failed', 'err');
		} finally {
			decodingAddVin = false;
		}
	}

	async function createAccount(e: SubmitEvent) {
		e.preventDefault();
		savingAcc = true;
		const effectiveType: Account['account_type'] = isAddPhysical
			? addAssetClass === 'real_estate'
				? 'real_estate'
				: 'vehicle'
			: accType;
		const isAsset = !['credit_card', 'mortgage', 'loan'].includes(effectiveType);
		try {
			const created = await apiFetch<{ account?: Account }>('/api/accounts', {
				method: 'POST',
				body: JSON.stringify({
					code: accCode.trim().toUpperCase(),
					name: accName.trim(),
					institution_name: isAddPhysical ? 'Property & Vehicles' : 'Manual',
					account_type: effectiveType,
					current_balance: Number(accBalance) || 0,
					credit_limit: !isAddPhysical && accCreditLimit > 0 ? Number(accCreditLimit) : null,
					interest_rate: !isAddPhysical && accApr > 0 ? Number(accApr) / 100 : null,
					is_asset: isAsset,
					include_in_net_worth: true,
					notes: accNotes.trim()
				})
			});

			const newId = created.account?.id;
			if (isAddPhysical && newId) {
				await apiFetch(`/api/wealth/assets/${newId}/profile`, {
					method: 'PUT',
					body: JSON.stringify({
						asset_class: addAssetClass,
						address: addAddress.trim(),
						zip_code: addZip.trim(),
						sqft: addSqft ? Number(addSqft) : null,
						vin: addVin.trim().toUpperCase(),
						year: addYear ? Number(addYear) : null,
						make: addMake.trim(),
						model: addModel.trim(),
						trim: addTrim.trim(),
						mileage: addMileage ? Number(addMileage) : null,
						condition: 'good',
						auto_valuate: true,
						notes: accNotes.trim()
					})
				});
			}

			showAddModal = false;
			appState.notify(isAddPhysical ? 'Physical asset added to Net Worth' : 'Account created');
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create account', 'err');
		} finally {
			savingAcc = false;
		}
	}

	function startEditBalance(acc: Account) {
		editingBalanceId = acc.id;
		editBalanceNum = Math.abs(Number(acc.current_balance));
	}

	async function saveInlineBalance(acc: Account) {
		savingBalance = true;
		try {
			await apiFetch(`/api/accounts/${acc.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ current_balance: Number(editBalanceNum) })
			});
			editingBalanceId = null;
			appState.notify(`Updated ${acc.code} balance`);
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update balance', 'err');
		} finally {
			savingBalance = false;
		}
	}

	function openEditAccount(acc: Account) {
		editModalAcc = acc;
		editCode = acc.code;
		editName = acc.name;
		editType = acc.account_type;
		editBal = Math.abs(Number(acc.current_balance));
		editLimit = acc.credit_limit != null ? Number(acc.credit_limit) : 0;
		const rawApr = acc.interest_rate != null ? Number(acc.interest_rate) : 0;
		editApr = rawApr > 0 && rawApr <= 1 ? Math.round(rawApr * 10000) / 100 : rawApr;
		editIncludeNw = acc.include_in_net_worth;
		editNotes = acc.notes ?? '';

		// Also populate physical asset specs so everything edits in ONE unified modal
		const fullAsset = assets.find((a) => a.id === acc.id);
		const p = fullAsset?.asset_profile;
		specClass =
			p?.asset_class ??
			(acc.account_type === 'real_estate'
				? 'real_estate'
				: acc.account_type === 'vehicle'
					? 'vehicle'
					: 'other');
		specAddress = p?.address ?? '';
		specZip = p?.zip_code ?? '';
		specBeds = p?.bedrooms != null ? String(p.bedrooms) : '';
		specBaths = p?.bathrooms != null ? String(p.bathrooms) : '';
		specSqft = p?.sqft != null ? String(p.sqft) : '';
		specVin = p?.vin ?? '';
		specYear = p?.year != null ? String(p.year) : '';
		specMake = p?.make ?? '';
		specModel = p?.model ?? '';
		specTrim = p?.trim ?? '';
		specMileage = p?.mileage != null ? String(p.mileage) : '';
		specCondition = p?.condition || 'good';
		specAutoValuate = p?.auto_valuate ?? true;
		specNotes = p?.notes ?? acc.notes ?? '';
	}

	async function saveEditAccount(e: SubmitEvent) {
		e.preventDefault();
		if (!editModalAcc) return;
		savingEdit = true;
		try {
			const payload: Record<string, unknown> = {
				code: editCode.trim().toUpperCase(),
				name: editName.trim(),
				account_type: editType,
				current_balance: Number(editBal),
				include_in_net_worth: editIncludeNw,
				notes: editNotes.trim()
			};
			if (!isEditPhysical) {
				if (editLimit > 0) payload.credit_limit = Number(editLimit);
				if (editApr > 0) payload.interest_rate = Number(editApr) / 100;
			}
			await apiFetch(`/api/accounts/${editModalAcc.id}`, {
				method: 'PATCH',
				body: JSON.stringify(payload)
			});

			if (isEditPhysical) {
				const profilePayload: Record<string, unknown> = {
					asset_class: specClass,
					condition: specCondition,
					auto_valuate: specAutoValuate,
					notes: (specNotes || editNotes).trim()
				};
				if (specClass === 'real_estate') {
					profilePayload.address = specAddress.trim();
					profilePayload.zip_code = specZip.trim();
					profilePayload.bedrooms = specBeds ? Number(specBeds) : null;
					profilePayload.bathrooms = specBaths ? Number(specBaths) : null;
					profilePayload.sqft = specSqft ? Number(specSqft) : null;
				} else {
					profilePayload.vin = specVin.trim().toUpperCase();
					profilePayload.year = specYear ? Number(specYear) : null;
					profilePayload.make = specMake.trim();
					profilePayload.model = specModel.trim();
					profilePayload.trim = specTrim.trim();
					profilePayload.mileage = specMileage ? Number(specMileage) : null;
				}
				await apiFetch(`/api/wealth/assets/${editModalAcc.id}/profile`, {
					method: 'PUT',
					body: JSON.stringify(profilePayload)
				});
			}

			appState.notify(`Saved "${editName.trim()}"`);
			editModalAcc = null;
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update account', 'err');
		} finally {
			savingEdit = false;
		}
	}

	async function hideAccount(acc: Account) {
		hidingId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}`, { method: 'DELETE' });
			appState.notify(`Hidden "${acc.name}" — excluded from totals & future SimpleFIN syncs`);
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to hide account', 'err');
		} finally {
			hidingId = null;
		}
	}

	async function archiveEditAccount() {
		if (!editModalAcc) return;
		archivingAcc = true;
		try {
			const label = editModalAcc.name;
			await apiFetch(`/api/accounts/${editModalAcc.id}`, { method: 'DELETE' });
			appState.notify(`Hidden "${label}"`);
			editModalAcc = null;
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to hide account', 'err');
		} finally {
			archivingAcc = false;
		}
	}

	async function restoreAccount(acc: Account) {
		restoringId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}/restore`, { method: 'POST' });
			appState.notify(`Restored "${acc.name}"`);
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to restore account', 'err');
		} finally {
			restoringId = null;
		}
	}

	async function toggleHoldings(accountId: number) {
		if (expandedHoldings[accountId]) {
			expandedHoldings = { ...expandedHoldings, [accountId]: false };
			return;
		}
		expandedHoldings = { ...expandedHoldings, [accountId]: true };
		if (!holdingsByAccount[accountId] || holdingsByAccount[accountId].length === 0) {
			try {
				const res = await apiFetch<{ items?: Holding[] } | Holding[]>(
					`/api/accounts/${accountId}/holdings`
				);
				const list = Array.isArray(res) ? res : (res.items ?? []);
				holdingsByAccount = { ...holdingsByAccount, [accountId]: list };
			} catch (err) {
				appState.notify(err instanceof ApiError ? err.detail : 'Could not load holdings', 'err');
			}
		}
	}

	function openSpecsModal(acc: WealthAssetAccount) {
		specsModalAcc = acc;
		const p = acc.asset_profile;
		specClass =
			p?.asset_class ?? (acc.account_type === 'real_estate' ? 'real_estate' : 'vehicle');
		specAddress = p?.address ?? '';
		specZip = p?.zip_code ?? '';
		specBeds = p?.bedrooms != null ? String(p.bedrooms) : '';
		specBaths = p?.bathrooms != null ? String(p.bathrooms) : '';
		specSqft = p?.sqft != null ? String(p.sqft) : '';
		specVin = p?.vin ?? '';
		specYear = p?.year != null ? String(p.year) : '';
		specMake = p?.make ?? '';
		specModel = p?.model ?? '';
		specTrim = p?.trim ?? '';
		specMileage = p?.mileage != null ? String(p.mileage) : '';
		specCondition = p?.condition || 'good';
		specAutoValuate = p?.auto_valuate ?? true;
		specNotes = p?.notes ?? acc.notes ?? '';
	}

	async function decodeSpecsVin() {
		const vin = specVin.trim();
		if (vin.length < 11) {
			appState.notify('Enter an 11–17 character VIN to decode.', 'info');
			return;
		}
		decodingVin = true;
		try {
			const res = await apiFetch<{
				vin: string;
				year: number | null;
				make: string;
				model: string;
				trim: string;
				vehicle_type: string;
			}>('/api/wealth/assets/decode-vin', {
				method: 'POST',
				body: JSON.stringify({ vin })
			});
			specVin = res.vin;
			if (res.year) specYear = String(res.year);
			if (res.make) specMake = res.make;
			if (res.model) specModel = res.model;
			if (res.trim) specTrim = res.trim;
			appState.notify(`NHTSA decoded: ${[res.year, res.make, res.model, res.trim].filter(Boolean).join(' ')}`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'VIN decode failed', 'err');
		} finally {
			decodingVin = false;
		}
	}

	async function saveAssetSpecs(e: SubmitEvent) {
		e.preventDefault();
		if (!specsModalAcc) return;
		savingSpecs = true;
		try {
			await apiFetch(`/api/wealth/assets/${specsModalAcc.id}/profile`, {
				method: 'PUT',
				body: JSON.stringify({
					asset_class: specClass,
					address: specAddress.trim(),
					zip_code: specZip.trim(),
					bedrooms: specBeds !== '' ? Number(specBeds) : null,
					bathrooms: specBaths !== '' ? Number(specBaths) : null,
					sqft: specSqft !== '' ? Number(specSqft) : null,
					vin: specVin.trim().toUpperCase(),
					year: specYear !== '' ? Number(specYear) : null,
					make: specMake.trim(),
					model: specModel.trim(),
					trim: specTrim.trim(),
					mileage: specMileage !== '' ? Number(specMileage) : null,
					condition: specCondition,
					auto_valuate: specAutoValuate,
					notes: specNotes.trim()
				})
			});
			appState.notify(`Saved specs for ${specsModalAcc.name}`);
			specsModalAcc = null;
			await loadAllWealth();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save specs', 'err');
		} finally {
			savingSpecs = false;
		}
	}

	async function valuateAsset(acc: WealthAssetAccount) {
		valuatingId = acc.id;
		try {
			const res = await apiFetch<{
				ok: boolean;
				message?: string;
				valuation?: {
					status?: string;
					estimated_value?: number;
					guardrail_triggered?: boolean;
				};
			}>(`/api/wealth/assets/${acc.id}/valuate`, { method: 'POST' });

			if (!res.ok) {
				appState.notify(res.message || 'Valuation worker unavailable', 'err');
				return;
			}
			const v = res.valuation;
			if (v?.guardrail_triggered || v?.status === 'needs_review') {
				appState.notify(
					`AI estimated ${fmtMoney(v?.estimated_value, true)} (>15% change) — review banner shown below`,
					'info',
					5200
				);
			} else {
				appState.notify(
					`AI valuation applied: ${acc.name} updated to ${fmtMoney(v?.estimated_value, true)}`
				);
			}
			await loadAllWealth();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'AI valuation failed', 'err');
		} finally {
			valuatingId = null;
		}
	}

	async function applyValuation(val: AssetValuation, accNameLabel: string) {
		applyingValId = val.id;
		try {
			await apiFetch(`/api/wealth/assets/valuations/${val.id}/apply`, { method: 'POST' });
			appState.notify(`Applied ${fmtMoney(val.estimated_value, true)} to ${accNameLabel}`);
			await loadAllWealth();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to apply valuation', 'err');
		} finally {
			applyingValId = null;
		}
	}

	async function linkLoanToAsset(assetId: number, loanIdStr: string) {
		const loanId = Number(loanIdStr);
		if (!loanId) return;
		linkingAssetId = assetId;
		try {
			await apiFetch(`/api/wealth/assets/${assetId}/links`, {
				method: 'POST',
				body: JSON.stringify({ loan_account_id: loanId })
			});
			appState.notify('Linked loan account to physical asset');
			await loadAllWealth();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to link loan account', 'err');
		} finally {
			linkingAssetId = null;
		}
	}

	async function unlinkLoanFromAsset(assetId: number, loanId: number) {
		linkingAssetId = assetId;
		try {
			await apiFetch(`/api/wealth/assets/${assetId}/links/${loanId}`, {
				method: 'DELETE'
			});
			appState.notify('Unlinked loan account');
			await loadAllWealth();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to unlink loan account', 'err');
		} finally {
			linkingAssetId = null;
		}
	}

	// -------------------------------------------------------------------------
	// Debt Actions (Configure Auto-Amortize, Run Amortization, Reconcile Balance)
	// -------------------------------------------------------------------------
	function openDebtProfileModal(d: WealthDebtAccount) {
		debtProfileModalAcc = d;
		const p = d.debt_profile;
		dpAprPct = d.effective_apr_pct || 0;
		dpScheduledPayment = Number(p?.scheduled_payment ?? 0);
		dpEscrowMonthly = Number(p?.escrow_monthly ?? 0);
		dpPmiMonthly = Number(p?.pmi_monthly ?? 0);
		dpEscrowBalance = p?.escrow_balance != null ? Number(p.escrow_balance) : null;
		dpPayoffDate = p?.payoff_date ? p.payoff_date.slice(0, 10) : '';
		dpPattern = p?.payment_match_pattern ?? '';
		dpAutoAmortize = Boolean(p?.auto_amortize);
		dpTaxCat = p?.tax_interest_category ?? (d.account_type === 'mortgage' ? 'mortgage_1098' : 'none');
		dpNotes = p?.notes ?? '';
	}

	async function saveDebtProfile(e: SubmitEvent) {
		e.preventDefault();
		if (!debtProfileModalAcc) return;
		savingDebtProfile = true;
		try {
			await apiFetch(`/api/wealth/debts/${debtProfileModalAcc.id}/profile`, {
				method: 'PUT',
				body: JSON.stringify({
					apr: Number(dpAprPct) / 100,
					scheduled_payment: Number(dpScheduledPayment) || 0,
					escrow_monthly: Number(dpEscrowMonthly) || 0,
					pmi_monthly: Number(dpPmiMonthly) || 0,
					escrow_balance: dpEscrowBalance != null && Number.isFinite(Number(dpEscrowBalance)) ? Number(dpEscrowBalance) : null,
					payoff_date: dpPayoffDate.trim() || null,
					payment_match_pattern: dpPattern.trim(),
					auto_amortize: dpAutoAmortize,
					tax_interest_category: dpTaxCat,
					notes: dpNotes.trim()
				})
			});
			appState.notify(`Saved debt profile for ${debtProfileModalAcc.name}`);
			debtProfileModalAcc = null;
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save debt profile', 'err');
		} finally {
			savingDebtProfile = false;
		}
	}

	async function runDebtAmortization(d: WealthDebtAccount) {
		amortizingId = d.id;
		try {
			const res = await apiFetch<{ payments_applied?: number; debts_checked?: number }>(
				`/api/wealth/debts/${d.id}/amortize`,
				{ method: 'POST' }
			);
			const applied = res.payments_applied ?? 0;
			appState.notify(
				applied > 0
					? `Auto-amortized ${applied} payment${applied === 1 ? '' : 's'} on ${d.name}`
					: `No new unmatched ledger payments found for ${d.name}`,
				applied > 0 ? 'ok' : 'info'
			);
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Amortization failed', 'err');
		} finally {
			amortizingId = null;
		}
	}

	function openReconcileModal(d: WealthDebtAccount) {
		reconcileModalAcc = d;
		recNewBalance = d.balance_abs;
		recDate = new Date().toISOString().slice(0, 10);
		recNotes = '';
	}

	async function submitDebtReconcile(e: SubmitEvent) {
		e.preventDefault();
		if (!reconcileModalAcc) return;
		savingReconcile = true;
		try {
			await apiFetch(`/api/wealth/debts/${reconcileModalAcc.id}/reconcile`, {
				method: 'POST',
				body: JSON.stringify({
					new_balance: Number(recNewBalance),
					reconcile_date: recDate || null,
					notes: recNotes.trim()
				})
			});
			appState.notify(`Reconciled ${reconcileModalAcc.name} to ${fmtMoney(recNewBalance)}`);
			reconcileModalAcc = null;
			await loadAllWealth(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to reconcile balance', 'err');
		} finally {
			savingReconcile = false;
		}
	}

	// -------------------------------------------------------------------------
	// Planning Tab Calculators
	// -------------------------------------------------------------------------
	function addCustomPlannerDebt() {
		plannerDebts = [
			...plannerDebts,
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

	async function savePlannerApr(d: PlannerDebtEntry) {
		if (d.account_id == null) return;
		savingAprAccountId = d.account_id;
		try {
			await apiFetch(`/api/accounts/${d.account_id}`, {
				method: 'PATCH',
				body: JSON.stringify({ interest_rate: Number(d.apr) / 100 })
			});
			d.saved_apr = Number(d.apr);
			appState.notify(`Saved ${Number(d.apr).toFixed(2)}% APR to ${d.account_code || d.name}`);
			await loadAllWealth(false);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save APR', 'err');
		} finally {
			savingAprAccountId = null;
		}
	}

	function applyLumpSumToDebts(
		list: PlannerDebtEntry[],
		lump: number,
		strategy: 'avalanche' | 'snowball'
	) {
		const cloned = list.map((d) => ({
			name: d.name.trim() || d.account_code || 'Debt',
			balance: Math.max(0, Number(d.balance) || 0),
			apr: (Number(d.apr) || 0) / 100,
			min_payment: Math.max(0, Number(d.min_payment) || 0)
		}));
		if (lump <= 0) return cloned;

		const ordered = [...cloned].sort((a, b) =>
			strategy === 'snowball'
				? a.balance - b.balance || b.apr - a.apr
				: b.apr - a.apr || a.balance - b.balance
		);
		let rem = lump;
		for (const item of ordered) {
			if (rem <= 0) break;
			const applied = Math.min(item.balance, rem);
			item.balance = Math.round((item.balance - applied) * 100) / 100;
			rem = Math.round((rem - applied) * 100) / 100;
		}
		return ordered;
	}

	function parseOrderRows(arr: unknown): PayoffOrderRow[] {
		if (!Array.isArray(arr)) return [];
		return arr.map((r) => {
			const o = r as Record<string, unknown>;
			return {
				name: String(o.name ?? ''),
				starting_balance: Number(o.starting_balance ?? 0),
				apr: Number(o.apr ?? 0),
				paid_off_month: Number(o.paid_off_month ?? 0),
				paid_off_date: String(o.paid_off_date ?? ''),
				total_interest_paid: Number(o.total_interest_paid ?? 0)
			};
		});
	}

	async function calcDebtPayoff(e?: SubmitEvent) {
		e?.preventDefault();
		const active = plannerDebts.filter((d) => d.included && Number(d.balance) > 0);
		if (active.length === 0) {
			debtResult = null;
			if (e) appState.notify('Select at least one debt with a balance above $0.', 'info');
			return;
		}
		calcDebtBusy = true;
		try {
			const lump = Math.max(0, Number(debtLumpSum) || 0);
			const extraTotal = Math.max(
				0,
				(Number(debtStartingSnowball) || 0) + (Number(debtExtraMonthly) || 0)
			);

			if (lump === 0) {
				const raw = await apiFetch<Record<string, unknown>>('/api/calculators/debt-payoff', {
					method: 'POST',
					body: JSON.stringify({
						extra_monthly_budget: extraTotal,
						strategy: 'avalanche',
						debts: applyLumpSumToDebts(active, 0, 'avalanche')
					})
				});
				const comp = (raw.comparison ?? {}) as Record<string, unknown>;
				debtResult = {
					avalanche: {
						months: Number(comp.avalanche_months ?? 0),
						debt_free_date: String(comp.avalanche_debt_free_date ?? ''),
						total_interest: Number(comp.avalanche_interest ?? 0),
						total_paid: Number(comp.avalanche_total_paid ?? 0),
						capped: Boolean(comp.avalanche_capped),
						order: parseOrderRows(raw.avalanche_payoff_order ?? raw.payoff_order)
					},
					snowball: {
						months: Number(comp.snowball_months ?? 0),
						debt_free_date: String(comp.snowball_debt_free_date ?? ''),
						total_interest: Number(comp.snowball_interest ?? 0),
						total_paid: Number(comp.snowball_total_paid ?? 0),
						capped: Boolean(comp.snowball_capped),
						order: parseOrderRows(raw.snowball_payoff_order)
					},
					interest_savings_avalanche: Number(comp.interest_saved_by_avalanche ?? 0),
					months_saved_by_avalanche: Number(comp.months_saved_by_avalanche ?? 0)
				};
			} else {
				const [avRaw, sbRaw] = await Promise.all([
					apiFetch<Record<string, unknown>>('/api/calculators/debt-payoff', {
						method: 'POST',
						body: JSON.stringify({
							extra_monthly_budget: extraTotal,
							strategy: 'avalanche',
							debts: applyLumpSumToDebts(active, lump, 'avalanche')
						})
					}),
					apiFetch<Record<string, unknown>>('/api/calculators/debt-payoff', {
						method: 'POST',
						body: JSON.stringify({
							extra_monthly_budget: extraTotal,
							strategy: 'snowball',
							debts: applyLumpSumToDebts(active, lump, 'snowball')
						})
					})
				]);
				const avComp = (avRaw.comparison ?? {}) as Record<string, unknown>;
				const sbComp = (sbRaw.comparison ?? {}) as Record<string, unknown>;
				const avInt = Number(avComp.avalanche_interest ?? 0);
				const sbInt = Number(sbComp.snowball_interest ?? 0);
				const avMo = Number(avComp.avalanche_months ?? 0);
				const sbMo = Number(sbComp.snowball_months ?? 0);
				debtResult = {
					avalanche: {
						months: avMo,
						debt_free_date: String(avComp.avalanche_debt_free_date ?? ''),
						total_interest: avInt,
						total_paid: Number(avComp.avalanche_total_paid ?? 0) + lump,
						capped: Boolean(avComp.avalanche_capped),
						order: parseOrderRows(avRaw.avalanche_payoff_order ?? avRaw.payoff_order)
					},
					snowball: {
						months: sbMo,
						debt_free_date: String(sbComp.snowball_debt_free_date ?? ''),
						total_interest: sbInt,
						total_paid: Number(sbComp.snowball_total_paid ?? 0) + lump,
						capped: Boolean(sbComp.snowball_capped),
						order: parseOrderRows(sbRaw.snowball_payoff_order ?? sbRaw.payoff_order)
					},
					interest_savings_avalanche: Math.round((sbInt - avInt) * 100) / 100,
					months_saved_by_avalanche: sbMo - avMo
				};
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Debt payoff calc failed', 'err');
		} finally {
			calcDebtBusy = false;
		}
	}

	async function fetchLiveMortgageRates(notifyUser = true) {
		loadingMortRates = true;
		try {
			mortRates = await apiFetch<{
				source: string;
				as_of_date: string;
				rate_30yr_pct: number;
				rate_15yr_pct: number | null;
				live: boolean;
			}>('/api/calculators/mortgage-rates');
			if (notifyUser && mortRates) {
				appState.notify(
					`Loaded ${mortRates.source}: 30-Yr ${mortRates.rate_30yr_pct.toFixed(2)}%${mortRates.rate_15yr_pct ? ` / 15-Yr ${mortRates.rate_15yr_pct.toFixed(2)}%` : ''}`
				);
			}
		} catch {
			if (notifyUser) appState.notify('Could not fetch live Freddie Mac rates', 'err');
		} finally {
			loadingMortRates = false;
		}
	}

	function applyMarketRate(ratePct: number, termYears: number) {
		mortAprPct = ratePct;
		mortTermYears = termYears;
		void calcMortgage();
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
						0
				),
				months_to_payoff: Number(raw.accelerated_months_remaining ?? 0),
				interest_saved: Number(raw.interest_saved ?? 0),
				estimated_payoff_date: String(raw.estimated_payoff_date ?? '')
			};
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Mortgage calc failed', 'err');
		} finally {
			calcMortBusy = false;
		}
	}

	// -------------------------------------------------------------------------
	// Lifecycle & Query Param Sync
	// -------------------------------------------------------------------------
	$effect(() => {
		const tabParam = $page.url.searchParams.get('tab');
		if (tabParam === 'assets' || tabParam === 'debts' || tabParam === 'planning') {
			activeTab = tabParam;
		}
	});

	$effect(() => {
		const _v = appState.dataVersion;
		if (_v > 0) {
			void loadAllWealth(true);
		}
	});

	onMount(async () => {
		const tabParam = $page.url.searchParams.get('tab');
		if (tabParam === 'assets' || tabParam === 'debts' || tabParam === 'planning') {
			activeTab = tabParam;
		}
		await loadAllWealth(false);
		if ($page.url.searchParams.get('add') === 'asset') {
			openAddModal('real_estate');
		}
		if (plannerDebts.some((d) => d.included && d.balance > 0)) {
			void calcDebtPayoff();
		}
		void fetchLiveMortgageRates(false);
		void calcMortgage();
	});
</script>

<!-- Page Header -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Assets, Debts &amp; Net Worth</h2>
		<p class="card-subtitle">
			Track real estate &amp; vehicles with VIN/AI valuations, auto-amortizing loans, investments, and debt payoff planning
		</p>
	</div>
	<div class="row">
		<button type="button" class="btn btn-sm" disabled={syncing} onclick={syncSimpleFin}>
			{syncing ? 'Syncing SimpleFIN…' : 'Sync SimpleFIN'}
		</button>
		<button type="button" class="btn btn-sm" onclick={() => openAddModal('real_estate')}>
			+ Add Home / Vehicle / RV
		</button>
		<button type="button" class="btn btn-primary btn-sm" onclick={() => openAddModal('account')}>
			+ Add Account
		</button>
	</div>
</div>

{#if errorMsg}
	<div class="banner banner-red">{errorMsg}</div>
{/if}

<!-- Top Net Worth Hero Strip -->
<section class="grid-kpi">
	<div class="kpi-card accent">
		<span class="kpi-label">Net Worth</span>
		<span class="kpi-value num">{fmtMoney(nwSummary.net_worth, true)}</span>
		<span class="kpi-meta muted">
			{assets.length + debts.length} active{#if hiddenAccounts.length > 0} · {hiddenAccounts.length} hidden{/if}
		</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Total Assets</span>
		<span class="kpi-value num pos">{fmtMoney(nwSummary.total_assets, true)}</span>
		<span class="kpi-meta muted num">
			Cash {fmtMoney(nwSummary.liquid_cash, true)} · Inv {fmtMoney(nwSummary.investments, true)}
		</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Total Debts</span>
		<span class="kpi-value num neg">{fmtMoney(nwSummary.total_liabilities, true)}</span>
		<span class="kpi-meta muted num">
			{debts.length} active · {fmtPct(debtSummary.weighted_apr, 2)} avg APR
		</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Home &amp; Vehicles</span>
		<span class="kpi-value num">{fmtMoney(nwSummary.physical_assets, true)}</span>
		<span class="kpi-meta muted">
			{physicalAssets.length} physical asset{physicalAssets.length === 1 ? '' : 's'}
		</span>
	</div>
</section>

<!-- 3-Tab Switcher -->
<div class="tabs" role="tablist" aria-label="Net Worth Sections">
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'assets'}
		class="tab-btn"
		class:active={activeTab === 'assets'}
		onclick={() => (activeTab = 'assets')}
	>
		Assets ({assets.length})
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'debts'}
		class="tab-btn"
		class:active={activeTab === 'debts'}
		onclick={() => (activeTab = 'debts')}
	>
		Debts ({debts.length})
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'planning'}
		class="tab-btn"
		class:active={activeTab === 'planning'}
		onclick={() => (activeTab = 'planning')}
	>
		Planning (Payoff &amp; Mortgage)
	</button>
</div>

{#if loading && assets.length === 0 && debts.length === 0}
	<div class="card"><p class="muted" style="margin: 0;">Loading assets and debts…</p></div>
{:else if activeTab === 'assets'}
	<!-- ===================================================================== -->
	<!-- TAB 1: ASSETS                                                         -->
	<!-- ===================================================================== -->

	<!-- Physical Assets (Real Estate, Vehicles & RV/Trailers) -->
	<section class="card stack">
		<div class="card-header" style="margin-bottom: 4px;">
			<div>
				<h3 class="card-title">Real Estate, Vehicles &amp; RV / Trailers</h3>
				<p class="card-subtitle">
					Decode VINs via free NHTSA lookup and run Gemini Google-grounded market valuations (auto-applies within ±15%)
				</p>
			</div>
			<div class="row">
				<button type="button" class="btn btn-xs" onclick={() => openAddModal('real_estate')}>+ Home</button>
				<button type="button" class="btn btn-xs" onclick={() => openAddModal('vehicle')}>+ Vehicle</button>
				<button type="button" class="btn btn-xs" onclick={() => openAddModal('rv_trailer')}>+ RV / Trailer</button>
				<strong class="num pos">{fmtMoney(nwSummary.physical_assets, true)}</strong>
			</div>
		</div>

		{#if physicalAssets.length === 0}
			<div class="empty-state">
				No homes, vehicles, or RVs tracked yet. Click <strong>+ Add Home / Vehicle / RV</strong> to track physical equity alongside your mortgage and loans.
			</div>
		{:else}
			<div class="physical-grid">
				{#each physicalAssets as acc (acc.id)}
					{@const prof = acc.asset_profile}
					{@const vals = acc.asset_valuations ?? []}
					{@const latestVal = vals[0] ?? null}
					{@const reviewVal = vals.find((v) => v.status === 'needs_review') ?? null}
					{@const linkedLoans = acc.linked_loans ?? []}
					{@const linkedDebtTotal = Number(acc.linked_debt_total ?? 0)}
					{@const netEquityVal = Number(acc.net_equity ?? (Number(acc.current_balance || 0) - linkedDebtTotal))}
					{@const unlinkedLoans = availableLoanAccounts.filter(
						(ln) => !linkedLoans.some((ll) => ll.loan_account_id === ln.id)
					)}
					<article class="asset-card">
						<div class="row-between" style="align-items: flex-start;">
							<div class="stack" style="gap: 4px; min-width: 0;">
								<div class="row" style="gap: 6px;">
									<span class="badge badge-sky">{acc.code}</span>
									<span class="badge badge-violet">{assetClassLabel(acc)}</span>
									{#if latestVal && latestVal.source === 'gemini_search'}
										<span class="badge badge-green">
											AI Est. · {fmtDate(latestVal.valuation_date)}
										</span>
									{:else}
										<span class="badge">Manual</span>
									{/if}
								</div>
								<strong style="font-size: 16px;">{acc.name}</strong>
							</div>
							<div style="text-align: right;">
								{#if editingBalanceId === acc.id}
									<div class="row" style="gap: 6px; justify-content: flex-end;">
										<div style="width: 140px;">
											<MoneyInput mode="currency" decimals={0} bind:value={editBalanceNum} />
										</div>
										<button
											type="button"
											class="btn btn-primary btn-xs"
											disabled={savingBalance}
											onclick={() => saveInlineBalance(acc)}
										>
											Save
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => (editingBalanceId = null)}
										>
											✕
										</button>
									</div>
								{:else}
									<div class="num pos" style="font-size: 20px; font-weight: 800;">
										{fmtMoney(acc.current_balance, true)}
									</div>
									{#if latestVal && latestVal.low_value && latestVal.high_value}
										<div class="dim num" style="font-size: 11.5px;">
											Range: {fmtMoney(latestVal.low_value, true)} – {fmtMoney(latestVal.high_value, true)}
										</div>
									{/if}
								{/if}
							</div>
						</div>

						<!-- Specs Summary -->
						<div class="specs-box">
							{#if (prof?.asset_class ?? acc.account_type) === 'real_estate'}
								<div class="row" style="gap: 10px; font-size: 12.5px;">
									{#if prof?.address}
										<span>{prof.address}{prof.zip_code ? `, ${prof.zip_code}` : ''}</span>
									{:else}
										<span class="dim">No address configured yet — click Edit Asset</span>
									{/if}
									{#if prof?.bedrooms || prof?.bathrooms || prof?.sqft}
										<span class="muted num">
											{[
												prof.bedrooms ? `${prof.bedrooms} bd` : '',
												prof.bathrooms ? `${prof.bathrooms} ba` : '',
												prof.sqft ? `${Number(prof.sqft).toLocaleString('en-US')} sqft` : ''
											]
												.filter(Boolean)
												.join(' · ')}
										</span>
									{/if}
								</div>
							{:else}
								<div class="stack" style="gap: 3px; font-size: 12.5px;">
									{#if prof?.year || prof?.make || prof?.model}
										<div class="row" style="gap: 8px;">
											<strong>
												{[prof.year, prof.make, prof.model, prof.trim].filter(Boolean).join(' ')}
											</strong>
											{#if prof.mileage != null}
												<span class="muted num">
													{Number(prof.mileage).toLocaleString('en-US')} mi
												</span>
											{/if}
											{#if prof.condition}
												<span class="badge">{prof.condition}</span>
											{/if}
										</div>
									{:else}
										<span class="dim">No vehicle specs yet — click Edit Asset to add or decode VIN</span>
									{/if}
									{#if prof?.vin}
										<div class="dim mono" style="font-size: 11.5px;">VIN: {prof.vin}</div>
									{/if}
								</div>
							{/if}
						</div>

						<!-- Amber Guardrail Review Banner (>15% swing) -->
						{#if reviewVal}
							{@const prevVal = Number(acc.current_balance || 0)}
							{@const diffPct =
								prevVal > 0 ? ((Number(reviewVal.estimated_value) - prevVal) / prevVal) * 100 : 0}
							<div class="banner banner-amber stack" style="gap: 8px;">
								<div class="row-between" style="width: 100%;">
									<div>
										<strong>Valuation Review (&gt;15% Guardrail)</strong>
										<div class="num" style="font-size: 12.5px; margin-top: 2px;">
											AI Estimate: <strong>{fmtMoney(reviewVal.estimated_value, true)}</strong>
											({diffPct >= 0 ? '+' : ''}{diffPct.toFixed(1)}% vs current {fmtMoney(prevVal, true)})
											{#if reviewVal.low_value && reviewVal.high_value}
												· Range {fmtMoney(reviewVal.low_value, true)}–{fmtMoney(reviewVal.high_value, true)}
											{/if}
										</div>
									</div>
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={applyingValId === reviewVal.id}
										onclick={() => applyValuation(reviewVal, acc.name)}
									>
										{applyingValId === reviewVal.id
											? 'Applying…'
											: `Apply ${fmtMoney(reviewVal.estimated_value, true)}`}
									</button>
								</div>
								{#if reviewVal.summary}
									<p style="margin: 0; font-size: 12.5px; line-height: 1.45;">{reviewVal.summary}</p>
								{/if}
								{#if reviewVal.citations && reviewVal.citations.length > 0}
									<div class="row" style="gap: 6px; font-size: 11.5px;">
										<span class="dim">Sources:</span>
										{#each reviewVal.citations as rawCit, cIdx (cIdx)}
											{@const cit = normalizeCitation(rawCit)}
											{#if cit}
												{#if cit.url}
													<a href={cit.url} target="_blank" rel="noopener noreferrer" class="citation-chip">
														{cit.title}
													</a>
												{:else}
													<span class="badge">{cit.title}</span>
												{/if}
											{/if}
										{/each}
									</div>
								{/if}
							</div>
						{:else if latestVal?.summary}
							<div class="dim" style="font-size: 12px; line-height: 1.45;">
								{latestVal.summary}
							</div>
						{/if}

						<!-- Linked Loan Accounts & Auto-Computed Net Equity -->
						<div class="equity-box stack" style="gap: 6px; padding: 8px 10px; border-radius: 8px; border: 1px solid var(--border); background: var(--surface);">
							<div class="row-between" style="font-size: 12.5px;">
								<span class="muted">Net Equity (Value − Linked Loans)</span>
								<strong class={netEquityVal >= 0 ? 'num pos' : 'num neg'} style="font-size: 14px;">
									{fmtMoney(netEquityVal, true)}
								</strong>
							</div>
							{#if linkedLoans.length > 0}
								<div class="stack" style="gap: 4px;">
									{#each linkedLoans as ln (ln.loan_account_id)}
										<div class="row-between" style="font-size: 12px; gap: 6px;">
											<div class="row" style="gap: 6px; flex-wrap: wrap;">
												<a href="/accounts" class="badge badge-amber" style="text-decoration: none;">
													{ln.name}
												</a>
												<span class="num neg">{fmtMoney(ln.balance_abs, true)}</span>
												{#if ln.apr_pct > 0}
													<span class="dim num">{fmtPct(ln.apr_pct, 2)}</span>
												{/if}
											</div>
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												disabled={linkingAssetId === acc.id}
												onclick={() => unlinkLoanFromAsset(acc.id, ln.loan_account_id)}
											>
												Unlink
											</button>
										</div>
									{/each}
								</div>
							{:else}
								<div class="dim" style="font-size: 11.5px;">No loan linked — 100% equity</div>
							{/if}
							{#if unlinkedLoans.length > 0}
								<select
									class="input"
									style="font-size: 12px; padding: 4px 8px;"
									aria-label={`Link loan to ${acc.name}`}
									disabled={linkingAssetId === acc.id}
									value=""
									onchange={(e) => {
										const sel = e.currentTarget as HTMLSelectElement;
										const val = sel.value;
										sel.value = '';
										void linkLoanToAsset(acc.id, val);
									}}
								>
									<option value="">+ Link a loan account…</option>
									{#each unlinkedLoans as ln (ln.id)}
										<option value={String(ln.id)}>
											{ln.name} ({ln.institution_name} · {fmtMoney(ln.balance_abs, true)})
										</option>
									{/each}
								</select>
							{/if}
						</div>

						<!-- Card Actions -->
						<div class="row" style="gap: 6px; margin-top: auto; padding-top: 6px; border-top: 1px solid var(--border);">
							<button type="button" class="btn btn-xs" onclick={() => openEditAccount(acc)}>
								Edit Asset
							</button>
							<button
								type="button"
								class="btn btn-primary btn-xs"
								disabled={valuatingId === acc.id}
								onclick={() => valuateAsset(acc)}
							>
								{valuatingId === acc.id ? 'Estimating…' : 'Estimate Value (AI)'}
							</button>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								style="margin-left: auto;"
								disabled={hidingId === acc.id}
								onclick={() => hideAccount(acc)}
							>
								{hidingId === acc.id ? 'Hiding…' : 'Hide'}
							</button>
						</div>
					</article>
				{/each}
			</div>
		{/if}
	</section>

	<!-- Cash & Banking Section -->
	<section class="card stack">
		<div class="card-header" style="margin-bottom: 4px;">
			<div>
				<h3 class="card-title">Cash &amp; Banking</h3>
				<p class="card-subtitle">Checking, savings, and liquid cash accounts</p>
			</div>
			<strong class="num pos">{fmtMoney(nwSummary.liquid_cash)}</strong>
		</div>

		{#if cashAssets.length === 0}
			<div class="empty-state">No cash or banking accounts yet. Sync SimpleFIN or add one manually.</div>
		{:else}
			<div class="stack" style="gap: 8px;">
				{#each cashAssets as acc (acc.id)}
					<div class="acct-row">
						<div class="row-between">
							<div>
								<div class="row" style="gap: 8px;">
									<span class="badge badge-sky">{acc.code}</span>
									<strong>{acc.name}</strong>
									{#if acc.institution_name}
										<span class="dim" style="font-size: 12px;">{acc.institution_name}</span>
									{/if}
									{#if !acc.include_in_net_worth}
										<span class="badge">Excluded from NW</span>
									{/if}
								</div>
								<div class="dim" style="font-size: 12px; margin-top: 3px;">
									{acc.account_type} · Synced: {fmtDateTime(acc.last_synced_at)}
									{#if acc.notes}· {acc.notes}{/if}
								</div>
							</div>

							<div class="row" style="gap: 6px;">
								{#if editingBalanceId === acc.id}
									<div style="width: 140px;">
										<MoneyInput mode="currency" bind:value={editBalanceNum} />
									</div>
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={savingBalance}
										onclick={() => saveInlineBalance(acc)}
									>
										Save
									</button>
									<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingBalanceId = null)}>
										Cancel
									</button>
								{:else}
									<strong class="num pos" style="font-size: 17px;">{fmtMoney(acc.current_balance)}</strong>
									<button type="button" class="btn btn-xs" onclick={() => openEditAccount(acc)}>
										Rename / Edit
									</button>
									<button type="button" class="btn btn-ghost btn-xs" onclick={() => startEditBalance(acc)}>
										Balance
									</button>
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										disabled={hidingId === acc.id}
										onclick={() => hideAccount(acc)}
									>
										{hidingId === acc.id ? 'Hiding…' : 'Hide'}
									</button>
								{/if}
							</div>
						</div>
					</div>
				{/each}
			</div>
		{/if}
	</section>

	<!-- Investments & Retirement Section (with Expandable Holdings) -->
	<section class="card stack">
		<div class="card-header" style="margin-bottom: 4px;">
			<div>
				<h3 class="card-title">Investments &amp; Retirement</h3>
				<p class="card-subtitle">401(k), IRA, brokerage, 529, and HSA portfolios with expandable holdings</p>
			</div>
			<strong class="num pos">{fmtMoney(nwSummary.investments)}</strong>
		</div>

		{#if investmentAssets.length === 0}
			<div class="empty-state">No investment or retirement accounts yet.</div>
		{:else}
			<div class="stack" style="gap: 10px;">
				{#each investmentAssets as acc (acc.id)}
					{@const holdings = holdingsByAccount[acc.id] ?? acc.holdings ?? []}
					{@const isExpanded = Boolean(expandedHoldings[acc.id])}
					<div class="acct-row">
						<div class="row-between">
							<div>
								<div class="row" style="gap: 8px;">
									<span class="badge badge-sky">{acc.code}</span>
									<strong>{acc.name}</strong>
									{#if acc.institution_name}
										<span class="dim" style="font-size: 12px;">{acc.institution_name}</span>
									{/if}
									<span class="badge">{acc.account_type}</span>
								</div>
								<div class="dim" style="font-size: 12px; margin-top: 3px;">
									Last synced: {fmtDateTime(acc.last_synced_at)}
									{#if acc.notes}· {acc.notes}{/if}
								</div>
							</div>

							<div class="row" style="gap: 6px;">
								{#if editingBalanceId === acc.id}
									<div style="width: 140px;">
										<MoneyInput mode="currency" bind:value={editBalanceNum} />
									</div>
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={savingBalance}
										onclick={() => saveInlineBalance(acc)}
									>
										Save
									</button>
									<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editingBalanceId = null)}>
										Cancel
									</button>
								{:else}
									<strong class="num pos" style="font-size: 17px;">{fmtMoney(acc.current_balance)}</strong>
									<button type="button" class="btn btn-xs" onclick={() => toggleHoldings(acc.id)}>
										{isExpanded ? 'Hide Holdings' : `Holdings (${holdings.length})`}
									</button>
									<button type="button" class="btn btn-xs" onclick={() => openEditAccount(acc)}>
										Rename / Edit
									</button>
									<button type="button" class="btn btn-ghost btn-xs" onclick={() => startEditBalance(acc)}>
										Balance
									</button>
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										disabled={hidingId === acc.id}
										onclick={() => hideAccount(acc)}
									>
										{hidingId === acc.id ? 'Hiding…' : 'Hide'}
									</button>
								{/if}
							</div>
						</div>

						{#if isExpanded}
							{#if holdings.length === 0}
								<div class="dim" style="font-size: 12.5px; margin-top: 10px;">
									No individual holdings reported by SimpleFIN for this account.
								</div>
							{:else}
								<div class="table-wrap" style="margin-top: 10px;">
									<table>
										<thead>
											<tr>
												<th>Symbol</th>
												<th>Description</th>
												<th class="right">Shares</th>
												<th class="right">Cost Basis</th>
												<th class="right">Market Value</th>
											</tr>
										</thead>
										<tbody>
											{#each holdings as h (h.id)}
												<tr>
													<td class="mono"><strong>{h.symbol}</strong></td>
													<td class="muted">{h.description}</td>
													<td class="right num">{Number(h.shares).toFixed(4)}</td>
													<td class="right num muted">
														{h.cost_basis != null ? fmtMoney(h.cost_basis) : '—'}
													</td>
													<td class="right num pos" style="font-weight: 700;">
														{fmtMoney(h.market_value)}
													</td>
												</tr>
											{/each}
										</tbody>
									</table>
								</div>
							{/if}
						{/if}
					</div>
				{/each}
			</div>
		{/if}
	</section>

	<!-- Collapsible Hidden / Ignored Accounts Drawer -->
	{#if hiddenAccounts.length > 0}
		<section class="card">
			<div class="row-between">
				<div>
					<h3 class="card-title">Hidden / Ignored Accounts ({hiddenAccounts.length})</h3>
					<p class="card-subtitle">
						Excluded from Net Worth, Dashboard, Ledger, and automatically skipped on future SimpleFIN syncs
					</p>
				</div>
				<button type="button" class="btn btn-sm" onclick={() => (showHidden = !showHidden)}>
					{showHidden ? 'Collapse' : `Show (${hiddenAccounts.length})`}
				</button>
			</div>

			{#if showHidden}
				<div class="stack" style="gap: 8px; margin-top: 12px;">
					{#each hiddenAccounts as acc (acc.id)}
						<div class="acct-row hidden-row">
							<div class="row-between">
								<div>
									<div class="row" style="gap: 8px;">
										<span class="badge">{acc.code}</span>
										<strong class="muted">{acc.name}</strong>
										{#if acc.institution_name}
											<span class="dim" style="font-size: 12px;">{acc.institution_name}</span>
										{/if}
										{#if acc.external_id}
											<span class="badge badge-amber">SimpleFIN ignored</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px; margin-top: 3px;">
										Type: {acc.account_type.replace('_', ' ')}
										{#if acc.last_synced_at}
											· Last synced: {fmtDateTime(acc.last_synced_at)}
										{/if}
									</div>
								</div>
								<div class="row">
									<span class="num dim" style="font-size: 15px;">
										{fmtMoney(Math.abs(acc.current_balance))}
									</span>
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={restoringId === acc.id}
										onclick={() => restoreAccount(acc)}
									>
										{restoringId === acc.id ? 'Restoring…' : 'Unhide / Restore'}
									</button>
								</div>
							</div>
						</div>
					{/each}
				</div>
			{/if}
		</section>
	{/if}
{:else if activeTab === 'debts'}
	<!-- ===================================================================== -->
	<!-- TAB 2: DEBTS                                                          -->
	<!-- ===================================================================== -->

	<!-- Debt Summary Strip -->
	<section class="grid-3">
		<div class="kpi-card">
			<span class="kpi-label">Total Debt</span>
			<span class="kpi-value num neg">{fmtMoney(debtSummary.total_debt)}</span>
			<span class="kpi-meta muted">{debtSummary.debt_count} active liability account{debtSummary.debt_count === 1 ? '' : 's'}</span>
		</div>
		<div class="kpi-card">
			<span class="kpi-label">Weighted Avg APR</span>
			<span class="kpi-value num warn">{fmtPct(debtSummary.weighted_apr, 2)}</span>
			<span class="kpi-meta muted">Balance-weighted across all active debts</span>
		</div>
		<div class="kpi-card">
			<span class="kpi-label">Est. Monthly Interest</span>
			<span class="kpi-value num neg">{fmtMoney(debtSummary.monthly_interest_est)}/mo</span>
			<span class="kpi-meta muted num">{fmtMoney(debtSummary.monthly_interest_est * 12, true)}/yr interest burn</span>
		</div>
	</section>

	<section class="card stack">
		<div class="card-header" style="margin-bottom: 4px;">
			<div>
				<h3 class="card-title">Credit Cards, Mortgages &amp; Student Loans</h3>
				<p class="card-subtitle">
					Enable <strong>Auto-Amortizing from Ledger</strong> on non-SimpleFIN loans (e.g. PennyMac, Aidvantage, SoFi) to automatically split principal vs. interest every time a payment posts
				</p>
			</div>
			<div class="row" style="gap: 8px;">
				<button
					type="button"
					class="btn btn-primary btn-sm"
					onclick={() => appState.openIntake('bill_statement')}
				>
					+ Upload Mortgage / Loan Statement
				</button>
				<button type="button" class="btn btn-sm" onclick={() => openAddModal('account')}>
					+ Add Loan / Card
				</button>
			</div>
		</div>

		{#if debts.length === 0}
			<div class="empty-state">No active debt accounts found. Add a mortgage, student loan, or credit card to track balances and amortization.</div>
		{:else}
			<div class="stack" style="gap: 12px;">
				{#each debts as d (d.id)}
					{@const prof = d.debt_profile}
					{@const recs = d.reconciliations ?? []}
					{@const lastAuto = recs.find((r) => r.kind === 'auto_payment') ?? null}
					{@const taxLabel = taxCatLabel(prof?.tax_interest_category)}
					{@const showHistory = Boolean(expandedRecHistory[d.id])}
					<article class="debt-card">
						<div class="row-between" style="align-items: flex-start;">
							<div class="stack" style="gap: 5px;">
								<div class="row" style="gap: 7px;">
									<span class="badge badge-sky">{d.code}</span>
									<strong style="font-size: 16px;">{d.name}</strong>
									<span class="dim" style="font-size: 12px;">{d.institution_name}</span>
									{#if d.effective_apr_pct > 0}
										<span class="badge badge-amber num">{fmtPct(d.effective_apr_pct, 2)} APR</span>
									{/if}
									{#if taxLabel}
										<span class="badge badge-violet">{taxLabel}</span>
									{/if}
									{#if prof?.auto_amortize}
										<span class="badge badge-sky">Auto-Amortizing from Ledger</span>
									{/if}
									{#if d.linked_asset}
										<span class="badge badge-green num">
											Linked: {d.linked_asset.name} · Equity {fmtMoney(d.linked_asset.net_equity, true)}
										</span>
									{/if}
								</div>

								<div class="row muted num" style="gap: 14px; font-size: 12.5px; flex-wrap: wrap;">
									<span>Est. Interest: <strong class="neg">{fmtMoney(d.monthly_interest_est)}/mo</strong></span>
									{#if d.loan_estimate?.has_sufficient_terms && !d.loan_estimate.negative_amortization}
										<span>
											Next P&amp;I:
											<strong class="pos">{fmtMoney(d.loan_estimate.next_payment_principal)}</strong> /
											<strong class="neg">{fmtMoney(d.loan_estimate.next_payment_interest)}</strong>
										</span>
										{#if d.loan_estimate.estimated_payoff_date}
											<span>Est. Payoff: <strong>{fmtDate(d.loan_estimate.estimated_payoff_date)}</strong> ({d.loan_estimate.remaining_months} mo)</span>
										{/if}
									{/if}
									{#if prof && Number(prof.scheduled_payment) > 0}
										<span>Scheduled Payment: <strong>{fmtMoney(prof.scheduled_payment)}/mo</strong></span>
									{/if}
									{#if prof && Number(prof.escrow_monthly ?? 0) > 0}
										<span>Escrow: <strong>{fmtMoney(prof.escrow_monthly ?? 0)}/mo</strong></span>
									{/if}
									{#if prof && Number(prof.pmi_monthly ?? 0) > 0}
										<span>PMI: <strong>{fmtMoney(prof.pmi_monthly ?? 0)}/mo</strong></span>
									{/if}
									{#if prof?.escrow_balance != null}
										<span>Escrow Bal: <strong class="pos">{fmtMoney(prof.escrow_balance)}</strong></span>
									{/if}
									{#if prof?.payoff_date}
										<span>Target Payoff: <strong>{fmtDate(prof.payoff_date)}</strong></span>
									{/if}
									{#if d.credit_limit}
										<span>Limit: <strong>{fmtMoney(d.credit_limit, true)}</strong></span>
									{/if}
									{#if prof?.last_reconciled_at}
										<span>Last Reconciled: <strong>{fmtDate(prof.last_reconciled_at)}</strong></span>
									{/if}
								</div>

								{#if prof?.auto_amortize}
									<div class="amort-strip num">
										<span>Pattern: <code class="mono">{prof.payment_match_pattern || '(not set)'}</code></span>
										{#if lastAuto}
											<span>
												Last Payment ({fmtDate(lastAuto.reconcile_date)}):
												<strong>{fmtMoney(lastAuto.payment_amount)}</strong> →
												<span class="pos">Principal {fmtMoney(lastAuto.principal_paid)}</span> /
												<span class="neg">Interest {fmtMoney(lastAuto.interest_paid)}</span>
												{#if lastAuto.escrow_paid && Number(lastAuto.escrow_paid) > 0}
													/ <span class="muted">Escrow {fmtMoney(lastAuto.escrow_paid)}</span>
												{/if}
											</span>
										{:else}
											<span class="dim">Upload latest PITI statement or click Run Amortization after your next payment</span>
										{/if}
									</div>
								{/if}
							</div>

							<div style="text-align: right;">
								<div class="num neg" style="font-size: 21px; font-weight: 800;">
									{fmtMoney(d.balance_abs)}
								</div>
								<div class="dim" style="font-size: 11.5px;">
									{d.account_type.replace('_', ' ')}
								</div>
							</div>
						</div>

						<!-- Debt Action Row -->
						<div class="row" style="gap: 6px; padding-top: 8px; border-top: 1px solid var(--border); flex-wrap: wrap;">
							<button
								type="button"
								class="btn btn-primary btn-xs"
								onclick={() => appState.openIntake('bill_statement')}
							>
								Upload PITI Statement
							</button>
							<button type="button" class="btn btn-xs" onclick={() => openDebtProfileModal(d)}>
								Configure Auto-Amortize
							</button>
							<button
								type="button"
								class="btn btn-xs"
								disabled={amortizingId === d.id || !prof?.auto_amortize}
								title={prof?.auto_amortize
									? 'Scan Ledger transactions and apply principal/interest/escrow reduction'
									: 'Enable Auto-Amortize first'}
								onclick={() => runDebtAmortization(d)}
							>
								{amortizingId === d.id ? 'Amortizing…' : 'Run Amortization'}
							</button>
							<button type="button" class="btn btn-xs" onclick={() => openReconcileModal(d)}>
								Reconcile Balance
							</button>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={() =>
									(expandedRecHistory = { ...expandedRecHistory, [d.id]: !showHistory })}
							>
								{showHistory ? 'Hide History' : `History (${recs.length})`}
							</button>
							<button type="button" class="btn btn-ghost btn-xs" onclick={() => openEditAccount(d)}>
								Rename / Edit
							</button>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								style="margin-left: auto;"
								disabled={hidingId === d.id}
								onclick={() => hideAccount(d)}
							>
								Hide
							</button>
						</div>

						<!-- Expandable Reconciliation History -->
						{#if showHistory}
							{#if recs.length === 0}
								<div class="dim" style="font-size: 12.5px;">
									No balance reconciliations or auto-amortization entries yet.
								</div>
							{:else}
								<div class="table-wrap">
									<table>
										<thead>
											<tr>
												<th>Date</th>
												<th>Type</th>
												<th class="right">Previous</th>
												<th class="right">New Balance</th>
												<th class="right">Payment</th>
												<th class="right">Principal</th>
												<th class="right">Interest</th>
												<th class="right">Escrow</th>
												<th>Notes</th>
											</tr>
										</thead>
										<tbody>
											{#each recs as r (r.id)}
												<tr>
													<td class="num">{fmtDate(r.reconcile_date)}</td>
													<td>
														<span
															class="badge"
															class:badge-sky={r.kind === 'auto_payment'}
															class:badge-green={r.kind === 'manual_reconcile'}
															class:badge-violet={r.kind === 'statement_upload'}
														>
															{r.kind === 'auto_payment'
																? 'Auto-Payment'
																: r.kind === 'statement_upload'
																	? 'PITI Statement'
																	: 'Manual Snap'}
														</span>
													</td>
													<td class="right num muted">{fmtMoney(r.previous_balance)}</td>
													<td class="right num"><strong>{fmtMoney(r.new_balance)}</strong></td>
													<td class="right num">
														{r.payment_amount != null ? fmtMoney(r.payment_amount) : '—'}
													</td>
													<td class="right num pos">
														{r.principal_paid != null ? fmtMoney(r.principal_paid) : '—'}
													</td>
													<td class="right num neg">
														{r.interest_paid != null ? fmtMoney(r.interest_paid) : '—'}
													</td>
													<td class="right num muted">
														{r.escrow_paid != null && Number(r.escrow_paid) > 0 ? fmtMoney(r.escrow_paid) : '—'}
													</td>
													<td class="muted" style="font-size: 12px;">{r.notes || '—'}</td>
												</tr>
											{/each}
										</tbody>
									</table>
								</div>
							{/if}
						{/if}
					</article>
				{/each}
			</div>
		{/if}
	</section>
{:else if activeTab === 'planning'}
	<!-- ===================================================================== -->
	<!-- TAB 3: PLANNING (DEBT SNOWBALL/AVALANCHE + MORTGAGE PITI/PMI)         -->
	<!-- ===================================================================== -->

	<!-- Debt Snowball & Avalanche Planner -->
	<section class="stack" style="gap: 16px;">
		<div class="debt-layout">
			<form class="card stack" onsubmit={calcDebtPayoff}>
				<div class="row-between">
					<div>
						<h3 class="card-title">Debt Snowball &amp; Avalanche Planner</h3>
						<p class="card-subtitle">
							Live-synced from your active debts — configure starting snowball, extra monthly payment, and one-time lump sum
						</p>
					</div>
					<div class="row" style="gap: 6px;">
						<button
							type="button"
							class="btn btn-xs"
							onclick={() => {
								syncPlannerFromDebts(debts);
								appState.notify('Refreshed live debt balances');
								void calcDebtPayoff();
							}}
						>
							↻ Refresh Live Debts
						</button>
						<button type="button" class="btn btn-xs" onclick={addCustomPlannerDebt}>
							+ Custom Debt
						</button>
					</div>
				</div>

				{#if plannerDebts.length === 0}
					<div class="empty-state">
						No active debts loaded. Add a debt in the <strong>Debts</strong> tab or click <strong>+ Custom Debt</strong>.
					</div>
				{:else}
					<div class="planner-table-head" aria-hidden="true">
						<span>Debt Account</span>
						<span class="right">Balance</span>
						<span class="right">APR</span>
						<span class="right">Min Payment / mo</span>
					</div>
					<div class="stack" style="gap: 8px;">
						{#each plannerDebts as d, idx (d.key)}
							{@const aprChanged =
								d.account_id != null &&
								(d.saved_apr === null || Math.abs(Number(d.apr) - Number(d.saved_apr)) > 0.004)}
							<div class="debt-item" class:excluded={!d.included}>
								<div class="row-between" style="gap: 8px;">
									<label class="checkbox-row">
										<input
											type="checkbox"
											bind:checked={d.included}
											onchange={() => void calcDebtPayoff()}
										/>
										{#if d.account_code}
											<span class="badge" class:badge-sky={d.account_id != null}>{d.account_code}</span>
										{/if}
										{#if d.account_id != null}
											<strong>{d.name}</strong>
										{:else}
											<input
												type="text"
												aria-label="Custom debt name"
												placeholder="Debt name"
												bind:value={d.name}
												style="max-width: 220px; padding: 5px 8px;"
											/>
										{/if}
										{#if d.account_type === 'mortgage'}
											<span class="dim" style="font-size: 11.5px;">(Mortgage)</span>
										{/if}
									</label>

									<div class="row" style="gap: 6px;">
										{#if aprChanged && d.account_id != null}
											<button
												type="button"
												class="btn btn-xs"
												disabled={savingAprAccountId === d.account_id}
												onclick={() => savePlannerApr(d)}
											>
												{savingAprAccountId === d.account_id ? 'Saving…' : 'Save APR'}
											</button>
										{/if}
										{#if d.account_id === null}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												onclick={() => (plannerDebts = plannerDebts.filter((_, i) => i !== idx))}
											>
												✕
											</button>
										{/if}
									</div>
								</div>

								<div class="form-row-3">
									<div class="field">
										<label for={`pl-bal-${d.key}`}>Balance</label>
										<MoneyInput id={`pl-bal-${d.key}`} mode="currency" bind:value={d.balance} />
									</div>
									<div class="field">
										<label for={`pl-apr-${d.key}`}>APR</label>
										<MoneyInput id={`pl-apr-${d.key}`} mode="percent" bind:value={d.apr} />
									</div>
									<div class="field">
										<label for={`pl-min-${d.key}`}>Min Payment / mo</label>
										<MoneyInput id={`pl-min-${d.key}`} mode="currency" bind:value={d.min_payment} />
									</div>
								</div>
							</div>
						{/each}
					</div>
				{/if}

				{#if budgetSnowballSurplus != null}
					<div class="row-between" style="gap: 8px; padding: 10px 12px; border-radius: 10px; background: var(--surface-2); border: 1px solid var(--emerald-border);">
						<div style="min-width: 0;">
							<div style="font-size: 12.5px; font-weight: 600;">
								Budget Snowball Surplus: <span class="num pos">{fmtMoney(budgetSnowballSurplus)}/mo</span>
							</div>
							<div class="dim" style="font-size: 11.5px;">
								From Budget Surplus{budgetEstCcPayment > 0
									? ` after Estimated CC Payment (${fmtMoney(budgetEstCcPayment)})`
									: ''}
							</div>
						</div>
						<button
							type="button"
							class="btn btn-sm"
							onclick={() => {
								debtStartingSnowball = budgetSnowballSurplus ?? 0;
								appState.notify(`Applied ${fmtMoney(budgetSnowballSurplus ?? 0)}/mo budget surplus to Starting Snowball`);
							}}
						>
							Use Budget Surplus ({fmtMoney(budgetSnowballSurplus)}/mo)
						</button>
					</div>
				{/if}

				<div class="form-row-3">
					<div class="field">
						<label for="pl-snow">Starting Snowball / mo</label>
						<MoneyInput id="pl-snow" mode="currency" bind:value={debtStartingSnowball} />
					</div>
					<div class="field">
						<label for="pl-extra">Extra Monthly Payment</label>
						<MoneyInput id="pl-extra" mode="currency" bind:value={debtExtraMonthly} />
					</div>
					<div class="field">
						<label for="pl-lump">One-Time Lump Sum</label>
						<MoneyInput id="pl-lump" mode="currency" bind:value={debtLumpSum} />
					</div>
				</div>

				<div class="debt-summary-strip num">
					<div>
						<span class="dim">Selected Debt ({includedPlannerDebts.length})</span>
						<strong>{fmtMoney(totalSelectedDebt)}</strong>
					</div>
					<div>
						<span class="dim">Minimums + Snowball/mo</span>
						<strong class="pos">{fmtMoney(totalMonthlyDebtCommit)}/mo</strong>
					</div>
					<div>
						<span class="dim">One-Time Lump Sum</span>
						<strong>{fmtMoney(debtLumpSum)}</strong>
					</div>
				</div>

				<button
					type="submit"
					class="btn btn-primary"
					disabled={calcDebtBusy || includedPlannerDebts.length === 0}
				>
					{calcDebtBusy ? 'Comparing…' : 'Compare Avalanche vs. Snowball'}
				</button>
			</form>

			<div class="card stack">
				<h3 class="card-title">Avalanche vs. Snowball Results</h3>
				<p class="card-subtitle" style="margin-top: -6px;">
					<strong>Avalanche</strong> targets highest APR first (lowest interest). <strong>Snowball</strong> targets smallest balance first (quickest wins).
				</p>

				{#if debtResult}
					<div class="grid-2">
						<div class="kpi-card accent">
							<span class="kpi-label">Avalanche (Highest APR)</span>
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
							<span class="kpi-label">Snowball (Smallest Bal)</span>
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
							Total monthly payment is too low to cover monthly interest on one or more debts. Increase minimum payments or extra budget.
						</div>
					{:else if debtResult.interest_savings_avalanche > 0}
						<div class="banner banner-green num">
							<span>
								Avalanche saves <strong>{fmtMoney(debtResult.interest_savings_avalanche)}</strong> in interest
								{#if debtResult.months_saved_by_avalanche > 0}
									and finishes <strong>{debtResult.months_saved_by_avalanche} mo sooner</strong>
								{/if}
								than Snowball.
							</span>
						</div>
					{:else}
						<div class="banner banner-green num">
							<span>
								Both strategies finish in <strong>{debtResult.avalanche.months} months</strong> with {fmtMoney(debtResult.avalanche.total_interest)} total interest.
							</span>
						</div>
					{/if}

					{@const activeOrder =
						orderView === 'avalanche' ? debtResult.avalanche.order : debtResult.snowball.order}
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
											<th>Debt Name</th>
											<th class="right">Starting Bal</th>
											<th class="right">APR</th>
											<th class="right">Payoff Month</th>
											<th class="right">Interest Paid</th>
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
					<div class="empty-state">
						Configure your debts and snowball amount on the left, then click <strong>Compare Avalanche vs. Snowball</strong>.
					</div>
				{/if}
			</div>
		</div>

		<!-- Mortgage & Refinance Calculator -->
		<div class="grid-2">
			<form class="card stack" onsubmit={calcMortgage}>
				<div class="row-between">
					<div>
						<h3 class="card-title">Mortgage &amp; Refinance Calculator (PITI + PMI)</h3>
						<p class="card-subtitle">Model purchase or refinance payments with 78% LTV auto-drop PMI</p>
					</div>
					<div class="row" style="gap: 6px;">
						{#if mortLtvPreview > 0}
							<span
								class="badge num"
								class:badge-amber={mortLtvPreview > 80}
								class:badge-green={mortLtvPreview <= 80}
							>
								LTV {mortLtvPreview.toFixed(1)}%
							</span>
						{/if}
						<button
							type="button"
							class="btn btn-xs"
							disabled={loadingMortRates}
							onclick={() => fetchLiveMortgageRates(true)}
						>
							{loadingMortRates ? 'Fetching…' : 'Fetch Live Avg Mortgage Rates'}
						</button>
					</div>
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
						<label for="m-hp">Home Price / Appraised Value</label>
						<MoneyInput id="m-hp" mode="currency" decimals={0} bind:value={mortHomePrice} />
					</div>
					<div class="field">
						<label for="m-p">Loan Principal</label>
						<MoneyInput id="m-p" mode="currency" decimals={0} bind:value={mortPrincipal} />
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
						<label for="m-ins">Homeowners Insurance / yr</label>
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
							<label for="m-pmi-fix">Fixed Monthly PMI</label>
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
					{calcMortBusy ? 'Calculating…' : 'Calculate Mortgage Payment'}
				</button>
			</form>

			<div class="card stack">
				<h3 class="card-title">Monthly PITI, PMI &amp; Payoff Breakdown</h3>
				{#if mortResult}
					<div class="kpi-card accent">
						<span class="kpi-label">
							Total Monthly Payment (PITI{mortResult.monthly_pmi > 0 ? ' + PMI' : ''})
						</span>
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
									(~{(mortResult.pmi_drop_month / 12).toFixed(1)} yrs) at 78% LTV.
								{/if}
							</span>
						</div>
					{:else if mortResult.ltv_pct > 0 && mortResult.ltv_pct <= 80}
						<div class="banner banner-green num">
							<span>LTV is <strong>{mortResult.ltv_pct.toFixed(1)}%</strong> (≤80%) — no PMI required.</span>
						</div>
					{/if}

					<div class="grid-2">
						<div class="kpi-card">
							<span class="kpi-label">Total Interest Remaining</span>
							<span class="kpi-value num neg" style="font-size: 21px;">
								{fmtMoney(mortResult.total_interest, true)}
							</span>
							<span class="kpi-meta muted num">
								Payoff {fmtMonthYear(mortResult.estimated_payoff_date)} ({mortResult.months_to_payoff} mo)
							</span>
						</div>
						<div class="kpi-card">
							<span class="kpi-label">Interest Saved (Extra)</span>
							<span class="kpi-value num pos" style="font-size: 21px;">
								{fmtMoney(mortResult.interest_saved, true)}
							</span>
							<span class="kpi-meta muted">From extra monthly principal</span>
						</div>
					</div>
				{:else}
					<div class="empty-state">Run the calculator to preview monthly PITI, PMI drop-off, and payoff savings.</div>
				{/if}
			</div>
		</div>
	</section>
{/if}

<!-- ========================================================================= -->
<!-- MODALS                                                                    -->
<!-- ========================================================================= -->

<!-- Add Home/Vehicle/RV or Account Modal -->
{#if showAddModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add Account or Asset">
		<form class="modal" onsubmit={createAccount}>
			<div class="modal-header">
				<h3 class="modal-title">
					{isAddPhysical ? 'Add Home, Vehicle or RV / Trailer' : 'Add Account'}
				</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddModal = false)}>✕</button>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="a-code">Short Code</label>
					<input
						id="a-code"
						type="text"
						required
						placeholder={isAddPhysical ? 'e.g. HOME, TRUCK, RV-1' : 'e.g. WF-J, FID-401K'}
						bind:value={accCode}
					/>
				</div>
				{#if isAddPhysical}
					<div class="field">
						<label for="a-cls">Asset Category</label>
						<select id="a-cls" bind:value={addAssetClass}>
							<option value="real_estate">Real Estate / Home</option>
							<option value="vehicle">Vehicle (Car / Truck / SUV)</option>
							<option value="rv_trailer">RV / Travel Trailer</option>
						</select>
					</div>
				{:else}
					<div class="field">
						<label for="a-type">Account Type</label>
						<select id="a-type" bind:value={accType}>
							<option value="checking">Checking</option>
							<option value="savings">Savings</option>
							<option value="investment">Investment</option>
							<option value="retirement">Retirement / 401(k)</option>
							<option value="credit_card">Credit Card</option>
							<option value="mortgage">Mortgage</option>
							<option value="loan">Student / Auto / Personal Loan</option>
							<option value="cash">Cash</option>
							<option value="real_estate">Real Estate / Home</option>
							<option value="vehicle">Vehicle / RV</option>
							<option value="other">Other</option>
						</select>
					</div>
				{/if}
			</div>

			<div class="field">
				<label for="a-name">{isAddPhysical ? 'Asset Display Name' : 'Account Display Name'}</label>
				<input
					id="a-name"
					type="text"
					required
					placeholder={isAddPhysical ? 'e.g. Primary Residence or 2022 Ford F-150' : 'e.g. Wells Fargo Joint Checking'}
					bind:value={accName}
				/>
			</div>

			{#if isAddPhysical}
				<div class="field">
					<label for="a-bal">Estimated Market Value</label>
					<MoneyInput id="a-bal" mode="currency" decimals={0} bind:value={accBalance} />
				</div>

				{#if addAssetClass === 'real_estate'}
					<div class="form-row">
						<div class="field">
							<label for="a-addr">Street Address (for AI Comps)</label>
							<input id="a-addr" type="text" placeholder="123 Main St, City, ST" bind:value={addAddress} />
						</div>
						<div class="form-row">
							<div class="field">
								<label for="a-zip">ZIP Code</label>
								<input id="a-zip" type="text" placeholder="83702" bind:value={addZip} />
							</div>
							<div class="field">
								<label for="a-sqft">Sq Ft</label>
								<input id="a-sqft" type="number" min="0" placeholder="2400" bind:value={addSqft} />
							</div>
						</div>
					</div>
				{:else}
					<div class="field">
						<label for="a-vin">VIN (Optional — Free NHTSA Lookup)</label>
						<div class="row" style="flex-wrap: nowrap;">
							<input
								id="a-vin"
								type="text"
								class="mono"
								placeholder="17-char VIN"
								bind:value={addVin}
							/>
							<button
								type="button"
								class="btn btn-sm"
								disabled={decodingAddVin || addVin.trim().length < 11}
								onclick={decodeAddModalVin}
							>
								{decodingAddVin ? 'Decoding…' : 'Decode VIN'}
							</button>
						</div>
					</div>
					<div class="form-row-3">
						<div class="field">
							<label for="a-yr">Year</label>
							<input id="a-yr" type="number" min="1950" max="2035" placeholder="2023" bind:value={addYear} />
						</div>
						<div class="field">
							<label for="a-mk">Make</label>
							<input id="a-mk" type="text" placeholder="Toyota" bind:value={addMake} />
						</div>
						<div class="field">
							<label for="a-md">Model</label>
							<input id="a-md" type="text" placeholder="Highlander" bind:value={addModel} />
						</div>
					</div>
					<div class="form-row">
						<div class="field">
							<label for="a-tr">Trim</label>
							<input id="a-tr" type="text" placeholder="XLE AWD" bind:value={addTrim} />
						</div>
						<div class="field">
							<label for="a-mi">Current Mileage</label>
							<input id="a-mi" type="number" min="0" placeholder="32000" bind:value={addMileage} />
						</div>
					</div>
				{/if}
			{:else}
				<div class="form-row-3">
					<div class="field">
						<label for="a-bal-gen">Current Balance</label>
						<MoneyInput id="a-bal-gen" mode="currency" bind:value={accBalance} />
					</div>
					<div class="field">
						<label for="a-lim">Credit Limit</label>
						<MoneyInput id="a-lim" mode="currency" decimals={0} bind:value={accCreditLimit} />
					</div>
					<div class="field">
						<label for="a-apr">APR</label>
						<MoneyInput id="a-apr" mode="percent" bind:value={accApr} />
					</div>
				</div>
			{/if}

			<div class="field">
				<label for="a-notes">Notes</label>
				<input id="a-notes" type="text" bind:value={accNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAddModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingAcc}>
					{savingAcc ? 'Saving…' : isAddPhysical ? 'Add Asset' : 'Create Account'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Unified Edit Asset / Account Modal -->
{#if editModalAcc}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Edit Asset or Account">
		<form class="modal modal-lg" onsubmit={saveEditAccount}>
			<div class="modal-header">
				<h3 class="modal-title">{isEditPhysical ? 'Edit Asset' : 'Rename & Edit Account'}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editModalAcc = null)}>✕</button>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="e-code">Short Code</label>
					<input id="e-code" type="text" required bind:value={editCode} />
				</div>
				<div class="field">
					<label for="e-type">Account / Asset Type</label>
					<select
						id="e-type"
						bind:value={editType}
						onchange={() => {
							if (editType === 'real_estate') specClass = 'real_estate';
							else if (editType === 'vehicle' && specClass === 'real_estate') specClass = 'vehicle';
						}}
					>
						<option value="checking">Checking</option>
						<option value="savings">Savings</option>
						<option value="credit_card">Credit Card</option>
						<option value="investment">Investment</option>
						<option value="retirement">Retirement / 401(k)</option>
						<option value="real_estate">Real Estate / Home</option>
						<option value="vehicle">Vehicle / RV</option>
						<option value="mortgage">Mortgage</option>
						<option value="loan">Student / Personal / Auto Loan</option>
						<option value="cash">Cash</option>
						<option value="other">Other</option>
					</select>
				</div>
			</div>

			<div class="field">
				<label for="e-name">Friendly Display Name</label>
				<input id="e-name" type="text" required bind:value={editName} />
			</div>

			{#if isEditPhysical}
				<div class="form-row-3">
					<div class="field">
						<label for="e-bal">Estimated Market Value</label>
						<MoneyInput id="e-bal" mode="currency" decimals={0} bind:value={editBal} />
					</div>
					<div class="field">
						<label for="sp-cls">Asset Class</label>
						<select id="sp-cls" bind:value={specClass}>
							<option value="real_estate">Real Estate / Home</option>
							<option value="vehicle">Vehicle (Car / Truck / SUV)</option>
							<option value="rv_trailer">RV / Travel Trailer</option>
							<option value="other">Other Physical Asset</option>
						</select>
					</div>
					<div class="field">
						<label for="sp-cond">Condition</label>
						<select id="sp-cond" bind:value={specCondition}>
							<option value="excellent">Excellent</option>
							<option value="good">Good</option>
							<option value="fair">Fair</option>
							<option value="rough">Needs Work</option>
						</select>
					</div>
				</div>

				{#if specClass === 'real_estate'}
					<div class="form-row">
						<div class="field">
							<label for="sp-addr">Property Address</label>
							<input id="sp-addr" type="text" placeholder="123 Main St, Boise, ID" bind:value={specAddress} />
						</div>
						<div class="field">
							<label for="sp-zip">ZIP Code</label>
							<input id="sp-zip" type="text" placeholder="83702" bind:value={specZip} />
						</div>
					</div>
					<div class="form-row-3">
						<div class="field">
							<label for="sp-bed">Bedrooms</label>
							<input id="sp-bed" type="number" min="0" bind:value={specBeds} />
						</div>
						<div class="field">
							<label for="sp-bath">Bathrooms</label>
							<input id="sp-bath" type="number" step="0.5" min="0" bind:value={specBaths} />
						</div>
						<div class="field">
							<label for="sp-sqft">Square Feet</label>
							<input id="sp-sqft" type="number" min="0" bind:value={specSqft} />
						</div>
					</div>
				{:else}
					<div class="field">
						<label for="sp-vin">VIN (11–17 chars)</label>
						<div class="row" style="flex-wrap: nowrap;">
							<input
								id="sp-vin"
								type="text"
								class="mono"
								placeholder="e.g. 1FTFW1E84NFA00001"
								bind:value={specVin}
							/>
							<button
								type="button"
								class="btn btn-primary btn-sm"
								disabled={decodingVin || specVin.trim().length < 11}
								onclick={decodeSpecsVin}
							>
								{decodingVin ? 'Decoding…' : 'Decode VIN (Free NHTSA)'}
							</button>
						</div>
					</div>
					<div class="form-row-3">
						<div class="field">
							<label for="sp-yr">Year</label>
							<input id="sp-yr" type="number" min="1950" max="2035" bind:value={specYear} />
						</div>
						<div class="field">
							<label for="sp-mk">Make</label>
							<input id="sp-mk" type="text" bind:value={specMake} />
						</div>
						<div class="field">
							<label for="sp-md">Model</label>
							<input id="sp-md" type="text" bind:value={specModel} />
						</div>
					</div>
					<div class="form-row">
						<div class="field">
							<label for="sp-tr">Trim / Package</label>
							<input id="sp-tr" type="text" bind:value={specTrim} />
						</div>
						<div class="field">
							<label for="sp-mi">Odometer / Mileage</label>
							<input id="sp-mi" type="number" min="0" bind:value={specMileage} />
						</div>
					</div>
				{/if}

				<label class="checkbox-row">
					<input type="checkbox" bind:checked={specAutoValuate} />
					<span>Include in monthly automatic AI market valuations</span>
				</label>
			{:else}
				<div class="form-row-3">
					<div class="field">
						<label for="e-bal">Current Balance</label>
						<MoneyInput id="e-bal" mode="currency" bind:value={editBal} />
					</div>
					<div class="field">
						<label for="e-lim">Credit Limit</label>
						<MoneyInput id="e-lim" mode="currency" decimals={0} bind:value={editLimit} />
					</div>
					<div class="field">
						<label for="e-apr">APR</label>
						<MoneyInput id="e-apr" mode="percent" bind:value={editApr} />
					</div>
				</div>
			{/if}

			<div class="field">
				<label for="e-notes">Notes (Upgrades, Solar, Roof, Hitch, etc.)</label>
				<input id="e-notes" type="text" bind:value={editNotes} />
			</div>

			<label class="checkbox-row">
				<input type="checkbox" bind:checked={editIncludeNw} />
				<span>Include in Net Worth totals</span>
			</label>

			<div class="modal-footer" style="justify-content: space-between;">
				<button
					type="button"
					class="btn btn-danger btn-sm"
					disabled={archivingAcc || savingEdit}
					onclick={archiveEditAccount}
				>
					{archivingAcc ? 'Hiding…' : 'Hide Account'}
				</button>
				<div class="row">
					<button type="button" class="btn" onclick={() => (editModalAcc = null)}>Cancel</button>
					<button type="submit" class="btn btn-primary" disabled={savingEdit}>
						{savingEdit ? 'Saving…' : 'Save Changes'}
					</button>
				</div>
			</div>
		</form>
	</div>
{/if}

<!-- Configure Auto-Amortize Debt Profile Modal -->
{#if debtProfileModalAcc}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Configure Debt Auto-Amortization">
		<form class="modal" onsubmit={saveDebtProfile}>
			<div class="modal-header">
				<h3 class="modal-title">Auto-Amortize &amp; Profile — {debtProfileModalAcc.name}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (debtProfileModalAcc = null)}>✕</button>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="dp-apr">Interest Rate (APR)</label>
					<MoneyInput id="dp-apr" mode="percent" bind:value={dpAprPct} />
				</div>
				<div class="field">
					<label for="dp-pmt">Total Payment / mo (PITI)</label>
					<MoneyInput id="dp-pmt" mode="currency" bind:value={dpScheduledPayment} />
				</div>
				<div class="field">
					<label for="dp-date">Target Payoff Date</label>
					<input id="dp-date" type="date" bind:value={dpPayoffDate} />
				</div>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="dp-escrow">Monthly Escrow (Tax + Ins)</label>
					<MoneyInput id="dp-escrow" mode="currency" bind:value={dpEscrowMonthly} />
				</div>
				<div class="field">
					<label for="dp-pmi">Monthly PMI (optional)</label>
					<MoneyInput id="dp-pmi" mode="currency" bind:value={dpPmiMonthly} />
				</div>
				<div class="field">
					<label for="dp-escrow-bal">Escrow Balance (optional)</label>
					<input
						id="dp-escrow-bal"
						type="number"
						step="0.01"
						placeholder="e.g. 2400.00"
						bind:value={dpEscrowBalance}
					/>
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="dp-tax">Tax Interest Category</label>
					<select id="dp-tax" bind:value={dpTaxCat}>
						<option value="none">None (Non-deductible)</option>
						<option value="mortgage_1098">Mortgage Interest (Form 1098)</option>
						<option value="student_loan_1098e">Student Loan Interest (Form 1098-E)</option>
						<option value="heloc">HELOC Interest</option>
					</select>
				</div>
				<div class="field">
					<label for="dp-pat">Ledger Payment Match Pattern</label>
					<input
						id="dp-pat"
						type="text"
						placeholder="e.g. pennymac or aidvantage|sofi"
						bind:value={dpPattern}
					/>
				</div>
			</div>

			<label class="checkbox-row">
				<input type="checkbox" bind:checked={dpAutoAmortize} />
				<span>Auto-amortize balance whenever a matching outgoing payment posts in Ledger</span>
			</label>

			<div class="field">
				<label for="dp-notes">Notes</label>
				<input id="dp-notes" type="text" placeholder="Servicer account notes, escrow details…" bind:value={dpNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (debtProfileModalAcc = null)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingDebtProfile}>
					{savingDebtProfile ? 'Saving…' : 'Save Debt Profile'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Reconcile Exact Debt Balance Modal -->
{#if reconcileModalAcc}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Reconcile Debt Balance">
		<form class="modal" onsubmit={submitDebtReconcile}>
			<div class="modal-header">
				<h3 class="modal-title">Reconcile Exact Balance — {reconcileModalAcc.name}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (reconcileModalAcc = null)}>✕</button>
			</div>

			<p class="card-subtitle" style="margin: 0;">
				Snap this loan's principal to the exact payoff balance shown on your servicer statement (e.g. annual 1098 / year-end check). Current tracked balance: <strong class="num">{fmtMoney(reconcileModalAcc.balance_abs)}</strong>.
			</p>

			<div class="form-row">
				<div class="field">
					<label for="rc-bal">Exact Statement Balance</label>
					<MoneyInput id="rc-bal" mode="currency" bind:value={recNewBalance} />
				</div>
				<div class="field">
					<label for="rc-date">Reconciliation Date</label>
					<input id="rc-date" type="date" bind:value={recDate} />
				</div>
			</div>

			<div class="field">
				<label for="rc-notes">Notes</label>
				<input id="rc-notes" type="text" placeholder="e.g. Year-end statement snap" bind:value={recNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (reconcileModalAcc = null)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingReconcile}>
					{savingReconcile ? 'Reconciling…' : 'Snap Balance'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.physical-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(360px, 1fr));
		gap: 14px;
	}

	.asset-card,
	.debt-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 13px;
		padding: 14px 16px;
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.specs-box {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 9px;
		padding: 8px 11px;
	}

	.citation-chip {
		display: inline-flex;
		align-items: center;
		padding: 2px 8px;
		border-radius: 999px;
		background: var(--surface);
		border: 1px solid var(--border-strong);
		font-size: 11.5px;
		max-width: 220px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.acct-row {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 12px 14px;
	}

	.hidden-row {
		opacity: 0.78;
	}

	.amort-strip {
		display: flex;
		flex-wrap: wrap;
		gap: 12px;
		font-size: 12px;
		background: var(--surface);
		border: 1px solid var(--sky-border);
		border-radius: 8px;
		padding: 7px 10px;
	}

	.debt-layout {
		display: grid;
		grid-template-columns: minmax(0, 1.15fr) minmax(0, 1fr);
		gap: 16px;
		align-items: start;
	}

	.planner-table-head {
		display: grid;
		grid-template-columns: 1.4fr 1fr 0.8fr 1fr;
		gap: 8px;
		font-size: 11px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-dim);
		padding: 0 12px;
	}

	.planner-table-head .right {
		text-align: right;
	}

	.debt-item {
		display: flex;
		flex-direction: column;
		gap: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 11px 13px;
		transition: opacity 0.14s ease;
	}

	.debt-item.excluded {
		opacity: 0.52;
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

	@media (max-width: 980px) {
		.debt-layout {
			grid-template-columns: 1fr;
		}
	}

	@media (max-width: 680px) {
		.physical-grid {
			grid-template-columns: 1fr;
		}
		.planner-table-head {
			display: none;
		}
		.debt-summary-strip {
			grid-template-columns: 1fr;
		}
	}
</style>
