<script lang="ts">
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		fmtSignedMoney,
		type Account,
		type CategorizationRule,
		type Category,
		type Receipt,
		type Transaction
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	let transactions = $state<Transaction[]>([]);
	let accounts = $state<Account[]>([]);
	let categories = $state<Category[]>([]);
	let rules = $state<CategorizationRule[]>([]);
	let loading = $state(true);
	let errorMsg = $state('');

	// Filters
	let search = $state('');
	let filterMonth = $state(true);
	let filterAccountId = $state('');
	let filterCategoryId = $state('');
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

	// Receipt preview modal (when clicking receipt badge on a transaction)
	let viewingReceipt = $state<Receipt | null>(null);
	let loadingReceipt = $state(false);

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
		loading = true;
		errorMsg = '';
		try {
			const params = new URLSearchParams();
			if (filterMonth && appState.month) params.set('month', appState.month);
			if (filterAccountId) params.set('account_id', filterAccountId);
			if (filterCategoryId === 'uncategorized') {
				params.set('uncategorized', 'true');
			} else if (filterCategoryId) {
				params.set('category_id', filterCategoryId);
			}
			if (search.trim()) params.set('q', search.trim());
			params.set('limit', '200');
			const res = await apiFetch<{ items?: Transaction[] } | Transaction[]>(
				`/api/transactions?${params.toString()}`
			);
			transactions = Array.isArray(res) ? res : (res.items ?? []);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load transactions.';
		} finally {
			loading = false;
		}
	}

	function clearFilters() {
		search = '';
		filterAccountId = '';
		filterCategoryId = '';
		lastAppliedSearch = '';
		if ($page.url.search) {
			void goto('/transactions', { replaceState: true, noScroll: true });
		}
	}

	$effect(() => {
		const qs = $page.url.search;
		if (qs && qs !== lastAppliedSearch) {
			lastAppliedSearch = qs;
			const sp = $page.url.searchParams;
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

	$effect(() => {
		void appState.dataVersion;
		void loadMeta();
	});

	$effect(() => {
		// Re-run whenever global month, filters, or MCP mutations change
		const _m = appState.month;
		const _fm = filterMonth;
		const _a = filterAccountId;
		const _c = filterCategoryId;
		const _v = appState.dataVersion;
		void _m;
		void _fm;
		void _a;
		void _c;
		void _v;
		void loadTransactions();
	});

	async function updateCategory(tx: Transaction, newCatIdStr: string) {
		const catId = newCatIdStr ? Number(newCatIdStr) : null;
		try {
			await apiFetch(`/api/transactions/${tx.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ category_id: catId })
			});
			const cat = categories.find((c) => c.id === catId);
			transactions = transactions.map((row) =>
				row.id === tx.id
					? { ...row, category_id: catId, category_name: cat?.name ?? 'Uncategorized' }
					: row
			);
			appState.notify('Category updated');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update category', 'err');
		}
	}

	async function toggleTransfer(tx: Transaction) {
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
					notes: txNotes.trim(),
					source: 'manual'
				})
			});
			showAddModal = false;
			txAmount = '';
			txMerchant = '';
			txDescription = '';
			txNotes = '';
			txIsTransfer = false;
			appState.notify('Transaction added');
			await loadTransactions();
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
			await loadTransactions();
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
			await loadMeta();
			await loadTransactions();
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
			const endpoint = tx.receipt_id
				? `/api/receipts/${tx.receipt_id}`
				: `/api/receipts?transaction_id=${tx.id}`;
			const res = await apiFetch<Receipt | { items?: Receipt[] } | Receipt[]>(endpoint);
			if (Array.isArray(res)) {
				viewingReceipt = res[0] ?? null;
			} else if ('items' in res && Array.isArray(res.items) && !('merchant_name' in res)) {
				viewingReceipt = res.items[0] ?? null;
			} else {
				viewingReceipt = res as Receipt;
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

	async function deleteRule(id: number) {
		try {
			await apiFetch(`/api/rules/${id}`, { method: 'DELETE' });
			rules = rules.filter((r) => r.id !== id);
			appState.notify('Rule removed');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete rule', 'err');
		}
	}

	let totalInflow = $derived(
		transactions
			.filter((t) => !t.is_transfer && t.amount > 0)
			.reduce((sum, t) => sum + Number(t.amount), 0)
	);
	let totalOutflow = $derived(
		transactions
			.filter((t) => !t.is_transfer && t.amount < 0)
			.reduce((sum, t) => sum + Math.abs(Number(t.amount)), 0)
	);
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Transaction Ledger &amp; Importers</h2>
		<p class="card-subtitle num">
			{transactions.length} shown · Inflow <span class="pos">{fmtMoney(totalInflow)}</span> · Spending
			<span class="neg">{fmtMoney(totalOutflow)}</span>
		</p>
	</div>
	<div class="row">
		<button type="button" class="btn btn-sm" onclick={() => (showRulesDrawer = true)}>
			Rules ({rules.length})
		</button>
		<button type="button" class="btn btn-sm" onclick={() => { csvSummary = null; showCsvModal = true; }}>
			Import CSV / OFX
		</button>
		<button type="button" class="btn btn-sm" onclick={() => { xlsxSummary = null; showXlsxModal = true; }}>
			Import Family Budget (.xlsx)
		</button>
		<button type="button" class="btn btn-primary btn-sm" onclick={() => (showAddModal = true)}>
			+ Manual Transaction
		</button>
	</div>
</div>

<!-- Filter Bar -->
<section class="card card-compact">
	<form
		class="filter-grid"
		onsubmit={(e) => {
			e.preventDefault();
			void loadTransactions();
		}}
	>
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
		<div class="row">
			<label class="checkbox-row" style="font-size: 12.5px;">
				<input type="checkbox" bind:checked={filterMonth} />
				<span>{appState.month} only</span>
			</label>
			<button type="submit" class="btn btn-sm">Search</button>
			{#if filterCategoryId || filterAccountId || search.trim()}
				<button type="button" class="btn btn-ghost btn-sm" onclick={clearFilters}>Clear</button>
			{/if}
		</div>
	</form>
</section>

{#if errorMsg}
	<div class="banner banner-red">{errorMsg}</div>
{/if}

<section class="card">
	{#if loading && transactions.length === 0}
		<p class="muted" style="margin: 0;">Loading transactions…</p>
	{:else if transactions.length === 0}
		<div class="empty-state">
			No transactions match your current filters. Try unchecking "{appState.month} only", adding a manual entry, or importing CSV/OFX.
		</div>
	{:else}
		<div class="table-wrap">
			<table>
				<thead>
					<tr>
						<th>Date</th>
						<th>Account</th>
						<th>Merchant &amp; Description</th>
						<th>Category</th>
						<th>Flags</th>
						<th class="right">Amount</th>
					</tr>
				</thead>
				<tbody>
					{#each transactions as tx (tx.id)}
						<tr>
							<td class="num muted" style="white-space: nowrap;">{fmtDate(tx.posted_date)}</td>
							<td><span class="badge badge-sky">{tx.account_code || `#${tx.account_id}`}</span></td>
							<td>
								<div style="font-weight: 600;">{tx.merchant_name || tx.description}</div>
								{#if tx.description && tx.description !== tx.merchant_name}
									<div class="dim" style="font-size: 12px;">{tx.description}</div>
								{/if}
							</td>
							<td style="min-width: 185px;">
								<select
									aria-label="Category for {tx.merchant_name}"
									value={tx.category_id ? String(tx.category_id) : ''}
									onchange={(e) => updateCategory(tx, (e.currentTarget as HTMLSelectElement).value)}
									style="padding: 5px 8px; font-size: 12.5px;"
								>
									<option value="">Uncategorized</option>
									{#each categories as cat (cat.id)}
										<option value={String(cat.id)}>{cat.name}</option>
									{/each}
								</select>
							</td>
							<td>
								<div class="row" style="gap: 5px;">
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
									{#if tx.has_receipt}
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
								class:pos={tx.amount > 0}
								class:neg={tx.amount < 0}
								style="font-weight: 700; white-space: nowrap;"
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

<!-- Manual Transaction Modal -->
{#if showAddModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={createTransaction}>
			<div class="modal-header">
				<h3 class="modal-title">Add Manual Transaction</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddModal = false)}>✕</button>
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
					<input id="t-amt" type="number" step="0.01" required placeholder="-64.25" bind:value={txAmount} />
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
				<input id="t-merch" type="text" required placeholder="e.g. Costco Wholesale" bind:value={txMerchant} />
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
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={uploadCsvOrOfx}>
			<div class="modal-header">
				<h3 class="modal-title">Import Bank CSV / OFX / QFX</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showCsvModal = false)}>✕</button>
			</div>
			<p class="muted" style="margin: 0; font-size: 13px;">
				Supports Wells Fargo, Chase, Capital One, Fidelity, and standard OFX/QFX downloads. Duplicate transactions are skipped automatically.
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
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={uploadXlsx}>
			<div class="modal-header">
				<h3 class="modal-title">Import Family Budget Workbook (.xlsx)</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showXlsxModal = false)}>✕</button>
			</div>
			<p class="muted" style="margin: 0; font-size: 13px;">
				Upload your 2025/2026 Family Budget Excel workbook to seed accounts, monthly bills, annual sinking funds, income sources, scenarios, and autopay directory entries.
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
									<strong class="num">{typeof v === 'object' ? JSON.stringify(v) : String(v)}</strong>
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
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<div class="modal modal-lg">
			<div class="modal-header">
				<h3 class="modal-title">Categorization Rules</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showRulesDrawer = false)}>✕</button>
			</div>

			<form class="stack" onsubmit={createRule}>
				<div class="form-row-3">
					<div class="field">
						<label for="r-pat">Match Keyword / Regex</label>
						<input id="r-pat" type="text" required placeholder="e.g. COSTCO" bind:value={rulePattern} />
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
						<label for="r-cat">Assign Category</label>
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
									<td>{r.category_name || categories.find((c) => c.id === r.category_id)?.name || r.category_id}</td>
									<td>{r.mark_transfer ? 'Yes' : 'No'}</td>
									<td class="right">
										<button type="button" class="btn btn-ghost btn-xs" onclick={() => deleteRule(r.id)}>✕</button>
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
	<div class="modal-backdrop" role="dialog" aria-modal="true">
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
									<td class="right num">{item.unit_price != null ? fmtMoney(item.unit_price) : '—'}</td>
									<td class="right num" style="font-weight: 600;">{fmtMoney(item.line_total)}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.filter-grid {
		display: grid;
		grid-template-columns: 1.5fr 1fr 1fr auto;
		gap: 10px;
		align-items: center;
	}

	@media (max-width: 960px) {
		.filter-grid {
			grid-template-columns: 1fr 1fr;
		}
	}

	@media (max-width: 600px) {
		.filter-grid {
			grid-template-columns: 1fr;
		}
	}
</style>
