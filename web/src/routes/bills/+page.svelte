<script lang="ts">
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		fmtSignedMoney,
		monthLabel,
		type Account,
		type AccountCashNeeded,
		type AutopayEntry,
		type BillStatement,
		type BillStatementLine,
		type Category,
		type RecurringBillItem
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface BillsResponse {
		month: string;
		monthly_bills: RecurringBillItem[];
		annual_bills: RecurringBillItem[];
		account_summary: AccountCashNeeded[];
		totals: {
			monthly_expected: number;
			monthly_paid: number;
			monthly_remaining: number;
			annual_yearly_total: number;
			annual_monthly_prorated: number;
		};
	}

	let activeTab = $state<'monthly' | 'annual' | 'statements' | 'autopay'>('monthly');
	let billsData = $state<BillsResponse | null>(null);
	let statements = $state<BillStatement[]>([]);
	let autopayList = $state<AutopayEntry[]>([]);
	let accounts = $state<Account[]>([]);
	let categories = $state<Category[]>([]);
	let loading = $state(true);
	let matching = $state(false);
	let errorMsg = $state('');

	// Add Bill modal
	let showBillModal = $state(false);
	let billName = $state('');
	let billCadence = $state<'monthly' | 'annual' | 'quarterly' | 'semi_annual' | 'weekly'>('monthly');
	let billExpected = $state('');
	let billDueDay = $state('');
	let billRenewalDate = $state('');
	let billAccountId = $state('');
	let billAccountLabel = $state('');
	let billCategoryId = $state('');
	let billMatchPattern = $state('');
	let billIsVariable = $state(false);
	let billIsAutopay = $state(true);
	let billNotes = $state('');
	let savingBill = $state(false);

	// Add Statement modal
	let showStmtModal = $state(false);
	let stmtProvider = $state('');
	let stmtDate = $state(new Date().toISOString().slice(0, 10));
	let stmtDueDate = $state('');
	let stmtTotal = $state('');
	let stmtSummary = $state('');
	let stmtLines = $state<BillStatementLine[]>([
		{ line_label: 'Base Plan', line_type: 'plan', amount: 0, notes: '' }
	]);
	let savingStmt = $state(false);

	// Add Autopay modal
	let showAutopayModal = $state(false);
	let apMerchant = $state('');
	let apAccountLabel = $state('');
	let apBillingNote = $state('');
	let apPortalUrl = $state('');
	let apNotes = $state('');
	let savingAutopay = $state(false);

	async function loadAll(month: string) {
		loading = true;
		errorMsg = '';
		try {
			const [bRes, sRes, apRes, accRes, catRes] = await Promise.all([
				apiFetch<BillsResponse>(`/api/bills?month=${encodeURIComponent(month)}`),
				apiFetch<{ items?: BillStatement[] } | BillStatement[]>('/api/bills/statements').catch(() => []),
				apiFetch<{ items?: AutopayEntry[] } | AutopayEntry[]>('/api/bills/autopay').catch(() => []),
				apiFetch<{ items?: Account[] } | Account[]>('/api/accounts').catch(() => []),
				apiFetch<{ items?: Category[] } | Category[]>('/api/categories').catch(() => [])
			]);
			billsData = bRes;
			statements = Array.isArray(sRes) ? sRes : (sRes.items ?? []);
			autopayList = Array.isArray(apRes) ? apRes : (apRes.items ?? []);
			accounts = Array.isArray(accRes) ? accRes : (accRes.items ?? []);
			categories = Array.isArray(catRes) ? catRes : (catRes.items ?? []);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load bills.';
		} finally {
			loading = false;
		}
	}

	$effect(() => {
		const m = appState.month;
		void appState.dataVersion;
		void loadAll(m);
	});

	async function togglePaid(bill: RecurringBillItem) {
		const currentlyPaid = Boolean(bill.occurrence?.is_paid);
		const nextPaid = !currentlyPaid;
		const actual = bill.occurrence?.actual_amount ?? bill.expected_amount;
		try {
			await apiFetch(`/api/bills/${bill.id}/occurrence`, {
				method: 'POST',
				body: JSON.stringify({
					month: appState.month,
					is_paid: nextPaid,
					expected_amount: bill.occurrence?.expected_amount ?? bill.expected_amount,
					actual_amount: nextPaid ? actual : null,
					paid_date: nextPaid ? new Date().toISOString().slice(0, 10) : null
				})
			});
			appState.notify(nextPaid ? `Marked "${bill.name}" paid` : `Marked "${bill.name}" unpaid`);
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update bill status', 'err');
		}
	}

	async function updateActualAmount(bill: RecurringBillItem, rawVal: string) {
		const parsed = Number(rawVal);
		if (!Number.isFinite(parsed) || parsed < 0) return;
		try {
			await apiFetch(`/api/bills/${bill.id}/occurrence`, {
				method: 'POST',
				body: JSON.stringify({
					month: appState.month,
					is_paid: Boolean(bill.occurrence?.is_paid),
					expected_amount: bill.occurrence?.expected_amount ?? bill.expected_amount,
					actual_amount: parsed
				})
			});
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update amount', 'err');
		}
	}

	async function runAutoMatch() {
		matching = true;
		try {
			const res = await apiFetch<{ matched?: number; bills_matched?: number }>(
				`/api/bills/auto-match?month=${encodeURIComponent(appState.month)}`,
				{ method: 'POST', body: JSON.stringify({ month: appState.month }) }
			);
			const count = res.matched ?? res.bills_matched ?? 0;
			appState.notify(`Auto-matched ${count} bill transaction(s) for ${monthLabel(appState.month)}`);
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Auto-match failed', 'err');
		} finally {
			matching = false;
		}
	}

	async function createBill(e: SubmitEvent) {
		e.preventDefault();
		savingBill = true;
		try {
			const selectedAcct = accounts.find((a) => String(a.id) === billAccountId);
			await apiFetch('/api/bills', {
				method: 'POST',
				body: JSON.stringify({
					name: billName.trim(),
					cadence: billCadence,
					expected_amount: Number(billExpected) || 0,
					due_day: billDueDay ? Number(billDueDay) : null,
					renewal_date: billRenewalDate || null,
					account_id: billAccountId ? Number(billAccountId) : null,
					account_label: billAccountLabel.trim() || selectedAcct?.code || '',
					category_id: billCategoryId ? Number(billCategoryId) : null,
					match_pattern: billMatchPattern.trim(),
					is_variable: billIsVariable,
					is_autopay: billIsAutopay,
					notes: billNotes.trim()
				})
			});
			showBillModal = false;
			billName = '';
			billExpected = '';
			billDueDay = '';
			billRenewalDate = '';
			billAccountLabel = '';
			billMatchPattern = '';
			billNotes = '';
			appState.notify('Recurring bill added');
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create bill', 'err');
		} finally {
			savingBill = false;
		}
	}

	async function deleteBill(id: number, name: string) {
		try {
			await apiFetch(`/api/bills/${id}`, { method: 'DELETE' });
			appState.notify(`Removed "${name}"`);
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Could not delete bill', 'err');
		}
	}

	function addStatementLine() {
		stmtLines = [...stmtLines, { line_label: '', line_type: 'charge', amount: 0, notes: '' }];
	}

	function removeStatementLine(idx: number) {
		stmtLines = stmtLines.filter((_, i) => i !== idx);
	}

	async function createStatement(e: SubmitEvent) {
		e.preventDefault();
		savingStmt = true;
		try {
			const cleanLines = stmtLines
				.filter((l) => l.line_label.trim())
				.map((l) => ({ ...l, amount: Number(l.amount) || 0 }));
			await apiFetch('/api/bills/statements', {
				method: 'POST',
				body: JSON.stringify({
					provider_name: stmtProvider.trim(),
					statement_date: stmtDate,
					due_date: stmtDueDate || null,
					total_amount: Number(stmtTotal) || 0,
					summary: stmtSummary.trim(),
					source: 'manual',
					lines: cleanLines
				})
			});
			showStmtModal = false;
			stmtProvider = '';
			stmtTotal = '';
			stmtSummary = '';
			stmtLines = [{ line_label: 'Base Plan', line_type: 'plan', amount: 0, notes: '' }];
			appState.notify('Utility/telecom statement recorded');
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save statement', 'err');
		} finally {
			savingStmt = false;
		}
	}

	async function createAutopay(e: SubmitEvent) {
		e.preventDefault();
		savingAutopay = true;
		try {
			await apiFetch('/api/bills/autopay', {
				method: 'POST',
				body: JSON.stringify({
					merchant_name: apMerchant.trim(),
					account_label: apAccountLabel.trim(),
					billing_address_note: apBillingNote.trim(),
					portal_url: apPortalUrl.trim(),
					notes: apNotes.trim()
				})
			});
			showAutopayModal = false;
			apMerchant = '';
			apAccountLabel = '';
			apBillingNote = '';
			apPortalUrl = '';
			apNotes = '';
			appState.notify('Autopay entry saved');
			await loadAll(appState.month);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save autopay entry', 'err');
		} finally {
			savingAutopay = false;
		}
	}
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Bills, Sinking Funds &amp; Utilities</h2>
		<p class="card-subtitle">{monthLabel(appState.month)} outgoing checklist, annual prorates &amp; bill creep monitor</p>
	</div>
	<div class="row">
		<button type="button" class="btn btn-sm" disabled={matching} onclick={runAutoMatch}>
			{matching ? 'Matching…' : 'Auto-Match Transactions'}
		</button>
		<button type="button" class="btn btn-primary btn-sm" onclick={() => (showBillModal = true)}>
			+ Add Bill
		</button>
	</div>
