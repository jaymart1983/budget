<script lang="ts">
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtSignedMoney,
		type Account,
		type CategorizationRule,
		type Category,
		type Receipt,
		type ReceiptLineItem,
		type Transaction
	} from '$lib/api';
	import { appState, type IntakeHint } from '$lib/state.svelte';
	import TransactionEditModal from '$lib/components/TransactionEditModal.svelte';
	import CategoryQuickAdd from '$lib/components/CategoryQuickAdd.svelte';

	interface IntakeDocument {
		id: number;
		source: string;
		hint_type: IntakeHint | string;
		detected_type: string;
		filename: string;
		mime_type: string;
		raw_text?: string;
		user_instructions?: string;
		status: 'queued' | 'processing' | 'needs_review' | 'applied' | 'failed';
		extracted_json: Record<string, unknown>;
		confidence?: number | null;
		error_message?: string;
		target_table?: string | null;
		target_id?: number | null;
		has_file?: boolean;
		created_at: string;
		updated_at: string;
	}

	interface ReceiptWithMatch extends Receipt {
		item_count?: number;
		matched_tx_merchant?: string | null;
		matched_tx_date?: string | null;
		matched_tx_amount?: number | null;
	}

	type LedgerTransaction = Transaction & {
		account_type?: string;
		is_cashflow_account?: boolean;
		is_reimbursement?: boolean;
		category_kind?: string;
	};

	interface ReimbursementSummary {
		outflow: number;
		inflow: number;
		net_pending: number;
	}

	type LedgerTab = 'transactions' | 'docs';

	// Active tab
	let activeTab = $state<LedgerTab>('transactions');

	// Shared metadata & transactions state
	let transactions = $state<LedgerTransaction[]>([]);
	let reimbursementSummary = $state<ReimbursementSummary | null>(null);
	let accounts = $state<Account[]>([]);
	let categories = $state<Category[]>([]);

	function handleCategoryCreated(cat: Category) {
		const next = categories.filter((c) => c.id !== cat.id);
		next.push(cat);
		next.sort((a, b) => a.name.localeCompare(b.name));
		categories = next;
	}
	let rules = $state<CategorizationRule[]>([]);
	let loadingTx = $state(true);
	let txError = $state('');
	let togglingReimbId = $state<number | null>(null);
	let editingTx = $state<LedgerTransaction | null>(null);

	function handleTxModalSaved(updated: Transaction) {
		transactions = transactions.map((row) =>
			row.id === updated.id ? { ...row, ...updated } : row
		);
	}

	// Transaction filters
	let search = $state('');
	let filterMonth = $state(true);
	let filterAccountId = $state('');
	let filterCategoryId = $state('');
	let dateFrom = $state('');
	let dateTo = $state('');
	let minAmount = $state('');
	let maxAmount = $state('');
	let cashflowOnly = $state(false);
	let showRangeFilters = $state(false);
	let lastAppliedSearch = '';

	// Manual transaction modal
	let showAddModal = $state(false);
	let txAccountId = $state('');
	let txDate = $state(new Date().toISOString().slice(0, 10));
	let txAmount = $state('');
	let txMerchant = $state('');
	let txDescription = $state('');
	let txCategoryId = $state('');
	let txIsTransfer = $state(false);
	let txNotes = $state('');
	let savingTx = $state(false);

	// CSV / OFX import modal
	let showCsvModal = $state(false);
	let importAccountId = $state('');
	let importFile = $state<File | null>(null);
	let importingCsv = $state(false);
	let csvSummary = $state<Record<string, unknown> | null>(null);

	// Family Budget XLSX import modal
	let showXlsxModal = $state(false);
	let xlsxFile = $state<File | null>(null);
	let importingXlsx = $state(false);
	let xlsxSummary = $state<Record<string, unknown> | null>(null);

	// Categorization rules drawer
	let showRulesDrawer = $state(false);
	let ruleName = $state('');
	let rulePattern = $state('');
	let ruleField = $state<'merchant' | 'description' | 'any'>('merchant');
	let ruleCategoryId = $state('');
	let ruleMarkTransfer = $state(false);
	let savingRule = $state(false);
	let applyingRules = $state(false);

	// Linked receipt preview modal (Tab 1)
	let viewingReceipt = $state<ReceiptWithMatch | null>(null);
	let loadingReceipt = $state(false);

	// Tab 2: AI Intake Queue & Saved Receipts state
	let intakeDocs = $state<IntakeDocument[]>([]);
	let loadingIntake = $state(false);
	let intakeError = $state('');
	let confirmingDocId = $state<number | null>(null);
	let deletingDocId = $state<number | null>(null);
	let reprocessingDocId = $state<number | null>(null);
	let editingReprocessId = $state<number | null>(null);
	let reprocessInstructions = $state('');
	let reprocessHint = $state<IntakeHint>('auto');

	let receipts = $state<ReceiptWithMatch[]>([]);
	let loadingReceipts = $state(false);
	let receiptSearch = $state('');
	let expandedReceiptIds = $state<Record<number, boolean>>({});
	let deletingReceiptId = $state<number | null>(null);

	async function loadMeta() {
		const [accRes, catRes, ruleRes] = await Promise.all([
			apiFetch<{ items?: Account[] } | Account[]>('/api/accounts').catch(() => []),
			apiFetch<{ items?: Category[] } | Category[]>('/api/categories').catch(() => []),
			apiFetch<{ items?: CategorizationRule[] } | CategorizationRule[]>('/api/rules').catch(() => [])
		]);
		accounts = Array.isArray(accRes) ? accRes : (accRes.items ?? []);
		categories = Array.isArray(catRes) ? catRes : (catRes.items ?? []);
		rules = Array.isArray(ruleRes) ? ruleRes : (ruleRes.items ?? []);
		if (!txAccountId && accounts.length > 0) txAccountId = String(accounts[0].id);
		if (!importAccountId && accounts.length > 0) importAccountId = String(accounts[0].id);
		if (!ruleCategoryId && categories.length > 0) ruleCategoryId = String(categories[0].id);
	}

	async function loadTransactions() {
		loadingTx = true;
		txError = '';
		try {
			const params = new URLSearchParams();
			if (filterMonth && appState.month && !dateFrom && !dateTo) {
				params.set('month', appState.month);
			}
			if (filterAccountId) params.set('account_id', filterAccountId);
			if (filterCategoryId === 'uncategorized') {
				params.set('uncategorized', 'true');
			} else if (filterCategoryId) {
				params.set('category_id', filterCategoryId);
			}
			if (search.trim()) params.set('q', search.trim());
			if (dateFrom) params.set('date_from', dateFrom);
			if (dateTo) params.set('date_to', dateTo);
			if (minAmount.trim() !== '') params.set('min_amount', minAmount.trim());
			if (maxAmount.trim() !== '') params.set('max_amount', maxAmount.trim());
			if (cashflowOnly) params.set('cashflow_only', 'true');
			params.set('limit', '200');
			const res = await apiFetch<
				{ items?: LedgerTransaction[]; reimbursement_summary?: ReimbursementSummary } | LedgerTransaction[]
			>(`/api/transactions?${params.toString()}`);
			if (Array.isArray(res)) {
				transactions = res;
				reimbursementSummary = null;
			} else {
				transactions = res.items ?? [];
				reimbursementSummary = res.reimbursement_summary ?? null;
			}
		} catch (err) {
			txError = err instanceof ApiError ? err.detail : 'Failed to load transactions.';
		} finally {
			loadingTx = false;
		}
	}

	async function loadIntakeQueue(silent = false) {
		if (!silent) loadingIntake = true;
		intakeError = '';
		try {
			const res = await apiFetch<{ items?: IntakeDocument[]; documents?: IntakeDocument[] }>(
				'/api/intake/documents'
			);
			intakeDocs = res.items ?? res.documents ?? [];
		} catch (err) {
			intakeError = err instanceof ApiError ? err.detail : 'Failed to load AI intake queue.';
		} finally {
			if (!silent) loadingIntake = false;
		}
	}

	async function loadReceipts() {
		loadingReceipts = true;
		try {
			const qs = receiptSearch.trim() ? `?q=${encodeURIComponent(receiptSearch.trim())}` : '';
			const res = await apiFetch<{ items?: ReceiptWithMatch[]; receipts?: ReceiptWithMatch[] }>(
				`/api/receipts${qs}`
			);
			receipts = res.items ?? res.receipts ?? [];
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load receipts', 'err');
		} finally {
			loadingReceipts = false;
		}
	}

	async function refreshDocsTab() {
		await Promise.all([loadIntakeQueue(), loadReceipts()]);
	}

	function switchTab(next: LedgerTab) {
		activeTab = next;
		const params = new URLSearchParams($page.url.searchParams);
		if (next === 'docs') {
			params.set('tab', 'docs');
		} else {
			params.delete('tab');
		}
		const qs = params.toString();
		const target = qs ? `/ledger?${qs}` : '/ledger';
		lastAppliedSearch = qs ? `?${qs}` : '';
		void goto(target, { replaceState: true, noScroll: true });
	}

	function clearFilters() {
		search = '';
		filterAccountId = '';
		filterCategoryId = '';
		dateFrom = '';
		dateTo = '';
		minAmount = '';
		maxAmount = '';
		cashflowOnly = false;
		lastAppliedSearch = '';
		const params = new URLSearchParams();
		if (activeTab === 'docs') params.set('tab', 'docs');
		const qs = params.toString();
		void goto(qs ? `/ledger?${qs}` : '/ledger', { replaceState: true, noScroll: true });
		void loadTransactions();
	}

	// Sync URL query params into state
	$effect(() => {
		const qs = $page.url.search;
		if (qs !== lastAppliedSearch) {
			lastAppliedSearch = qs;
			const sp = $page.url.searchParams;
			const tabParam = sp.get('tab');
			if (tabParam === 'docs') {
				activeTab = 'docs';
			} else if (tabParam === 'transactions') {
				activeTab = 'transactions';
			}
			const m = sp.get('month');
			if (m && /^\d{4}-\d{2}$/.test(m)) {
				appState.month = m;
				filterMonth = true;
			}
			const uncat = sp.get('uncategorized');
			const cid = sp.get('category_id');
			if (uncat === '1' || uncat === 'true') {
				filterCategoryId = 'uncategorized';
			} else if (cid) {
				filterCategoryId = cid;
			}
			const aid = sp.get('account_id');
			if (aid) {
				filterAccountId = aid;
			}
			const qParam = sp.get('q');
			if (qParam !== null) {
				search = qParam;
			}
		}
	});

	// Load accounts, categories, rules
	$effect(() => {
		void appState.dataVersion;
		void loadMeta();
	});

	// Load transactions whenever filters, month, or dataVersion change
	$effect(() => {
		const _m = appState.month;
		const _fm = filterMonth;
		const _a = filterAccountId;
		const _c = filterCategoryId;
		const _df = dateFrom;
		const _dt = dateTo;
		const _cf = cashflowOnly;
		const _v = appState.dataVersion;
		void _m;
		void _fm;
		void _a;
		void _c;
		void _df;
		void _dt;
		void _cf;
		void _v;
		void loadTransactions();
	});

	// Load docs tab data when opened or when dataVersion bumps
	$effect(() => {
		const _v = appState.dataVersion;
		void _v;
		void loadIntakeQueue(activeTab !== 'docs');
		if (activeTab === 'docs') {
			void loadReceipts();
		}
	});

	// Poll intake queue softly while items are queued/processing on docs tab
	$effect(() => {
		if (activeTab !== 'docs') return;
		const hasPending = intakeDocs.some(
			(d) => d.status === 'queued' || d.status === 'processing'
		);
		if (!hasPending || typeof window === 'undefined') return;
		const timer = window.setInterval(() => {
			void loadIntakeQueue(true);
		}, 2500);
		return () => window.clearInterval(timer);
	});

	// Tab 1 actions
	async function updateCategory(tx: LedgerTransaction, newCatIdStr: string) {
		const catId = newCatIdStr ? Number(newCatIdStr) : null;
		const pattern = (tx.merchant_name || tx.description || '').trim();
		try {
			await apiFetch(`/api/transactions/${tx.id}`, {
				method: 'PATCH',
				body: JSON.stringify({
					category_id: catId,
					create_rule: Boolean(catId && pattern),
					rule_pattern: pattern
				})
			});
			appState.notify(
				catId && pattern ? 'Category updated & rule remembered for future entries' : 'Category updated'
			);
			await loadTransactions();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update category', 'err');
		}
	}

	async function toggleTransfer(tx: LedgerTransaction) {
		try {
			await apiFetch(`/api/transactions/${tx.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_transfer: !tx.is_transfer })
			});
			transactions = transactions.map((row) =>
				row.id === tx.id ? { ...row, is_transfer: !row.is_transfer } : row
			);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to toggle transfer', 'err');
		}
	}

	async function toggleReimbursement(tx: LedgerTransaction) {
		const nextVal = !tx.is_reimbursement;
		togglingReimbId = tx.id;
		try {
			await apiFetch(`/api/transactions/${tx.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_reimbursement: nextVal })
			});
			await loadTransactions();
			appState.notify(nextVal ? 'Marked as reimbursable' : 'Unmarked reimbursable');
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to toggle reimbursement flag',
				'err'
			);
		} finally {
			if (togglingReimbId === tx.id) togglingReimbId = null;
		}
	}

	async function createTransaction(e: SubmitEvent) {
		e.preventDefault();
		if (!txAccountId) {
			appState.notify('Please select an account first', 'err');
			return;
		}
		savingTx = true;
		try {
			await apiFetch('/api/transactions', {
				method: 'POST',
				body: JSON.stringify({
					account_id: Number(txAccountId),
					posted_date: txDate,
					amount: Number(txAmount),
					merchant_name: txMerchant.trim(),
					description: txDescription.trim() || txMerchant.trim(),
					category_id: txCategoryId ? Number(txCategoryId) : null,
					is_transfer: txIsTransfer,
					notes: txNotes.trim()
				})
			});
			showAddModal = false;
			txAmount = '';
			txMerchant = '';
			txDescription = '';
			txNotes = '';
			txIsTransfer = false;
			appState.notify('Transaction added');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add transaction', 'err');
		} finally {
			savingTx = false;
		}
	}

	async function uploadCsvOrOfx(e: SubmitEvent) {
		e.preventDefault();
		if (!importFile || !importAccountId) return;
		importingCsv = true;
		csvSummary = null;
		try {
			const fd = new FormData();
			fd.append('file', importFile);
			fd.append('account_id', importAccountId);
			const isOfx = /\.(ofx|qfx)$/i.test(importFile.name);
			const endpoint = isOfx ? '/api/imports/ofx' : '/api/imports/csv';
			csvSummary = await apiFetch<Record<string, unknown>>(endpoint, {
				method: 'POST',
				body: fd
			});
			appState.notify('Statement imported');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Import failed', 'err');
		} finally {
			importingCsv = false;
		}
	}

	async function uploadXlsx(e: SubmitEvent) {
		e.preventDefault();
		if (!xlsxFile) return;
		importingXlsx = true;
		xlsxSummary = null;
		try {
			const fd = new FormData();
			fd.append('file', xlsxFile);
			xlsxSummary = await apiFetch<Record<string, unknown>>('/api/imports/xlsx', {
				method: 'POST',
				body: fd
			});
			appState.notify('Family Budget workbook imported');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Excel import failed', 'err');
		} finally {
			importingXlsx = false;
		}
	}

	async function openReceiptForTx(tx: Transaction) {
		loadingReceipt = true;
		viewingReceipt = null;
		try {
			if (tx.receipt_id) {
				const res = await apiFetch<{
					receipt?: ReceiptWithMatch;
					items?: ReceiptLineItem[];
				} & Partial<ReceiptWithMatch>>(`/api/receipts/${tx.receipt_id}`);
				if (res.receipt) {
					viewingReceipt = { ...res.receipt, items: res.items ?? res.receipt.items ?? [] };
				} else if (res.merchant_name) {
					viewingReceipt = res as ReceiptWithMatch;
				}
			} else {
				const res = await apiFetch<{ items?: ReceiptWithMatch[] }>('/api/receipts?limit=100');
				const all = res.items ?? [];
				viewingReceipt = all.find((r) => r.matched_transaction_id === tx.id) ?? null;
			}
			if (!viewingReceipt) {
				appState.notify('No linked receipt details found', 'info');
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load receipt', 'err');
		} finally {
			loadingReceipt = false;
		}
	}

	async function createRule(e: SubmitEvent) {
		e.preventDefault();
		if (!ruleCategoryId) return;
		savingRule = true;
		try {
			await apiFetch('/api/rules', {
				method: 'POST',
				body: JSON.stringify({
					name: ruleName.trim() || rulePattern.trim(),
					match_pattern: rulePattern.trim(),
					match_field: ruleField,
					category_id: Number(ruleCategoryId),
					mark_transfer: ruleMarkTransfer
				})
			});
			ruleName = '';
			rulePattern = '';
			ruleMarkTransfer = false;
			appState.notify('Categorization rule saved');
			await loadMeta();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create rule', 'err');
		} finally {
			savingRule = false;
		}
	}

	async function applyRulesNow() {
		applyingRules = true;
		try {
			const res = await apiFetch<{ categorized: number; transfers_paired: number }>(
				'/api/rules/apply',
				{ method: 'POST' }
			);
			appState.notify(
				`Rules applied: ${res.categorized} categorized, ${res.transfers_paired} transfers paired`
			);
			await loadTransactions();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to apply rules', 'err');
		} finally {
			applyingRules = false;
		}
	}

	async function deleteRule(id: number) {
		try {
			await apiFetch(`/api/rules/${id}`, { method: 'DELETE' });
			rules = rules.filter((r) => r.id !== id);
			appState.notify('Rule removed');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete rule', 'err');
		}
	}

	// Tab 2 actions: Intake Queue & Receipts
	async function confirmIntakeDoc(doc: IntakeDocument) {
		confirmingDocId = doc.id;
		try {
			await apiFetch(`/api/intake/documents/${doc.id}/confirm`, {
				method: 'POST',
				body: JSON.stringify({ overrides: {} })
			});
			appState.notify(`Saved "${doc.filename}" to ${doc.detected_type.replaceAll('_', ' ')}`);
			appState.bumpDataVersion();
			await refreshDocsTab();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to confirm document',
				'err'
			);
		} finally {
			confirmingDocId = null;
		}
	}

	function openReprocessEditor(doc: IntakeDocument) {
		if (editingReprocessId === doc.id) {
			editingReprocessId = null;
			return;
		}
		editingReprocessId = doc.id;
		reprocessInstructions = doc.user_instructions ?? '';
		const validHints: IntakeHint[] = ['auto', 'paystub', 'receipt', 'tax_form', 'bill_statement'];
		const candidate = doc.hint_type as IntakeHint;
		reprocessHint = validHints.includes(candidate) ? candidate : 'auto';
	}

	async function submitReprocess(docId: number) {
		reprocessingDocId = docId;
		try {
			await apiFetch(`/api/intake/documents/${docId}/reprocess`, {
				method: 'POST',
				body: JSON.stringify({
					hint_type: reprocessHint,
					user_instructions: reprocessInstructions.trim()
				})
			});
			editingReprocessId = null;
			appState.notify('Document queued for AI reprocessing', 'info');
			await loadIntakeQueue();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to reprocess document', 'err');
		} finally {
			reprocessingDocId = null;
		}
	}

	async function deleteIntakeDoc(docId: number) {
		deletingDocId = docId;
		try {
			await apiFetch(`/api/intake/documents/${docId}`, { method: 'DELETE' });
			intakeDocs = intakeDocs.filter((d) => d.id !== docId);
			appState.notify('Intake document deleted');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete document', 'err');
		} finally {
			deletingDocId = null;
		}
	}

	async function deleteReceipt(id: number) {
		deletingReceiptId = id;
		try {
			await apiFetch(`/api/receipts/${id}`, { method: 'DELETE' });
			receipts = receipts.filter((r) => r.id !== id);
			appState.notify('Receipt deleted');
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete receipt', 'err');
		} finally {
			deletingReceiptId = null;
		}
	}

	function toggleReceiptExpand(id: number) {
		expandedReceiptIds = { ...expandedReceiptIds, [id]: !expandedReceiptIds[id] };
	}

	function numVal(obj: Record<string, unknown>, key: string): number | null {
		const v = obj?.[key];
		if (v === null || v === undefined || v === '') return null;
		const n = Number(v);
		return Number.isFinite(n) ? n : null;
	}

	function docSummaryLine(doc: IntakeDocument): string {
		const ex = doc.extracted_json ?? {};
		if (doc.detected_type === 'paystub') {
			const earner = String(ex.earner_name || '');
			const emp = String(ex.employer_name || '');
			const net = numVal(ex, 'net_pay');
			const gross = numVal(ex, 'gross_pay');
			const parts = [
				[earner, emp].filter(Boolean).join(' · '),
				ex.pay_date ? fmtDate(String(ex.pay_date)) : '',
				gross !== null ? `Gross ${fmtMoney(gross)}` : '',
				net !== null ? `Net ${fmtMoney(net)}` : ''
			].filter(Boolean);
			return parts.join(' · ') || 'Paystub extracted';
		}
		if (doc.detected_type === 'receipt') {
			const merch = String(ex.merchant_name || '');
			const total = numVal(ex, 'total');
			const itemsLen = Array.isArray(ex.items) ? ex.items.length : 0;
			const parts = [
				merch,
				ex.receipt_date ? fmtDate(String(ex.receipt_date)) : '',
				total !== null ? fmtMoney(total) : '',
				itemsLen > 0 ? `${itemsLen} items` : ''
			].filter(Boolean);
			return parts.join(' · ') || 'Receipt extracted';
		}
		if (doc.detected_type === 'tax_form') {
			const parts = [
				String(ex.form_type || ''),
				String(ex.issuer_name || ''),
				ex.tax_year ? `TY ${ex.tax_year}` : ''
			].filter(Boolean);
			return parts.join(' · ') || 'Tax form extracted';
		}
		if (doc.detected_type === 'bill_statement') {
			const total = numVal(ex, 'total_amount');
			const parts = [
				String(ex.provider_name || ''),
				ex.statement_date ? fmtDate(String(ex.statement_date)) : '',
				total !== null ? fmtMoney(total) : ''
			].filter(Boolean);
			return parts.join(' · ') || 'Bill statement extracted';
		}
		return '';
	}

	function formatTypeLabel(raw: string): string {
		if (!raw || raw === 'pending') return 'Detecting…';
		if (raw === 'tax_form') return 'Tax Form';
		if (raw === 'bill_statement') return 'Bill Statement';
		return raw.charAt(0).toUpperCase() + raw.slice(1);
	}

	function formatStatusLabel(status: IntakeDocument['status']): string {
		if (status === 'needs_review') return 'Needs Review';
		if (status === 'applied') return 'Saved';
		return status.charAt(0).toUpperCase() + status.slice(1);
	}

	let totalInflow = $derived(
		transactions
			.filter(
				(t) =>
					!t.is_transfer &&
					t.is_cashflow_account !== false &&
					!t.is_reimbursement &&
					Number(t.amount) > 0
			)
			.reduce((sum, t) => sum + Number(t.amount), 0)
	);
	let totalOutflow = $derived(
		transactions
			.filter(
				(t) =>
					!t.is_transfer &&
					t.is_cashflow_account !== false &&
					!t.is_reimbursement &&
					Number(t.amount) < 0
			)
			.reduce((sum, t) => sum + Math.abs(Number(t.amount)), 0)
	);
	let hasAnyFilter = $derived(
		Boolean(
			filterCategoryId ||
				filterAccountId ||
				search.trim() ||
				dateFrom ||
				dateTo ||
				minAmount.trim() !== '' ||
				maxAmount.trim() !== '' ||
				cashflowOnly
		)
	);
	let activeRangeFilterCount = $derived(
		[dateFrom, dateTo, minAmount.trim(), maxAmount.trim(), cashflowOnly ? '1' : ''].filter(Boolean)
			.length
	);
	let pendingReviewCount = $derived(
		intakeDocs.filter(
			(d) => d.status === 'needs_review' || d.status === 'queued' || d.status === 'processing'
		).length
	);
