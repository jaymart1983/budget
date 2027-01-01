export class ApiError extends Error {
	status: number;
	detail: string;

	constructor(status: number, detail: string) {
		super(detail);
		this.name = 'ApiError';
		this.status = status;
		this.detail = detail;
	}
}

export interface UserProfile {
	phone?: string;
	address?: string;
	about_me?: string;
	timezone?: string;
}

export interface HouseholdRecord {
	id: number;
	name: string;
	owner_user_id?: string | null;
	owner_name?: string;
	owner_email?: string;
	is_owner?: boolean;
	created_at?: string;
}

export interface HouseholdMember {
	id: number;
	household_id: number;
	user_id?: string | null;
	invited_email: string;
	email: string;
	display_name?: string;
	avatar_url?: string;
	role: 'owner' | 'member';
	status: 'invited' | 'active' | 'declined';
	is_self?: boolean;
	joined_at?: string | null;
	created_at?: string;
}

export interface PendingHouseholdInvite {
	id: number;
	household_id: number;
	household_name: string;
	invited_email: string;
	invited_by_name: string;
	invited_by_email?: string;
	created_at?: string;
}

export interface HouseholdResponse {
	independent: boolean;
	household: HouseholdRecord | null;
	members: HouseholdMember[];
	active_member_count: number;
	can_transfer_owner: boolean;
	pending_invites: PendingHouseholdInvite[];
}

export interface ProfileFields {
	phone: boolean;
	address: boolean;
	about_me: boolean;
	timezone: boolean;
}

export interface AuthUser {
	id: string;
	email: string;
	display_name: string;
	avatar_url: string;
	role: 'admin' | 'member';
	profile?: UserProfile;
}

export interface AuthMeResponse {
	authenticated: boolean;
	app_slug?: string;
	app_name?: string;
	dev_login?: boolean;
	turnstile_enabled?: boolean;
	turnstile_site_key?: string;
	sso_enabled?: boolean;
	version?: string;
	app_commit?: string;
	app_version?: string;
	platform_version?: string;
	profile_fields?: ProfileFields;
	user?: AuthUser | null;
}

export interface LoanScheduleRow {
	month_index: number;
	payment_date: string;
	starting_balance: number;
	payment: number;
	principal: number;
	interest: number;
	escrow: number;
	ending_balance: number;
}

export interface LoanPIEstimate {
	estimate_pi_enabled: boolean;
	has_sufficient_terms: boolean;
	negative_amortization: boolean;
	current_balance: number;
	apr_pct: number;
	monthly_payment: number;
	escrow_monthly: number;
	extra_principal_monthly: number;
	next_payment_date: string;
	next_payment_principal: number;
	next_payment_interest: number;
	next_payment_escrow: number;
	next_payment_total: number;
	remaining_months: number;
	estimated_payoff_date: string;
	total_remaining_interest: number;
	total_remaining_payments: number;
	schedule_12m: LoanScheduleRow[];
}

export interface LinkedAssetSummary {
	id: number;
	code: string;
	name: string;
	account_type: string;
	asset_class?: string;
	current_balance: number;
	linked_debt_total?: number;
	net_equity: number;
	relationship?: string;
}

export interface LinkedLoanSummary {
	id: number;
	loan_account_id: number;
	code: string;
	name: string;
	account_type: string;
	institution_name: string;
	last_four?: string;
	current_balance: number;
	balance_abs: number;
	apr_pct: number;
	monthly_payment: number;
	escrow_monthly: number;
	estimate_pi_enabled: boolean;
	relationship: string;
}

export interface AccountDebtProfile {
	id?: number;
	account_id: number;
	loan_type?: 'mortgage' | 'auto' | 'personal' | 'student' | 'heloc' | 'credit_card' | 'other';
	apr: number;
	scheduled_payment: number;
	original_principal?: number | null;
	term_months?: number | null;
	origination_date?: string | null;
	next_due_date?: string | null;
	escrow_monthly?: number;
	pmi_monthly?: number;
	escrow_balance?: number | null;
	property_tax_monthly?: number;
	insurance_monthly?: number;
	extra_principal_monthly?: number;
	estimate_pi_enabled?: boolean;
	last_statement_date?: string | null;
	last_principal_amount?: number | null;
	last_interest_amount?: number | null;
	payoff_date?: string | null;
	payment_match_pattern?: string;
	auto_amortize?: boolean;
	last_reconciled_at?: string | null;
	tax_interest_category?: 'none' | 'mortgage_1098' | 'student_loan_1098e' | 'heloc';
	notes?: string;
}

