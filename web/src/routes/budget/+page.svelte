<script lang="ts">
	import {
		apiFetch,
		ApiError,
		currentMonthIso,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtPct,
		fmtSignedMoney,
		monthLabel,
		progressColor,
		shiftMonth,
		type Account,
		type Category,
		type Transaction
	} from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import CategoryQuickAdd from '$lib/components/CategoryQuickAdd.svelte';
	import CategoryManager from '$lib/components/CategoryManager.svelte';
	import { appState } from '$lib/state.svelte';

	// ---------------------------------------------------------------------------
	// V2 Budget Types (matching budget/api/budgets_v2.py & obligations.py 100%)
	// ---------------------------------------------------------------------------

	type ItemKind = 'bill' | 'variable_bucket' | 'progressive' | 'sinking_fund';
	type CutFlexibility = 'essential' | 'sticky' | 'easy_to_cut';
	type Cadence = 'monthly' | 'annual' | 'quarterly' | 'semi_annual' | 'weekly';

	interface CheckingAccountBrief {
		id: number;
		code: string;
		name: string;
		account_type: string;
		current_balance: number;
	}

	interface MonthlyBudgetMeta {
		id: number;
		budget_month: string;
		status: string;
		checking_balance_override: number | null;
		expected_first_paychecks: number | null;
		projected_surplus: number | null;
		notes: string;
	}

	interface LinkedTxBrief {
		id: number;
		posted_date: string;
		merchant_name: string;
		description: string;
		amount: number;
		account_code?: string;
		account_name?: string;
		is_cashflow_account?: boolean;
	}

	type LinkSearchTransaction = Transaction & {
		is_cashflow_account?: boolean;
		is_reimbursement?: boolean;
	};

	interface MonthLine {
		id: number;
		monthly_budget_id: number;
		recurring_bill_id: number | null;
		name: string;
		item_kind: ItemKind;
		cut_flexibility: CutFlexibility;
		expected_amount: number;
		actual_amount: number | null;
		is_paid: boolean;
		paid_date: string | null;
		due_day: number | null;
		account_id: number | null;
		account_label: string;
		account_name: string;
		account_code: string;
		funding_account_id?: number | null;
		effective_funding_account_id?: number | null;
		funding_account_name?: string;
		funding_account_code?: string;
		funding_account_type?: string;
		manual_paid_amount?: number;
		estimated_remaining_override?: number | null;
		has_remaining_override?: boolean;
		linked_paid_total?: number;
		total_paid?: number;
		remaining?: number;
		overage?: number;
		effective_budget?: number;
		pct_used?: number;
		category_id: number | null;
		category_name: string | null;
		category_color: string | null;
		matched_transaction_id: number | null;
		price_changed: boolean;
		previous_amount: number | null;
		sort_order: number;
		notes: string;
		is_autopay?: boolean;
		is_variable?: boolean;
		match_pattern?: string | null;
		group_all_matches?: boolean;
		linked_transactions?: LinkedTxBrief[];
		linked_count?: number;
	}

	interface VariableBucketLine extends MonthLine {
		category_ids: number[];
		spent: number;
		tx_count: number;
		remaining: number;
		overage: number;
		effective_budget: number;
		pct_used: number;
		projected_month_end_pace: number;
	}

	interface ProgressiveLine extends MonthLine {
		linked_paid_total: number;
		manual_paid_amount: number;
		total_paid: number;
		remaining: number;
		overage: number;
		effective_budget: number;
		pct_used: number;
		has_remaining_override: boolean;
		estimated_remaining_override: number | null;
	}

	interface AccountBreakdownItem {
		id: number;
		name: string;
		item_kind: string;
		budgeted: number;
		paid: number;
		remaining: number;
		is_paid: boolean;
		has_remaining_override: boolean;
	}

	interface AccountBreakdownGroup {
		account_id: number | null;
		account_name: string;
		account_code: string;
		account_type: string;
		is_credit_card: boolean;
		budgeted_total: number;
		paid_total: number;
		remaining_total: number;
		item_count: number;
		items: AccountBreakdownItem[];
	}

	interface SmartCCPlan {
		visible: boolean;
		total_cc_balance: number;
		cc_budget_total: number;
		raw_surplus: number;
		max_cc_capacity: number;
		can_pay_in_full: boolean;
		cc_surplus_split_pct: number;
		surplus_to_cc: number;
		est_cc_payment: number;
		net_surplus: number;
		snowball_surplus: number;
		cc_accounts?: { id: number; code: string; name: string; balance: number }[];
	}

	interface DiscretionaryTx {
		id: number;
		account_id: number;
		posted_date: string;
		amount: number;
		merchant_name: string;
		description: string;
		category_id: number | null;
		is_pending: boolean;
		notes: string;
		account_name: string;
		account_code: string;
		category_name: string;
		category_color: string;
	}

	interface AiReviewItem {
		id: number;
		kind: string;
		severity: 'info' | 'tip' | 'warning' | 'alert';
		title: string;
		body: string;
		estimated_monthly_savings: number | null;
		source: string;
		is_read: boolean;
		created_at: string;
	}

	interface PreviewBillItem {
		id: number;
		name: string;
		cadence: Cadence;
		item_kind: ItemKind;
		cut_flexibility: CutFlexibility;
		expected_amount: number;
		monthly_prorated?: number;
		due_day: number | null;
		account_name: string;
		category_name: string | null;
	}

	interface MonthBudgetResponse {
		exists: boolean;
		month: string;
		available_months: string[];
		monthly_budget: MonthlyBudgetMeta | null;
		checking_balance: number;
		checking_balance_source: string;
		checking_accounts: CheckingAccountBrief[];
		expected_first_paychecks: number;
		expected_first_paychecks_source: string;
		next_month_budget_total: number;
		next_month_source: string;
		remaining_this_month: number;
		raw_projected_surplus?: number;
		net_surplus?: number;
		projected_surplus: number;
		unpaid_bills_total?: number;
		paid_bills_total?: number;
		bills_expected_total?: number;
		buckets_expected_total?: number;
		buckets_spent_total?: number;
		buckets_remaining_total?: number;
		bucket_overage_total?: number;
		progressive_expected_total?: number;
		progressive_paid_total?: number;
		progressive_remaining_total?: number;
		sinking_funds_total?: number;
		recurring_bills: MonthLine[];
		variable_buckets: VariableBucketLine[];
		progressive_items?: ProgressiveLine[];
		sinking_funds: MonthLine[];
		account_breakdown?: AccountBreakdownGroup[];
		credit_card_plan?: SmartCCPlan;
		preview?: {
			recurring_bills: PreviewBillItem[];
			variable_buckets: PreviewBillItem[];
			progressive_items?: PreviewBillItem[];
			sinking_funds: PreviewBillItem[];
			total_expected: number;
		};
		discretionary_spending: {
			total: number;
			count: number;
			transactions: DiscretionaryTx[];
		};
		latest_ai_review: AiReviewItem | null;
	}

	interface MainBudgetItem {
		id: number;
		name: string;
		cadence: Cadence;
		item_kind: ItemKind;
		cut_flexibility: CutFlexibility;
		expected_amount: number;
		monthly_equivalent: number;
		monthly_prorated?: number;
		due_day: number | null;
		renewal_date: string | null;
		account_id: number | null;
		account_label: string;
		account_name: string;
		account_code: string;
		funding_account_id?: number | null;
		effective_funding_account_id?: number | null;
		funding_account_name?: string;
		category_id: number | null;
		category_name: string | null;
		category_color: string | null;
		match_pattern: string;
		group_all_matches?: boolean;
		is_variable: boolean;
		is_autopay: boolean;
		notes: string;
		price_review_status?: string;
		previous_expected_amount: number | null;
		last_seen_tx_id: number | null;
		last_seen_at: string | null;
		last_seen_tx_date: string | null;
		last_seen_tx_amount: number | null;
		last_seen_tx_merchant: string | null;
		link_health: 'price_changed' | 'linked_seen' | 'unlinked';
	}

	type LinkModalTarget =
		| { kind: 'line'; line: MonthLine }
		| { kind: 'main'; bill: MainBudgetItem };

	interface MainIncomeSource {
		id: number;
		earner_name: string;
		source_name: string;
		pay_cadence: string;
		gross_per_paycheck: number;
		net_per_paycheck: number;
		annual_bonus: number;
		is_first_of_month: boolean;
		monthly_net: number;
		notes: string;
	}

	interface MainBudgetResponse {
		bills: MainBudgetItem[];
		variable_buckets: MainBudgetItem[];
		progressive_items?: MainBudgetItem[];
		sinking_funds: MainBudgetItem[];
		income_sources: MainIncomeSource[];
		essential_total: number;
		sticky_total: number;
		easy_to_cut_total: number;
		price_review_count: number;
		link_health_summary: {
			linked_seen: number;
			price_changed: number;
			unlinked: number;
		};
		totals: {
			monthly_bills_total: number;
			variable_buckets_total: number;
			progressive_total?: number;
			sinking_funds_annual_total: number;
			sinking_funds_monthly_prorated: number;
			total_monthly_outgoing: number;
			monthly_net_income: number;
			annual_bonuses: number;
			monthly_surplus: number;
			annual_surplus: number;
			essential_total: number;
			sticky_total: number;
			easy_to_cut_total: number;
		};
	}

	interface AlternateSummary {
		id: number;
		name: string;
		description: string;
		source_month: string | null;
		monthly_net_income: number;
		annual_bonuses: number;
		promoted_at: string | null;
		monthly_outgoing: number;
		monthly_surplus: number;
		diff_outgoing_vs_main: number;
		diff_surplus_vs_main: number;
		item_count: number;
		enabled_item_count: number;
	}

	interface AlternateItem {
		id: number;
		alternate_budget_id: number;
		source_recurring_bill_id: number | null;
		name: string;
		item_kind: ItemKind;
		cadence: Cadence;
		cut_flexibility: CutFlexibility;
		expected_amount: number;
		monthly_equivalent: number;
		account_label: string;
		category_id: number | null;
		category_name: string | null;
		due_day: number | null;
		is_enabled: boolean;
		sort_order: number;
		notes: string;
	}

	interface AlternateComparison {
		main_monthly_outgoing: number;
		alt_monthly_outgoing: number;
		outgoing_delta: number;
		main_monthly_income: number;
		alt_monthly_income: number;
		income_delta: number;
		main_monthly_surplus: number;
		alt_monthly_surplus: number;
		surplus_delta: number;
		annual_surplus_delta: number;
	}

	interface AlternateDetailResponse {
		alternate: {
			id: number;
			name: string;
			description: string;
			source_month: string | null;
			monthly_net_income: number;
			annual_bonuses: number;
			promoted_at: string | null;
		};
		items: AlternateItem[];
		comparison: AlternateComparison;
	}

	// ---------------------------------------------------------------------------
	// Tab & Core Data State
	// ---------------------------------------------------------------------------

	let activeTab = $state<string>('month'); // 'month' | 'main' | 'alt:<id>'
	let accounts = $state<Account[]>([]);
	let categories = $state<Category[]>([]);
	let metaLoaded = $state(false);

	// Tab 1: This Month
	let monthData = $state<MonthBudgetResponse | null>(null);
	let monthLoading = $state(true);
	let monthError = $state('');
	let creatingMonth = $state(false);

	// Inline Hero Overrides
	let editingChecking = $state(false);
	let checkingDraft = $state(0);
	let savingChecking = $state(false);

	let editingPaychecks = $state(false);
	let paychecksDraft = $state(0);
	let savingPaychecks = $state(false);

	// Variable Bucket Transaction Drill-down
	let expandedBucketId = $state<number | null>(null);
	let bucketTxs = $state<Transaction[]>([]);
	let bucketTxLoading = $state(false);
	let bucketTxError = $state('');
	let bucketTxSeq = 0;

	// Discretionary Spending Expand
	let discretionaryOpen = $state(false);

	// AI Review
	let runningAiReview = $state(false);

	// One-off / Edit Monthly Line Modal
	let showLineModal = $state(false);
	let editingLineId = $state<number | null>(null);
	let lineName = $state('');
	let lineKind = $state<ItemKind>('bill');
	let lineFlex = $state<CutFlexibility>('essential');
	let lineExpected = $state(0);
	let lineActual = $state(0);
	let lineUseActual = $state(false);
	let lineDueDay = $state('');
	let lineAccountId = $state('');
	let lineFundingAccountId = $state('');
	let lineCategoryId = $state('');
	let lineIsPaid = $state(false);
	let lineManualPaid = $state(0);
	let lineUseEstRemaining = $state(false);
	let lineEstRemaining = $state(0);
	let lineNotes = $state('');
	let savingLine = $state(false);

	// Inline Est. Remaining Override & Manual Paid editors (Progressive & Variable Buckets)
	let editingRemainingLineId = $state<number | null>(null);
	let remainingDraft = $state(0);
	let savingRemainingId = $state<number | null>(null);
	let editingManualPaidLineId = $state<number | null>(null);
	let manualPaidDraft = $state(0);
	let savingManualPaidId = $state<number | null>(null);

	// Smart CC Surplus Split & Account Breakdown UI state
	let ccSplitDraft = $state(100);
	let savingCcSplit = $state(false);
	let expandedAccountKeys = $state<Record<string, boolean>>({});
	let updatingFundingLineId = $state<number | null>(null);
	let showCategoryManager = $state(false);

	function handleCategoryCreated(cat: Category) {
		const next = categories.filter((c) => c.id !== cat.id);
		next.push(cat);
		next.sort((a, b) => a.name.localeCompare(b.name));
		categories = next;
	}

	// Tab 2: Main Budget
	let mainData = $state<MainBudgetResponse | null>(null);
	let mainLoading = $state(false);
	let mainError = $state('');
	let busyBillId = $state<number | null>(null);

	// Add/Edit Main Budget Item Modal
	let showMainModal = $state(false);
	let editingBillId = $state<number | null>(null);
	let billName = $state('');
	let billKind = $state<ItemKind>('bill');
	let billCadence = $state<Cadence>('monthly');
	let billFlex = $state<CutFlexibility>('essential');
	let billExpected = $state(0);
	let billDueDay = $state('');
	let billAccountId = $state('');
	let billFundingAccountId = $state('');
	let billCategoryId = $state('');
	let billMatchPattern = $state('');
	let billGroupAllMatches = $state(false);
	let billIsAutopay = $state(true);
	let billIsVariable = $state(false);
	let billNotes = $state('');
	let savingBill = $state(false);

	// Multi-Transaction Link to Ledger Modal (shared by This Month & Main Budget)
	let unlinkingKey = $state<string | null>(null);
	let linkModalTarget = $state<LinkModalTarget | null>(null);
	let linkSearch = $state('');
	let linkDateFrom = $state('');
	let linkDateTo = $state('');
	let linkMinAmount = $state('');
	let linkMaxAmount = $state('');
	let linkAccountId = $state('');
	let linkCashflowOnly = $state(false);
	let linkSuggestions = $state<LinkSearchTransaction[]>([]);
	let linkTxs = $state<LinkSearchTransaction[]>([]);
	let linkTotal = $state(0);
	let linkHasMore = $state(false);
	let linkOffset = $state(0);
	let linkLoading = $state(false);
	let linkLoadingMore = $state(false);
	const LINK_PAGE_SIZE = 50;
	let linkSearchTimer: ReturnType<typeof setTimeout> | null = null;
	let linkSelectedIds = $state<number[]>([]);
	let linkSelectedMap = $state<Record<number, LinkedTxBrief>>({});
	let linkPattern = $state('');
	let linkPatternDirty = $state(false);
	let linkUpdatePattern = $state(true);
	let linkGroupAll = $state(false);
	let linkGroupAllDirty = $state(false);
	let savingLink = $state(false);

	// Tab 3+: Alternates
	let alternates = $state<AlternateSummary[]>([]);
	let altDetail = $state<AlternateDetailResponse | null>(null);
	let altLoading = $state(false);
	let altError = $state('');

	// Alternate header editing
	let altNameDraft = $state('');
	let altDescDraft = $state('');
	let altIncomeDraft = $state(0);
	let savingAltMeta = $state(false);

	// Alternate inline item amounts map
	let altItemDrafts = $state<Record<number, number>>({});
	let savingAltItemId = $state<number | null>(null);

	// New Alternate Modal
	let showNewAltModal = $state(false);
	let newAltName = $state('');
	let newAltDesc = $state('');
	let newAltSource = $state<'main' | 'month' | 'alternate'>('main');
	let newAltSourceMonth = $state(appState.month);
	let newAltSourceAltId = $state<number | null>(null);
	let creatingAlt = $state(false);

	// Add Alternate Item Modal
	let showAltItemModal = $state(false);
	let altItemName = $state('');
	let altItemKind = $state<ItemKind>('bill');
	let altItemCadence = $state<Cadence>('monthly');
	let altItemFlex = $state<CutFlexibility>('essential');
	let altItemAmount = $state(0);
	let altItemAccount = $state('');
	let altItemCategoryId = $state('');
	let altItemDueDay = $state('');
	let altItemNotes = $state('');
	let savingNewAltItem = $state(false);

	// Promote Alternate Confirmation Modal
	let showPromoteModal = $state(false);
	let promotingAlt = $state(false);

	// ---------------------------------------------------------------------------
	// Derived Values
	// ---------------------------------------------------------------------------

	let activeAltId = $derived.by(() => {
		if (!activeTab.startsWith('alt:')) return null;
		const parsed = Number(activeTab.slice(4));
		return Number.isFinite(parsed) ? parsed : null;
	});

	let monthOptions = $derived.by(() => {
		const set = new Set<string>();
		const cur = currentMonthIso();
		set.add(cur);
		set.add(shiftMonth(cur, 1));
		set.add(appState.month);
		for (const m of monthData?.available_months ?? []) {
			set.add(m);
		}
		return Array.from(set).sort((a, b) => b.localeCompare(a));
	});

	let paidBillsCount = $derived.by(
		() => (monthData?.recurring_bills ?? []).filter((b) => b.is_paid).length
	);

	let nextMonthIso = $derived(shiftMonth(appState.month, 1));

	let linkSelectedCount = $derived(linkSelectedIds.length);

	let linkSelectedTotal = $derived(
		linkSelectedIds.reduce((sum, id) => {
			const tx = linkSelectedMap[id];
			return sum + (tx ? Math.abs(Number(tx.amount)) : 0);
		}, 0)
	);

	let linkTargetName = $derived.by(() => {
		if (!linkModalTarget) return '';
		return linkModalTarget.kind === 'line' ? linkModalTarget.line.name : linkModalTarget.bill.name;
	});

	let linkTargetHasRecurringBill = $derived.by(() => {
		if (!linkModalTarget) return false;
		return linkModalTarget.kind === 'main' || linkModalTarget.line.recurring_bill_id != null;
	});

	// ---------------------------------------------------------------------------
	// Data Loaders
	// ---------------------------------------------------------------------------

	async function loadMetadata() {
		if (metaLoaded) return;
		try {
			const [acctRes, catRes] = await Promise.all([
				apiFetch<{ items?: Account[]; accounts?: Account[] }>('/api/accounts'),
				apiFetch<{ items?: Category[]; categories?: Category[] }>('/api/categories')
			]);
			accounts = acctRes.accounts ?? acctRes.items ?? [];
			categories = catRes.categories ?? catRes.items ?? [];
			metaLoaded = true;
		} catch {
			// Non-fatal: modals still work with empty dropdowns
		}
	}

	async function loadAlternates() {
		try {
			const res = await apiFetch<{ alternates?: AlternateSummary[]; items?: AlternateSummary[] }>(
				'/api/budget/alternates'
			);
			alternates = res.alternates ?? res.items ?? [];
		} catch {
			// Keep existing list on transient failure
		}
	}

	async function loadMonthBudget(month: string, silent = false) {
		if (!silent) monthLoading = true;
		monthError = '';
		try {
			const res = await apiFetch<MonthBudgetResponse>(
				`/api/budget/month?month=${encodeURIComponent(month)}`
			);
			monthData = res;
			if (res.credit_card_plan) {
				ccSplitDraft = Number(res.credit_card_plan.cc_surplus_split_pct ?? 100);
			}
		} catch (err) {
			monthError = err instanceof ApiError ? err.detail : 'Failed to load monthly budget.';
		} finally {
			if (!silent) monthLoading = false;
		}
	}

	async function loadMainBudget(silent = false) {
		if (!silent) mainLoading = true;
		mainError = '';
		try {
			mainData = await apiFetch<MainBudgetResponse>('/api/budget/main');
		} catch (err) {
			mainError = err instanceof ApiError ? err.detail : 'Failed to load Main Budget.';
		} finally {
			if (!silent) mainLoading = false;
		}
	}

	async function loadAlternateDetail(altId: number, silent = false) {
		if (!silent) altLoading = true;
		altError = '';
		try {
			const data = await apiFetch<AlternateDetailResponse>(`/api/budget/alternates/${altId}`);
			altDetail = data;
			altNameDraft = data.alternate.name;
			altDescDraft = data.alternate.description ?? '';
			altIncomeDraft = Number(data.alternate.monthly_net_income ?? 0);
			const drafts: Record<number, number> = {};
			for (const item of data.items) {
				drafts[item.id] = Number(item.expected_amount ?? 0);
			}
			altItemDrafts = drafts;
		} catch (err) {
			altError = err instanceof ApiError ? err.detail : 'Failed to load alternate budget.';
		} finally {
			if (!silent) altLoading = false;
		}
	}

	// Load initial metadata & alternates
	$effect(() => {
		void appState.dataVersion;
		void loadMetadata();
		void loadAlternates();
	});

	// Reload This Month whenever month or global dataVersion changes
	$effect(() => {
		const m = appState.month;
		void appState.dataVersion;
		expandedBucketId = null;
		bucketTxs = [];
		bucketTxError = '';
		editingChecking = false;
		editingPaychecks = false;
		void loadMonthBudget(m);
	});

	// Load Main Budget or Alternate Detail when tab switches or dataVersion bumps
	$effect(() => {
		const tab = activeTab;
		void appState.dataVersion;
		if (tab === 'main') {
			void loadMainBudget(Boolean(mainData));
		} else if (tab.startsWith('alt:')) {
			const id = Number(tab.slice(4));
			if (Number.isFinite(id)) {
				void loadAlternateDetail(id, altDetail?.alternate.id === id);
			}
		}
	});

	// ---------------------------------------------------------------------------
	// Tab 1 Actions: This Month
	// ---------------------------------------------------------------------------

	async function createMonthSheet(targetMonth: string, switchToTarget = false) {
		creatingMonth = true;
		try {
			const res = await apiFetch<{ ok: boolean; month: string; created: boolean; line_count: number }>(
				'/api/budget/month/create',
				{
					method: 'POST',
					body: JSON.stringify({ month: targetMonth })
				}
			);
			appState.notify(
				res.created
					? `Created ${monthLabel(res.month)} sheet (${res.line_count} items)`
					: `${monthLabel(res.month)} sheet already exists`
			);
			if (switchToTarget) {
				appState.month = res.month;
			}
			await loadMonthBudget(switchToTarget ? res.month : appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Could not create month sheet', 'err');
		} finally {
			creatingMonth = false;
		}
	}

	function startEditChecking() {
		if (!monthData) return;
		checkingDraft = Number(monthData.checking_balance ?? 0);
		editingChecking = true;
	}

	async function saveCheckingOverride(clear = false) {
		savingChecking = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(appState.month)}`, {
				method: 'PATCH',
				body: JSON.stringify({ checking_balance_override: clear ? null : checkingDraft })
			});
			editingChecking = false;
			appState.notify(clear ? 'Using live checking balance' : 'Checking balance override saved');
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update checking balance', 'err');
		} finally {
			savingChecking = false;
		}
	}

	function startEditPaychecks() {
		if (!monthData) return;
		paychecksDraft = Number(monthData.expected_first_paychecks ?? 0);
		editingPaychecks = true;
	}

	async function savePaychecksOverride(clear = false) {
		savingPaychecks = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(appState.month)}`, {
				method: 'PATCH',
				body: JSON.stringify({ expected_first_paychecks: clear ? null : paychecksDraft })
			});
			editingPaychecks = false;
			appState.notify(clear ? 'Using expected paychecks baseline' : '1st paychecks override saved');
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update 1st paychecks', 'err');
		} finally {
			savingPaychecks = false;
		}
	}

	async function toggleBucketDrilldown(bucket: VariableBucketLine) {
		if (expandedBucketId === bucket.id) {
			expandedBucketId = null;
			bucketTxs = [];
			bucketTxError = '';
			return;
		}
		expandedBucketId = bucket.id;
		const seq = ++bucketTxSeq;
		bucketTxLoading = true;
		bucketTxError = '';
		bucketTxs = [];

		try {
			const catIds =
				bucket.category_ids && bucket.category_ids.length > 0
					? bucket.category_ids
					: bucket.category_id != null
						? [bucket.category_id]
						: [];

			if (catIds.length === 0) {
				bucketTxs = [];
				bucketTxLoading = false;
				return;
			}

			const responses = await Promise.all(
				catIds.map((cid) => {
					const params = new URLSearchParams({
						month: appState.month,
						exclude_transfers: 'true',
						category_id: String(cid),
						limit: '200'
					});
					return apiFetch<{ items?: Transaction[] }>(`/api/transactions?${params.toString()}`);
				})
			);
			if (seq !== bucketTxSeq) return;
			const byId = new Map<number, Transaction>();
			for (const res of responses) {
				for (const tx of res.items ?? []) {
					if (tx.amount < 0) byId.set(tx.id, tx);
				}
			}
			bucketTxs = Array.from(byId.values()).sort(
				(a, b) => b.posted_date.localeCompare(a.posted_date) || b.id - a.id
			);
		} catch (err) {
			if (seq !== bucketTxSeq) return;
			bucketTxError = err instanceof ApiError ? err.detail : 'Failed to load bucket transactions.';
		} finally {
			if (seq === bucketTxSeq) bucketTxLoading = false;
		}
	}

	async function toggleBillPaid(bill: MonthLine) {
		const nextPaid = !bill.is_paid;
		// Optimistic toggle
		if (monthData) {
			monthData = {
				...monthData,
				recurring_bills: monthData.recurring_bills.map((b) =>
					b.id === bill.id ? { ...b, is_paid: nextPaid } : b
				)
			};
		}
		try {
			await apiFetch(`/api/budget/month/lines/${bill.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_paid: nextPaid })
			});
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update bill status', 'err');
			await loadMonthBudget(appState.month, true);
		}
	}

	function openAddLineModal(defaultKind: ItemKind = 'bill') {
		editingLineId = null;
		lineName = '';
		lineKind = defaultKind;
		lineFlex = defaultKind === 'progressive' || defaultKind === 'variable_bucket' ? 'sticky' : 'easy_to_cut';
		lineExpected = 0;
		lineActual = 0;
		lineUseActual = false;
		lineDueDay = '';
		lineAccountId = '';
		lineFundingAccountId = '';
		lineCategoryId = '';
		lineIsPaid = false;
		lineManualPaid = 0;
		lineUseEstRemaining = false;
		lineEstRemaining = 0;
		lineNotes = '';
		showLineModal = true;
	}

	function openEditLineModal(line: MonthLine) {
		editingLineId = line.id;
		lineName = line.name;
		lineKind = line.item_kind;
		lineFlex = line.cut_flexibility;
		lineExpected = Number(line.expected_amount ?? 0);
		lineActual = Number(line.actual_amount ?? line.expected_amount ?? 0);
		lineUseActual = line.actual_amount != null;
		lineDueDay = line.due_day != null ? String(line.due_day) : '';
		lineAccountId = line.account_id != null ? String(line.account_id) : '';
		lineFundingAccountId =
			line.funding_account_id != null
				? String(line.funding_account_id)
				: line.account_id != null
					? String(line.account_id)
					: '';
		lineCategoryId = line.category_id != null ? String(line.category_id) : '';
		lineIsPaid = line.is_paid;
		lineManualPaid = Number(line.manual_paid_amount ?? 0);
		lineUseEstRemaining = line.estimated_remaining_override != null;
		lineEstRemaining = Number(line.estimated_remaining_override ?? line.remaining ?? 0);
		lineNotes = line.notes ?? '';
		showLineModal = true;
	}

	async function saveMonthLine(e: SubmitEvent) {
		e.preventDefault();
		if (!lineName.trim()) return;
		savingLine = true;
		try {
			const resolvedAcctId = lineFundingAccountId || lineAccountId;
			const selectedAcct = accounts.find((a) => String(a.id) === resolvedAcctId);
			const payload: Record<string, unknown> = {
				name: lineName.trim(),
				item_kind: lineKind,
				cut_flexibility: lineFlex,
				expected_amount: lineExpected,
				actual_amount: lineUseActual ? lineActual : null,
				is_paid: lineIsPaid,
				due_day: lineDueDay ? Number(lineDueDay) : null,
				account_id: resolvedAcctId ? Number(resolvedAcctId) : null,
				funding_account_id: lineFundingAccountId ? Number(lineFundingAccountId) : null,
				account_label: selectedAcct ? selectedAcct.name : '',
				category_id: lineCategoryId ? Number(lineCategoryId) : null,
				manual_paid_amount:
					lineKind === 'progressive' || lineKind === 'variable_bucket'
						? Math.max(0, Number(lineManualPaid || 0))
						: 0,
				estimated_remaining_override:
					(lineKind === 'progressive' || lineKind === 'variable_bucket') && lineUseEstRemaining
						? Math.max(0, Number(lineEstRemaining || 0))
						: null,
				notes: lineNotes.trim()
			};

			if (editingLineId != null) {
				await apiFetch(`/api/budget/month/lines/${editingLineId}`, {
					method: 'PATCH',
					body: JSON.stringify(payload)
				});
				appState.notify('Budget line updated');
			} else {
				payload.month = appState.month;
				await apiFetch('/api/budget/month/lines', {
					method: 'POST',
					body: JSON.stringify(payload)
				});
				appState.notify(lineKind === 'progressive' ? 'Progressive line added' : 'One-off line added');
			}
			showLineModal = false;
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save line', 'err');
		} finally {
			savingLine = false;
		}
	}

	function startEditRemaining(line: MonthLine) {
		editingRemainingLineId = line.id;
		remainingDraft = Number(line.estimated_remaining_override ?? line.remaining ?? 0);
	}

	async function saveRemainingOverride(line: MonthLine, resetToAuto = false) {
		savingRemainingId = line.id;
		try {
			await apiFetch(`/api/budget/month/lines/${line.id}`, {
				method: 'PATCH',
				body: JSON.stringify({
					estimated_remaining_override: resetToAuto ? null : Math.max(0, Number(remainingDraft || 0))
				})
			});
			editingRemainingLineId = null;
			appState.notify(
				resetToAuto
					? `Reset "${line.name}" remaining to auto calculation`
					: `Updated "${line.name}" estimated remaining for ${monthLabel(appState.month)}`
			);
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save remaining override', 'err');
		} finally {
			savingRemainingId = null;
		}
	}

	function startEditManualPaid(line: MonthLine) {
		editingManualPaidLineId = line.id;
		manualPaidDraft = Number(line.manual_paid_amount ?? 0);
	}

	async function saveManualPaid(line: MonthLine) {
		savingManualPaidId = line.id;
		try {
			await apiFetch(`/api/budget/month/lines/${line.id}`, {
				method: 'PATCH',
				body: JSON.stringify({
					manual_paid_amount: Math.max(0, Number(manualPaidDraft || 0))
				})
			});
			editingManualPaidLineId = null;
			appState.notify(`Updated manual paid on "${line.name}"`);
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save manual paid', 'err');
		} finally {
			savingManualPaidId = null;
		}
	}

	async function saveCcSplitPct(pct: number) {
		const clamped = Math.max(0, Math.min(100, Math.round(Number(pct) || 0)));
		ccSplitDraft = clamped;
		savingCcSplit = true;
		try {
			await apiFetch(`/api/budget/month/${encodeURIComponent(appState.month)}`, {
				method: 'PATCH',
				body: JSON.stringify({ cc_surplus_split_pct: clamped })
			});
			appState.notify(`CC surplus split set to ${clamped}%`);
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save CC split', 'err');
		} finally {
			savingCcSplit = false;
		}
	}

	function toggleAccountBreakdown(key: string) {
		expandedAccountKeys = {
			...expandedAccountKeys,
			[key]: !expandedAccountKeys[key]
		};
	}

	function lineFundingValue(line: MonthLine): string {
		const id = line.funding_account_id ?? line.effective_funding_account_id ?? line.account_id;
		return id != null && id > 0 ? String(id) : '';
	}

	async function quickSetFundingAccount(line: MonthLine, accountIdStr: string) {
		updatingFundingLineId = line.id;
		try {
			const acctId = accountIdStr ? Number(accountIdStr) : null;
			const selectedAcct = accounts.find((a) => String(a.id) === accountIdStr);
			await apiFetch(`/api/budget/month/lines/${line.id}`, {
				method: 'PATCH',
				body: JSON.stringify({
					funding_account_id: acctId,
					account_id: acctId,
					account_label: selectedAcct ? selectedAcct.name : ''
				})
			});
			appState.notify(
				selectedAcct
					? `Funded "${line.name}" via ${selectedAcct.name}`
					: `Reset "${line.name}" to Primary Checking`
			);
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update funding account', 'err');
		} finally {
			updatingFundingLineId = null;
		}
	}

	async function deleteMonthLine(line: MonthLine) {
		if (!confirm(`Remove "${line.name}" from ${monthLabel(appState.month)}?`)) return;
		try {
			await apiFetch(`/api/budget/month/lines/${line.id}`, { method: 'DELETE' });
			appState.notify(`Removed "${line.name}"`);
			await loadMonthBudget(appState.month, true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete line', 'err');
		}
	}

	async function runAiReview() {
		runningAiReview = true;
		try {
			const res = await apiFetch<{ ok: boolean; insight: AiReviewItem }>(
				`/api/ai/budget-review?month=${encodeURIComponent(appState.month)}`,
				{ method: 'POST' }
			);
			if (monthData && res.insight) {
				monthData = { ...monthData, latest_ai_review: res.insight };
			} else {
				await loadMonthBudget(appState.month, true);
			}
			appState.notify('AI monthly budget review complete');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'AI review failed', 'err');
		} finally {
			runningAiReview = false;
		}
	}

	// ---------------------------------------------------------------------------
	// Tab 2 Actions: Main Budget
	// ---------------------------------------------------------------------------

	async function acknowledgePrice(bill: MainBudgetItem) {
		busyBillId = bill.id;
		try {
			await apiFetch(`/api/budget/main/${bill.id}/acknowledge-price`, { method: 'POST' });
			appState.notify(`Accepted new price for ${bill.name}`);
			await Promise.all([loadMainBudget(true), loadMonthBudget(appState.month, true)]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to acknowledge price', 'err');
		} finally {
			busyBillId = null;
		}
	}

	async function revertPrice(bill: MainBudgetItem) {
		busyBillId = bill.id;
		try {
			await apiFetch(`/api/budget/main/${bill.id}/revert-price`, { method: 'POST' });
			appState.notify(`Reverted ${bill.name} to previous amount`);
			await Promise.all([loadMainBudget(true), loadMonthBudget(appState.month, true)]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to revert price', 'err');
		} finally {
			busyBillId = null;
		}
	}

	async function unlinkLineTransaction(line: MonthLine, tx: LinkedTxBrief) {
		const key = `${line.id}:${tx.id}`;
		unlinkingKey = key;
		try {
			await apiFetch(`/api/budget/month/lines/${line.id}/transactions/${tx.id}`, {
				method: 'DELETE'
			});
			appState.notify(`Unlinked "${tx.merchant_name || tx.description}" from ${line.name}`);
			await Promise.all([
				loadMonthBudget(appState.month, true),
				mainData ? loadMainBudget(true) : Promise.resolve()
			]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to unlink transaction', 'err');
		} finally {
			if (unlinkingKey === key) unlinkingKey = null;
		}
	}

	async function openLineLinkModal(line: MonthLine) {
		const existing = line.linked_transactions ?? [];
		const ids: number[] = [];
		const map: Record<number, LinkedTxBrief> = {};
		for (const tx of existing) {
			ids.push(tx.id);
			map[tx.id] = tx;
		}
		const existingPattern = (line.match_pattern ?? '').trim();
		const firstSelectedMerchant = existing[0]
			? (existing[0].merchant_name || existing[0].description || '').trim()
			: '';

		linkModalTarget = { kind: 'line', line };
		linkSelectedIds = ids;
		linkSelectedMap = map;
		linkSearch = '';
		linkDateFrom = '';
		linkDateTo = '';
		linkMinAmount = '';
		linkMaxAmount = '';
		linkAccountId = '';
		linkCashflowOnly = false;
		linkSuggestions = [];
		linkPattern = existingPattern || firstSelectedMerchant;
		linkPatternDirty = Boolean(existingPattern);
		linkUpdatePattern = line.recurring_bill_id != null;
		linkGroupAll = Boolean(line.group_all_matches || existing.length > 1);
		linkGroupAllDirty = false;
		await Promise.all([
			loadLinkSuggestions(existingPattern || line.name, Number(line.expected_amount || 0)),
			searchLinkTransactions(false)
		]);
	}

	async function openMainLinkModal(bill: MainBudgetItem) {
		const matchingMonthLine = (monthData?.recurring_bills ?? []).find(
			(l) => l.recurring_bill_id === bill.id
		);
		const existing = matchingMonthLine?.linked_transactions ?? [];
		const ids: number[] = [];
		const map: Record<number, LinkedTxBrief> = {};
		for (const tx of existing) {
			ids.push(tx.id);
			map[tx.id] = tx;
		}
		const existingPattern = (bill.match_pattern ?? '').trim();
		const firstSelectedMerchant = existing[0]
			? (existing[0].merchant_name || existing[0].description || '').trim()
			: '';

		linkModalTarget = { kind: 'main', bill };
		linkSelectedIds = ids;
		linkSelectedMap = map;
		linkSearch = '';
		linkDateFrom = '';
		linkDateTo = '';
		linkMinAmount = '';
		linkMaxAmount = '';
		linkAccountId = '';
		linkCashflowOnly = false;
		linkSuggestions = [];
		linkPattern = existingPattern || firstSelectedMerchant;
		linkPatternDirty = Boolean(existingPattern);
		linkUpdatePattern = true;
		linkGroupAll = Boolean(bill.group_all_matches || existing.length > 1);
		linkGroupAllDirty = false;
		await Promise.all([
			loadLinkSuggestions(existingPattern || bill.name, Number(bill.expected_amount || 0)),
			searchLinkTransactions(false)
		]);
	}

	async function loadLinkSuggestions(queryHint: string, expectedAmt: number) {
		const cleaned = queryHint.trim();
		if (!cleaned && expectedAmt <= 0) {
			linkSuggestions = [];
			return;
		}
		try {
			const params = new URLSearchParams({ limit: '8', offset: '0' });
			if (cleaned) {
				params.set('q', cleaned);
			} else if (expectedAmt > 0) {
				params.set('min_amount', String(Math.max(0, Number((expectedAmt * 0.8).toFixed(2)))));
				params.set('max_amount', String(Number((expectedAmt * 1.2).toFixed(2))));
			}
			const res = await apiFetch<{ items?: LinkSearchTransaction[] }>(
				`/api/transactions?${params.toString()}`
			);
			let found = res.items ?? [];
			if (found.length === 0 && cleaned && expectedAmt > 0) {
				const fallbackParams = new URLSearchParams({
					limit: '6',
					offset: '0',
					min_amount: String(Math.max(0, Number((expectedAmt * 0.85).toFixed(2)))),
					max_amount: String(Number((expectedAmt * 1.15).toFixed(2)))
				});
				const fbRes = await apiFetch<{ items?: LinkSearchTransaction[] }>(
					`/api/transactions?${fallbackParams.toString()}`
				);
				found = fbRes.items ?? [];
			}
			linkSuggestions = found.slice(0, 6);
		} catch {
			linkSuggestions = [];
		}
	}

	function scheduleLinkSearch() {
		if (linkSearchTimer) clearTimeout(linkSearchTimer);
		linkSearchTimer = setTimeout(() => {
			void searchLinkTransactions(false);
		}, 250);
	}

	async function searchLinkTransactions(append = false) {
		if (append) {
			if (linkLoadingMore || !linkHasMore) return;
			linkLoadingMore = true;
		} else {
			linkLoading = true;
			linkOffset = 0;
		}
		const nextOffset = append ? linkOffset : 0;
		try {
			const params = new URLSearchParams({
				limit: String(LINK_PAGE_SIZE),
				offset: String(nextOffset)
			});
			if (linkSearch.trim()) params.set('q', linkSearch.trim());
			if (linkDateFrom) params.set('date_from', linkDateFrom);
			if (linkDateTo) params.set('date_to', linkDateTo);
			if (linkMinAmount.trim() !== '') params.set('min_amount', linkMinAmount.trim());
			if (linkMaxAmount.trim() !== '') params.set('max_amount', linkMaxAmount.trim());
			if (linkAccountId) params.set('account_id', linkAccountId);
			if (linkCashflowOnly) params.set('cashflow_only', 'true');
			const res = await apiFetch<{
				items?: LinkSearchTransaction[];
				total?: number;
				has_more?: boolean;
			}>(`/api/transactions?${params.toString()}`);
			const items = res.items ?? [];
			if (append) {
				const seen = new Set(linkTxs.map((t) => t.id));
				linkTxs = [...linkTxs, ...items.filter((t) => !seen.has(t.id))];
			} else {
				linkTxs = items;
			}
			linkOffset = nextOffset + items.length;
			linkTotal = Number(res.total ?? linkTxs.length);
			linkHasMore = Boolean(res.has_more ?? linkTxs.length < linkTotal);
			// Refresh cached details for any selected tx appearing in results
			if (linkSelectedIds.length > 0) {
				const selectedSet = new Set(linkSelectedIds);
				let changed = false;
				const nextMap = { ...linkSelectedMap };
				for (const tx of items) {
					if (selectedSet.has(tx.id)) {
						nextMap[tx.id] = {
							id: tx.id,
							posted_date: tx.posted_date,
							merchant_name: tx.merchant_name,
							description: tx.description,
							amount: tx.amount,
							account_code: tx.account_code,
							account_name: tx.account_name,
							is_cashflow_account: tx.is_cashflow_account
						};
						changed = true;
					}
				}
				if (changed) linkSelectedMap = nextMap;
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load transactions', 'err');
		} finally {
			linkLoading = false;
			linkLoadingMore = false;
		}
	}

	function handleLinkListScroll(e: Event) {
		const el = e.currentTarget as HTMLDivElement;
		if (!linkHasMore || linkLoadingMore || linkLoading) return;
		if (el.scrollHeight - el.scrollTop - el.clientHeight < 90) {
			void searchLinkTransactions(true);
		}
	}

	function toggleLinkTxSelection(tx: LinkSearchTransaction) {
		const exists = linkSelectedIds.includes(tx.id);
		if (exists) {
			linkSelectedIds = linkSelectedIds.filter((id) => id !== tx.id);
			const nextMap = { ...linkSelectedMap };
			delete nextMap[tx.id];
			linkSelectedMap = nextMap;
		} else {
			const nextIds = [...linkSelectedIds, tx.id];
			linkSelectedIds = nextIds;
			linkSelectedMap = {
				...linkSelectedMap,
				[tx.id]: {
					id: tx.id,
					posted_date: tx.posted_date,
					merchant_name: tx.merchant_name,
					description: tx.description,
					amount: tx.amount,
					account_code: tx.account_code,
					account_name: tx.account_name,
					is_cashflow_account: tx.is_cashflow_account
				}
			};
			if (!linkPatternDirty && !linkPattern.trim()) {
				const cand = (tx.merchant_name || tx.description || '').trim();
				if (cand) linkPattern = cand;
			}
			if (!linkGroupAllDirty && nextIds.length > 1) {
				linkGroupAll = true;
			}
		}
	}

	function clearLinkFilters() {
		linkSearch = '';
		linkDateFrom = '';
		linkDateTo = '';
		linkMinAmount = '';
		linkMaxAmount = '';
		linkAccountId = '';
		linkCashflowOnly = false;
		void searchLinkTransactions(false);
	}

	async function submitLinkTransactions() {
		if (!linkModalTarget) return;
		if (linkModalTarget.kind === 'main' && linkSelectedIds.length === 0) {
			appState.notify('Select at least one transaction to link', 'err');
			return;
		}
		savingLink = true;
		try {
			const target = linkModalTarget;
			if (target.kind === 'line') {
				const hasBill = target.line.recurring_bill_id != null;
				await apiFetch(`/api/budget/month/lines/${target.line.id}/transactions`, {
					method: 'POST',
					body: JSON.stringify({
						transaction_ids: linkSelectedIds,
						replace_existing: true,
						update_bill_pattern: hasBill ? linkUpdatePattern : false,
						match_pattern:
							hasBill && linkUpdatePattern && linkPattern.trim() ? linkPattern.trim() : null,
						group_all_matches: hasBill ? linkGroupAll : null
					})
				});
				appState.notify(
					linkSelectedIds.length > 0
						? `Linked ${linkSelectedIds.length} ${linkSelectedIds.length === 1 ? 'transaction' : 'transactions'} to "${target.line.name}"`
						: `Cleared linked transactions on "${target.line.name}"`
				);
			} else {
				await apiFetch(`/api/budget/main/${target.bill.id}/link-transaction`, {
					method: 'POST',
					body: JSON.stringify({
						transaction_ids: linkSelectedIds,
						month: appState.month,
						update_match_pattern: linkUpdatePattern,
						match_pattern: linkUpdatePattern && linkPattern.trim() ? linkPattern.trim() : null,
						group_all_matches: linkGroupAll,
						replace_existing: true
					})
				});
				appState.notify(
					`Linked ${linkSelectedIds.length} ${linkSelectedIds.length === 1 ? 'transaction' : 'transactions'} to "${target.bill.name}"`
				);
			}
			linkModalTarget = null;
			await Promise.all([
				loadMonthBudget(appState.month, true),
				mainData || activeTab === 'main' ? loadMainBudget(true) : Promise.resolve()
			]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to link transactions', 'err');
		} finally {
			savingLink = false;
		}
	}

	function openAddMainModal(defaultKind: ItemKind = 'bill') {
		editingBillId = null;
		billName = '';
		billKind = defaultKind;
		billCadence = defaultKind === 'sinking_fund' ? 'annual' : 'monthly';
		billFlex =
			defaultKind === 'variable_bucket' || defaultKind === 'progressive' ? 'sticky' : 'essential';
		billExpected = 0;
		billDueDay = defaultKind === 'bill' ? '1' : '';
		billAccountId = '';
		billFundingAccountId = '';
		billCategoryId = '';
		billMatchPattern = '';
		billGroupAllMatches = defaultKind === 'progressive';
		billIsAutopay = defaultKind === 'bill';
		billIsVariable = defaultKind === 'variable_bucket' || defaultKind === 'progressive';
		billNotes = '';
		showMainModal = true;
	}

	function openEditMainModal(item: MainBudgetItem) {
		editingBillId = item.id;
		billName = item.name;
		billKind = item.item_kind;
		billCadence = item.cadence;
		billFlex = item.cut_flexibility;
		billExpected = Number(item.expected_amount ?? 0);
		billDueDay = item.due_day != null ? String(item.due_day) : '';
		billAccountId = item.account_id != null ? String(item.account_id) : '';
		billFundingAccountId =
			item.funding_account_id != null
				? String(item.funding_account_id)
				: item.account_id != null
					? String(item.account_id)
					: '';
		billCategoryId = item.category_id != null ? String(item.category_id) : '';
		billMatchPattern = item.match_pattern ?? '';
		billGroupAllMatches = Boolean(item.group_all_matches);
		billIsAutopay = Boolean(item.is_autopay);
		billIsVariable = Boolean(item.is_variable);
		billNotes = item.notes ?? '';
		showMainModal = true;
	}

	async function saveMainItem(e: SubmitEvent) {
		e.preventDefault();
		if (!billName.trim()) return;
		savingBill = true;
		try {
			const resolvedBillAcctId = billFundingAccountId || billAccountId;
			const selectedAcct = accounts.find((a) => String(a.id) === resolvedBillAcctId);
			const payload = {
				name: billName.trim(),
				item_kind: billKind,
				cadence: billCadence,
				cut_flexibility: billFlex,
				expected_amount: billExpected,
				due_day: billDueDay ? Number(billDueDay) : null,
				account_id: resolvedBillAcctId ? Number(resolvedBillAcctId) : null,
				funding_account_id: billFundingAccountId ? Number(billFundingAccountId) : null,
				account_label: selectedAcct ? selectedAcct.name : '',
				category_id: billCategoryId ? Number(billCategoryId) : null,
				match_pattern: billMatchPattern.trim(),
				group_all_matches: billGroupAllMatches,
				is_autopay: billIsAutopay,
				is_variable: billIsVariable || billKind === 'variable_bucket',
				notes: billNotes.trim()
			};

			if (editingBillId != null) {
				await apiFetch(`/api/bills/${editingBillId}`, {
					method: 'PATCH',
					body: JSON.stringify(payload)
				});
				appState.notify('Main Budget item updated');
			} else {
				await apiFetch('/api/bills', {
					method: 'POST',
					body: JSON.stringify(payload)
				});
				appState.notify('Main Budget item added');
			}
			showMainModal = false;
			await Promise.all([loadMainBudget(true), loadMonthBudget(appState.month, true)]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save item', 'err');
		} finally {
			savingBill = false;
		}
	}

	async function deleteMainItem(item: MainBudgetItem) {
		if (!confirm(`Deactivate "${item.name}" from your Main Budget?`)) return;
		busyBillId = item.id;
		try {
			await apiFetch(`/api/bills/${item.id}`, { method: 'DELETE' });
			appState.notify(`Removed "${item.name}" from Main Budget`);
			await Promise.all([loadMainBudget(true), loadMonthBudget(appState.month, true)]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove item', 'err');
		} finally {
			busyBillId = null;
		}
	}

	// ---------------------------------------------------------------------------
	// Tab 3+ Actions: Alternate Budgets
	// ---------------------------------------------------------------------------

	function openNewAlternateModal(
		source: 'main' | 'month' | 'alternate' = 'main',
		sourceAltId: number | null = null,
		suggestedName = ''
	) {
		newAltSource = source;
		newAltSourceMonth = appState.month;
		newAltSourceAltId = sourceAltId;
		newAltName = suggestedName;
		newAltDesc = '';
		showNewAltModal = true;
	}

	async function createAlternate(e: SubmitEvent) {
		e.preventDefault();
		if (!newAltName.trim()) return;
		creatingAlt = true;
		try {
			const payload: Record<string, unknown> = {
				name: newAltName.trim(),
				description: newAltDesc.trim(),
				source: newAltSource
			};
			if (newAltSource === 'month') payload.source_month = newAltSourceMonth;
			if (newAltSource === 'alternate') payload.source_alternate_id = newAltSourceAltId;

			const res = await apiFetch<AlternateDetailResponse>('/api/budget/alternates', {
				method: 'POST',
				body: JSON.stringify(payload)
			});
			showNewAltModal = false;
			await loadAlternates();
			activeTab = `alt:${res.alternate.id}`;
			altDetail = res;
			altNameDraft = res.alternate.name;
			altDescDraft = res.alternate.description ?? '';
			altIncomeDraft = Number(res.alternate.monthly_net_income ?? 0);
			appState.notify(`Created "${res.alternate.name}" tab`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create alternate budget', 'err');
		} finally {
			creatingAlt = false;
		}
	}

	async function saveAltMetadata() {
		if (!altDetail || !altNameDraft.trim()) return;
		savingAltMeta = true;
		try {
			await apiFetch(`/api/budget/alternates/${altDetail.alternate.id}`, {
				method: 'PATCH',
				body: JSON.stringify({
					name: altNameDraft.trim(),
					description: altDescDraft.trim(),
					monthly_net_income: altIncomeDraft
				})
			});
			appState.notify('Alternate budget updated');
			await Promise.all([loadAlternates(), loadAlternateDetail(altDetail.alternate.id, true)]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save changes', 'err');
		} finally {
			savingAltMeta = false;
		}
	}

	async function toggleAltItemEnabled(item: AlternateItem) {
		if (!altDetail) return;
		const nextEnabled = !item.is_enabled;
		altDetail = {
			...altDetail,
			items: altDetail.items.map((it) => (it.id === item.id ? { ...it, is_enabled: nextEnabled } : it))
		};
		try {
			await apiFetch(`/api/budget/alternates/items/${item.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_enabled: nextEnabled })
			});
			await Promise.all([loadAlternateDetail(altDetail.alternate.id, true), loadAlternates()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to toggle item', 'err');
			await loadAlternateDetail(altDetail.alternate.id, true);
		}
	}

	async function saveAltItemAmount(item: AlternateItem) {
		if (!altDetail) return;
		const nextAmt = altItemDrafts[item.id];
		if (nextAmt === undefined || Number(nextAmt) === Number(item.expected_amount)) return;
		savingAltItemId = item.id;
		try {
			await apiFetch(`/api/budget/alternates/items/${item.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ expected_amount: nextAmt })
			});
			await Promise.all([loadAlternateDetail(altDetail.alternate.id, true), loadAlternates()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update amount', 'err');
		} finally {
			savingAltItemId = null;
		}
	}

	async function deleteAltItem(item: AlternateItem) {
		if (!altDetail) return;
		if (!confirm(`Delete "${item.name}" from ${altDetail.alternate.name}?`)) return;
		try {
			await apiFetch(`/api/budget/alternates/items/${item.id}`, { method: 'DELETE' });
			appState.notify(`Deleted "${item.name}"`);
			await Promise.all([loadAlternateDetail(altDetail.alternate.id, true), loadAlternates()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete item', 'err');
		}
	}

	function openAddAltItemModal() {
		altItemName = '';
		altItemKind = 'bill';
		altItemCadence = 'monthly';
		altItemFlex = 'essential';
		altItemAmount = 0;
		altItemAccount = '';
		altItemCategoryId = '';
		altItemDueDay = '';
		altItemNotes = '';
		showAltItemModal = true;
	}

	async function saveNewAltItem(e: SubmitEvent) {
		e.preventDefault();
		if (!altDetail || !altItemName.trim()) return;
		savingNewAltItem = true;
		try {
			await apiFetch(`/api/budget/alternates/${altDetail.alternate.id}/items`, {
				method: 'POST',
				body: JSON.stringify({
					name: altItemName.trim(),
					item_kind: altItemKind,
					cadence: altItemCadence,
					cut_flexibility: altItemFlex,
					expected_amount: altItemAmount,
					account_label: altItemAccount.trim(),
					category_id: altItemCategoryId ? Number(altItemCategoryId) : null,
					due_day: altItemDueDay ? Number(altItemDueDay) : null,
					is_enabled: true,
					notes: altItemNotes.trim()
				})
			});
			showAltItemModal = false;
			appState.notify('Item added to alternate budget');
			await Promise.all([loadAlternateDetail(altDetail.alternate.id, true), loadAlternates()]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add item', 'err');
		} finally {
			savingNewAltItem = false;
		}
	}

	async function confirmPromoteAlternate() {
		if (!altDetail) return;
		promotingAlt = true;
		try {
			const res = await apiFetch<{
				ok: boolean;
				backup_name: string;
				active_bills_count: number;
			}>(`/api/budget/alternates/${altDetail.alternate.id}/promote`, { method: 'POST' });
			showPromoteModal = false;
			appState.notify(
				`Promoted to Main Budget (${res.active_bills_count} items). Backup saved as "${res.backup_name}".`
			);
			await Promise.all([
				loadAlternates(),
				loadMainBudget(true),
				loadAlternateDetail(altDetail.alternate.id, true),
				loadMonthBudget(appState.month, true)
			]);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Promotion failed', 'err');
		} finally {
			promotingAlt = false;
		}
	}

	async function deleteAlternateTab() {
		if (!altDetail) return;
		const name = altDetail.alternate.name;
		if (!confirm(`Delete the alternate budget tab "${name}"? This cannot be undone.`)) return;
		try {
			await apiFetch(`/api/budget/alternates/${altDetail.alternate.id}`, { method: 'DELETE' });
			appState.notify(`Deleted "${name}"`);
			altDetail = null;
			activeTab = 'month';
			await loadAlternates();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete tab', 'err');
		}
	}

	// ---------------------------------------------------------------------------
	// Formatting & Badge Helpers
	// ---------------------------------------------------------------------------

	function kindLabel(kind: string): string {
		if (kind === 'progressive') return 'Progressive';
		if (kind === 'variable_bucket') return 'Variable Bucket';
		if (kind === 'sinking_fund') return 'Sinking Fund';
		return 'Bill';
	}

	function flexLabel(flex: string): string {
		if (flex === 'easy_to_cut') return 'Easy to Cut';
		if (flex === 'sticky') return 'Sticky';
		return 'Essential';
	}

	function cadenceLabel(cadence: string): string {
		if (cadence === 'semi_annual') return 'Semi-Annual';
		if (cadence === 'quarterly') return 'Quarterly';
		if (cadence === 'annual') return 'Annual';
		if (cadence === 'weekly') return 'Weekly';
		return 'Monthly';
	}

	function payCadenceLabel(cadence: string): string {
		if (cadence === 'semi_monthly') return 'Semi-Monthly (2x/mo)';
		if (cadence === 'biweekly') return 'Biweekly (26x/yr)';
		if (cadence === 'weekly') return 'Weekly';
		return 'Monthly';
	}

	function bucketLedgerHref(bucket: VariableBucketLine): string {
		const params = new URLSearchParams({ month: appState.month });
		const cid = bucket.category_id ?? bucket.category_ids?.[0];
		if (cid != null) params.set('category_id', String(cid));
		return `/ledger?${params.toString()}`;
	}
</script>

<!-- Scrollable Horizontal Tab Bar -->
<div class="budget-tabs-scroll" role="tablist" aria-label="Budget Sections">
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'month'}
		class="budget-tab"
		class:active={activeTab === 'month'}
		onclick={() => (activeTab = 'month')}
	>
		This Month
	</button>

	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'main'}
		class="budget-tab"
		class:active={activeTab === 'main'}
		onclick={() => (activeTab = 'main')}
	>
		Main Budget
		{#if (mainData?.price_review_count ?? 0) > 0}
			<span class="tab-dot amber" title="{mainData?.price_review_count} price changes to review"></span>
		{/if}
	</button>

	{#each alternates as alt (alt.id)}
		<button
			type="button"
			role="tab"
			aria-selected={activeTab === `alt:${alt.id}`}
			class="budget-tab"
			class:active={activeTab === `alt:${alt.id}`}
			onclick={() => (activeTab = `alt:${alt.id}`)}
		>
			<span class="tab-name">{alt.name}</span>
			{#if alt.diff_surplus_vs_main !== 0}
				<span
					class="tab-delta num"
					class:pos={alt.diff_surplus_vs_main > 0}
					class:neg={alt.diff_surplus_vs_main < 0}
				>
					{fmtSignedMoney(alt.diff_surplus_vs_main)}
				</span>
			{/if}
		</button>
	{/each}

	<button
		type="button"
		class="budget-tab budget-tab-add"
		onclick={() => openNewAlternateModal('main', null, '')}
	>
		+ New Alternate
	</button>
</div>

<!-- =========================================================================
     TAB 1: THIS MONTH
     ========================================================================= -->
{#if activeTab === 'month'}
	<!-- Mobile-First Action Bar -->
	<div class="month-toolbar">
		<div class="month-switcher" aria-label="Prior and Future Month Picker">
			<button
				type="button"
				class="month-nav-btn"
				title="Previous month"
				aria-label="Previous month"
				onclick={() => (appState.month = shiftMonth(appState.month, -1))}
			>
				‹
			</button>
			<select
				class="month-select"
				aria-label="Select budget month"
				value={appState.month}
				onchange={(e) => (appState.month = (e.currentTarget as HTMLSelectElement).value)}
			>
				{#each monthOptions as m (m)}
					<option value={m}>{monthLabel(m)}</option>
				{/each}
			</select>
			<button
				type="button"
				class="month-nav-btn"
				title="Next month"
				aria-label="Next month"
				onclick={() => (appState.month = shiftMonth(appState.month, 1))}
			>
				›
			</button>
		</div>

		<div class="month-actions">
			<button
				type="button"
				class="btn btn-primary btn-sm"
				onclick={() => appState.openIntake('paystub')}
			>
				+ Import Paystub
			</button>
			<button
				type="button"
				class="btn btn-sm"
				disabled={creatingMonth}
				onclick={() => createMonthSheet(nextMonthIso, true)}
			>
				{creatingMonth ? 'Creating…' : '+ Create Next Month'}
			</button>
			{#if monthData?.exists}
				<button
					type="button"
					class="btn btn-sm"
					onclick={() =>
						openNewAlternateModal('month', null, `${monthLabel(appState.month)} Alternate`)}
				>
					Duplicate as Alternate
				</button>
			{/if}
			<button type="button" class="btn btn-sm" onclick={() => (showCategoryManager = true)}>
				Manage Categories
			</button>
		</div>
	</div>

	{#if monthError}
		<div class="banner banner-red">
			<span>{monthError}</span>
			<button type="button" class="btn btn-xs" onclick={() => loadMonthBudget(appState.month)}>
				Retry
			</button>
		</div>
	{/if}

	{#if monthLoading && !monthData}
		<div class="card">
			<p class="muted" style="margin: 0;">Loading {monthLabel(appState.month)} budget…</p>
		</div>
	{:else if monthData && !monthData.exists}
		<!-- Uncreated Future Month Preview -->
		<section class="card preview-hero">
			<div class="row-between" style="align-items: flex-start;">
				<div>
					<span class="badge badge-sky">Future Month Preview</span>
					<h2 style="margin: 8px 0 4px; font-size: 20px;">
						{monthLabel(appState.month)} Sheet Not Created Yet
					</h2>
					<p class="muted" style="margin: 0; font-size: 13.5px;">
						Previewing items from your Main Budget template. Create this working sheet to check off
						bills, adjust one-off expenses, and track variable spending.
					</p>
				</div>
				<button
					type="button"
					class="btn btn-primary"
					disabled={creatingMonth}
					onclick={() => createMonthSheet(appState.month, false)}
				>
					{creatingMonth ? 'Creating…' : `Create ${monthLabel(appState.month)} Budget Sheet`}
				</button>
			</div>

			{#if monthData.preview}
				<div class="preview-stats">
					<div class="stat-pill">
						<span class="dim">Recurring Bills</span>
						<strong class="num">{monthData.preview.recurring_bills.length}</strong>
					</div>
					<div class="stat-pill">
						<span class="dim">Variable Buckets</span>
						<strong class="num">{monthData.preview.variable_buckets.length}</strong>
					</div>
					{#if (monthData.preview.progressive_items?.length ?? 0) > 0}
						<div class="stat-pill">
							<span class="dim">Progressive Items</span>
							<strong class="num">{monthData.preview.progressive_items?.length ?? 0}</strong>
						</div>
					{/if}
					<div class="stat-pill">
						<span class="dim">Sinking Funds</span>
						<strong class="num">{monthData.preview.sinking_funds.length}</strong>
					</div>
					<div class="stat-pill">
						<span class="dim">Projected Monthly Total</span>
						<strong class="num">{fmtMoney(monthData.preview.total_expected)}</strong>
					</div>
				</div>

				<div class="preview-list">
					{#each [...monthData.preview.recurring_bills, ...(monthData.preview.progressive_items ?? []), ...monthData.preview.variable_buckets, ...monthData.preview.sinking_funds] as item (item.id)}
						<div class="preview-row">
							<div class="row" style="gap: 8px; min-width: 0;">
								<strong>{item.name}</strong>
								<span class="badge">{kindLabel(item.item_kind)}</span>
								<span class="muted" style="font-size: 12px;">{item.account_name}</span>
							</div>
							<strong class="num">
								{fmtMoney(item.monthly_prorated ?? item.expected_amount)}
							</strong>
						</div>
					{/each}
				</div>
			{/if}
		</section>
	{:else if monthData}
		{@const heroSurplus = monthData.raw_projected_surplus ?? monthData.projected_surplus}
		<!-- End-of-Month Projected Surplus Hero Card (Always True Raw Checking Surplus) -->
		<section
			class="surplus-hero"
			class:positive={heroSurplus >= 0}
			class:negative={heroSurplus < 0}
			aria-label="End-of-Month Projected Surplus"
		>
			<div class="surplus-top">
				<div>
					<div class="surplus-kicker">End-of-Month Projected Surplus · {monthLabel(appState.month)}</div>
					<div
						class="surplus-figure num"
						class:pos={heroSurplus >= 0}
						class:neg={heroSurplus < 0}
					>
						{fmtSignedMoney(heroSurplus)}
					</div>
					<p class="surplus-caption">
						Checking-only 1-month-ahead math: cash in checking minus everything left to pay this month,
						plus expected 1st-of-month paychecks, minus next month&rsquo;s full budget.
					</p>
				</div>
			</div>

			<div class="surplus-breakdown">
				<!-- Row 1: Checking Balance -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">Checking Balance</span>
						<span class="badge" class:badge-amber={monthData.checking_balance_source === 'override'}>
							{monthData.checking_balance_source === 'override'
								? 'Manual Override'
								: monthData.checking_balance_source === 'primary_checking_preference'
									? 'Primary Checking'
									: 'Live Checking'}
						</span>
					</div>
					<div class="breakdown-right">
						{#if editingChecking}
							<div class="inline-override">
								<div style="width: 132px;">
									<MoneyInput bind:value={checkingDraft} ariaLabel="Checking balance override" />
								</div>
								<button
									type="button"
									class="btn btn-primary btn-xs"
									disabled={savingChecking}
									onclick={() => saveCheckingOverride(false)}
								>
									Save
								</button>
								{#if monthData.checking_balance_source === 'override'}
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										disabled={savingChecking}
										onclick={() => saveCheckingOverride(true)}
									>
										Reset
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									onclick={() => (editingChecking = false)}
								>
									×
								</button>
							</div>
						{:else}
							<strong class="num">{fmtMoney(monthData.checking_balance)}</strong>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={startEditChecking}
							>
								Edit
							</button>
						{/if}
					</div>
				</div>

				<!-- Row 2: - Remaining This Month -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">− Remaining This Month</span>
						<span class="dim num" style="font-size: 12px;">
							Unpaid bills {fmtMoney(monthData.unpaid_bills_total ?? 0)}
							{#if (monthData.progressive_remaining_total ?? 0) > 0}
								+ Progressive left {fmtMoney(monthData.progressive_remaining_total ?? 0)}
							{/if}
							+ Buckets left {fmtMoney(monthData.buckets_remaining_total ?? 0)}
						</span>
					</div>
					<div class="breakdown-right">
						<strong class="num neg">−{fmtMoney(monthData.remaining_this_month)}</strong>
					</div>
				</div>

				<!-- Row 3: + 1st Paychecks -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">+ 1st Paychecks</span>
						<span
							class="badge"
							class:badge-amber={monthData.expected_first_paychecks_source === 'override'}
						>
							{monthData.expected_first_paychecks_source === 'override'
								? 'Manual Override'
								: 'Income Baseline'}
						</span>
					</div>
					<div class="breakdown-right">
						{#if editingPaychecks}
							<div class="inline-override">
								<div style="width: 132px;">
									<MoneyInput bind:value={paychecksDraft} ariaLabel="Expected 1st paychecks override" />
								</div>
								<button
									type="button"
									class="btn btn-primary btn-xs"
									disabled={savingPaychecks}
									onclick={() => savePaychecksOverride(false)}
								>
									Save
								</button>
								{#if monthData.expected_first_paychecks_source === 'override'}
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										disabled={savingPaychecks}
										onclick={() => savePaychecksOverride(true)}
									>
										Reset
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									onclick={() => (editingPaychecks = false)}
								>
									×
								</button>
							</div>
						{:else}
							<strong class="num pos">+{fmtMoney(monthData.expected_first_paychecks)}</strong>
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								onclick={startEditPaychecks}
							>
								Edit
							</button>
						{/if}
					</div>
				</div>

				<!-- Row 4: - Next Month's Budget -->
				<div class="breakdown-row">
					<div class="breakdown-left">
						<span class="breakdown-label">− Next Month&rsquo;s Budget</span>
						<span class="dim" style="font-size: 12px;">
							{monthData.next_month_source === 'next_month_sheet'
								? 'From next month sheet'
								: 'From Main Budget'}
						</span>
					</div>
					<div class="breakdown-right">
						<strong class="num neg">−{fmtMoney(monthData.next_month_budget_total)}</strong>
					</div>
				</div>
			</div>
		</section>

		<!-- Smart Estimated Credit Card Payment & Snowball Surplus Split (only visible when CC balance > 0) -->
		{#if monthData.credit_card_plan?.visible}
			{@const cc = monthData.credit_card_plan}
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
					<a class="btn btn-ghost btn-xs" href="/net-worth">
						Debt Snowball →
					</a>
				</div>

				<div class="cc-plan-grid">
					<div class="cc-plan-stat primary">
						<span class="kpi-label">Estimated Credit Card Payment</span>
						<strong class="num" style="font-size: 24px; color: var(--sky);">
							{fmtMoney(cc.est_cc_payment)}
						</strong>
						<div class="dim num" style="font-size: 12px; margin-top: 4px;">
							Current CC Balance: {fmtMoney(cc.total_cc_balance)}
							{#if cc.total_cc_balance > cc.est_cc_payment}
								· Est. After Payment: {fmtMoney(cc.total_cc_balance - cc.est_cc_payment)}
							{/if}
						</div>
					</div>

					<div class="cc-plan-stat">
						<span class="kpi-label">Surplus Left for Debt Snowball</span>
						<strong
							class="num"
							class:pos={cc.net_surplus > 0}
							class:neg={cc.net_surplus < 0}
							style="font-size: 24px;"
						>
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
						<span>
							+ Credit Card Budget Items
							<span class="dim">(budget lines funded by a Credit Card)</span>
						</span>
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
							<label for="cc-split-slider" style="font-size: 13px; font-weight: 600;">
								Optional Surplus Split: Credit Card vs. Debt Snowball
							</label>
							<span class="num" style="font-size: 12.5px;">
								<strong>{ccSplitDraft}%</strong> to CC · <strong>{100 - ccSplitDraft}%</strong> to Snowball
							</span>
						</div>
						<div class="row" style="gap: 10px;">
							<input
								id="cc-split-slider"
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
							<button
								type="button"
								class="btn btn-primary btn-xs"
								disabled={savingCcSplit}
								onclick={() => saveCcSplitPct(ccSplitDraft)}
							>
								{savingCcSplit ? 'Saving…' : 'Apply'}
							</button>
						</div>
					</div>
				{/if}
			</section>
		{/if}

		<!-- Progressive Budget Lines Section -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">
						Progressive Budget Lines
						{#if (monthData.progressive_items?.length ?? 0) > 0}
							<span class="badge badge-sky num">
								{monthData.progressive_items?.length ?? 0} active
							</span>
						{/if}
					</h3>
					<p class="card-subtitle">
						Multi-payment items (e.g., Groceries, Home Projects) · Paid
						<span class="num pos">{fmtMoney(monthData.progressive_paid_total ?? 0)}</span> · Est. Remaining
						<span class="num warn">{fmtMoney(monthData.progressive_remaining_total ?? 0)}</span>
					</p>
				</div>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => openAddLineModal('progressive')}
				>
					+ Add Progressive Line
				</button>
			</div>

			{#if !monthData.progressive_items || monthData.progressive_items.length === 0}
				<div class="empty-state" style="padding: 16px;">
					No progressive budget lines this month. Use <strong>+ Add Progressive Line</strong> for
					multi-payment categories where you want to link multiple transactions, log manual paid amounts,
					or override your remaining estimate for this month.
				</div>
			{:else}
				<div class="progressive-grid">
					{#each monthData.progressive_items as prog (prog.id)}
						{@const color = progressColor(prog.pct_used)}
						{@const linkedList = prog.linked_transactions ?? []}
						<div class="progressive-card">
							<div class="row-between" style="gap: 8px; align-items: flex-start;">
								<div style="min-width: 0;">
									<div class="row" style="gap: 6px;">
										<strong style="font-size: 14.5px;">{prog.name}</strong>
										<span class="badge badge-sky">Progressive</span>
										<select
											class="inline-acct-select"
											class:is-cc={prog.funding_account_type === 'credit_card'}
											aria-label="Funding account for {prog.name}"
											value={lineFundingValue(prog)}
											disabled={updatingFundingLineId === prog.id}
											onchange={(e) =>
												quickSetFundingAccount(prog, (e.currentTarget as HTMLSelectElement).value)}
										>
											<option value="">Primary Checking</option>
											{#each accounts as a (a.id)}
												<option value={String(a.id)}>
													{a.name}{a.account_type === 'credit_card' ? ' (CC)' : ''}
												</option>
											{/each}
										</select>
										{#if prog.has_remaining_override}
											<span class="badge badge-amber">Manual Est.</span>
										{/if}
									</div>
								</div>
								<div class="row" style="gap: 4px; flex-shrink: 0;">
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										onclick={() => openLineLinkModal(prog)}
									>
										+ Link Tx
									</button>
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										onclick={() => openEditLineModal(prog)}
									>
										Edit
									</button>
									<button
										type="button"
										class="btn btn-ghost btn-xs neg"
										onclick={() => deleteMonthLine(prog)}
									>
										Del
									</button>
								</div>
							</div>

							<div class="row-between num" style="margin-top: 8px; font-size: 13px;">
								<span>
									Paid <strong>{fmtMoney(prog.total_paid)}</strong>
									<span class="muted">
										/ {fmtMoney(prog.effective_budget)}
										{#if prog.has_remaining_override && prog.effective_budget !== prog.expected_amount}
											(base {fmtMoney(prog.expected_amount)})
										{/if}
									</span>
								</span>
								<span
									class:pos={color === 'green'}
									class:warn={color === 'amber'}
									class:neg={color === 'red'}
								>
									{fmtMoney(prog.remaining)} remaining
								</span>
							</div>

							<div class="progress progress-sm" style="margin-top: 6px;">
								<div
									class="progress-fill"
									class:amber={color === 'amber'}
									class:red={color === 'red'}
									style:width="{Math.min(100, prog.pct_used)}%"
								></div>
							</div>

							<!-- Inline Paid / Manual Paid / Est. Remaining Controls -->
							<div class="prog-controls">
								<div class="prog-metric-pill">
									<span class="dim">Linked</span>
									<strong class="num">{fmtMoney(prog.linked_paid_total)}</strong>
									<span class="dim">({linkedList.length})</span>
								</div>

								<div class="prog-metric-pill">
									<span class="dim">Manual Paid</span>
									{#if editingManualPaidLineId === prog.id}
										<div class="inline-override">
											<div style="width: 100px;">
												<MoneyInput bind:value={manualPaidDraft} ariaLabel="Manual paid amount" />
											</div>
											<button
												type="button"
												class="btn btn-primary btn-xs"
												disabled={savingManualPaidId === prog.id}
												onclick={() => saveManualPaid(prog)}
											>
												Save
											</button>
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												onclick={() => (editingManualPaidLineId = null)}
											>
												×
											</button>
										</div>
									{:else}
										<strong class="num">{fmtMoney(prog.manual_paid_amount)}</strong>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => startEditManualPaid(prog)}
										>
											Edit
										</button>
									{/if}
								</div>

								<div class="prog-metric-pill">
									<span class="dim">Est. Remaining</span>
									{#if editingRemainingLineId === prog.id}
										<div class="inline-override">
											<div style="width: 100px;">
												<MoneyInput bind:value={remainingDraft} ariaLabel="Estimated remaining override" />
											</div>
											<button
												type="button"
												class="btn btn-primary btn-xs"
												disabled={savingRemainingId === prog.id}
												onclick={() => saveRemainingOverride(prog, false)}
											>
												Save
											</button>
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												onclick={() => (editingRemainingLineId = null)}
											>
												×
											</button>
										</div>
									{:else}
										<strong class="num warn">{fmtMoney(prog.remaining)}</strong>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => startEditRemaining(prog)}
										>
											Adjust
										</button>
										{#if prog.has_remaining_override}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												disabled={savingRemainingId === prog.id}
												onclick={() => saveRemainingOverride(prog, true)}
											>
												Reset to Auto
											</button>
										{/if}
									{/if}
								</div>
							</div>

							{#if linkedList.length > 0}
								<div class="prog-linked-list">
									{#each linkedList as tx (tx.id)}
										{@const uKey = `${prog.id}:${tx.id}`}
										<div class="prog-linked-row">
											<span class="dim num" style="font-size: 11.5px;">{fmtDate(tx.posted_date)}</span>
											<span class="prog-linked-merchant">{tx.merchant_name || tx.description}</span>
											<strong class="num">{fmtMoney(Math.abs(tx.amount))}</strong>
											<button
												type="button"
												class="btn btn-ghost btn-xs neg"
												title="Unlink transaction"
												disabled={unlinkingKey === uKey}
												onclick={() => unlinkLineTransaction(prog, tx)}
											>
												×
											</button>
										</div>
									{/each}
								</div>
							{/if}
						</div>
					{/each}
				</div>
			{/if}
		</section>

		<!-- Variable Buckets Section -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Variable Buckets</h3>
					<p class="card-subtitle">
						Tap any bucket to inspect matching ledger spending · Spent
						<span class="num">{fmtMoney(monthData.buckets_spent_total ?? 0)}</span> of
						<span class="num">{fmtMoney(monthData.buckets_expected_total ?? 0)}</span>
					</p>
				</div>
				{#if (monthData.bucket_overage_total ?? 0) > 0}
					<span class="badge badge-red num">
						Overage {fmtMoney(monthData.bucket_overage_total ?? 0)}
					</span>
				{/if}
			</div>

			{#if monthData.variable_buckets.length === 0}
				<div class="empty-state">
					No variable buckets in this month&rsquo;s sheet yet. Add one under Main Budget or as a one-off
					line.
				</div>
			{:else}
				<div class="bucket-grid">
					{#each monthData.variable_buckets as bucket (bucket.id)}
						{@const color = progressColor(bucket.pct_used)}
						{@const pacingOver =
							bucket.expected_amount > 0 && bucket.projected_month_end_pace > bucket.expected_amount}
						{@const paceSevere =
							bucket.overage > 0 ||
							(bucket.expected_amount > 0 &&
								bucket.projected_month_end_pace > bucket.expected_amount * 1.15)}
						{@const isExpanded = expandedBucketId === bucket.id}
						<div class="bucket-card" class:expanded={isExpanded}>
							<button
								type="button"
								class="bucket-btn"
								aria-expanded={isExpanded}
								onclick={() => toggleBucketDrilldown(bucket)}
							>
								<div class="row-between" style="gap: 8px;">
									<div class="row" style="gap: 7px; min-width: 0;">
										<strong style="font-size: 14.5px;">{bucket.name}</strong>
										<span class="dim num" style="font-size: 12px;">
											({bucket.tx_count} {bucket.tx_count === 1 ? 'tx' : 'txs'})
										</span>
										{#if bucket.funding_account_name}
											<span
												class="badge"
												class:badge-amber={bucket.funding_account_type === 'credit_card'}
											>
												{bucket.funding_account_name}
											</span>
										{/if}
										{#if bucket.has_remaining_override}
											<span class="badge badge-amber">Manual Est.</span>
										{/if}
									</div>
									<div class="row" style="gap: 6px; flex-shrink: 0;">
										{#if bucket.overage > 0}
											<span class="badge badge-red num">
												Over {fmtMoney(bucket.overage)}
											</span>
										{/if}
										{#if pacingOver}
											<span
												class="badge num"
												class:badge-red={paceSevere}
												class:badge-amber={!paceSevere}
											>
												Pace: {fmtMoney(bucket.projected_month_end_pace, true)}
											</span>
										{:else}
											<span class="badge badge-green">On Pace</span>
										{/if}
										<span class="chevron" class:open={isExpanded} aria-hidden="true">›</span>
									</div>
								</div>

								<div class="row-between num" style="margin-top: 8px; font-size: 13px;">
									<span>
										<strong>{fmtMoney(bucket.spent)}</strong>
										<span class="muted"> / {fmtMoney(bucket.expected_amount)}</span>
									</span>
									<span
										class:pos={color === 'green'}
										class:warn={color === 'amber'}
										class:neg={color === 'red'}
									>
										{#if bucket.remaining > 0}
											{fmtMoney(bucket.remaining)} left
										{:else}
											{fmtPct(bucket.pct_used, 0)}
										{/if}
									</span>
								</div>

								<div class="progress progress-sm" style="margin-top: 6px;">
									<div
										class="progress-fill"
										class:amber={color === 'amber'}
										class:red={color === 'red'}
										style:width="{Math.min(100, bucket.pct_used)}%"
									></div>
								</div>
							</button>

							{#if isExpanded}
								<div class="bucket-drill">
									<div class="row-between" style="gap: 8px; padding-bottom: 8px; margin-bottom: 8px; border-bottom: 1px solid var(--border);">
										<span class="dim" style="font-size: 12px;">Funding Account</span>
										<select
											class="inline-acct-select"
											class:is-cc={bucket.funding_account_type === 'credit_card'}
											aria-label="Funding account for {bucket.name}"
											value={lineFundingValue(bucket)}
											disabled={updatingFundingLineId === bucket.id}
											onchange={(e) =>
												quickSetFundingAccount(bucket, (e.currentTarget as HTMLSelectElement).value)}
										>
											<option value="">Primary Checking</option>
											{#each accounts as a (a.id)}
												<option value={String(a.id)}>
													{a.name}{a.account_type === 'credit_card' ? ' (CC)' : ''}
												</option>
											{/each}
										</select>
									</div>
									{#if bucketTxLoading}
										<p class="muted" style="margin: 0; font-size: 12.5px;">Loading transactions…</p>
									{:else if bucketTxError}
										<p class="neg" style="margin: 0; font-size: 12.5px;">{bucketTxError}</p>
									{:else if bucketTxs.length === 0}
										<div class="row-between">
											<span class="muted" style="font-size: 12.5px;">
												No matching spending recorded yet in {monthLabel(appState.month)}.
											</span>
											<a class="btn btn-ghost btn-xs" href={bucketLedgerHref(bucket)}>
												Open in Ledger →
											</a>
										</div>
									{:else}
										<div class="drill-list">
											{#each bucketTxs as tx (tx.id)}
												<div class="drill-row">
													<div style="min-width: 0; flex: 1;">
														<div class="drill-merchant">{tx.merchant_name || tx.description}</div>
														<div class="dim" style="font-size: 11.5px;">
															<span class="num">{fmtDate(tx.posted_date)}</span>
															{#if tx.account_name || tx.account_code}
																· {tx.account_name || tx.account_code}
															{/if}
															{#if tx.category_name}
																· {tx.category_name}
															{/if}
														</div>
													</div>
													<strong class="num neg" style="white-space: nowrap;">
														{fmtSignedMoney(tx.amount)}
													</strong>
												</div>
											{/each}
										</div>
										<div class="row-between" style="padding-top: 8px; border-top: 1px solid var(--border); gap: 8px;">
											<div class="row" style="gap: 6px;">
												{#if editingRemainingLineId === bucket.id}
													<div class="inline-override">
														<span class="dim" style="font-size: 11.5px;">Est. Rem:</span>
														<div style="width: 100px;">
															<MoneyInput bind:value={remainingDraft} ariaLabel="Bucket estimated remaining override" />
														</div>
														<button
															type="button"
															class="btn btn-primary btn-xs"
															disabled={savingRemainingId === bucket.id}
															onclick={() => saveRemainingOverride(bucket, false)}
														>
															Save
														</button>
														<button
															type="button"
															class="btn btn-ghost btn-xs"
															onclick={() => (editingRemainingLineId = null)}
														>
															×
														</button>
													</div>
												{:else}
													<button
														type="button"
														class="btn btn-ghost btn-xs"
														onclick={() => startEditRemaining(bucket)}
													>
														Set Est. Remaining
													</button>
													{#if bucket.has_remaining_override}
														<button
															type="button"
															class="btn btn-ghost btn-xs"
															disabled={savingRemainingId === bucket.id}
															onclick={() => saveRemainingOverride(bucket, true)}
														>
															Reset to Auto
														</button>
													{/if}
												{/if}
												<button
													type="button"
													class="btn btn-ghost btn-xs"
													onclick={() => openEditLineModal(bucket)}
												>
													Adjust Target
												</button>
											</div>
											<a class="btn btn-ghost btn-xs" href={bucketLedgerHref(bucket)}>
												Open in Ledger →
											</a>
										</div>
									{/if}
									{#if !bucketTxLoading && !bucketTxError && bucketTxs.length === 0}
										<div class="row-between" style="padding-top: 8px; margin-top: 8px; border-top: 1px solid var(--border); gap: 8px;">
											<div class="row" style="gap: 6px;">
												{#if editingRemainingLineId === bucket.id}
													<div class="inline-override">
														<span class="dim" style="font-size: 11.5px;">Est. Rem:</span>
														<div style="width: 100px;">
															<MoneyInput bind:value={remainingDraft} ariaLabel="Bucket estimated remaining override" />
														</div>
														<button
															type="button"
															class="btn btn-primary btn-xs"
															disabled={savingRemainingId === bucket.id}
															onclick={() => saveRemainingOverride(bucket, false)}
														>
															Save
														</button>
														<button
															type="button"
															class="btn btn-ghost btn-xs"
															onclick={() => (editingRemainingLineId = null)}
														>
															×
														</button>
													</div>
												{:else}
													<button
														type="button"
														class="btn btn-ghost btn-xs"
														onclick={() => startEditRemaining(bucket)}
													>
														Set Est. Remaining
													</button>
													{#if bucket.has_remaining_override}
														<button
															type="button"
															class="btn btn-ghost btn-xs"
															disabled={savingRemainingId === bucket.id}
															onclick={() => saveRemainingOverride(bucket, true)}
														>
															Reset to Auto
														</button>
													{/if}
												{/if}
												<button
													type="button"
													class="btn btn-ghost btn-xs"
													onclick={() => openEditLineModal(bucket)}
												>
													Adjust Target
												</button>
											</div>
										</div>
									{/if}
								</div>
							{/if}
						</div>
					{/each}
				</div>
			{/if}
		</section>

		<!-- Recurring Bills Checklist -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">
						Recurring Bills Checklist
						<span class="badge badge-green num">
							{paidBillsCount} / {monthData.recurring_bills.length} paid
						</span>
					</h3>
					<p class="card-subtitle">
						Paid <span class="num pos">{fmtMoney(monthData.paid_bills_total ?? 0)}</span> ·
						Remaining <span class="num warn">{fmtMoney(monthData.unpaid_bills_total ?? 0)}</span>
					</p>
				</div>
				<button type="button" class="btn btn-sm" onclick={() => openAddLineModal('bill')}>
					+ Add One-Off Line
				</button>
			</div>

			{#if monthData.recurring_bills.length === 0}
				<div class="empty-state">
					No recurring bills in this month&rsquo;s sheet yet. Add bills in Main Budget or click
					<strong>+ Add One-Off Line</strong>.
				</div>
			{:else}
				<div class="bill-checklist">
					{#each monthData.recurring_bills as bill (bill.id)}
						{@const priceUp =
							bill.price_changed &&
							bill.previous_amount != null &&
							bill.expected_amount > bill.previous_amount}
						{@const linkedList = bill.linked_transactions ?? []}
						{@const linkedCount = bill.linked_count ?? linkedList.length}
						<div class="bill-row" class:paid={bill.is_paid} class:price-warn={bill.price_changed}>
							<label class="bill-check-wrap" aria-label="Mark {bill.name} paid">
								<input
									type="checkbox"
									checked={bill.is_paid}
									onchange={() => toggleBillPaid(bill)}
								/>
							</label>

							<div class="bill-info">
								<div class="bill-title-line">
									<span class="bill-name" class:strike={bill.is_paid}>{bill.name}</span>
									{#if bill.recurring_bill_id == null}
										<span class="badge badge-sky">One-Off</span>
									{/if}
									{#if bill.group_all_matches}
										<span class="badge badge-sky">Grouped</span>
									{/if}
									{#if bill.price_changed && bill.previous_amount != null}
										<span class="badge badge-amber num">
											Price Changed · {priceUp ? 'Up' : 'Down'} from {fmtMoney(bill.previous_amount)}
										</span>
									{/if}
									{#if bill.cut_flexibility === 'easy_to_cut'}
										<span class="badge badge-violet">Easy to Cut</span>
									{:else if bill.cut_flexibility === 'sticky'}
										<span class="badge badge-amber">Sticky</span>
									{/if}
								</div>
								<div class="bill-meta">
									<select
										class="inline-acct-select"
										class:is-cc={bill.funding_account_type === 'credit_card'}
										aria-label="Funding account for {bill.name}"
										value={lineFundingValue(bill)}
										disabled={updatingFundingLineId === bill.id}
										onchange={(e) =>
											quickSetFundingAccount(bill, (e.currentTarget as HTMLSelectElement).value)}
									>
										<option value="">Primary Checking</option>
										{#each accounts as a (a.id)}
											<option value={String(a.id)}>
												{a.name}{a.account_type === 'credit_card' ? ' (CC)' : ''}
											</option>
										{/each}
									</select>
									{#if bill.due_day != null}
										<span class="dim num">Due day {bill.due_day}</span>
									{/if}
									{#if bill.paid_date}
										<span class="pos num">Paid {fmtDate(bill.paid_date)}</span>
									{/if}
									{#if bill.notes}
										<span class="dim">· {bill.notes}</span>
									{/if}
								</div>

								{#if linkedList.length > 0}
									<div class="linked-tx-list">
										{#each linkedList as ltx (ltx.id)}
											{@const unlinkId = `${bill.id}:${ltx.id}`}
											<div class="linked-tx-chip">
												<span class="linked-tx-date num">{fmtDate(ltx.posted_date)}</span>
												<span class="linked-tx-merch">{ltx.merchant_name || ltx.description}</span>
												{#if ltx.account_code || ltx.account_name}
													<span class="badge linked-tx-acct">{ltx.account_code || ltx.account_name}</span>
												{/if}
												<strong class="num linked-tx-amt">{fmtMoney(Math.abs(ltx.amount))}</strong>
												<button
													type="button"
													class="linked-tx-unlink"
													title="Unlink transaction"
													aria-label="Unlink {ltx.merchant_name || ltx.description}"
													disabled={unlinkingKey === unlinkId}
													onclick={() => unlinkLineTransaction(bill, ltx)}
												>
													×
												</button>
											</div>
										{/each}
									</div>
								{/if}
							</div>

							<div class="bill-right">
								<div class="bill-amounts num">
									<div class="bill-exp">{fmtMoney(bill.expected_amount)}</div>
									{#if bill.actual_amount != null}
										<div class="bill-act" class:warn={bill.actual_amount !== bill.expected_amount}>
											Act {fmtMoney(bill.actual_amount)}
										</div>
									{/if}
								</div>
								<div class="bill-row-actions">
									<button
										type="button"
										class="btn btn-xs"
										class:link-cta={linkedCount > 0}
										title="Link ledger transactions to this bill"
										onclick={() => openLineLinkModal(bill)}
									>
										{linkedCount > 0 ? `${linkedCount} linked` : 'Link Txns'}
									</button>
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										title="Edit line"
										onclick={() => openEditLineModal(bill)}
									>
										Edit
									</button>
									{#if bill.recurring_bill_id == null}
										<button
											type="button"
											class="btn btn-ghost btn-xs neg"
											title="Delete one-off line"
											onclick={() => deleteMonthLine(bill)}
										>
											Del
										</button>
									{/if}
								</div>
							</div>
						</div>
					{/each}
				</div>
			{/if}

			{#if monthData.sinking_funds.length > 0}
				<div class="sinking-sub">
					<div class="row-between" style="margin-bottom: 8px;">
						<strong style="font-size: 13px;" class="muted">
							Sinking Funds (Monthly Reserve)
						</strong>
						<strong class="num" style="font-size: 13px;">
							{fmtMoney(monthData.sinking_funds_total ?? 0)}/mo
						</strong>
					</div>
					<div class="sinking-chips">
						{#each monthData.sinking_funds as sf (sf.id)}
							<div class="sinking-chip">
								<span>{sf.name}</span>
								<strong class="num">{fmtMoney(sf.expected_amount)}</strong>
							</div>
						{/each}
					</div>
				</div>
			{/if}
		</section>

		<!-- Breakdown by Account Section -->
		{#if (monthData.account_breakdown?.length ?? 0) > 0}
			<section class="card" aria-label="Breakdown by Account">
				<div class="card-header">
					<div>
						<h3 class="card-title">Breakdown by Account</h3>
						<p class="card-subtitle">
							Monthly budget grouped by funding account — Checking vs. Credit Card obligations
						</p>
					</div>
				</div>

				<div class="acct-breakdown-list">
					{#each monthData.account_breakdown ?? [] as grp (`${grp.account_id ?? 'unassigned'}-${grp.account_name}`)}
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
									<span
										class="badge"
										class:badge-amber={grp.is_credit_card}
										class:badge-green={!grp.is_credit_card}
									>
										{grp.is_credit_card ? 'Credit Card' : grp.account_type.replaceAll('_', ' ')}
									</span>
									<span class="dim num" style="font-size: 12px;">
										{grp.item_count} {grp.item_count === 1 ? 'item' : 'items'}
									</span>
								</div>
								<div class="acct-breakdown-totals num">
									<div>
										<span class="dim">Budgeted</span>
										<strong>{fmtMoney(grp.budgeted_total)}</strong>
									</div>
									<div>
										<span class="dim">Paid</span>
										<strong class="pos">{fmtMoney(grp.paid_total)}</strong>
									</div>
									<div>
										<span class="dim">Remaining</span>
										<strong class:warn={grp.remaining_total > 0}>{fmtMoney(grp.remaining_total)}</strong>
									</div>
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
												{#if item.has_remaining_override}
													<span class="badge badge-amber">Manual Est.</span>
												{/if}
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

		<!-- Discretionary Spending & Monthly AI Review Grid -->
		<div class="grid-2">
			<!-- Discretionary Spending Card -->
			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">Discretionary Spending</h3>
						<p class="card-subtitle">Unbudgeted spending outside recurring bills &amp; variable buckets</p>
					</div>
					<strong class="num neg" style="font-size: 18px;">
						{fmtMoney(monthData.discretionary_spending.total)}
					</strong>
				</div>

				<div class="row-between" style="margin-bottom: 8px;">
					<span class="muted num" style="font-size: 12.5px;">
						{monthData.discretionary_spending.count}
						{monthData.discretionary_spending.count === 1 ? 'transaction' : 'transactions'}
					</span>
					<div class="row" style="gap: 6px;">
						{#if monthData.discretionary_spending.transactions.length > 0}
							<button
								type="button"
								class="btn btn-ghost btn-xs"
								aria-expanded={discretionaryOpen}
								onclick={() => (discretionaryOpen = !discretionaryOpen)}
							>
								{discretionaryOpen ? 'Hide list' : 'Show transactions'}
							</button>
						{/if}
						<a class="btn btn-ghost btn-xs" href="/ledger?month={encodeURIComponent(appState.month)}">
							Ledger →
						</a>
					</div>
				</div>

				{#if discretionaryOpen && monthData.discretionary_spending.transactions.length > 0}
					<div class="drill-list">
						{#each monthData.discretionary_spending.transactions as tx (tx.id)}
							<div class="drill-row">
								<div style="min-width: 0; flex: 1;">
									<div class="drill-merchant">{tx.merchant_name || tx.description}</div>
									<div class="row" style="gap: 6px; margin-top: 2px;">
										<span class="dim num" style="font-size: 11.5px;">{fmtDate(tx.posted_date)}</span>
										<span class="badge" style="font-size: 10.5px; padding: 1px 6px;">
											{tx.category_name}
										</span>
										{#if tx.account_name}
											<span class="dim" style="font-size: 11.5px;">{tx.account_name}</span>
										{/if}
									</div>
								</div>
								<strong class="num neg" style="white-space: nowrap;">
									{fmtMoney(Math.abs(tx.amount))}
								</strong>
							</div>
						{/each}
					</div>
				{:else if monthData.discretionary_spending.count === 0}
					<p class="muted" style="margin: 0; font-size: 13px;">
						No unbudgeted discretionary spending detected this month.
					</p>
				{/if}
			</section>

			<!-- Monthly AI Budget Review Card -->
			<section class="card">
				<div class="card-header">
					<div>
						<h3 class="card-title">Monthly AI Budget Review</h3>
						<p class="card-subtitle">Gemini review of pace, bill drift &amp; savings opportunities</p>
					</div>
					<button
						type="button"
						class="btn btn-primary btn-sm"
						disabled={runningAiReview}
						onclick={runAiReview}
					>
						{runningAiReview ? 'Analyzing…' : 'Run AI Monthly Review'}
					</button>
				</div>

				{#if monthData.latest_ai_review}
					{@const review = monthData.latest_ai_review}
					<div class="ai-review-box">
						<div class="row-between" style="margin-bottom: 6px;">
							<span
								class="badge"
								class:badge-red={review.severity === 'alert'}
								class:badge-amber={review.severity === 'warning'}
								class:badge-green={review.severity === 'tip'}
								class:badge-sky={review.severity === 'info'}
							>
								{review.kind.replaceAll('_', ' ')}
							</span>
							<div class="row" style="gap: 6px;">
								{#if review.estimated_monthly_savings && review.estimated_monthly_savings > 0}
									<span class="badge badge-green num">
										Save {fmtMoney(review.estimated_monthly_savings, true)}/mo
									</span>
								{/if}
								<span class="dim" style="font-size: 11.5px;">
									{fmtDateTime(review.created_at)}
								</span>
							</div>
						</div>
						<h4 style="margin: 4px 0 6px; font-size: 14.5px;">{review.title}</h4>
						<p class="muted ai-review-body">{review.body}</p>
					</div>
				{:else}
					<div class="empty-state" style="padding: 20px 14px;">
						No monthly AI review generated yet. Click <strong>Run AI Monthly Review</strong> to
						analyze {monthLabel(appState.month)}.
					</div>
				{/if}
			</section>
		</div>
	{/if}

<!-- =========================================================================
     TAB 2: MAIN BUDGET
     ========================================================================= -->
{:else if activeTab === 'main'}
	<div class="row-between">
		<div>
			<h2 style="margin: 0; font-size: 19px; letter-spacing: -0.02em;">Main Budget Template</h2>
			<p class="card-subtitle">
				Recurring bills, variable buckets, annual sinking funds &amp; Ledger link health
			</p>
		</div>
		<div class="row">
			<button
				type="button"
				class="btn btn-sm"
				onclick={() => openNewAlternateModal('main', null, 'New Scenario')}
			>
				Clone to Alternate
			</button>
			<button type="button" class="btn btn-sm" onclick={() => (showCategoryManager = true)}>
				Manage Categories
			</button>
			<button type="button" class="btn btn-primary btn-sm" onclick={() => openAddMainModal('bill')}>
				+ Add Main Budget Item
			</button>
		</div>
	</div>

	{#if mainError}
		<div class="banner banner-red">
			<span>{mainError}</span>
			<button type="button" class="btn btn-xs" onclick={() => loadMainBudget()}>Retry</button>
		</div>
	{/if}

	{#if mainLoading && !mainData}
		<div class="card">
			<p class="muted" style="margin: 0;">Loading Main Budget…</p>
		</div>
	{:else if mainData}
		<!-- 4 KPI Cards -->
		<section class="grid-kpi" aria-label="Main Budget Summary">
			<div class="kpi-tile">
				<span class="kpi-label">Monthly Recurring</span>
				<span class="kpi-value num">{fmtMoney(mainData.totals.monthly_bills_total)}</span>
				<div class="kpi-meta num">
					<span>{mainData.bills.length} recurring bills</span>
					<span class="pos">{mainData.link_health_summary.linked_seen} seen</span>
				</div>
			</div>

			<div class="kpi-tile">
				<span class="kpi-label">Variable Buckets</span>
				<span class="kpi-value num">{fmtMoney(mainData.totals.variable_buckets_total)}</span>
				<div class="kpi-meta num">
					<span>{mainData.variable_buckets.length} active buckets</span>
					<span class="muted">Tracked via Ledger</span>
				</div>
			</div>

			<div class="kpi-tile">
				<span class="kpi-label">Annual Sinking (/12)</span>
				<span class="kpi-value num">{fmtMoney(mainData.totals.sinking_funds_monthly_prorated)}</span>
				<div class="kpi-meta num">
					<span>Annual {fmtMoney(mainData.totals.sinking_funds_annual_total, true)}</span>
					<span>{mainData.sinking_funds.length} items</span>
				</div>
			</div>

			<div class="kpi-tile accent">
				<span class="kpi-label">Easy to Cut Buffer</span>
				<span class="kpi-value num" style="color: var(--violet);">
					{fmtMoney(mainData.easy_to_cut_total)}
				</span>
				<div class="kpi-meta num">
					<span>Sticky {fmtMoney(mainData.sticky_total, true)}</span>
					<span>Essential {fmtMoney(mainData.essential_total, true)}</span>
				</div>
			</div>
		</section>

		<!-- Amber Price Review Banner -->
		{#if mainData.price_review_count > 0}
			<div class="banner banner-amber" role="alert">
				<div>
					<strong>
						{mainData.price_review_count}
						{mainData.price_review_count === 1 ? 'bill' : 'bills'} auto-updated from Ledger — review
						below
					</strong>
					<div style="font-size: 12.5px; opacity: 0.9; margin-top: 2px;">
						Accept the new price with <strong>OK</strong> or restore the previous amount with
						<strong>Revert</strong>.
					</div>
				</div>
			</div>
		{/if}

		<!-- Section A: Monthly Recurring Bills -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Monthly Recurring Bills</h3>
					<p class="card-subtitle">Fixed &amp; recurring monthly obligations</p>
				</div>
				<button type="button" class="btn btn-sm" onclick={() => openAddMainModal('bill')}>
					+ Add Bill
				</button>
			</div>

			{#if mainData.bills.length === 0}
				<div class="empty-state">No monthly recurring bills configured yet.</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Item</th>
								<th>Account</th>
								<th>Flexibility</th>
								<th class="right">Expected</th>
								<th>Ledger Link Health</th>
								<th class="right">Actions</th>
							</tr>
						</thead>
						<tbody>
							{#each mainData.bills as item (item.id)}
								<tr class:row-amber={item.link_health === 'price_changed'}>
									<td>
										<div class="row" style="gap: 6px;">
											<span style="font-weight: 600;">{item.name}</span>
											{#if item.group_all_matches}
												<span class="badge badge-sky">Grouped</span>
											{/if}
										</div>
										<div class="row" style="gap: 6px; margin-top: 2px;">
											<span class="badge">{kindLabel(item.item_kind)}</span>
											{#if item.due_day != null}
												<span class="dim num" style="font-size: 11.5px;">Due {item.due_day}</span>
											{/if}
											{#if item.is_autopay}
												<span class="dim" style="font-size: 11.5px;">· Autopay</span>
											{/if}
										</div>
									</td>
									<td>
										<span class="acct-pill">{item.account_name || item.account_label || 'Unassigned'}</span>
									</td>
									<td>
										<span
											class="badge"
											class:badge-violet={item.cut_flexibility === 'easy_to_cut'}
											class:badge-amber={item.cut_flexibility === 'sticky'}
										>
											{flexLabel(item.cut_flexibility)}
										</span>
									</td>
									<td class="right num" style="font-weight: 700; white-space: nowrap;">
										{fmtMoney(item.expected_amount)}
									</td>
									<td>
										{#if item.link_health === 'price_changed'}
											<div class="row" style="gap: 6px;">
												<span class="badge badge-amber num">
													{fmtMoney(item.previous_expected_amount ?? 0)} → {fmtMoney(item.expected_amount)}
												</span>
												<button
													type="button"
													class="btn btn-primary btn-xs"
													disabled={busyBillId === item.id}
													onclick={() => acknowledgePrice(item)}
												>
													OK
												</button>
												<button
													type="button"
													class="btn btn-xs"
													disabled={busyBillId === item.id}
													onclick={() => revertPrice(item)}
												>
													Revert
												</button>
											</div>
										{:else if item.link_health === 'linked_seen'}
											<span class="link-seen">
												<span class="status-dot green"></span>
												<span class="num">
													Seen {fmtDate(item.last_seen_tx_date || item.last_seen_at)}
												</span>
											</span>
										{:else}
											<button
												type="button"
												class="btn btn-xs link-cta"
												onclick={() => openMainLinkModal(item)}
											>
												Link to Ledger
											</button>
										{/if}
									</td>
									<td class="right" style="white-space: nowrap;">
										{#if item.link_health !== 'unlinked'}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												title="Link ledger transactions"
												onclick={() => openMainLinkModal(item)}
											>
												Link
											</button>
										{/if}
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => openEditMainModal(item)}
										>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs neg"
											disabled={busyBillId === item.id}
											onclick={() => deleteMainItem(item)}
										>
											Del
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>

		<!-- Section B: Variable Buckets -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Variable Buckets</h3>
					<p class="card-subtitle">Monthly spending envelopes tracked automatically from Ledger categories</p>
				</div>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => openAddMainModal('variable_bucket')}
				>
					+ Add Bucket
				</button>
			</div>

			{#if mainData.variable_buckets.length === 0}
				<div class="empty-state">No variable buckets configured yet.</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Bucket</th>
								<th>Category / Account</th>
								<th>Flexibility</th>
								<th class="right">Monthly Target</th>
								<th>Ledger Link Health</th>
								<th class="right">Actions</th>
							</tr>
						</thead>
						<tbody>
							{#each mainData.variable_buckets as item (item.id)}
								<tr>
									<td>
										<div class="row" style="gap: 6px;">
											<span style="font-weight: 600;">{item.name}</span>
											{#if item.group_all_matches}
												<span class="badge badge-sky">Grouped</span>
											{/if}
										</div>
										<span class="badge badge-sky">Variable Bucket</span>
									</td>
									<td>
										<div class="row" style="gap: 6px;">
											{#if item.category_name}
												<span class="badge">{item.category_name}</span>
											{/if}
											<span class="acct-pill">
												{item.account_name || item.account_label || 'Unassigned'}
											</span>
										</div>
									</td>
									<td>
										<span
											class="badge"
											class:badge-violet={item.cut_flexibility === 'easy_to_cut'}
											class:badge-amber={item.cut_flexibility === 'sticky'}
										>
											{flexLabel(item.cut_flexibility)}
										</span>
									</td>
									<td class="right num" style="font-weight: 700;">
										{fmtMoney(item.expected_amount)}
									</td>
									<td>
										{#if item.category_id != null}
											<span class="link-seen">
												<span class="status-dot green"></span>
												Category linked
											</span>
										{:else if item.link_health === 'linked_seen'}
											<span class="link-seen">
												<span class="status-dot green"></span>
												Seen {fmtDate(item.last_seen_tx_date || item.last_seen_at)}
											</span>
										{:else}
											<button
												type="button"
												class="btn btn-xs link-cta"
												onclick={() => openMainLinkModal(item)}
											>
												Link to Ledger
											</button>
										{/if}
									</td>
									<td class="right" style="white-space: nowrap;">
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => openEditMainModal(item)}
										>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs neg"
											disabled={busyBillId === item.id}
											onclick={() => deleteMainItem(item)}
										>
											Del
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>

		<!-- Section B2: Progressive Budget Templates -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Progressive Budget Items</h3>
					<p class="card-subtitle">
						Multi-payment monthly budgets cloned into each month with multi-tx linking &amp; remaining overrides
					</p>
				</div>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => openAddMainModal('progressive')}
				>
					+ Add Progressive Item
				</button>
			</div>

			{#if !mainData.progressive_items || mainData.progressive_items.length === 0}
				<div class="empty-state">No recurring progressive items configured yet.</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Name</th>
								<th>Funding Account</th>
								<th>Flexibility</th>
								<th class="right">Monthly Target</th>
								<th class="right">Actions</th>
							</tr>
						</thead>
						<tbody>
							{#each mainData.progressive_items as item (item.id)}
								<tr>
									<td>
										<strong>{item.name}</strong>
										{#if item.notes}
											<div class="dim" style="font-size: 11.5px;">{item.notes}</div>
										{/if}
									</td>
									<td>{item.funding_account_name || item.account_name || 'Primary Checking'}</td>
									<td><span class="badge">{flexLabel(item.cut_flexibility)}</span></td>
									<td class="right num"><strong>{fmtMoney(item.expected_amount)}</strong></td>
									<td class="right" style="white-space: nowrap;">
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => openEditMainModal(item)}
										>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs neg"
											disabled={busyBillId === item.id}
											onclick={() => deleteMainItem(item)}
										>
											Del
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>

		<!-- Section C: Annual / Sinking Funds -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Annual &amp; Sinking Funds</h3>
					<p class="card-subtitle">Non-monthly bills prorated into your monthly cashflow</p>
				</div>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => openAddMainModal('sinking_fund')}
				>
					+ Add Sinking Fund
				</button>
			</div>

			{#if mainData.sinking_funds.length === 0}
				<div class="empty-state">No annual or sinking fund items yet.</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Item</th>
								<th>Account</th>
								<th>Flexibility</th>
								<th class="right">Amount</th>
								<th class="right">Monthly (/12)</th>
								<th>Ledger Link Health</th>
								<th class="right">Actions</th>
							</tr>
						</thead>
						<tbody>
							{#each mainData.sinking_funds as item (item.id)}
								<tr class:row-amber={item.link_health === 'price_changed'}>
									<td>
										<div class="row" style="gap: 6px;">
											<span style="font-weight: 600;">{item.name}</span>
											{#if item.group_all_matches}
												<span class="badge badge-sky">Grouped</span>
											{/if}
										</div>
										<div class="row" style="gap: 6px; margin-top: 2px;">
											<span class="badge">Sinking Fund</span>
											<span class="dim" style="font-size: 11.5px;">{cadenceLabel(item.cadence)}</span>
										</div>
									</td>
									<td>
										<span class="acct-pill">{item.account_name || item.account_label || 'Unassigned'}</span>
									</td>
									<td>
										<span
											class="badge"
											class:badge-violet={item.cut_flexibility === 'easy_to_cut'}
											class:badge-amber={item.cut_flexibility === 'sticky'}
										>
											{flexLabel(item.cut_flexibility)}
										</span>
									</td>
									<td class="right num">{fmtMoney(item.expected_amount)}</td>
									<td class="right num" style="font-weight: 700;">
										{fmtMoney(item.monthly_prorated ?? item.monthly_equivalent)}
									</td>
									<td>
										{#if item.link_health === 'price_changed'}
											<div class="row" style="gap: 6px;">
												<span class="badge badge-amber num">
													{fmtMoney(item.previous_expected_amount ?? 0)} → {fmtMoney(item.expected_amount)}
												</span>
												<button
													type="button"
													class="btn btn-primary btn-xs"
													disabled={busyBillId === item.id}
													onclick={() => acknowledgePrice(item)}
												>
													OK
												</button>
												<button
													type="button"
													class="btn btn-xs"
													disabled={busyBillId === item.id}
													onclick={() => revertPrice(item)}
												>
													Revert
												</button>
											</div>
										{:else if item.link_health === 'linked_seen'}
											<span class="link-seen">
												<span class="status-dot green"></span>
												<span class="num">
													Seen {fmtDate(item.last_seen_tx_date || item.last_seen_at)}
												</span>
											</span>
										{:else}
											<button
												type="button"
												class="btn btn-xs link-cta"
												onclick={() => openMainLinkModal(item)}
											>
												Link to Ledger
											</button>
										{/if}
									</td>
									<td class="right" style="white-space: nowrap;">
										{#if item.link_health !== 'unlinked'}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												title="Link ledger transactions"
												onclick={() => openMainLinkModal(item)}
											>
												Link
											</button>
										{/if}
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => openEditMainModal(item)}
										>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs neg"
											disabled={busyBillId === item.id}
											onclick={() => deleteMainItem(item)}
										>
											Del
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>

		<!-- Section D: Expected Paychecks -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Expected Paychecks</h3>
					<p class="card-subtitle">
						Monthly Net Income: <strong class="num pos">{fmtMoney(mainData.totals.monthly_net_income)}</strong>
						· Annual Bonuses: <strong class="num">{fmtMoney(mainData.totals.annual_bonuses, true)}</strong>
					</p>
				</div>
				<div class="row">
					<button
						type="button"
						class="btn btn-primary btn-sm"
						onclick={() => appState.openIntake('paystub')}
					>
						+ Import Paystub
					</button>
					<a class="btn btn-sm" href="/income-taxes">Manage Income →</a>
				</div>
			</div>

			{#if mainData.income_sources.length === 0}
				<div class="empty-state">
					No expected paychecks configured yet. Upload a paystub or add income sources in
					<a href="/income-taxes">Income &amp; Taxes</a>.
				</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Earner &amp; Source</th>
								<th>Cadence</th>
								<th class="right">Net / Paycheck</th>
								<th class="right">Monthly Net</th>
								<th class="right">Annual Bonus</th>
							</tr>
						</thead>
						<tbody>
							{#each mainData.income_sources as inc (inc.id)}
								<tr>
									<td>
										<div style="font-weight: 600;">{inc.earner_name} — {inc.source_name}</div>
										{#if inc.is_first_of_month}
											<span class="badge badge-green">Counts toward 1st Paychecks</span>
										{/if}
									</td>
									<td class="muted">{payCadenceLabel(inc.pay_cadence)}</td>
									<td class="right num">{fmtMoney(inc.net_per_paycheck)}</td>
									<td class="right num pos" style="font-weight: 700;">
										{fmtMoney(inc.monthly_net)}
									</td>
									<td class="right num">{fmtMoney(inc.annual_bonus, true)}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</section>
	{/if}

<!-- =========================================================================
     DYNAMIC TABS 3+: NAMED ALTERNATE BUDGETS
     ========================================================================= -->
{:else if activeAltId != null}
	{#if altError}
		<div class="banner banner-red">
			<span>{altError}</span>
			<button type="button" class="btn btn-xs" onclick={() => loadAlternateDetail(activeAltId)}>
				Retry
			</button>
		</div>
	{/if}

	{#if altLoading && !altDetail}
		<div class="card">
			<p class="muted" style="margin: 0;">Loading alternate budget…</p>
		</div>
	{:else if altDetail}
		<!-- Alternate Top Bar -->
		<section class="card card-compact">
			<div class="alt-header-grid">
				<div class="alt-title-inputs">
					<input
						type="text"
						class="alt-name-input"
						aria-label="Alternate budget title"
						bind:value={altNameDraft}
						onblur={saveAltMetadata}
					/>
					<input
						type="text"
						class="alt-desc-input"
						aria-label="Alternate budget description"
						placeholder="Add a short scenario note (e.g. Moving to Utah, new mortgage, single income…)"
						bind:value={altDescDraft}
						onblur={saveAltMetadata}
					/>
				</div>
				<div class="row" style="justify-content: flex-end;">
					<button
						type="button"
						class="btn btn-primary btn-sm"
						onclick={() => (showPromoteModal = true)}
					>
						Promote to Main Budget
					</button>
					<button
						type="button"
						class="btn btn-sm"
						onclick={() =>
							openNewAlternateModal(
								'alternate',
								altDetail?.alternate.id ?? null,
								`${altDetail?.alternate.name ?? 'Scenario'} Copy`
							)}
					>
						Duplicate
					</button>
					<button type="button" class="btn btn-danger btn-sm" onclick={deleteAlternateTab}>
						Delete Tab
					</button>
				</div>
			</div>
		</section>

		<!-- Live Diff vs. Main Budget Strip (4 Cards) -->
		<section class="grid-kpi" aria-label="Live Comparison vs Main Budget">
			<div class="kpi-tile">
				<span class="kpi-label">Monthly Outgoing</span>
				<span class="kpi-value num">{fmtMoney(altDetail.comparison.alt_monthly_outgoing)}</span>
				<div class="kpi-meta num">
					<span>Main {fmtMoney(altDetail.comparison.main_monthly_outgoing)}</span>
					<span
						class:pos={altDetail.comparison.outgoing_delta <= 0}
						class:neg={altDetail.comparison.outgoing_delta > 0}
					>
						{fmtSignedMoney(altDetail.comparison.outgoing_delta)}
					</span>
				</div>
			</div>

			<div class="kpi-tile">
				<span class="kpi-label">Monthly Net Income</span>
				<div class="row" style="gap: 6px; flex-wrap: nowrap;">
					<div style="flex: 1; min-width: 0;">
						<MoneyInput
							bind:value={altIncomeDraft}
							ariaLabel="Alternate monthly net income"
						/>
					</div>
					<button
						type="button"
						class="btn btn-xs"
						disabled={savingAltMeta}
						onclick={saveAltMetadata}
					>
						Save
					</button>
				</div>
				<div class="kpi-meta num">
					<span>Main {fmtMoney(altDetail.comparison.main_monthly_income)}</span>
					<span
						class:pos={altDetail.comparison.income_delta >= 0}
						class:neg={altDetail.comparison.income_delta < 0}
					>
						{fmtSignedMoney(altDetail.comparison.income_delta)}
					</span>
				</div>
			</div>

			<div class="kpi-tile accent">
				<span class="kpi-label">Monthly Surplus</span>
				<span
					class="kpi-value num"
					class:pos={altDetail.comparison.alt_monthly_surplus >= 0}
					class:neg={altDetail.comparison.alt_monthly_surplus < 0}
				>
					{fmtSignedMoney(altDetail.comparison.alt_monthly_surplus)}
				</span>
				<div class="kpi-meta num">
					<span>Main {fmtSignedMoney(altDetail.comparison.main_monthly_surplus)}</span>
					<span
						class:pos={altDetail.comparison.surplus_delta >= 0}
						class:neg={altDetail.comparison.surplus_delta < 0}
					>
						{fmtSignedMoney(altDetail.comparison.surplus_delta)}/mo
					</span>
				</div>
			</div>

			<div class="kpi-tile">
				<span class="kpi-label">Annual Savings Impact</span>
				<span
					class="kpi-value num"
					class:pos={altDetail.comparison.annual_surplus_delta >= 0}
					class:neg={altDetail.comparison.annual_surplus_delta < 0}
				>
					{fmtSignedMoney(altDetail.comparison.annual_surplus_delta)}
				</span>
				<div class="kpi-meta">
					<span>vs. Main Budget / year</span>
					{#if altDetail.alternate.promoted_at}
						<span class="badge badge-green">Promoted</span>
					{/if}
				</div>
			</div>
		</section>

		<!-- Editable Alternate Items List -->
		<section class="card">
			<div class="card-header">
				<div>
					<h3 class="card-title">Scenario Line Items</h3>
					<p class="card-subtitle">
						Toggle items on/off to stress-test cashflow, or edit amounts inline
					</p>
				</div>
				<button type="button" class="btn btn-primary btn-sm" onclick={openAddAltItemModal}>
					+ Add Item
				</button>
			</div>

			{#if altDetail.items.length === 0}
				<div class="empty-state">
					No items in this alternate budget yet. Click <strong>+ Add Item</strong> to begin.
				</div>
			{:else}
				<div class="alt-items-list">
					{#each altDetail.items as item (item.id)}
						<div class="alt-item-row" class:disabled-row={!item.is_enabled}>
							<label class="bill-check-wrap" aria-label="Include {item.name} in scenario">
								<input
									type="checkbox"
									checked={item.is_enabled}
									onchange={() => toggleAltItemEnabled(item)}
								/>
							</label>

							<div class="alt-item-info">
								<div class="row" style="gap: 6px;">
									<strong class:strike={!item.is_enabled}>{item.name}</strong>
									<span class="badge">{kindLabel(item.item_kind)}</span>
									{#if item.cadence !== 'monthly'}
										<span class="badge badge-sky">{cadenceLabel(item.cadence)}</span>
									{/if}
									<span
										class="badge"
										class:badge-violet={item.cut_flexibility === 'easy_to_cut'}
										class:badge-amber={item.cut_flexibility === 'sticky'}
									>
										{flexLabel(item.cut_flexibility)}
									</span>
								</div>
								<div class="dim" style="font-size: 12px; margin-top: 2px;">
									{#if item.account_label}
										<span>{item.account_label}</span>
									{/if}
									{#if item.cadence !== 'monthly'}
										<span> · Monthly eq: {fmtMoney(item.monthly_equivalent)}</span>
									{/if}
									{#if item.notes}
										<span> · {item.notes}</span>
									{/if}
								</div>
							</div>

							<div class="alt-item-controls">
								<div style="width: 128px;">
									<MoneyInput
										bind:value={altItemDrafts[item.id]}
										disabled={!item.is_enabled || savingAltItemId === item.id}
										ariaLabel="Amount for {item.name}"
									/>
								</div>
								{#if altItemDrafts[item.id] !== undefined && Number(altItemDrafts[item.id]) !== Number(item.expected_amount)}
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={savingAltItemId === item.id}
										onclick={() => saveAltItemAmount(item)}
									>
										Save
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-ghost btn-xs neg"
									onclick={() => deleteAltItem(item)}
								>
									Del
								</button>
							</div>
						</div>
					{/each}
				</div>
			{/if}
		</section>
	{/if}
{/if}

<!-- =========================================================================
     MODALS
     ========================================================================= -->

<!-- Modal 1: Add / Edit Monthly Line (One-Off or Edit) -->
{#if showLineModal}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) showLineModal = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') showLineModal = false;
		}}
	>
		<form class="modal" onsubmit={saveMonthLine}>
			<div class="modal-header">
				<h3 class="modal-title">
					{editingLineId != null ? 'Edit Monthly Line' : `Add One-Off Line (${monthLabel(appState.month)})`}
				</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showLineModal = false)}>
					×
				</button>
			</div>

			<div class="field">
				<label for="line-name">Name</label>
				<input
					id="line-name"
					type="text"
					required
					placeholder="e.g. Car Registration, Plumber, Birthday Dinner"
					bind:value={lineName}
				/>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="line-kind">Type</label>
					<select id="line-kind" bind:value={lineKind}>
						<option value="bill">Bill / Expense</option>
						<option value="progressive">Progressive (Multi-Payment)</option>
						<option value="variable_bucket">Variable Bucket</option>
						<option value="sinking_fund">Sinking Fund</option>
					</select>
				</div>
				<div class="field">
					<label for="line-flex">Cut Flexibility</label>
					<select id="line-flex" bind:value={lineFlex}>
						<option value="essential">Essential</option>
						<option value="sticky">Sticky</option>
						<option value="easy_to_cut">Easy to Cut</option>
					</select>
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="line-expected">Expected Amount</label>
					<MoneyInput id="line-expected" bind:value={lineExpected} />
				</div>
				<div class="field">
					<label for="line-due">Due Day (1–31)</label>
					<input id="line-due" type="number" min="1" max="31" placeholder="Optional" bind:value={lineDueDay} />
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="line-funding-acct">Funding Account</label>
					<select id="line-funding-acct" bind:value={lineFundingAccountId}>
						<option value="">Default (Primary Checking)</option>
						{#each accounts as a (a.id)}
							<option value={String(a.id)}>
								{a.name} ({a.account_type === 'credit_card' ? 'Credit Card' : a.account_type})
							</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<div class="row-between" style="gap: 6px;">
						<label for="line-cat">Category</label>
						<CategoryQuickAdd
							{categories}
							compact={true}
							onCreated={(cat) => {
								handleCategoryCreated(cat);
								lineCategoryId = String(cat.id);
							}}
						/>
					</div>
					<select id="line-cat" bind:value={lineCategoryId}>
						<option value="">None</option>
						{#each categories as c (c.id)}
							<option value={String(c.id)}>{c.name}</option>
						{/each}
					</select>
				</div>
			</div>

			{#if lineKind === 'progressive' || lineKind === 'variable_bucket'}
				<div class="form-row">
					<div class="field">
						<label for="line-manual-paid">Manual Paid Amount</label>
						<MoneyInput id="line-manual-paid" bind:value={lineManualPaid} />
					</div>
					<div class="field">
						<label class="checkbox-row" style="margin-bottom: 4px;">
							<input type="checkbox" bind:checked={lineUseEstRemaining} />
							<span>Override Est. Remaining (This Month)</span>
						</label>
						{#if lineUseEstRemaining}
							<MoneyInput id="line-est-rem" bind:value={lineEstRemaining} />
						{/if}
					</div>
				</div>
			{/if}

			<div class="row" style="gap: 16px;">
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={lineIsPaid} />
					<span>Already Paid</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={lineUseActual} />
					<span>Record Actual Amount</span>
				</label>
			</div>

			{#if lineUseActual}
				<div class="field">
					<label for="line-actual">Actual Amount Paid</label>
					<MoneyInput id="line-actual" bind:value={lineActual} />
				</div>
			{/if}

			<div class="field">
				<label for="line-notes">Notes</label>
				<input id="line-notes" type="text" placeholder="Optional note" bind:value={lineNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showLineModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingLine}>
					{savingLine ? 'Saving…' : 'Save Line'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Modal 2: Add / Edit Main Budget Item -->
{#if showMainModal}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) showMainModal = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') showMainModal = false;
		}}
	>
		<form class="modal" onsubmit={saveMainItem}>
			<div class="modal-header">
				<h3 class="modal-title">
					{editingBillId != null ? 'Edit Main Budget Item' : 'Add Main Budget Item'}
				</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showMainModal = false)}>
					×
				</button>
			</div>

			<div class="field">
				<label for="bill-name">Name</label>
				<input
					id="bill-name"
					type="text"
					required
					placeholder="e.g. Mortgage, Food & Going Out, Auto Insurance"
					bind:value={billName}
				/>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="bill-kind">Kind</label>
					<select id="bill-kind" bind:value={billKind}>
						<option value="bill">Bill</option>
						<option value="progressive">Progressive (Multi-Payment)</option>
						<option value="variable_bucket">Variable Bucket</option>
						<option value="sinking_fund">Sinking Fund</option>
					</select>
				</div>
				<div class="field">
					<label for="bill-cadence">Cadence</label>
					<select id="bill-cadence" bind:value={billCadence}>
						<option value="monthly">Monthly</option>
						<option value="annual">Annual</option>
						<option value="semi_annual">Semi-Annual</option>
						<option value="quarterly">Quarterly</option>
						<option value="weekly">Weekly</option>
					</select>
				</div>
				<div class="field">
					<label for="bill-flex">Cut Flexibility</label>
					<select id="bill-flex" bind:value={billFlex}>
						<option value="essential">Essential</option>
						<option value="sticky">Sticky</option>
						<option value="easy_to_cut">Easy to Cut</option>
					</select>
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="bill-amt">Expected Amount</label>
					<MoneyInput id="bill-amt" bind:value={billExpected} />
				</div>
				<div class="field">
					<label for="bill-due">Due Day (1–31)</label>
					<input id="bill-due" type="number" min="1" max="31" placeholder="Optional" bind:value={billDueDay} />
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="bill-funding-acct">Funding Account</label>
					<select id="bill-funding-acct" bind:value={billFundingAccountId}>
						<option value="">Default (Primary Checking)</option>
						{#each accounts as a (a.id)}
							<option value={String(a.id)}>
								{a.name} ({a.account_type === 'credit_card' ? 'Credit Card' : a.account_type})
							</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<div class="row-between" style="gap: 6px;">
						<label for="bill-cat">Category</label>
						<CategoryQuickAdd
							{categories}
							compact={true}
							onCreated={(cat) => {
								handleCategoryCreated(cat);
								billCategoryId = String(cat.id);
							}}
						/>
					</div>
					<select id="bill-cat" bind:value={billCategoryId}>
						<option value="">None</option>
						{#each categories as c (c.id)}
							<option value={String(c.id)}>{c.name}</option>
						{/each}
					</select>
				</div>
			</div>

			<div class="field">
				<label for="bill-pattern">Ledger Match Pattern</label>
				<input
					id="bill-pattern"
					type="text"
					placeholder="Merchant substring to auto-match synced transactions"
					bind:value={billMatchPattern}
				/>
			</div>

			<div class="row" style="gap: 16px;">
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={billIsAutopay} />
					<span>Autopay</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={billIsVariable} />
					<span>Variable amount</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={billGroupAllMatches} />
					<span>Group all matching transactions each month</span>
				</label>
			</div>

			<div class="field">
				<label for="bill-notes">Notes</label>
				<input id="bill-notes" type="text" placeholder="Optional notes" bind:value={billNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showMainModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingBill}>
					{savingBill ? 'Saving…' : editingBillId != null ? 'Save Changes' : 'Add Item'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Modal 3: Multi-Transaction Link to Ledger (This Month & Main Budget) -->
{#if linkModalTarget}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Link transactions to {linkTargetName}"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) linkModalTarget = null;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') linkModalTarget = null;
		}}
	>
		<div class="modal modal-lg">
			<div class="modal-header">
				<div>
					<h3 class="modal-title">Link Transactions · &ldquo;{linkTargetName}&rdquo;</h3>
					<p class="card-subtitle">
						Select one or more transactions for {monthLabel(appState.month)} — combined total updates
						actual amount automatically
					</p>
				</div>
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					onclick={() => (linkModalTarget = null)}
				>
					×
				</button>
			</div>

			<!-- Search & Range Filters -->
			<form
				class="link-filter-box"
				onsubmit={(e) => {
					e.preventDefault();
					void searchLinkTransactions(false);
				}}
			>
				<div class="row" style="gap: 8px;">
					<input
						type="search"
						style="flex: 1; min-width: 180px;"
						placeholder="Search entire ledger: merchant, description, amount, category, account, or date…"
						bind:value={linkSearch}
						oninput={scheduleLinkSearch}
					/>
					<select
						aria-label="Filter by account"
						style="width: auto; min-width: 170px; max-width: 240px;"
						bind:value={linkAccountId}
						onchange={() => void searchLinkTransactions(false)}
					>
						<option value="">All Accounts</option>
						{#each accounts as a (a.id)}
							<option value={String(a.id)}>{a.code} — {a.name}</option>
						{/each}
					</select>
					<button type="submit" class="btn btn-primary btn-sm" disabled={linkLoading}>
						{linkLoading ? 'Searching…' : 'Search'}
					</button>
					{#if linkSearch || linkDateFrom || linkDateTo || linkMinAmount || linkMaxAmount || linkAccountId || linkCashflowOnly}
						<button type="button" class="btn btn-ghost btn-sm" onclick={clearLinkFilters}>
							Reset
						</button>
					{/if}
				</div>

				<div class="link-range-grid">
					<div class="field">
						<label for="link-date-from">Date From</label>
						<input
							id="link-date-from"
							type="date"
							bind:value={linkDateFrom}
							onchange={() => void searchLinkTransactions(false)}
						/>
					</div>
					<div class="field">
						<label for="link-date-to">Date To</label>
						<input
							id="link-date-to"
							type="date"
							bind:value={linkDateTo}
							onchange={() => void searchLinkTransactions(false)}
						/>
					</div>
					<div class="field">
						<label for="link-min-amt">Min $</label>
						<input
							id="link-min-amt"
							type="number"
							step="0.01"
							min="0"
							placeholder="0.00"
							bind:value={linkMinAmount}
						/>
					</div>
					<div class="field">
						<label for="link-max-amt">Max $</label>
						<input
							id="link-max-amt"
							type="number"
							step="0.01"
							min="0"
							placeholder="Any"
							bind:value={linkMaxAmount}
						/>
					</div>
				</div>

				<div class="row-between" style="gap: 8px; margin-top: 2px;">
					<label class="checkbox-row" style="font-size: 12.5px;">
						<input
							type="checkbox"
							bind:checked={linkCashflowOnly}
							onchange={() => void searchLinkTransactions(false)}
						/>
						<span>Cashflow accounts only</span>
					</label>
					<span class="dim num" style="font-size: 11.5px;">
						Showing {linkTxs.length} of {linkTotal} in ledger
					</span>
				</div>
			</form>

			<!-- Live Selection Summary Bar -->
			<div class="link-summary-bar">
				<span class="num">
					Selected: <strong>{linkSelectedCount}</strong>
					{linkSelectedCount === 1 ? 'transaction' : 'transactions'} · Combined Total:
					<strong class="pos">{fmtMoney(linkSelectedTotal)}</strong>
				</span>
				{#if linkSelectedCount > 0}
					<button
						type="button"
						class="btn btn-ghost btn-xs"
						onclick={() => {
							linkSelectedIds = [];
							linkSelectedMap = {};
						}}
					>
						Clear selection
					</button>
				{/if}
			</div>

			<!-- Multi-Select Scrollable Entire-Ledger Results (with Smart Suggestions at Top) -->
			<div class="link-tx-list" onscroll={handleLinkListScroll}>
				{#if !linkSearch.trim() && linkSuggestions.length > 0}
					<div class="link-section-label">Smart Suggested Matches</div>
					{#each linkSuggestions as tx (`sug-${tx.id}`)}
						{@const isSelected = linkSelectedIds.includes(tx.id)}
						{@const isNonCashflow = tx.is_cashflow_account === false}
						<label class="link-tx-row suggested-row" class:selected={isSelected}>
							<input
								type="checkbox"
								class="link-tx-check"
								checked={isSelected}
								onchange={() => toggleLinkTxSelection(tx)}
							/>
							<div style="min-width: 0; flex: 1;">
								<div class="row" style="gap: 6px;">
									<span style="font-weight: 600;">{tx.merchant_name || tx.description}</span>
									<span class="badge badge-green">Suggested</span>
								</div>
								<div class="dim" style="font-size: 12px;">
									<span class="num">{fmtDate(tx.posted_date)}</span>
									{#if tx.account_code || tx.account_name}
										· {tx.account_code || tx.account_name}
									{/if}
									{#if tx.category_name}
										· {tx.category_name}
									{/if}
								</div>
							</div>
							<strong
								class="num"
								class:dim={isNonCashflow}
								class:pos={!isNonCashflow && Number(tx.amount) > 0}
								class:neg={!isNonCashflow && Number(tx.amount) < 0}
								style="white-space: nowrap; flex-shrink: 0;"
							>
								{fmtSignedMoney(tx.amount)}
							</strong>
						</label>
					{/each}
					<div class="link-section-label" style="margin-top: 6px;">
						All Ledger Transactions ({linkTotal})
					</div>
				{/if}

				{#if linkLoading}
					<p class="muted" style="margin: 10px 0;">Loading ledger transactions…</p>
				{:else if linkTxs.length === 0}
					<div class="empty-state" style="padding: 18px;">
						No matching transactions found across the ledger. Try adjusting your search or filters.
					</div>
				{:else}
					{#each linkTxs as tx (tx.id)}
						{@const isSelected = linkSelectedIds.includes(tx.id)}
						{@const isNonCashflow = tx.is_cashflow_account === false}
						<label class="link-tx-row" class:selected={isSelected}>
							<input
								type="checkbox"
								class="link-tx-check"
								checked={isSelected}
								onchange={() => toggleLinkTxSelection(tx)}
							/>
							<div style="min-width: 0; flex: 1;">
								<div class="row" style="gap: 6px;">
									<span style="font-weight: 600;">{tx.merchant_name || tx.description}</span>
									{#if isNonCashflow}
										<span class="badge">Non-Cashflow</span>
									{/if}
									{#if tx.is_reimbursement}
										<span class="badge badge-sky">Reimbursable</span>
									{/if}
									{#if tx.is_transfer}
										<span class="badge badge-violet">Transfer</span>
									{/if}
								</div>
								<div class="dim" style="font-size: 12px;">
									<span class="num">{fmtDate(tx.posted_date)}</span>
									{#if tx.account_code || tx.account_name}
										· {tx.account_code || tx.account_name}
									{/if}
									{#if tx.category_name}
										· {tx.category_name}
									{/if}
									{#if tx.description && tx.description !== tx.merchant_name}
										· {tx.description}
									{/if}
								</div>
							</div>
							<strong
								class="num"
								class:dim={isNonCashflow}
								class:pos={!isNonCashflow && Number(tx.amount) > 0}
								class:neg={!isNonCashflow && Number(tx.amount) < 0}
								style="white-space: nowrap; flex-shrink: 0;"
							>
								{fmtSignedMoney(tx.amount)}
							</strong>
						</label>
					{/each}

					{#if linkHasMore}
						<div style="padding: 10px 4px; text-align: center;">
							<button
								type="button"
								class="btn btn-sm"
								disabled={linkLoadingMore}
								onclick={() => void searchLinkTransactions(true)}
							>
								{linkLoadingMore
									? 'Loading more…'
									: `Load More (${Math.max(0, linkTotal - linkTxs.length)} more in ledger)`}
							</button>
						</div>
					{/if}
				{/if}
			</div>

			<!-- Remember Pattern & Auto-Group Controls -->
			{#if linkTargetHasRecurringBill}
				<div class="link-pattern-box">
					<div class="field">
						<label for="link-merchant-pattern">Remember Merchant Pattern</label>
						<input
							id="link-merchant-pattern"
							type="text"
							placeholder="e.g. SAMPLE UTILITY, AUTO LOAN, RENT"
							bind:value={linkPattern}
							oninput={() => (linkPatternDirty = true)}
						/>
					</div>
					<div class="row" style="gap: 16px; margin-top: 8px;">
						<label class="checkbox-row" style="font-size: 12.5px;">
							<input type="checkbox" bind:checked={linkUpdatePattern} />
							<span>Update pattern for future months</span>
						</label>
						<label class="checkbox-row" style="font-size: 12.5px;">
							<input
								type="checkbox"
								bind:checked={linkGroupAll}
								onchange={() => (linkGroupAllDirty = true)}
							/>
							<span>Auto-group all matching charges each month</span>
						</label>
					</div>
				</div>
			{/if}

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (linkModalTarget = null)}>Cancel</button>
				<button
					type="button"
					class="btn btn-primary"
					disabled={savingLink ||
						(linkModalTarget.kind === 'main' && linkSelectedCount === 0) ||
						(linkModalTarget.kind === 'line' &&
							linkSelectedCount === 0 &&
							(linkModalTarget.line.linked_count ?? 0) === 0)}
					onclick={submitLinkTransactions}
				>
					{#if savingLink}
						Saving…
					{:else if linkSelectedCount === 0}
						Clear Linked Transactions
					{:else}
						Link {linkSelectedCount}
						{linkSelectedCount === 1 ? 'Transaction' : 'Transactions'} ({fmtMoney(linkSelectedTotal)})
					{/if}
				</button>
			</div>
		</div>
	</div>
{/if}

<!-- Modal 4: Create New Alternate Budget Tab -->
{#if showNewAltModal}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) showNewAltModal = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') showNewAltModal = false;
		}}
	>
		<form class="modal" onsubmit={createAlternate}>
			<div class="modal-header">
				<h3 class="modal-title">New Alternate Budget Tab</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showNewAltModal = false)}>
					×
				</button>
			</div>

			<div class="field">
				<label for="alt-name">Tab Name</label>
				<input
					id="alt-name"
					type="text"
					required
					placeholder="e.g. Utah Move 2027, Lean Cut Mode, New Car Plan"
					bind:value={newAltName}
				/>
			</div>

			<div class="field">
				<label for="alt-desc">Description</label>
				<input
					id="alt-desc"
					type="text"
					placeholder="Optional scenario notes"
					bind:value={newAltDesc}
				/>
			</div>

			<div class="field">
				<label for="alt-source">Clone Starting Items From</label>
				<select id="alt-source" bind:value={newAltSource}>
					<option value="main">Main Budget Template</option>
					<option value="month">Monthly Sheet ({monthLabel(newAltSourceMonth)})</option>
					{#if alternates.length > 0}
						<option value="alternate">Existing Alternate Tab</option>
					{/if}
				</select>
			</div>

			{#if newAltSource === 'alternate' && alternates.length > 0}
				<div class="field">
					<label for="alt-src-id">Source Alternate Tab</label>
					<select
						id="alt-src-id"
						value={newAltSourceAltId ? String(newAltSourceAltId) : String(alternates[0].id)}
						onchange={(e) => (newAltSourceAltId = Number((e.currentTarget as HTMLSelectElement).value))}
					>
						{#each alternates as a (a.id)}
							<option value={String(a.id)}>{a.name}</option>
						{/each}
					</select>
				</div>
			{/if}

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showNewAltModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={creatingAlt}>
					{creatingAlt ? 'Creating…' : 'Create Alternate Tab'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Modal 5: Add Item to Alternate Budget -->
{#if showAltItemModal && altDetail}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) showAltItemModal = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') showAltItemModal = false;
		}}
	>
		<form class="modal" onsubmit={saveNewAltItem}>
			<div class="modal-header">
				<h3 class="modal-title">Add Item to {altDetail.alternate.name}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAltItemModal = false)}>
					×
				</button>
			</div>

			<div class="field">
				<label for="ai-name">Item Name</label>
				<input
					id="ai-name"
					type="text"
					required
					placeholder="e.g. New Mortgage, HOA Dues, Commute Gas"
					bind:value={altItemName}
				/>
			</div>

			<div class="form-row-3">
				<div class="field">
					<label for="ai-kind">Kind</label>
					<select id="ai-kind" bind:value={altItemKind}>
						<option value="bill">Bill</option>
						<option value="variable_bucket">Variable Bucket</option>
						<option value="sinking_fund">Sinking Fund</option>
					</select>
				</div>
				<div class="field">
					<label for="ai-cadence">Cadence</label>
					<select id="ai-cadence" bind:value={altItemCadence}>
						<option value="monthly">Monthly</option>
						<option value="annual">Annual</option>
						<option value="semi_annual">Semi-Annual</option>
						<option value="quarterly">Quarterly</option>
						<option value="weekly">Weekly</option>
					</select>
				</div>
				<div class="field">
					<label for="ai-flex">Flexibility</label>
					<select id="ai-flex" bind:value={altItemFlex}>
						<option value="essential">Essential</option>
						<option value="sticky">Sticky</option>
						<option value="easy_to_cut">Easy to Cut</option>
					</select>
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="ai-amt">Amount</label>
					<MoneyInput id="ai-amt" bind:value={altItemAmount} />
				</div>
				<div class="field">
					<label for="ai-due">Due Day (1–31)</label>
					<input id="ai-due" type="number" min="1" max="31" placeholder="Optional" bind:value={altItemDueDay} />
				</div>
			</div>

			<div class="form-row">
				<div class="field">
					<label for="ai-acct">Account Label</label>
					<input id="ai-acct" type="text" placeholder="Optional" bind:value={altItemAccount} />
				</div>
				<div class="field">
					<label for="ai-cat">Category</label>
					<select id="ai-cat" bind:value={altItemCategoryId}>
						<option value="">None</option>
						{#each categories as c (c.id)}
							<option value={String(c.id)}>{c.name}</option>
						{/each}
					</select>
				</div>
			</div>

			<div class="field">
				<label for="ai-notes">Notes</label>
				<input id="ai-notes" type="text" placeholder="Optional notes" bind:value={altItemNotes} />
			</div>

			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAltItemModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingNewAltItem}>
					{savingNewAltItem ? 'Adding…' : 'Add Item'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Modal 6: Promote Alternate to Main Budget Confirmation -->
{#if showPromoteModal && altDetail}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) showPromoteModal = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') showPromoteModal = false;
		}}
	>
		<div class="modal">
			<div class="modal-header">
				<h3 class="modal-title">Promote &ldquo;{altDetail.alternate.name}&rdquo; to Main Budget?</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showPromoteModal = false)}>
					×
				</button>
			</div>
			<p class="muted" style="margin: 0; font-size: 13.5px;">
				Your current Main Budget will be automatically archived as a dated backup snapshot before
				replacing active recurring bills, variable buckets, and sinking funds with the enabled items
				in <strong>{altDetail.alternate.name}</strong>.
			</p>
			<div class="banner banner-sky" style="font-size: 13px;">
				<span>
					New Monthly Outgoing: <strong class="num">{fmtMoney(altDetail.comparison.alt_monthly_outgoing)}</strong>
					({fmtSignedMoney(altDetail.comparison.outgoing_delta)} vs current Main)
				</span>
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showPromoteModal = false)}>Cancel</button>
				<button
					type="button"
					class="btn btn-primary"
					disabled={promotingAlt}
					onclick={confirmPromoteAlternate}
				>
					{promotingAlt ? 'Promoting…' : 'Backup & Promote'}
				</button>
			</div>
		</div>
	</div>
{/if}

{#if showCategoryManager}
	<CategoryManager
		asModal={true}
		onClose={() => (showCategoryManager = false)}
		onChanged={(active) => {
			categories = active;
		}}
	/>
{/if}

<style>
	/* Scrollable Tab Bar (mobile-friendly) */
	.budget-tabs-scroll {
		display: flex;
		align-items: center;
		gap: 6px;
		overflow-x: auto;
		-webkit-overflow-scrolling: touch;
		scrollbar-width: none;
		padding: 4px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 13px;
	}

	.budget-tabs-scroll::-webkit-scrollbar {
		display: none;
	}

	.budget-tab {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		padding: 8px 14px;
		border-radius: 9px;
		border: 1px solid transparent;
		background: transparent;
		color: var(--text-muted);
		font-family: var(--font-sans);
		font-size: 13.5px;
		font-weight: 600;
		white-space: nowrap;
		flex-shrink: 0;
		cursor: pointer;
		transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
	}

	.budget-tab:hover {
		color: var(--text);
		background: var(--surface-hover);
	}

	.budget-tab.active {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
		color: var(--emerald-bright);
	}

	.budget-tab-add {
		color: var(--sky);
		border: 1px dashed var(--sky-border);
	}

	.budget-tab-add:hover {
		background: var(--sky-bg);
		color: var(--sky);
	}

	.tab-dot {
		width: 7px;
		height: 7px;
		border-radius: 999px;
		display: inline-block;
	}

	.tab-dot.amber {
		background: var(--amber);
	}

	.tab-delta {
		font-size: 11.5px;
		font-weight: 700;
	}

	/* Top Action Bar */
	.month-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
	}

	.month-switcher {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		background: var(--surface);
		border: 1px solid var(--border-strong);
		border-radius: 11px;
		padding: 3px;
	}

	.month-nav-btn {
		width: 32px;
		height: 32px;
		border-radius: 8px;
		border: none;
		background: transparent;
		color: var(--text-muted);
		font-size: 18px;
		cursor: pointer;
		display: grid;
		place-items: center;
	}

	.month-nav-btn:hover {
		background: var(--surface-hover);
		color: var(--text);
	}

	.month-select {
		width: auto;
		min-width: 158px;
		border: none !important;
		background: transparent !important;
		color: var(--text);
		font-weight: 700;
		font-size: 14px;
		padding: 5px 8px;
		color-scheme: inherit;
		box-shadow: none !important;
	}

	.month-actions {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}

	/* Projected Surplus Hero Card */
	.surplus-hero {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--radius-lg);
		padding: 20px;
		box-shadow: var(--shadow);
		display: flex;
		flex-direction: column;
		gap: 16px;
	}

	.surplus-hero.positive {
		border-color: var(--emerald-border);
		background: linear-gradient(180deg, var(--emerald-bg), var(--surface) 58%);
	}

	.surplus-hero.negative {
		border-color: var(--red-border);
		background: linear-gradient(180deg, var(--red-bg), var(--surface) 58%);
	}

	.surplus-kicker {
		font-size: 12px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.06em;
		color: var(--text-muted);
	}

	.surplus-figure {
		font-size: clamp(32px, 6vw, 44px);
		font-weight: 800;
		letter-spacing: -0.03em;
		line-height: 1.08;
		margin-top: 4px;
	}

	.surplus-caption {
		margin: 6px 0 0;
		font-size: 12.5px;
		color: var(--text-muted);
		max-width: 68ch;
	}

	.surplus-breakdown {
		display: flex;
		flex-direction: column;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 4px 14px;
	}

	.breakdown-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 10px 0;
		border-bottom: 1px solid var(--border);
		flex-wrap: wrap;
	}

	.breakdown-row:last-child {
		border-bottom: none;
	}

	.breakdown-left {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}

	.breakdown-label {
		font-weight: 600;
		font-size: 13.5px;
		color: var(--text);
	}

	.breakdown-right {
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: 14.5px;
	}

	.inline-override {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
	}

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

	/* Preview Hero */
	.preview-hero {
		display: flex;
		flex-direction: column;
		gap: 14px;
	}

	.preview-stats {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
		gap: 10px;
	}

	.stat-pill {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
		padding: 10px 12px;
		display: flex;
		flex-direction: column;
		gap: 2px;
		font-size: 12px;
	}

	.stat-pill strong {
		font-size: 17px;
		color: var(--text);
	}

	.preview-list {
		display: flex;
		flex-direction: column;
		border-top: 1px solid var(--border);
	}

	.preview-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 9px 0;
		border-bottom: 1px solid var(--border);
	}

	/* Variable Buckets */
	.bucket-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(290px, 1fr));
		gap: 12px;
	}

	.bucket-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		overflow: hidden;
		transition: border-color 0.14s ease;
	}

	.bucket-card.expanded {
		border-color: var(--emerald-border);
	}

	.bucket-btn {
		width: 100%;
		background: transparent;
		border: none;
		color: inherit;
		font: inherit;
		text-align: left;
		padding: 13px 14px;
		cursor: pointer;
		display: block;
	}

	.bucket-btn:hover {
		background: var(--surface-hover);
	}

	.chevron {
		color: var(--text-dim);
		font-size: 16px;
		display: inline-block;
		transition: transform 0.15s ease;
	}

	.chevron.open {
		transform: rotate(90deg);
		color: var(--emerald-bright);
	}

	.bucket-drill {
		padding: 10px 14px 12px;
		background: var(--surface-solid);
		border-top: 1px solid var(--border);
	}

	.drill-list {
		display: flex;
		flex-direction: column;
	}

	.drill-row {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 0;
		border-bottom: 1px solid var(--border);
	}

	.drill-row:last-child {
		border-bottom: none;
	}

	.drill-merchant {
		font-weight: 600;
		font-size: 13px;
		word-break: break-word;
	}

	/* Bills Checklist */
	.bill-checklist {
		display: flex;
		flex-direction: column;
	}

	.bill-row {
		display: flex;
		align-items: center;
		gap: 12px;
		padding: 11px 8px;
		border-bottom: 1px solid var(--border);
		border-radius: 9px;
		transition: background 0.12s ease;
	}

	.bill-row:last-child {
		border-bottom: none;
	}

	.bill-row:hover {
		background: var(--surface-hover);
	}

	.bill-row.paid {
		opacity: 0.72;
	}

	.bill-row.price-warn {
		background: var(--amber-bg);
	}

	.bill-check-wrap {
		display: grid;
		place-items: center;
		cursor: pointer;
		padding: 4px;
		flex-shrink: 0;
	}

	.bill-check-wrap input[type='checkbox'] {
		width: 20px;
		height: 20px;
		accent-color: var(--emerald);
		cursor: pointer;
	}

	.bill-info {
		flex: 1;
		min-width: 0;
	}

	.bill-title-line {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
	}

	.bill-name {
		font-weight: 600;
		font-size: 14px;
		color: var(--text);
	}

	.strike {
		text-decoration: line-through;
		color: var(--text-muted);
	}

	.bill-meta {
		display: flex;
		align-items: center;
		gap: 7px;
		flex-wrap: wrap;
		margin-top: 3px;
		font-size: 12px;
	}

	.acct-pill {
		display: inline-flex;
		align-items: center;
		padding: 1px 8px;
		border-radius: 999px;
		background: var(--sky-bg);
		border: 1px solid var(--sky-border);
		color: var(--sky);
		font-size: 11.5px;
		font-weight: 600;
		white-space: nowrap;
	}

	.bill-right {
		display: flex;
		align-items: center;
		gap: 10px;
		flex-shrink: 0;
	}

	.bill-amounts {
		text-align: right;
	}

	.bill-exp {
		font-weight: 700;
		font-size: 14.5px;
		color: var(--text);
	}

	.bill-act {
		font-size: 11.5px;
		color: var(--text-muted);
	}

	.bill-row-actions {
		display: flex;
		align-items: center;
		gap: 2px;
	}

	.sinking-sub {
		margin-top: 14px;
		padding-top: 12px;
		border-top: 1px dashed var(--border-strong);
	}

	.sinking-chips {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
	}

	.sinking-chip {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		padding: 5px 10px;
		border-radius: 9px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		font-size: 12.5px;
	}

	/* AI Review */
	.ai-review-box {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 13px 14px;
	}

	.ai-review-body {
		margin: 0;
		font-size: 13px;
		white-space: pre-line;
		line-height: 1.55;
	}

	/* Main Budget Link Health */
	.row-amber {
		background: var(--amber-bg);
	}

	.link-seen {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: 12.5px;
		color: var(--emerald-bright);
		font-weight: 600;
		white-space: nowrap;
	}

	.status-dot {
		width: 8px;
		height: 8px;
		border-radius: 999px;
		display: inline-block;
	}

	.status-dot.green {
		background: var(--emerald);
	}

	.link-cta {
		background: var(--sky-bg);
		border-color: var(--sky-border);
		color: var(--sky);
	}

	.link-cta:hover {
		background: var(--surface-hover);
	}

	/* Linked Transactions on This Month bill rows */
	.linked-tx-list {
		display: flex;
		flex-direction: column;
		gap: 4px;
		margin-top: 6px;
	}

	.linked-tx-chip {
		display: inline-flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px;
		padding: 3px 8px;
		border-radius: 8px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		font-size: 11.5px;
		max-width: 100%;
	}

	.linked-tx-date {
		color: var(--text-dim);
		white-space: nowrap;
	}

	.linked-tx-merch {
		font-weight: 600;
		color: var(--text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 220px;
	}

	.linked-tx-acct {
		font-size: 10.5px;
		padding: 0 6px;
	}

	.linked-tx-amt {
		color: var(--text);
		margin-left: auto;
		white-space: nowrap;
	}

	.linked-tx-unlink {
		background: transparent;
		border: none;
		color: var(--text-muted);
		font-size: 14px;
		line-height: 1;
		padding: 0 4px;
		border-radius: 5px;
		cursor: pointer;
	}

	.linked-tx-unlink:hover:not(:disabled) {
		background: var(--red-bg);
		color: var(--red-bright);
	}

	.linked-tx-unlink:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	/* Multi-Transaction Link Modal */
	.link-filter-box {
		display: flex;
		flex-direction: column;
		gap: 9px;
		padding: 11px 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
	}

	.link-range-grid {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 8px;
	}

	.link-summary-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 12px;
		border-radius: 10px;
		background: var(--emerald-bg);
		border: 1px solid var(--emerald-border);
		font-size: 13px;
		color: var(--text);
	}

	.link-tx-list {
		display: flex;
		flex-direction: column;
		max-height: min(44dvh, 380px);
		overflow-y: auto;
		-webkit-overflow-scrolling: touch;
		overscroll-behavior: contain;
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 4px 8px;
		background: var(--surface-2);
	}

	.link-section-label {
		font-size: 11px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-muted);
		padding: 6px 6px 4px;
		border-bottom: 1px solid var(--border);
	}

	.suggested-row {
		background: color-mix(in oklab, var(--emerald-bg) 55%, transparent);
	}

	.link-tx-row {
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 8px 6px;
		border-bottom: 1px solid var(--border);
		border-radius: 8px;
		cursor: pointer;
		transition: background 0.12s ease;
	}

	.link-tx-row:hover {
		background: var(--surface-hover);
	}

	.link-tx-row.selected {
		background: var(--emerald-bg);
	}

	.link-tx-row:last-child {
		border-bottom: none;
	}

	.link-tx-check {
		width: 17px;
		height: 17px;
		accent-color: var(--emerald);
		cursor: pointer;
		flex-shrink: 0;
	}

	.link-pattern-box {
		padding: 10px 12px;
		border-radius: 11px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}

	/* Alternate Budget Tab */
	.alt-header-grid {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 12px;
		flex-wrap: wrap;
	}

	.alt-title-inputs {
		display: flex;
		flex-direction: column;
		gap: 6px;
		flex: 1;
		min-width: 220px;
	}

	.alt-name-input {
		font-size: 17px !important;
		font-weight: 700 !important;
		background: var(--surface-2) !important;
		color: var(--text) !important;
		color-scheme: inherit;
	}

	.alt-desc-input {
		font-size: 13px !important;
		background: var(--surface-2) !important;
		color: var(--text-muted) !important;
		color-scheme: inherit;
	}

	.alt-items-list {
		display: flex;
		flex-direction: column;
	}

	.alt-item-row {
		display: flex;
		align-items: center;
		gap: 12px;
		padding: 10px 6px;
		border-bottom: 1px solid var(--border);
		flex-wrap: wrap;
	}

	.alt-item-row:last-child {
		border-bottom: none;
	}

	.alt-item-row.disabled-row {
		opacity: 0.55;
	}

	.alt-item-info {
		flex: 1;
		min-width: 190px;
	}

	.alt-item-controls {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-shrink: 0;
	}

	/* Light-theme safe modal inputs */
	.modal input[type='text'],
	.modal input[type='number'],
	.modal input[type='date'],
	.modal input[type='search'],
	.modal select {
		background: var(--input-bg);
		color: var(--text);
		border-color: var(--border-strong);
		color-scheme: inherit;
	}

	/* Smart CC Payment & Surplus Split */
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

	.cc-split-bar {
		margin-top: 12px;
		padding: 12px 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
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

	.inline-acct-select {
		font-size: 11.5px;
		font-weight: 600;
		padding: 3px 8px;
		border-radius: 999px;
		border: 1px solid var(--border-strong);
		background: var(--surface-2);
		color: var(--text);
		max-width: 195px;
		cursor: pointer;
	}

	.inline-acct-select.is-cc {
		border-color: var(--amber-border, rgba(245, 158, 11, 0.45));
		background: var(--amber-bg, rgba(245, 158, 11, 0.14));
		color: var(--amber);
	}

	/* Progressive Budget Cards */
	.progressive-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
		gap: 12px;
	}

	.progressive-card {
		padding: 14px;
		border-radius: 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.prog-controls {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 8px;
		padding-top: 8px;
		border-top: 1px solid var(--border);
	}

	.prog-metric-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: 12px;
		padding: 4px 8px;
		border-radius: 8px;
		background: var(--surface);
		border: 1px solid var(--border);
		flex-wrap: wrap;
	}

	.prog-linked-list {
		display: flex;
		flex-direction: column;
		gap: 4px;
		margin-top: 6px;
		padding-top: 6px;
		border-top: 1px dashed var(--border);
	}

	.prog-linked-row {
		display: flex;
		align-items: center;
		gap: 8px;
		font-size: 12px;
	}

	.prog-linked-merchant {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* Breakdown by Account */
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

	.acct-breakdown-btn:hover {
		background: var(--surface-hover);
	}

	.acct-breakdown-totals {
		display: flex;
		align-items: center;
		gap: 16px;
		font-size: 12.5px;
		flex-wrap: wrap;
	}

	.acct-breakdown-totals > div {
		display: flex;
		flex-direction: column;
		align-items: flex-end;
		gap: 1px;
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

	@media (max-width: 640px) {
		.cc-plan-grid {
			grid-template-columns: 1fr;
		}
		.progressive-grid {
			grid-template-columns: 1fr;
		}
		.month-toolbar {
			flex-direction: column;
			align-items: stretch;
		}
		.month-switcher {
			justify-content: space-between;
		}
		.month-select {
			flex: 1;
			text-align: center;
		}
		.bill-row {
			align-items: flex-start;
		}
		.bill-right {
			flex-direction: column;
			align-items: flex-end;
			gap: 4px;
		}
		.link-range-grid {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
	}
</style>