</div>

{#if errorMsg}
	<div class="banner banner-red">{errorMsg}</div>
{/if}

<!-- Per-Account Summary Cards -->
{#if billsData && billsData.account_summary.length > 0}
	<section class="grid-auto" aria-label="Per-Account Bill Summary">
		{#each billsData.account_summary as acc (acc.account_label)}
			{@const pct = acc.expected_total > 0 ? Math.min(100, (acc.paid_total / acc.expected_total) * 100) : 0}
			<div class="kpi-card">
				<div class="row-between">
					<span class="badge badge-sky">{acc.account_label || 'Unassigned'}</span>
					<span class="muted num" style="font-size: 12px;">{acc.paid_count}/{acc.bill_count} paid</span>
				</div>
				<div class="kpi-value num" style="font-size: 21px;">
					{fmtMoney(acc.remaining_total)}
					<span class="dim" style="font-size: 12px; font-weight: 500;">left</span>
				</div>
				<div class="progress progress-sm">
					<div class="progress-fill" style:width="{pct}%"></div>
				</div>
				<div class="kpi-meta num">
					<span>Total {fmtMoney(acc.expected_total)}</span>
					<span class="pos">Paid {fmtMoney(acc.paid_total)}</span>
				</div>
			</div>
		{/each}
	</section>
{/if}

<div class="row-between">
	<div class="tabs" role="tablist">
		<button type="button" class="tab-btn" class:active={activeTab === 'monthly'} onclick={() => (activeTab = 'monthly')}>
			Monthly Checklist ({billsData?.monthly_bills.length ?? 0})
		</button>
		<button type="button" class="tab-btn" class:active={activeTab === 'annual'} onclick={() => (activeTab = 'annual')}>
			Annual &amp; Sinking Funds ({billsData?.annual_bills.length ?? 0})
		</button>
		<button type="button" class="tab-btn" class:active={activeTab === 'statements'} onclick={() => (activeTab = 'statements')}>
			Telecom &amp; Utilities ({statements.length})
		</button>
		<button type="button" class="tab-btn" class:active={activeTab === 'autopay'} onclick={() => (activeTab = 'autopay')}>
			Autopay Directory ({autopayList.length})
		</button>
	</div>
</div>

{#if loading && !billsData}
	<div class="card"><p class="muted" style="margin: 0;">Loading monthly bills…</p></div>
{:else if activeTab === 'monthly' && billsData}
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Monthly Recurring Bills Checklist</h3>
				<p class="card-subtitle num">
					Expected {fmtMoney(billsData.totals.monthly_expected)} · Paid
					<span class="pos">{fmtMoney(billsData.totals.monthly_paid)}</span> · Remaining
					<span class="warn">{fmtMoney(billsData.totals.monthly_remaining)}</span>
				</p>
			</div>
		</div>

		{#if billsData.monthly_bills.length === 0}
			<div class="empty-state">
				No monthly recurring bills yet. Click <strong>+ Add Bill</strong> or import your Family Budget Excel sheet.
			</div>
		{:else}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th style="width: 54px;">Paid</th>
							<th style="width: 66px;">Due</th>
							<th>Account</th>
							<th>Bill Name</th>
							<th class="right">Expected</th>
							<th class="right">Actual</th>
							<th class="right">Variance</th>
							<th></th>
						</tr>
					</thead>
					<tbody>
						{#each billsData.monthly_bills as bill (bill.id)}
							{@const occ = bill.occurrence}
							{@const isPaid = Boolean(occ?.is_paid)}
							{@const expected = occ?.expected_amount ?? bill.expected_amount}
							{@const actual = occ?.actual_amount}
							{@const variance = actual != null ? actual - expected : null}
							<tr class:paid-row={isPaid}>
								<td>
									<input
										type="checkbox"
										aria-label="Mark {bill.name} as paid"
										checked={isPaid}
										onchange={() => togglePaid(bill)}
										style="width: 18px; height: 18px; accent-color: var(--emerald); cursor: pointer;"
									/>
								</td>
								<td class="num muted">{bill.due_day ? `Day ${bill.due_day}` : '—'}</td>
								<td>
									<span class="badge badge-sky">{bill.account_label || '—'}</span>
								</td>
								<td>
									<div style="font-weight: 600;">{bill.name}</div>
									<div class="row" style="gap: 5px; margin-top: 2px;">
										{#if bill.is_autopay}
											<span class="badge badge-green">Autopay</span>
										{/if}
										{#if bill.is_variable}
											<span class="badge badge-amber">Variable</span>
										{/if}
										{#if occ?.matched_transaction_id}
											<span class="badge">Matched Tx</span>
										{/if}
									</div>
								</td>
								<td class="right num">{fmtMoney(expected)}</td>
								<td class="right num" style="width: 120px;">
									<input
										type="number"
										step="0.01"
										class="num"
										style="text-align: right; padding: 4px 8px; width: 105px;"
										value={actual ?? ''}
										placeholder={expected.toFixed(2)}
										onchange={(e) => updateActualAmount(bill, (e.currentTarget as HTMLInputElement).value)}
									/>
								</td>
								<td class="right num">
									{#if variance !== null}
										<span class:neg={variance > 0.01} class:pos={variance < -0.01} class:muted={Math.abs(variance) <= 0.01}>
											{fmtSignedMoney(variance)}
										</span>
									{:else}
										<span class="dim">—</span>
									{/if}
								</td>
								<td class="right">
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										title="Delete bill"
										onclick={() => deleteBill(bill.id, bill.name)}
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
	</section>
{:else if activeTab === 'annual' && billsData}
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Annual &amp; Irregular Sinking Funds</h3>
				<p class="card-subtitle num">
					Yearly Total: <strong>{fmtMoney(billsData.totals.annual_yearly_total)}</strong> · Monthly Prorated (Yearly / 12):
					<strong class="pos">{fmtMoney(billsData.totals.annual_monthly_prorated)}/mo</strong>
				</p>
			</div>
			<button
				type="button"
				class="btn btn-primary btn-sm"
				onclick={() => {
					billCadence = 'annual';
					showBillModal = true;
				}}
			>
				+ Add Annual Obligation
			</button>
		</div>

		{#if billsData.annual_bills.length === 0}
			<div class="empty-state">No annual/irregular obligations tracked yet (e.g., Prime, Costco, Car Tags, Insurance).</div>
		{:else}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th>Obligation</th>
							<th>Cadence</th>
							<th>Account</th>
							<th>Renewal Date</th>
							<th class="right">Yearly Amount</th>
							<th class="right">Monthly Prorated (÷ 12)</th>
							<th></th>
						</tr>
					</thead>
					<tbody>
						{#each billsData.annual_bills as item (item.id)}
							{@const prorated = item.monthly_prorated ?? item.expected_amount / 12}
							<tr>
								<td>
									<strong>{item.name}</strong>
									{#if item.notes}
										<div class="dim" style="font-size: 12px;">{item.notes}</div>
									{/if}
								</td>
								<td><span class="badge">{item.cadence}</span></td>
								<td><span class="badge badge-sky">{item.account_label || '—'}</span></td>
								<td class="muted num">{fmtDate(item.renewal_date)}</td>
								<td class="right num">{fmtMoney(item.expected_amount)}</td>
								<td class="right num pos" style="font-weight: 700;">{fmtMoney(prorated)}</td>
								<td class="right">
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										onclick={() => deleteBill(item.id, item.name)}
									>
										✕
									</button>
								</td>
							</tr>
						{/each}
					</tbody>
					<tfoot>
						<tr>
							<td colspan="4" style="font-weight: 700;">Total Sinking Fund Requirement</td>
							<td class="right num" style="font-weight: 700;">{fmtMoney(billsData.totals.annual_yearly_total)}</td>
							<td class="right num pos" style="font-weight: 800;">{fmtMoney(billsData.totals.annual_monthly_prorated)}/mo</td>
							<td></td>
						</tr>
					</tfoot>
				</table>
			</div>
		{/if}
	</section>
{:else if activeTab === 'statements'}
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Telecom &amp; Utility Bill Statements</h3>
				<p class="card-subtitle">
					Itemized statements (T-Mobile, Sparklight, US Mobile, Electric, Gas) with automatic bill-creep alerts
				</p>
			</div>
			<button type="button" class="btn btn-primary btn-sm" onclick={() => (showStmtModal = true)}>
				+ Add Statement
			</button>
		</div>

		{#if statements.length === 0}
			<div class="empty-state">
				No itemized statements yet. Add one manually or let Gemini parse utility/telecom bills from Gmail via MCP!
			</div>
		{:else}
			<div class="stack">
				{#each statements as st (st.id)}
					{@const delta = st.delta_amount ?? (st.previous_amount != null ? st.total_amount - st.previous_amount : null)}
					<div class="stmt-card">
						<div class="row-between">
							<div class="row">
								<strong style="font-size: 15px;">{st.provider_name}</strong>
								<span class="muted num">{fmtDate(st.statement_date)}</span>
								{#if st.due_date}
									<span class="badge">Due {fmtDate(st.due_date)}</span>
								{/if}
								{#if delta !== null && delta > 2}
									<span class="badge badge-red num">Bill Creep +{fmtMoney(delta)}</span>
								{:else if delta !== null && delta < -2}
									<span class="badge badge-green num">Down {fmtMoney(Math.abs(delta))}</span>
								{/if}
							</div>
							<div class="num" style="font-size: 18px; font-weight: 800;">{fmtMoney(st.total_amount)}</div>
						</div>
						{#if st.summary}
							<p class="muted" style="margin: 6px 0 8px; font-size: 13px;">{st.summary}</p>
						{/if}
						{#if st.lines && st.lines.length > 0}
							<div class="table-wrap" style="margin-top: 6px;">
								<table>
									<thead>
										<tr>
											<th>Line Item</th>
											<th>Type</th>
											<th class="right">Amount</th>
										</tr>
									</thead>
									<tbody>
										{#each st.lines as line, idx (line.id ?? idx)}
											<tr>
												<td>{line.line_label}</td>
												<td><span class="badge">{line.line_type.replace('_', ' ')}</span></td>
												<td class="right num">{fmtMoney(line.amount)}</td>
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
{:else if activeTab === 'autopay'}
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Autopay &amp; Billing Directory</h3>
				<p class="card-subtitle">Quick reference for which card or checking account pays each merchant</p>
			</div>
			<button type="button" class="btn btn-primary btn-sm" onclick={() => (showAutopayModal = true)}>
				+ Add Entry
			</button>
		</div>

		{#if autopayList.length === 0}
			<div class="empty-state">No autopay directory entries yet.</div>
		{:else}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th>Merchant</th>
							<th>Payment Account</th>
							<th>Billing / Address Note</th>
							<th>Notes</th>
						</tr>
					</thead>
					<tbody>
						{#each autopayList as entry (entry.id)}
							<tr>
								<td>
									<strong>{entry.merchant_name}</strong>
									{#if entry.portal_url}
										<div>
											<a href={entry.portal_url} target="_blank" rel="noopener noreferrer" style="font-size: 12px;">
												Billing Portal ↗
											</a>
										</div>
									{/if}
								</td>
								<td><span class="badge badge-sky">{entry.account_label || '—'}</span></td>
								<td class="muted">{entry.billing_address_note || '—'}</td>
								<td class="muted">{entry.notes || '—'}</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</section>
{/if}

<!-- Add Bill Modal -->
{#if showBillModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={createBill}>
			<div class="modal-header">
				<h3 class="modal-title">Add Recurring Bill / Sinking Fund</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showBillModal = false)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="b-name">Bill Name</label>
					<input id="b-name" type="text" required placeholder="e.g. PennyMac Mortgage" bind:value={billName} />
				</div>
				<div class="field">
					<label for="b-cadence">Cadence</label>
					<select id="b-cadence" bind:value={billCadence}>
						<option value="monthly">Monthly</option>
						<option value="annual">Annual (Sinking Fund)</option>
						<option value="semi_annual">Semi-Annual</option>
						<option value="quarterly">Quarterly</option>
						<option value="weekly">Weekly</option>
					</select>
				</div>
			</div>
			<div class="form-row-3">
				<div class="field">
					<label for="b-amt">Expected Amount ($)</label>
					<input id="b-amt" type="number" step="0.01" required bind:value={billExpected} />
				</div>
				<div class="field">
					<label for="b-due">Due Day (1–31)</label>
					<input id="b-due" type="number" min="1" max="31" bind:value={billDueDay} />
				</div>
				<div class="field">
					<label for="b-renew">Renewal Date (Annual)</label>
					<input id="b-renew" type="date" bind:value={billRenewalDate} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="b-acct">Linked Account</label>
					<select id="b-acct" bind:value={billAccountId}>
						<option value="">None / Label Only</option>
						{#each accounts as acc (acc.id)}
							<option value={String(acc.id)}>{acc.code} — {acc.name}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="b-alabel">Account Badge Label</label>
					<input id="b-alabel" type="text" placeholder="e.g. WF-J, Chase, CapOne" bind:value={billAccountLabel} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="b-cat">Category</label>
					<select id="b-cat" bind:value={billCategoryId}>
						<option value="">Uncategorized</option>
						{#each categories as cat (cat.id)}
							<option value={String(cat.id)}>{cat.name}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="b-pat">Auto-Match Keyword</label>
					<input id="b-pat" type="text" placeholder="e.g. PENNYMAC" bind:value={billMatchPattern} />
				</div>
			</div>
			<div class="row">
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={billIsAutopay} />
					<span>Autopay enabled</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={billIsVariable} />
					<span>Variable amount</span>
				</label>
			</div>
			<div class="field">
				<label for="b-notes">Notes</label>
				<input id="b-notes" type="text" bind:value={billNotes} />
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showBillModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingBill}>
					{savingBill ? 'Saving…' : 'Save Bill'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Add Statement Modal -->
{#if showStmtModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal modal-lg" onsubmit={createStatement}>
			<div class="modal-header">
				<h3 class="modal-title">Add Telecom / Utility Statement</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showStmtModal = false)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="s-prov">Provider</label>
					<input id="s-prov" type="text" required placeholder="e.g. T-Mobile, Sparklight, Electric" bind:value={stmtProvider} />
				</div>
				<div class="field">
					<label for="s-tot">Total Amount ($)</label>
					<input id="s-tot" type="number" step="0.01" required bind:value={stmtTotal} />
				</div>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="s-date">Statement Date</label>
					<input id="s-date" type="date" required bind:value={stmtDate} />
				</div>
				<div class="field">
					<label for="s-due">Due Date</label>
					<input id="s-due" type="date" bind:value={stmtDueDate} />
				</div>
			</div>
			<div class="field">
				<label for="s-sum">Summary / Changes</label>
				<input id="s-sum" type="text" placeholder="e.g. Promo credit expired, +$12/mo" bind:value={stmtSummary} />
			</div>
			<div class="stack">
				<div class="row-between">
					<strong style="font-size: 13px;">Itemized Lines</strong>
					<button type="button" class="btn btn-xs" onclick={addStatementLine}>+ Add Line</button>
				</div>
				{#each stmtLines as line, idx (idx)}
					<div class="stmt-line-row">
						<input type="text" placeholder="Label (e.g. Go5G Plan)" bind:value={line.line_label} />
						<select bind:value={line.line_type}>
							<option value="plan">Plan</option>
							<option value="device">Device</option>
							<option value="tax_fee">Tax/Fee</option>
							<option value="discount">Discount</option>
							<option value="usage">Usage</option>
							<option value="charge">Charge</option>
						</select>
						<input type="number" step="0.01" placeholder="0.00" bind:value={line.amount} />
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => removeStatementLine(idx)}>✕</button>
					</div>
				{/each}
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showStmtModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingStmt}>
					{savingStmt ? 'Saving…' : 'Save Statement'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Add Autopay Modal -->
{#if showAutopayModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={createAutopay}>
			<div class="modal-header">
				<h3 class="modal-title">Add Autopay Directory Entry</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAutopayModal = false)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="ap-m">Merchant</label>
					<input id="ap-m" type="text" required placeholder="e.g. Sparklight" bind:value={apMerchant} />
				</div>
				<div class="field">
					<label for="ap-a">Payment Account</label>
					<input id="ap-a" type="text" required placeholder="e.g. Chase Sapphire" bind:value={apAccountLabel} />
				</div>
			</div>
			<div class="field">
				<label for="ap-b">Billing Address / Card Note</label>
				<input id="ap-b" type="text" bind:value={apBillingNote} />
			</div>
			<div class="field">
				<label for="ap-u">Portal URL</label>
				<input id="ap-u" type="url" placeholder="https://..." bind:value={apPortalUrl} />
			</div>
			<div class="field">
				<label for="ap-n">Notes</label>
				<input id="ap-n" type="text" bind:value={apNotes} />
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAutopayModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingAutopay}>
					{savingAutopay ? 'Saving…' : 'Save Entry'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.paid-row {
		opacity: 0.72;
	}

	.stmt-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 14px 16px;
	}

	.stmt-line-row {
		display: grid;
		grid-template-columns: 1.5fr 1fr 0.9fr auto;
		gap: 8px;
		align-items: center;
	}

	@media (max-width: 640px) {
		.stmt-line-row {
			grid-template-columns: 1fr 1fr;
		}
	}
</style>