export interface BalanceClarity {
	posted_balance: number;
	available_balance?: number | null;
	pending_total: number;
	balance_includes_pending: boolean;
	balance_subtitle: string;
}

export interface AccountSourceSnapshot {
	id: number;
	account_id: number;
	source: 'simplefin' | 'plaid';
	external_account_id: string;
	institution_name: string;
	account_name: string;
	balance_current?: number | null;
	balance_available?: number | null;
	pending_total: number;
	balance_includes_pending: boolean;
	raw_payload: Record<string, unknown>;
	synced_at: string;
}

export interface AccountSourceTransaction {
	id: number;
	account_id: number;
	source: 'simplefin' | 'plaid';
	external_tx_id: string;
	posted_date: string;
	amount: number;
	description: string;
	merchant_name: string;
	pending: boolean;
	category: string;
	matched_transaction_id?: number | null;
	is_matched?: boolean;
	ledger_source?: string | null;
	obfuscated?: boolean;
	raw_payload: Record<string, unknown>;
	synced_at: string;
}

export interface AccountExplorerResponse {
	account: Account;
	connected_sources: ('simplefin' | 'plaid')[];
	source: 'simplefin' | 'plaid' | 'all';
	snapshots: Partial<Record<'simplefin' | 'plaid', AccountSourceSnapshot>>;
	transactions: AccountSourceTransaction[];
	transactions_hidden: boolean;
	obfuscated: boolean;
}

export interface Account {
	id: number;
	institution_id?: number | null;
	institution_name?: string;
	institution_provider?: string;
	code: string;
	name: string;
	last_four?: string;
	account_type:
		| 'checking'
		| 'savings'
		| 'credit_card'
		| 'investment'
		| 'retirement'
		| 'mortgage'
		| 'loan'
		| 'cash'
		| 'real_estate'
		| 'vehicle'
		| 'other';
	currency: string;
	current_balance: number;
	balance_abs?: number;
	available_balance?: number | null;
	credit_limit?: number | null;
	interest_rate?: number | null;
	is_asset: boolean;
	is_synced?: boolean;
	is_simplefin?: boolean;
	is_plaid?: boolean;
	connected_sources?: ('simplefin' | 'plaid')[];
	has_explorer?: boolean;
	plaid_item_id?: number | null;
	household_id?: number | null;
	visibility?: 'full' | 'obfuscated' | 'balance_only';
	owner_user_id?: string | null;
	is_owner?: boolean;
	transactions_hidden?: boolean;
	pending_total?: number;
	balance_includes_pending?: boolean;
	balance_clarity?: BalanceClarity | null;
	include_in_net_worth: boolean;
	is_active: boolean;
	is_hidden?: boolean;
	external_id?: string | null;
	last_synced_at?: string | null;
	linked_asset_id?: number | null;
	linked_asset?: LinkedAssetSummary | null;
	debt_profile?: AccountDebtProfile | null;
	loan_estimate?: LoanPIEstimate | null;
	module_badges?: string[];
	notes?: string;
	holdings?: Holding[];
}

export interface Holding {
	id: number;
	account_id: number;
	symbol: string;
	description: string;
	shares: number;
	cost_basis?: number | null;
	market_value: number;
	as_of_date: string;
}

export interface Category {
	id: number;
	name: string;
	group_name: string;
	kind: 'income' | 'expense' | 'transfer' | 'savings' | 'debt' | 'reimbursement';
	monthly_target: number;
	rollover_enabled: boolean;
	rollover_balance: number;
	color: string;
	sort_order: number;
	is_active: boolean;
}