</script>

<!-- Top Header & 2-Tab Switcher -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Ledger</h2>
		<div class="row card-subtitle num" style="gap: 8px; margin-top: 2px;">
			{#if activeTab === 'transactions'}
				<span>
					{transactions.length} shown · Inflow <span class="pos">{fmtMoney(totalInflow)}</span> ·
					Spending <span class="neg">{fmtMoney(totalOutflow)}</span>
				</span>
				{#if reimbursementSummary && (reimbursementSummary.outflow > 0 || reimbursementSummary.inflow > 0)}
					<span
						class="badge badge-sky num"
						title="Reimbursable outflow {fmtMoney(reimbursementSummary.outflow)} − inflow {fmtMoney(reimbursementSummary.inflow)}"
					>
						Pending Reimb: {fmtMoney(reimbursementSummary.net_pending)}
					</span>
				{/if}
			{:else}
				<span>{intakeDocs.length} intake items · {receipts.length} saved receipts</span>
			{/if}
		</div>
	</div>

	<div class="tabs" role="tablist" aria-label="Ledger sections">
		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'transactions'}
			class="tab-btn"
			class:active={activeTab === 'transactions'}
			onclick={() => switchTab('transactions')}
		>
			Transactions
		</button>
		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'docs'}
			class="tab-btn"
			class:active={activeTab === 'docs'}
			onclick={() => switchTab('docs')}
		>
			Receipts &amp; Documents
			{#if pendingReviewCount > 0}
				<span class="tab-pill num">{pendingReviewCount}</span>
			{/if}
		</button>
	</div>
</div>

{#if activeTab === 'transactions'}
	<!-- Tab 1 Action Bar -->
	<div class="row-between">
		<div class="row" style="gap: 8px;">
			<button type="button" class="btn btn-sm" onclick={() => (showRulesDrawer = true)}>
				Rules ({rules.length})
			</button>
			<button
				type="button"
				class="btn btn-sm"
				onclick={() => {
					csvSummary = null;
					showCsvModal = true;
				}}
			>
				Import CSV / OFX
			</button>
			<button
				type="button"
				class="btn btn-sm"
				onclick={() => {
					xlsxSummary = null;
					showXlsxModal = true;
				}}
			>
				Import Family Budget (.xlsx)
			</button>
		</div>
		<button type="button" class="btn btn-primary btn-sm" onclick={() => (showAddModal = true)}>
			+ Manual Transaction
		</button>
	</div>

	<!-- Filter Bar -->
	<section class="card card-compact themed-form">
		<form
			class="filter-stack"
			onsubmit={(e) => {
				e.preventDefault();
				void loadTransactions();
			}}
		>
			<div class="filter-grid">
				<input
					type="search"
					placeholder="Search merchant, description, notes…"
					bind:value={search}
				/>
				<select bind:value={filterAccountId} aria-label="Filter by account">
					<option value="">All Accounts</option>
					{#each accounts as acc (acc.id)}
						<option value={String(acc.id)}>{acc.code} — {acc.name}</option>
					{/each}
				</select>
				<select bind:value={filterCategoryId} aria-label="Filter by category">
					<option value="">All Categories</option>
					<option value="uncategorized">Uncategorized Only</option>
					{#each categories as cat (cat.id)}
						<option value={String(cat.id)}>{cat.name}</option>
					{/each}
				</select>
				<div class="row" style="gap: 6px;">
					<label class="checkbox-row" style="font-size: 12.5px;">
						<input type="checkbox" bind:checked={filterMonth} disabled={Boolean(dateFrom || dateTo)} />
						<span>{appState.month} only</span>
					</label>
					<button
						type="button"
						class="btn btn-ghost btn-sm"
						aria-expanded={showRangeFilters || activeRangeFilterCount > 0}
						onclick={() => (showRangeFilters = !showRangeFilters)}
					>
						Range{#if activeRangeFilterCount > 0} ({activeRangeFilterCount}){/if}
					</button>
					<button type="submit" class="btn btn-sm">Search</button>
					{#if hasAnyFilter}
						<button type="button" class="btn btn-ghost btn-sm" onclick={clearFilters}>
							Clear
						</button>
					{/if}
				</div>
			</div>

			{#if showRangeFilters || activeRangeFilterCount > 0}
				<div class="filter-range-row">
					<div class="range-field">
						<label for="ledger-date-from">Date From</label>
						<input
							id="ledger-date-from"
							type="date"
							bind:value={dateFrom}
							onchange={() => {
								if (dateFrom) filterMonth = false;
							}}
						/>
					</div>
					<div class="range-field">
						<label for="ledger-date-to">Date To</label>
						<input
							id="ledger-date-to"
							type="date"
							bind:value={dateTo}
							onchange={() => {
								if (dateTo) filterMonth = false;
							}}
						/>
					</div>
					<div class="range-field">
						<label for="ledger-min-amt">Min $</label>
						<input
							id="ledger-min-amt"
							type="number"
							step="0.01"
							min="0"
							placeholder="0.00"
							bind:value={minAmount}
						/>
					</div>
					<div class="range-field">
						<label for="ledger-max-amt">Max $</label>
						<input
							id="ledger-max-amt"
							type="number"
							step="0.01"
							min="0"
							placeholder="Any"
							bind:value={maxAmount}
						/>
					</div>
					<label class="checkbox-row range-cashflow-toggle" style="font-size: 12.5px;">
						<input type="checkbox" bind:checked={cashflowOnly} />
						<span>Cashflow only</span>
					</label>
				</div>
			{/if}
		</form>
	</section>

	{#if txError}
		<div class="banner banner-red">{txError}</div>
	{/if}

	<!-- Transactions Table -->
	<section class="card themed-form">
		{#if loadingTx && transactions.length === 0}
			<p class="muted" style="margin: 0;">Loading transactions…</p>
		{:else if transactions.length === 0}
			<div class="empty-state">
				No transactions match your current filters. Try unchecking "{appState.month} only", widening
				your date or dollar range, adding a manual entry, or importing CSV/OFX.
			</div>
		{:else}
			<div class="table-wrap ledger-tx-desktop">
				<table>
					<colgroup>
						<col style="width: 9%;" />
						<col style="width: 9%;" />
						<col style="width: 30%;" />
						<col style="width: 17%;" />
						<col style="width: 11%;" />
						<col style="width: 12%;" />
						<col style="width: 12%;" />
					</colgroup>
					<thead>
						<tr>
							<th>Date</th>
							<th>Account</th>
							<th>Merchant &amp; Description</th>
							<th>Category</th>
							<th>Flags</th>
							<th class="right">Amount</th>
							<th class="right">Balance</th>
						</tr>
					</thead>
					<tbody>
						{#each transactions as tx (tx.id)}
							{@const isNonCashflow = tx.is_cashflow_account === false}
							<tr
								class="clickable-tx-row"
								onclick={() => {
									if (!tx.obfuscated) editingTx = tx;
								}}
							>
								<td class="num muted" style="white-space: nowrap;">{fmtDate(tx.posted_date)}</td>
								<td>
									<span class="badge badge-sky">{tx.account_code || `#${tx.account_id}`}</span>
								</td>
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
										{#if tx.description && tx.description !== tx.merchant_name}
											<div class="dim" style="font-size: 12px;">{tx.description}</div>
										{/if}
										{#if tx.budget_line_name}
											<div style="margin-top: 3px;">
												<span class="badge badge-sky">Budget: {tx.budget_line_name}</span>
											</div>
										{/if}
									{/if}
								</td>
								<td onclick={(e) => e.stopPropagation()}>
									<select
										aria-label="Category for {tx.merchant_name}"
										value={tx.category_id ? String(tx.category_id) : ''}
										onchange={(e) =>
											updateCategory(tx, (e.currentTarget as HTMLSelectElement).value)}
										style="padding: 5px 6px; font-size: 12px; width: 100%;"
									>
										<option value="">Uncategorized</option>
										{#each categories as cat (cat.id)}
											<option value={String(cat.id)}>{cat.name}</option>
										{/each}
									</select>
								</td>
								<td onclick={(e) => e.stopPropagation()}>
									<div class="row" style="gap: 5px;">
										{#if isNonCashflow}
											<span class="badge">Non-Cashflow</span>
										{/if}
										{#if tx.is_pending}
											<span class="badge badge-amber">Pending</span>
										{/if}
										<button
											type="button"
											class="badge"
											class:badge-violet={tx.is_transfer}
											style="cursor: pointer;"
											title="Click to toggle transfer exclusion"
											onclick={() => toggleTransfer(tx)}
										>
											{tx.is_transfer ? 'Transfer' : 'Std'}
										</button>
										<button
											type="button"
											class="badge"
											class:badge-sky={Boolean(tx.is_reimbursement)}
											style="cursor: pointer;"
											disabled={togglingReimbId === tx.id}
											title="Click to toggle employer reimbursement exclusion"
											onclick={() => toggleReimbursement(tx)}
										>
											Reimbursable
										</button>
										{#if tx.has_receipt || tx.receipt_id}
											<button
												type="button"
												class="badge badge-green"
												style="cursor: pointer;"
												onclick={() => openReceiptForTx(tx)}
											>
												Receipt ↗
											</button>
										{/if}
									</div>
								</td>
								<td
									class="right num"
									class:dim={isNonCashflow}
									class:pos={!isNonCashflow && Number(tx.amount) > 0}
									class:neg={!isNonCashflow && Number(tx.amount) < 0}
									style="font-weight: 700; white-space: nowrap;"
								>
									{fmtSignedMoney(tx.amount)}
								</td>
								<td class="right num muted" style="white-space: nowrap;">
									{#if tx.running_balance != null}
										<span class:dim={Boolean(tx.running_balance_pending)}>
											{fmtMoney(tx.running_balance)}
										</span>
										{#if tx.running_balance_pending}
											<div class="dim" style="font-size: 10px; line-height: 1.1;">Pending</div>
										{/if}
									{:else}
										<span class="dim">—</span>
									{/if}
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>

			<!-- Mobile 2-line responsive ledger cards (Amount never clipped) -->
			<div class="ledger-tx-mobile">
				{#each transactions as tx (tx.id)}
					{@const isNonCashflow = tx.is_cashflow_account === false}
					<button
						type="button"
						class="mobile-tx-card"
						onclick={() => {
							if (!tx.obfuscated) editingTx = tx;
						}}
					>
						<div class="mobile-tx-top">
							{#if tx.obfuscated}
								<span class="obfuscated-pill" title="Obfuscated by account owner">••••••••••</span>
							{:else}
								<span class="mobile-tx-merchant">{tx.merchant_name || tx.description}</span>
							{/if}
							<div class="stack" style="align-items: flex-end; gap: 1px;">
								<strong
									class="mobile-tx-amt num"
									class:dim={isNonCashflow}
									class:pos={!isNonCashflow && Number(tx.amount) > 0}
									class:neg={!isNonCashflow && Number(tx.amount) < 0}
								>
									{fmtSignedMoney(tx.amount)}
								</strong>
								{#if tx.running_balance != null}
									<span class="dim num" style="font-size: 11px;">
										Bal {fmtMoney(tx.running_balance)}{tx.running_balance_pending ? ' (pend.)' : ''}
									</span>
								{/if}
							</div>
						</div>
						<div class="mobile-tx-meta">
							<span class="num">{fmtDate(tx.posted_date)}</span>
							<span class="badge badge-sky">{tx.account_code || `#${tx.account_id}`}</span>
							<span class="badge">{tx.category_name || 'Uncategorized'}</span>
							{#if tx.budget_line_name}
								<span class="badge badge-sky">Budget: {tx.budget_line_name}</span>
							{/if}
							{#if tx.is_transfer}
								<span class="badge badge-violet">Transfer</span>
							{/if}
							{#if tx.is_reimbursement}
								<span class="badge badge-sky">Reimbursable</span>
							{/if}
							{#if tx.is_pending}
								<span class="badge badge-amber">Pending</span>
							{/if}
						</div>
					</button>
				{/each}
			</div>
		{/if}
	</section>
{:else}
	<!-- Tab 2: Receipts & Documents -->
	<section class="card card-compact">
		<div class="row-between">
			<div class="row" style="gap: 8px;">
				<button
					type="button"
					class="btn btn-primary btn-sm"
					onclick={() => appState.openIntake('receipt')}
				>
					+ Scan Receipt
				</button>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => appState.openIntake('paystub')}
				>
					+ Import Paystub
				</button>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => appState.openIntake('auto')}
				>
					+ Scan Tax Form / Bill
				</button>
			</div>
			<button
				type="button"
				class="btn btn-ghost btn-sm"
				disabled={loadingIntake || loadingReceipts}
				onclick={refreshDocsTab}
			>
				{loadingIntake || loadingReceipts ? 'Refreshing…' : 'Refresh Queue'}
			</button>
		</div>
	</section>

	{#if intakeError}
		<div class="banner banner-red">{intakeError}</div>
	{/if}

	<!-- AI Document Intake Queue -->
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">
					AI Document Intake Queue
					<span class="badge">{intakeDocs.length}</span>
				</h3>
				<p class="card-subtitle">
					Camera uploads, PDFs, and Gmail-ingested documents parsed in the background
				</p>
			</div>
		</div>

		{#if loadingIntake && intakeDocs.length === 0}
			<p class="muted" style="margin: 0;">Loading intake queue…</p>
		{:else if intakeDocs.length === 0}
			<div class="empty-state">
				No documents in the intake queue yet. Use <strong>+ Scan Receipt</strong>,
				<strong>+ Import Paystub</strong>, or Gmail auto-sync to queue documents for AI extraction.
			</div>
		{:else}
			<div class="stack" style="gap: 10px;">
				{#each intakeDocs as doc (doc.id)}
					{@const summaryText = docSummaryLine(doc)}
					<div class="intake-card" class:needs-review={doc.status === 'needs_review'}>
						<div class="row-between">
							<div class="row" style="gap: 7px;">
								<span
									class="badge"
									class:badge-sky={doc.detected_type === 'paystub' || doc.detected_type === 'receipt'}
									class:badge-violet={doc.detected_type === 'tax_form'}
									class:badge-amber={doc.detected_type === 'bill_statement'}
								>
									{formatTypeLabel(doc.detected_type)}
								</span>
								<span
									class="badge"
									class:badge-amber={doc.status === 'queued' || doc.status === 'processing'}
									class:badge-sky={doc.status === 'needs_review'}
									class:badge-green={doc.status === 'applied'}
									class:badge-red={doc.status === 'failed'}
								>
									{formatStatusLabel(doc.status)}
								</span>
								<span class="badge">{doc.source}</span>
								{#if doc.confidence != null && doc.confidence > 0}
									<span class="dim num" style="font-size: 11.5px;">
										{Math.round(Number(doc.confidence) * 100)}% conf
									</span>
								{/if}
							</div>
							<span class="dim num" style="font-size: 11.5px;">{fmtDateTime(doc.created_at)}</span>
						</div>

						<div class="row-between" style="align-items: flex-start;">
							<div style="min-width: 0; flex: 1;">
								<div style="font-weight: 600; word-break: break-word;">{doc.filename}</div>
								{#if summaryText}
									<div class="muted num" style="font-size: 12.5px; margin-top: 2px;">
										{summaryText}
									</div>
								{/if}
								{#if doc.user_instructions}
									<div class="instr-pill">
										Instructions: {doc.user_instructions}
									</div>
								{/if}
								{#if doc.status === 'failed' && doc.error_message}
									<div class="neg" style="font-size: 12.5px; margin-top: 4px;">
										{doc.error_message}
									</div>
								{/if}
							</div>

							<div class="row" style="gap: 6px; flex-shrink: 0;">
								{#if doc.status === 'needs_review'}
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={confirmingDocId === doc.id}
										onclick={() => confirmIntakeDoc(doc)}
									>
										{confirmingDocId === doc.id ? 'Saving…' : 'Confirm & Save'}
									</button>
								{/if}
								{#if doc.status !== 'applied'}
									<button
										type="button"
										class="btn btn-xs"
										onclick={() => openReprocessEditor(doc)}
									>
										Reprocess
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-danger btn-xs"
									disabled={deletingDocId === doc.id}
									onclick={() => deleteIntakeDoc(doc.id)}
								>
									Delete
								</button>
							</div>
						</div>

						{#if editingReprocessId === doc.id}
							<div class="reprocess-panel themed-form">
								<div class="form-row">
									<div class="field">
										<label for="reproc-hint-{doc.id}">Document Hint</label>
										<select id="reproc-hint-{doc.id}" bind:value={reprocessHint}>
											<option value="auto">Auto-Detect</option>
											<option value="paystub">Paystub</option>
											<option value="receipt">Receipt</option>
											<option value="tax_form">Tax Form</option>
											<option value="bill_statement">Bill Statement</option>
										</select>
									</div>
									<div class="field">
										<label for="reproc-inst-{doc.id}">Instructions for AI</label>
										<input
											id="reproc-inst-{doc.id}"
											type="text"
											placeholder="e.g. Ignore employer HSA column, use net deposit date…"
											bind:value={reprocessInstructions}
										/>
									</div>
								</div>
								<div class="row" style="justify-content: flex-end; gap: 8px; margin-top: 8px;">
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										onclick={() => (editingReprocessId = null)}
									>
										Cancel
									</button>
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={reprocessingDocId === doc.id}
										onclick={() => submitReprocess(doc.id)}
									>
										{reprocessingDocId === doc.id ? 'Reprocessing…' : 'Run AI Reprocess'}
									</button>
								</div>
							</div>
						{/if}
					</div>
				{/each}
			</div>
		{/if}
	</section>

	<!-- Saved Receipts (Expandable Cards) -->
	<section class="card themed-form">
		<div class="card-header">
			<div>
				<h3 class="card-title">
					Saved Receipts
					<span class="badge">{receipts.length}</span>
				</h3>
				<p class="card-subtitle">
					Click any receipt card to inspect itemized line items, unit prices, and matched ledger entries
				</p>
			</div>
			<form
				class="row"
				style="gap: 6px;"
				onsubmit={(e) => {
					e.preventDefault();
					void loadReceipts();
				}}
			>
				<input
					type="search"
					placeholder="Search merchant or item…"
					bind:value={receiptSearch}
					style="width: 220px;"
				/>
				<button type="submit" class="btn btn-sm">Filter</button>
			</form>
		</div>

		{#if loadingReceipts && receipts.length === 0}
			<p class="muted" style="margin: 0;">Loading receipts…</p>
		{:else if receipts.length === 0}
			<div class="empty-state">
				No saved receipts found. Scan a receipt above to extract line items and auto-match to your
				ledger!
			</div>
		{:else}
			<div class="stack" style="gap: 10px;">
				{#each receipts as r (r.id)}
					{@const isExpanded = Boolean(expandedReceiptIds[r.id])}
					<div class="receipt-card" class:expanded={isExpanded}>
						<div class="receipt-card-top">
							<button
								type="button"
								class="receipt-toggle"
								aria-expanded={isExpanded}
								onclick={() => toggleReceiptExpand(r.id)}
							>
								<span class="chevron" class:open={isExpanded}>▸</span>
								<div style="min-width: 0; text-align: left;">
									<div class="row" style="gap: 8px;">
										<strong style="font-size: 14.5px;">{r.merchant_name}</strong>
										{#if r.matched_transaction_id}
											<span class="badge badge-green">
												Matched Tx #{r.matched_transaction_id}
												{#if r.matched_tx_date}
													· {fmtDate(r.matched_tx_date)}
												{/if}
											</span>
										{:else}
											<span class="badge badge-amber">{r.status || 'unmatched'}</span>
										{/if}
									</div>
									<div class="muted num" style="font-size: 12px; margin-top: 2px;">
										{fmtDate(r.receipt_date)} · {r.items?.length ?? r.item_count ?? 0} line items
										{#if r.payment_method}
											· {r.payment_method}
											{#if r.card_last4} ••••{r.card_last4}{/if}
										{/if}
									</div>
								</div>
							</button>

							<div class="row" style="gap: 10px; flex-shrink: 0;">
								<strong class="num" style="font-size: 16px;">{fmtMoney(r.total)}</strong>
								<button
									type="button"
									class="btn btn-danger btn-xs"
									disabled={deletingReceiptId === r.id}
									onclick={() => deleteReceipt(r.id)}
								>
									Delete
								</button>
							</div>
						</div>

						{#if isExpanded}
							<div class="receipt-details">
								<div class="totals-bar num">
									<div>
										<span class="dim">Subtotal</span>
										<strong>{r.subtotal != null ? fmtMoney(r.subtotal) : '—'}</strong>
									</div>
									<div>
										<span class="dim">Tax</span>
										<strong>{r.tax != null ? fmtMoney(r.tax) : '—'}</strong>
									</div>
									<div>
										<span class="dim">Tip</span>
										<strong>{r.tip != null ? fmtMoney(r.tip) : '—'}</strong>
									</div>
									<div>
										<span class="dim">Total</span>
										<strong class="pos">{fmtMoney(r.total)}</strong>
									</div>
								</div>

								{#if r.matched_transaction_id && r.matched_tx_merchant}
									<div class="banner banner-green" style="margin-top: 10px; padding: 8px 12px; font-size: 12.5px;">
										<span>
											Linked Ledger Transaction: <strong>{r.matched_tx_merchant}</strong>
											{#if r.matched_tx_date} on {fmtDate(r.matched_tx_date)}{/if}
										</span>
										{#if r.matched_tx_amount != null}
											<strong class="num">{fmtSignedMoney(r.matched_tx_amount)}</strong>
										{/if}
									</div>
								{/if}

								{#if !r.items || r.items.length === 0}
									<div class="empty-state" style="margin-top: 10px; padding: 16px;">
										No itemized line items stored on this receipt.
									</div>
								{:else}
									<div class="table-wrap" style="margin-top: 10px;">
										<table>
											<thead>
												<tr>
													<th>Item</th>
													<th>Category</th>
													<th class="right">Qty</th>
													<th class="right">Unit Price</th>
													<th class="right">Line Total</th>
												</tr>
											</thead>
											<tbody>
												{#each r.items as item (item.id)}
													<tr>
														<td>
															<div style="font-weight: 600;">
																{item.normalized_name || item.raw_name}
															</div>
															{#if item.normalized_name && item.raw_name !== item.normalized_name}
																<div class="dim mono" style="font-size: 11px;">
																	{item.raw_name}
																</div>
															{/if}
														</td>
														<td>
															<span class="badge">
																{item.category_name || item.category_hint || 'Item'}
															</span>
														</td>
														<td class="right num">{item.quantity} {item.unit}</td>
														<td class="right num">
															{item.unit_price != null ? fmtMoney(item.unit_price) : '—'}
														</td>
														<td class="right num" style="font-weight: 700;">
															{fmtMoney(item.line_total)}
														</td>
													</tr>
												{/each}
											</tbody>
										</table>
									</div>
								{/if}
							</div>
						{/if}
					</div>
				{/each}
			</div>
		{/if}
	</section>
{/if}

<!-- Manual Transaction Modal -->
{#if showAddModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add Manual Transaction">
		<form class="modal themed-form" onsubmit={createTransaction}>
			<div class="modal-header">
				<h3 class="modal-title">Add Manual Transaction</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddModal = false)}>
					✕
				</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="t-acc">Account</label>
					<select id="t-acc" required bind:value={txAccountId}>
						{#each accounts as acc (acc.id)}
							<option value={String(acc.id)}>{acc.code} — {acc.name}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="t-date">Posted Date</label>
					<input id="t-date" type="date" required bind:value={txDate} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="t-amt">Amount (negative for expense, positive for income)</label>
					<input
						id="t-amt"
						type="number"
						step="0.01"
						required
						placeholder="-64.25"
						bind:value={txAmount}
					/>
				</div>
				<div class="field">
					<label for="t-cat">Category</label>
					<select id="t-cat" bind:value={txCategoryId}>
						<option value="">Auto / Uncategorized</option>
						{#each categories as cat (cat.id)}
							<option value={String(cat.id)}>{cat.name}</option>
						{/each}
					</select>
				</div>
			</div>
			<div class="field">
				<label for="t-merch">Merchant</label>
				<input
					id="t-merch"
					type="text"
					required
					placeholder="e.g. Costco Wholesale"
					bind:value={txMerchant}
				/>
			</div>
			<div class="field">
				<label for="t-desc">Description</label>
				<input id="t-desc" type="text" bind:value={txDescription} />
			</div>
			<div class="field">
				<label for="t-notes">Notes</label>
				<input id="t-notes" type="text" bind:value={txNotes} />
			</div>
			<label class="checkbox-row">
				<input type="checkbox" bind:checked={txIsTransfer} />
				<span>Mark as internal transfer / credit card payment</span>
			</label>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAddModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingTx}>
					{savingTx ? 'Saving…' : 'Save Transaction'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- CSV / OFX Import Modal -->
{#if showCsvModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Import Bank Statement">
		<form class="modal themed-form" onsubmit={uploadCsvOrOfx}>
			<div class="modal-header">
				<h3 class="modal-title">Import Bank CSV / OFX / QFX</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showCsvModal = false)}>
					✕
				</button>
			</div>
			<p class="muted" style="margin: 0; font-size: 13px;">
				Supports Wells Fargo, Chase, Capital One, Fidelity, and standard OFX/QFX downloads. Duplicate
				transactions are skipped automatically.
			</p>
			<div class="field">
				<label for="imp-acc">Destination Account</label>
				<select id="imp-acc" required bind:value={importAccountId}>
					{#each accounts as acc (acc.id)}
						<option value={String(acc.id)}>{acc.code} — {acc.name}</option>
					{/each}
				</select>
			</div>
			<div class="field">
				<label for="imp-file">Statement File (.csv, .ofx, .qfx)</label>
				<input
					id="imp-file"
					type="file"
					accept=".csv,.ofx,.qfx"
					required
					onchange={(e) => {
						importFile = (e.currentTarget as HTMLInputElement).files?.[0] ?? null;
					}}
				/>
			</div>
			{#if csvSummary}
				<div class="banner banner-green">
					<div class="stack" style="gap: 4px;">
						<strong>Import Complete</strong>
						<span class="mono" style="font-size: 12px;">{JSON.stringify(csvSummary)}</span>
					</div>
				</div>
			{/if}
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showCsvModal = false)}>Close</button>
				<button type="submit" class="btn btn-primary" disabled={importingCsv || !importFile}>
					{importingCsv ? 'Importing…' : 'Upload & Import'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Family Budget XLSX Import Modal -->
{#if showXlsxModal}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Import Family Budget Workbook"
	>
		<form class="modal themed-form" onsubmit={uploadXlsx}>
			<div class="modal-header">
				<h3 class="modal-title">Import Family Budget Workbook (.xlsx)</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showXlsxModal = false)}>
					✕
				</button>
			</div>
			<p class="muted" style="margin: 0; font-size: 13px;">
				Upload your 2025/2026 Family Budget Excel workbook to seed accounts, monthly bills, annual
				sinking funds, income sources, scenarios, and autopay directory entries.
			</p>
			<div class="field">
				<label for="xlsx-file">Excel Workbook (.xlsx)</label>
				<input
					id="xlsx-file"
					type="file"
					accept=".xlsx"
					required
					onchange={(e) => {
						xlsxFile = (e.currentTarget as HTMLInputElement).files?.[0] ?? null;
					}}
				/>
			</div>
			{#if xlsxSummary}
				<div class="banner banner-green">
					<div class="stack" style="gap: 6px; width: 100%;">
						<strong>Workbook Import Summary</strong>
						<div class="grid-2" style="gap: 6px;">
							{#each Object.entries(xlsxSummary) as [k, v] (k)}
								<div class="row-between" style="font-size: 12.5px;">
									<span class="muted">{k.replaceAll('_', ' ')}</span>
									<strong class="num">
										{typeof v === 'object' ? JSON.stringify(v) : String(v)}
									</strong>
								</div>
							{/each}
						</div>
					</div>
				</div>
			{/if}
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showXlsxModal = false)}>Close</button>
				<button type="submit" class="btn btn-primary" disabled={importingXlsx || !xlsxFile}>
					{importingXlsx ? 'Importing Workbook…' : 'Import Workbook'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Categorization Rules Drawer -->
{#if showRulesDrawer}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Categorization Rules">
		<div class="modal modal-lg themed-form">
			<div class="modal-header">
				<h3 class="modal-title">Categorization Rules</h3>
				<div class="row" style="gap: 8px;">
					<button
						type="button"
						class="btn btn-sm"
						disabled={applyingRules}
						onclick={applyRulesNow}
					>
						{applyingRules ? 'Applying…' : 'Apply Rules Now'}
					</button>
					<button
						type="button"
						class="btn btn-ghost btn-xs"
						onclick={() => (showRulesDrawer = false)}
					>
						✕
					</button>
				</div>
			</div>

			<form class="stack" onsubmit={createRule}>
				<div class="form-row-3">
					<div class="field">
						<label for="r-pat">Match Keyword / Regex</label>
						<input
							id="r-pat"
							type="text"
							required
							placeholder="e.g. COSTCO"
							bind:value={rulePattern}
						/>
					</div>
					<div class="field">
						<label for="r-field">Match Field</label>
						<select id="r-field" bind:value={ruleField}>
							<option value="merchant">Merchant</option>
							<option value="description">Description</option>
							<option value="any">Any</option>
						</select>
					</div>
					<div class="field">
						<div class="row-between" style="gap: 6px;">
							<label for="r-cat">Assign Category</label>
							<CategoryQuickAdd
								{categories}
								compact={true}
								onCreated={(cat) => {
									handleCategoryCreated(cat);
									ruleCategoryId = String(cat.id);
								}}
							/>
						</div>
						<select id="r-cat" required bind:value={ruleCategoryId}>
							{#each categories as cat (cat.id)}
								<option value={String(cat.id)}>{cat.name}</option>
							{/each}
						</select>
					</div>
				</div>
				<div class="row-between">
					<label class="checkbox-row">
						<input type="checkbox" bind:checked={ruleMarkTransfer} />
						<span>Mark matched transactions as transfers</span>
					</label>
					<button type="submit" class="btn btn-primary btn-sm" disabled={savingRule}>
						{savingRule ? 'Adding…' : '+ Add Rule'}
					</button>
				</div>
			</form>

			{#if rules.length === 0}
				<div class="empty-state">No categorization rules configured yet.</div>
			{:else}
				<div class="table-wrap">
					<table>
						<thead>
							<tr>
								<th>Pattern</th>
								<th>Field</th>
								<th>Category</th>
								<th>Transfer</th>
								<th></th>
							</tr>
						</thead>
						<tbody>
							{#each rules as r (r.id)}
								<tr>
									<td class="mono">{r.match_pattern}</td>
									<td><span class="badge">{r.match_field}</span></td>
									<td>
										{r.category_name ||
											categories.find((c) => c.id === r.category_id)?.name ||
											r.category_id}
									</td>
									<td>{r.mark_transfer ? 'Yes' : 'No'}</td>
									<td class="right">
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => deleteRule(r.id)}
										>
											✕
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</div>
	</div>
{/if}

<!-- Linked Receipt Modal -->
{#if loadingReceipt || viewingReceipt}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Linked Receipt Details">
		<div class="modal modal-lg">
			<div class="modal-header">
				<h3 class="modal-title">
					{viewingReceipt ? `${viewingReceipt.merchant_name} Receipt` : 'Loading Receipt…'}
				</h3>
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					onclick={() => {
						viewingReceipt = null;
						loadingReceipt = false;
					}}
				>
					✕
				</button>
			</div>
			{#if viewingReceipt}
				<div class="row-between num">
					<span class="muted">{fmtDate(viewingReceipt.receipt_date)}</span>
					<strong>Total {fmtMoney(viewingReceipt.total)}</strong>
				</div>
				{#if !viewingReceipt.items || viewingReceipt.items.length === 0}
					<div class="empty-state">No line items stored on this receipt.</div>
				{:else}
					<div class="table-wrap">
						<table>
							<thead>
								<tr>
									<th>Item</th>
									<th class="right">Qty</th>
									<th class="right">Unit Price</th>
									<th class="right">Line Total</th>
								</tr>
							</thead>
							<tbody>
								{#each viewingReceipt.items as item (item.id)}
									<tr>
										<td>
											<div>{item.normalized_name || item.raw_name}</div>
											{#if item.category_name}
												<span class="dim" style="font-size: 11.5px;">{item.category_name}</span>
											{/if}
										</td>
										<td class="right num">{item.quantity} {item.unit}</td>
										<td class="right num">
											{item.unit_price != null ? fmtMoney(item.unit_price) : '—'}
										</td>
										<td class="right num" style="font-weight: 600;">
											{fmtMoney(item.line_total)}
										</td>
									</tr>
								{/each}
							</tbody>
						</table>
					</div>
				{/if}
			{/if}
		</div>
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

	.filter-stack {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.filter-grid {
		display: grid;
		grid-template-columns: 1.4fr 1fr 1fr auto;
		gap: 10px;
		align-items: center;
	}

	.filter-range-row {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr)) auto;
		gap: 10px;
		align-items: end;
		padding-top: 10px;
		border-top: 1px solid var(--border);
	}

	.range-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	.range-field label {
		font-size: 11.5px;
		font-weight: 600;
		color: var(--text-muted);
	}

	.range-cashflow-toggle {
		padding-bottom: 8px;
		white-space: nowrap;
	}

	@media (max-width: 960px) {
		.filter-grid {
			grid-template-columns: 1fr 1fr;
		}
		.filter-range-row {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.range-cashflow-toggle {
			padding-bottom: 0;
		}
	}

	@media (max-width: 600px) {
		.filter-grid {
			grid-template-columns: 1fr;
		}
		.filter-range-row {
			grid-template-columns: 1fr;
		}
	}

	.tab-pill {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		margin-left: 5px;
		border-radius: 999px;
		background: var(--emerald);
		color: var(--bg);
		font-size: 11px;
		font-weight: 700;
	}

	.intake-card {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 13px 14px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
	}

	.intake-card.needs-review {
		border-color: var(--emerald-border);
	}

	.instr-pill {
		margin-top: 5px;
		padding: 4px 8px;
		border-radius: 7px;
		background: var(--surface-solid);
		border: 1px solid var(--border);
		color: var(--text-muted);
		font-size: 12px;
		display: inline-block;
	}

	.reprocess-panel {
		margin-top: 4px;
		padding: 11px 12px;
		border-radius: 10px;
		background: var(--surface-solid);
		border: 1px solid var(--border-strong);
	}

	.receipt-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		overflow: hidden;
		transition: border-color 0.14s ease;
	}

	.receipt-card.expanded {
		border-color: var(--emerald-border);
	}

	.receipt-card-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		padding: 12px 14px;
	}

	.receipt-toggle {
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

	.receipt-details {
		padding: 0 14px 14px;
		border-top: 1px solid var(--border);
		background: var(--surface-solid);
	}

	.totals-bar {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 10px;
		margin-top: 12px;
		padding: 10px 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 10px;
	}

	.totals-bar div {
		display: flex;
		flex-direction: column;
		gap: 2px;
		font-size: 12px;
	}

	@media (max-width: 640px) {
		.totals-bar {
			grid-template-columns: repeat(2, 1fr);
		}
		.receipt-card-top {
			flex-direction: column;
			align-items: stretch;
		}
	}

	.clickable-tx-row {
		cursor: pointer;
	}
	.clickable-tx-row:hover {
		background: var(--surface-hover);
	}
	.ledger-tx-mobile {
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
		.ledger-tx-desktop {
			display: none;
		}
		.ledger-tx-mobile {
			display: flex;
			flex-direction: column;
			gap: 8px;
		}
	}
</style>

<TransactionEditModal
	transaction={editingTx}
	{categories}
	onClose={() => (editingTx = null)}
	onSaved={handleTxModalSaved}
	onCategoryCreated={handleCategoryCreated}
/>