export interface Transaction {
	id: number;
	account_id: number;
	account_code?: string;
	account_name?: string;
	posted_date: string;
	transacted_date?: string | null;
	amount: number;
	running_balance?: number | null;
	running_balance_pending?: boolean;
	obfuscated?: boolean;
	merchant_name: string;
	description: string;
	category_id?: number | null;
	category_name?: string;
	is_pending: boolean;
	is_transfer: boolean;
	is_reimbursement?: boolean;
	is_cashflow_account?: boolean;
	budget_line_id?: number | null;
	budget_line_name?: string | null;
	notes: string;
	tags?: string[];
	source: string;
	has_receipt?: boolean;
	receipt_id?: number | null;
}

export interface CategorizationRule {
	id: number;
	name: string;
	match_pattern: string;
	match_field: 'merchant' | 'description' | 'any';
	category_id: number;
	category_name?: string;
	set_merchant_name?: string | null;
	mark_transfer: boolean;
	priority: number;
	is_active: boolean;
}

export interface AccountCashNeeded {
	account_label: string;
	account_id?: number | null;
	expected_total: number;
	paid_total: number;
	remaining_total: number;
	bill_count: number;
	paid_count: number;
}

export interface CategoryProgress {
	category_id: number;
	category_name: string;
	group_name: string;
	kind: string;
	monthly_target: number;
	spent: number;
	remaining: number;
	pct_used: number;
	rollover_enabled: boolean;
	rollover_balance: number;
	color?: string;
	transaction_count?: number;
	is_uncategorized?: boolean;
}

export interface AiInsight {
	id: number;
	kind: string;
	severity: 'info' | 'tip' | 'warning' | 'alert';
	title: string;
	body: string;
	estimated_monthly_savings?: number | null;
	source: string;
	is_read: boolean;
	is_dismissed: boolean;
	created_at: string;
}

export interface DashboardSummary {
	month: string;
	net_worth: {
		total_assets: number;
		total_liabilities: number;
		net_worth: number;
		liquid_cash?: number;
		investments?: number;
		property_and_vehicles?: number;
		credit_card_debt?: number;
		loans_and_mortgage?: number;
	};
	monthly_bills: {
		expected_total: number;
		paid_total: number;
		remaining_total: number;
		annual_prorated_monthly: number;
		bill_count: number;
		paid_count: number;
	};
	cashflow: {
		monthly_net_income: number;
		actual_inflow: number;
		actual_spending: number;
		monthly_extra: number;
		annual_savings_capability: number;
	};
	account_matrix: AccountCashNeeded[];
	category_progress: CategoryProgress[];
	insights: AiInsight[];
	recent_transactions: Transaction[];
}

export interface RecurringBillItem {
	id: number;
	name: string;
	cadence: 'monthly' | 'annual' | 'quarterly' | 'semi_annual' | 'weekly';
	expected_amount: number;
	monthly_prorated?: number;
	due_day?: number | null;
	renewal_date?: string | null;
	account_id?: number | null;
	account_label: string;
	category_id?: number | null;
	category_name?: string;
	match_pattern: string;
	is_variable: boolean;
	is_autopay: boolean;
	is_active: boolean;
	notes: string;
	occurrence?: {
		id?: number;
		budget_month: string;
		expected_amount: number;
		actual_amount?: number | null;
		is_paid: boolean;
		paid_date?: string | null;
		matched_transaction_id?: number | null;
		notes?: string;
	} | null;
}

export interface BillStatementLine {
	id?: number;
	line_label: string;
	line_type: 'plan' | 'device' | 'tax_fee' | 'discount' | 'usage' | 'charge';
	amount: number;
	notes?: string;
}

export interface BillStatement {
	id: number;
	recurring_bill_id?: number | null;
	provider_name: string;
	statement_date: string;
	due_date?: string | null;
	total_amount: number;
	previous_amount?: number | null;
	delta_amount?: number | null;
	source: string;
	summary: string;
	lines: BillStatementLine[];
}

export interface AutopayEntry {
	id: number;
	merchant_name: string;
	account_label: string;
	account_id?: number | null;
	billing_address_note: string;
	portal_url: string;
	notes: string;
}

export interface ReceiptLineItem {
	id: number;
	receipt_id: number;
	raw_name: string;
	normalized_name: string;
	quantity: number;
	unit: string;
	unit_price?: number | null;
	line_total: number;
	category_id?: number | null;
	category_hint?: string;
	category_name?: string;
}

export interface Receipt {
	id: number;
	merchant_name: string;
	receipt_date: string;
	receipt_time?: string | null;
	subtotal?: number | null;
	tax?: number | null;
	tip?: number | null;
	total: number;
	payment_method: string;
	card_last4: string;
	source: string;
	matched_transaction_id?: number | null;
	match_confidence?: number | null;
	status: string;
	notes: string;
	items: ReceiptLineItem[];
}

export interface ReceiptItemSearchResult {
	id: number;
	receipt_id: number;
	receipt_date: string;
	merchant_name: string;
	item_name: string;
	raw_name: string;
	quantity: number;
	unit: string;
	unit_price?: number | null;
	line_total: number;
	category_name?: string;
}

export interface ScenarioItem {
	id?: number;
	name: string;
	cadence: 'monthly' | 'annual';
	amount: number;
	account_label: string;
	category_name: string;
	notes: string;
}

export interface BudgetScenario {
	id: number;
	name: string;
	description: string;
	is_baseline: boolean;
	monthly_net_income: number;
	annual_bonuses: number;
	personal_draws_monthly: number;
	retirement_current_balance: number;
	retirement_monthly_contrib: number;
	retirement_years: number;
	retirement_return_rate: number;
	safe_withdrawal_rate: number;
	gas_miles_per_month: number;
	gas_mpg: number;
	gas_price_per_gallon: number;
	items: ScenarioItem[];
	computed?: {
		monthly_outgoing: number;
		annual_prorated_monthly: number;
		gas_monthly: number;
		monthly_extra: number;
		annual_savings_capability: number;
		retirement_future_value?: number;
		retirement_monthly_swr?: number;
	};
}

export interface OAuthClient {
	client_id: string;
	client_name: string;
	redirect_uris: string[];
	token_endpoint_auth_method: string;
	registration_mode: 'dcr' | 'cimd' | 'static' | string;
	status: 'pending' | 'active' | 'revoked' | string;
	approved_by_user_id?: string;
	approved_at?: string | null;
	last_used_at?: string | null;
	expires_at?: string | null;
	created_at: string;
}

export interface PersonalAccessToken {
	id: string;
	user_id?: string;
	name: string;
	display_prefix: string;
	scopes: string[];
	created_at: string;
	expires_at?: string | null;
	last_used_at?: string | null;
	revoked_at?: string | null;
}

export interface McpSettingsOverview {
	mcp_url: string;
	clients: OAuthClient[];
	pats: PersonalAccessToken[];
}

export interface SyncRun {
	id: number;
	provider: string;
	status: 'running' | 'succeeded' | 'failed';
	accounts_synced: number;
	transactions_added: number;
	transactions_updated: number;
	bills_matched: number;
	error_message: string;
	started_at: string;
	finished_at?: string | null;
}

export interface ApiFetchOptions extends RequestInit {
	skipAuthRedirect?: boolean;
}

export async function apiFetch<T = unknown>(
	path: string,
	options: ApiFetchOptions = {}
): Promise<T> {
	const { skipAuthRedirect = false, headers: customHeaders, body, ...rest } = options;
	const headers = new Headers(customHeaders ?? {});

	if (body && !(body instanceof FormData) && !headers.has('Content-Type')) {
		headers.set('Content-Type', 'application/json');
	}
	if (!headers.has('Accept')) {
		headers.set('Accept', 'application/json');
	}

	const res = await fetch(path, {
		credentials: 'include',
		headers,
		body,
		...rest
	});

	if (res.status === 401 && !skipAuthRedirect && typeof window !== 'undefined') {
		const loc = window.location;
		if (!loc.pathname.startsWith('/login')) {
			const next = encodeURIComponent(loc.pathname + loc.search);
			window.location.assign(`/login?next=${next}`);
		}
		throw new ApiError(401, 'Authentication required');
	}

	const contentType = res.headers.get('content-type') ?? '';
	let payload: unknown = null;
	if (res.status !== 204) {
		if (contentType.includes('application/json')) {
			payload = await res.json().catch(() => null);
		} else {
			payload = await res.text().catch(() => null);
		}
	}

	if (!res.ok) {
		const detail =
			(typeof payload === 'object' &&
				payload !== null &&
				'detail' in payload &&
				typeof (payload as { detail: unknown }).detail === 'string' &&
				(payload as { detail: string }).detail) ||
			(typeof payload === 'object' &&
				payload !== null &&
				'error' in payload &&
				typeof (payload as { error: unknown }).error === 'string' &&
				(payload as { error: string }).error) ||
			(typeof payload === 'string' && payload.trim()) ||
			`Request failed (${res.status})`;
		throw new ApiError(res.status, detail);
	}

	return payload as T;
}

const moneyFormatter = new Intl.NumberFormat('en-US', {
	style: 'currency',
	currency: 'USD',
	minimumFractionDigits: 2,
	maximumFractionDigits: 2
});

const moneyWholeFormatter = new Intl.NumberFormat('en-US', {
	style: 'currency',
	currency: 'USD',
	minimumFractionDigits: 0,
	maximumFractionDigits: 0
});

export function fmtMoney(val: number | string | null | undefined, whole = false): string {
	const n = Number(val ?? 0);
	if (!Number.isFinite(n)) return '$0.00';
	return whole ? moneyWholeFormatter.format(n) : moneyFormatter.format(n);
}

export function fmtSignedMoney(val: number | string | null | undefined): string {
	const n = Number(val ?? 0);
	if (!Number.isFinite(n)) return '$0.00';
	const formatted = moneyFormatter.format(Math.abs(n));
	if (n > 0) return `+${formatted}`;
	if (n < 0) return `-${formatted}`;
	return formatted;
}

export function fmtPct(val: number | string | null | undefined, digits = 1): string {
	const n = Number(val ?? 0);
	if (!Number.isFinite(n)) return '0.0%';
	return `${n.toFixed(digits)}%`;
}

export function fmtDate(iso: string | null | undefined): string {
	if (!iso) return '—';
	const part = iso.slice(0, 10);
	const parts = part.split('-').map(Number);
	if (parts.length !== 3 || parts.some((x) => !Number.isFinite(x))) return iso;
	const d = new Date(parts[0], parts[1] - 1, parts[2]);
	return d.toLocaleDateString('en-US', { month: 'short', day: 'numeric', year: 'numeric' });
}

export function fmtDateTime(iso: string | null | undefined): string {
	if (!iso) return '—';
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return iso;
	return d.toLocaleString('en-US', {
		month: 'short',
		day: 'numeric',
		hour: 'numeric',
		minute: '2-digit'
	});
}

export function currentMonthIso(): string {
	const d = new Date();
	const y = d.getFullYear();
	const m = String(d.getMonth() + 1).padStart(2, '0');
	return `${y}-${m}`;
}

export function shiftMonth(monthIso: string, delta: number): string {
	const [yStr, mStr] = monthIso.split('-');
	const y = Number(yStr);
	const m = Number(mStr);
	if (!Number.isFinite(y) || !Number.isFinite(m)) return currentMonthIso();
	const d = new Date(y, m - 1 + delta, 1);
	return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`;
}

export function monthLabel(monthIso: string): string {
	const [yStr, mStr] = monthIso.split('-');
	const y = Number(yStr);
	const m = Number(mStr);
	if (!Number.isFinite(y) || !Number.isFinite(m)) return monthIso;
	return new Date(y, m - 1, 1).toLocaleDateString('en-US', {
		month: 'long',
		year: 'numeric'
	});
}

export function progressColor(pct: number): 'green' | 'amber' | 'red' {
	if (pct >= 100) return 'red';
	if (pct >= 80) return 'amber';
	return 'green';
}

export async function copyText(text: string): Promise<boolean> {
	try {
		await navigator.clipboard.writeText(text);
		return true;
	} catch {
		return false;
	}
}
