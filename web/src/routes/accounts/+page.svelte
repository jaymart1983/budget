<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import {
		apiFetch,
		ApiError,
		fmtDateTime,
		fmtMoney,
		fmtPct,
		type Account,
		type Holding
	} from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import { appState } from '$lib/state.svelte';

	let accounts = $state<Account[]>([]);
	let hiddenAccounts = $state<Account[]>([]);
	let showHidden = $state(false);
	let hidingId = $state<number | null>(null);
	let restoringId = $state<number | null>(null);
	let holdingsByAccount = $state<Record<number, Holding[]>>({});
	let loading = $state(true);
	let syncing = $state(false);
	let errorMsg = $state('');

	// Inline balance editing
	let editingId = $state<number | null>(null);
	let editBalanceVal = $state('');
	let savingBalance = $state(false);

	// Edit / Rename account modal
	let editModalAcc = $state<Account | null>(null);
	let editCode = $state('');
	let editName = $state('');
	let editType = $state<Account['account_type']>('checking');
	let editBal = $state('0');
	let editLimit = $state('');
	let editApr = $state('');
	let editIncludeNw = $state(true);
	let editNotes = $state('');
	let savingEdit = $state(false);
	let archivingAcc = $state(false);

	// Add account / property modal
	let showAddModal = $state(false);
	let accCode = $state('');
	let accName = $state('');
	let accType = $state<Account['account_type']>('checking');
	let accBalance = $state(0);
	let accCreditLimit = $state('');
	let accApr = $state('');
	let accNotes = $state('');
	let savingAcc = $state(false);

	let isAddPhysicalAsset = $derived(accType === 'real_estate' || accType === 'vehicle');
	let isEditPhysicalAsset = $derived(editType === 'real_estate' || editType === 'vehicle');

	function openAddModal(preset: 'account' | 'real_estate' | 'vehicle' = 'account') {
		if (preset === 'real_estate') {
			accType = 'real_estate';
			accCode = 'HOME';
			accName = 'Primary Residence';
			accBalance = 0;
			accCreditLimit = '';
			accApr = '';
			accNotes = 'Estimated market value';
		} else if (preset === 'vehicle') {
			accType = 'vehicle';
			const carNum = accounts.filter((a) => a.account_type === 'vehicle').length + 1;
			accCode = `CAR-${carNum}`;
			accName = '';
			accBalance = 0;
			accCreditLimit = '';
			accApr = '';
			accNotes = 'Estimated value (KBB)';
		} else {
			accType = 'checking';
			accCode = '';
			accName = '';
			accBalance = 0;
			accCreditLimit = '';
			accApr = '';
			accNotes = '';
		}
		showAddModal = true;
	}

	async function loadAccounts() {
		loading = true;
		errorMsg = '';
		try {
			const res = await apiFetch<
				{ items?: Account[]; hidden_accounts?: Account[] } | Account[]
			>('/api/accounts');
			accounts = Array.isArray(res) ? res : (res.items ?? []);
			hiddenAccounts = Array.isArray(res) ? [] : (res.hidden_accounts ?? []);
			const map: Record<number, Holding[]> = {};
			for (const a of accounts) {
				if (a.holdings && a.holdings.length > 0) {
					map[a.id] = a.holdings;
				}
			}
			holdingsByAccount = map;
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load accounts.';
		} finally {
			loading = false;
		}
	}

	async function loadHoldings(accountId: number) {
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
			await loadAccounts();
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

	function startEditBalance(acc: Account) {
		editingId = acc.id;
		editBalanceVal = String(acc.current_balance);
	}

	async function saveBalance(acc: Account) {
		const num = Number(editBalanceVal);
		if (!Number.isFinite(num)) return;
		savingBalance = true;
		try {
			await apiFetch(`/api/accounts/${acc.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ current_balance: num })
			});
			editingId = null;
			appState.notify(`Updated ${acc.code} balance`);
			await loadAccounts();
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
		editBal = String(acc.current_balance);
		editLimit = acc.credit_limit != null ? String(acc.credit_limit) : '';
		editApr = acc.interest_rate != null ? String((Number(acc.interest_rate) * 100).toFixed(2)) : '';
		editIncludeNw = acc.include_in_net_worth;
		editNotes = acc.notes ?? '';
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
				include_in_net_worth: editIncludeNw,
				notes: editNotes.trim()
			};
			if (editBal !== '' && Number.isFinite(Number(editBal))) {
				payload.current_balance = Number(editBal);
			}
			if (editLimit !== '' && Number.isFinite(Number(editLimit))) {
				payload.credit_limit = Number(editLimit);
			}
			if (editApr !== '' && Number.isFinite(Number(editApr))) {
				payload.interest_rate = Number(editApr) / 100;
			}
			await apiFetch(`/api/accounts/${editModalAcc.id}`, {
				method: 'PATCH',
				body: JSON.stringify(payload)
			});
			appState.notify(`Saved "${editName.trim()}" (${editCode.trim().toUpperCase()})`);
			editModalAcc = null;
			await loadAccounts();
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
			appState.notify(
				`Hidden "${acc.name}" — excluded from totals & skipped on future SimpleFIN syncs`
			);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to hide account', 'err');
		} finally {
			hidingId = null;
		}
	}

	async function restoreAccount(acc: Account) {
		restoringId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}/restore`, { method: 'POST' });
			appState.notify(
				acc.external_id
					? `Restored "${acc.name}" — will resume syncing on next SimpleFIN sync`
					: `Restored "${acc.name}"`
			);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to restore account', 'err');
		} finally {
			restoringId = null;
		}
	}

	async function archiveEditAccount() {
		if (!editModalAcc) return;
		archivingAcc = true;
		try {
			const label = editModalAcc.name;
			await apiFetch(`/api/accounts/${editModalAcc.id}`, { method: 'DELETE' });
			appState.notify(
				`Hidden "${label}" — excluded from totals & skipped on future SimpleFIN syncs`
			);
			editModalAcc = null;
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to hide account', 'err');
		} finally {
			archivingAcc = false;
		}
	}

	async function createAccount(e: SubmitEvent) {
		e.preventDefault();
		savingAcc = true;
		const isAsset = !['credit_card', 'mortgage', 'loan'].includes(accType);
		const isPhysical = accType === 'real_estate' || accType === 'vehicle';
		try {
			await apiFetch('/api/accounts', {
				method: 'POST',
				body: JSON.stringify({
					code: accCode.trim().toUpperCase(),
					name: accName.trim(),
					institution_name: isPhysical ? 'Property & Vehicles' : 'Manual',
					account_type: accType,
					current_balance: Number(accBalance) || 0,
					credit_limit: !isPhysical && accCreditLimit ? Number(accCreditLimit) : null,
					interest_rate: !isPhysical && accApr ? Number(accApr) / 100 : null,
					is_asset: isAsset,
					include_in_net_worth: true,
					notes: accNotes.trim()
				})
			});
			showAddModal = false;
			accCode = '';
			accName = '';
			accBalance = 0;
			accCreditLimit = '';
			accApr = '';
			accNotes = '';
			appState.notify(isPhysical ? 'Asset added to Net Worth' : 'Account created');
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create account', 'err');
		} finally {
			savingAcc = false;
		}
	}

	let cashAccounts = $derived(
		accounts.filter((a) => ['checking', 'savings', 'cash'].includes(a.account_type))
	);
	let investmentAccounts = $derived(
		accounts.filter((a) => ['investment', 'retirement'].includes(a.account_type))
	);
	let propertyAccounts = $derived(
		accounts.filter((a) => ['real_estate', 'vehicle'].includes(a.account_type))
	);
	let creditCards = $derived(accounts.filter((a) => a.account_type === 'credit_card'));
	let loanAccounts = $derived(
		accounts.filter((a) => ['mortgage', 'loan'].includes(a.account_type))
	);
	let otherAccounts = $derived(accounts.filter((a) => a.account_type === 'other'));

	let totalProperty = $derived(
		propertyAccounts
			.filter((a) => a.include_in_net_worth)
			.reduce((s, a) => s + Number(a.current_balance), 0)
	);
	let totalAssets = $derived(
		accounts
			.filter((a) => a.is_asset && a.include_in_net_worth)
			.reduce((s, a) => s + Number(a.current_balance), 0)
	);
	let totalLiabilities = $derived(
		accounts
			.filter((a) => !a.is_asset && a.include_in_net_worth)
			.reduce((s, a) => s + Math.abs(Number(a.current_balance)), 0)
	);
	let netWorth = $derived(totalAssets - totalLiabilities);
	let totalCreditLimit = $derived(
		creditCards.reduce((s, a) => s + Number(a.credit_limit || 0), 0)
	);
	let totalCreditUsed = $derived(
		creditCards.reduce((s, a) => s + Math.abs(Number(a.current_balance)), 0)
	);
	let creditUtilPct = $derived(
		totalCreditLimit > 0 ? (totalCreditUsed / totalCreditLimit) * 100 : 0
	);

	$effect(() => {
		const _v = appState.dataVersion;
		if (_v > 0) {
			void loadAccounts();
		}
	});

	onMount(() => {
		void loadAccounts();
		if ($page.url.searchParams.get('add') === 'asset') {
			openAddModal('real_estate');
		}
	});
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Accounts, Property &amp; Net Worth</h2>
		<p class="card-subtitle">
			Track bank accounts, investments, your <strong>home &amp; paid-off vehicles</strong>, and loans — click <strong>Hide</strong> on any synced account (like old 401(k)s) to exclude it from totals &amp; future SimpleFIN syncs
		</p>
	</div>
	<div class="row">
		<button type="button" class="btn btn-sm" disabled={syncing} onclick={syncSimpleFin}>
			{syncing ? 'Syncing SimpleFIN…' : 'Sync SimpleFIN Now'}
		</button>
		<button type="button" class="btn btn-sm" onclick={() => openAddModal('real_estate')}>
			+ Add Home / Vehicle
		</button>
		<button type="button" class="btn btn-primary btn-sm" onclick={() => openAddModal('account')}>
			+ Add Account
		</button>
	</div>
</div>

{#if errorMsg}
	<div class="banner banner-red">{errorMsg}</div>
{/if}

<section class="grid-kpi">
	<div class="kpi-card accent">
		<span class="kpi-label">Net Worth</span>
		<span class="kpi-value num">{fmtMoney(netWorth, true)}</span>
		<span class="kpi-meta muted">
			{accounts.length} active{#if hiddenAccounts.length > 0} · {hiddenAccounts.length} hidden{/if}
		</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Total Assets</span>
		<span class="kpi-value num pos">{fmtMoney(totalAssets, true)}</span>
		<span class="kpi-meta muted">
			{#if totalProperty > 0}
				Includes {fmtMoney(totalProperty, true)} home &amp; vehicles
			{:else}
				Cash + Investments + Property
			{/if}
		</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Total Liabilities</span>
		<span class="kpi-value num neg">{fmtMoney(totalLiabilities, true)}</span>
		<span class="kpi-meta muted">Cards + Mortgage + Loans</span>
	</div>
	<div class="kpi-card">
		<span class="kpi-label">Credit Utilization</span>
		<span class="kpi-value num">{fmtPct(creditUtilPct, 1)}</span>
		<span class="kpi-meta muted num">
			{fmtMoney(totalCreditUsed, true)} / {fmtMoney(totalCreditLimit, true)}
		</span>
	</div>
</section>

{#if loading && accounts.length === 0}
	<div class="card"><p class="muted" style="margin: 0;">Loading accounts…</p></div>
{:else}
	{#each [
		{ title: 'Checking & Savings (Assets)', list: cashAccounts, isLiability: false, kind: 'cash' },
		{ title: 'Investments & Retirement (Fidelity / 401k / 529)', list: investmentAccounts, isLiability: false, kind: 'inv' },
		{ title: 'Home, Vehicles & Property (Assets)', list: propertyAccounts, isLiability: false, kind: 'property' },
		{ title: 'Credit Cards', list: creditCards, isLiability: true, kind: 'cc' },
		{ title: 'Mortgage & Student Loans (PennyMac / SoFi / Aidvantage)', list: loanAccounts, isLiability: true, kind: 'loan' },
		...(otherAccounts.length ? [{ title: 'Other Accounts', list: otherAccounts, isLiability: false, kind: 'other' }] : [])
	] as group (group.title)}
		<section class="card">
			<div class="card-header">
				<h3 class="card-title">{group.title}</h3>
				<div class="row">
					{#if group.kind === 'property'}
						<button type="button" class="btn btn-xs" onclick={() => openAddModal('real_estate')}>
							+ Home
						</button>
						<button type="button" class="btn btn-xs" onclick={() => openAddModal('vehicle')}>
							+ Vehicle
						</button>
					{/if}
					<strong class="num" class:pos={!group.isLiability} class:neg={group.isLiability}>
						{fmtMoney(
							group.list.reduce((s, a) => s + Math.abs(Number(a.current_balance)), 0)
						)}
					</strong>
				</div>
			</div>

			{#if group.list.length === 0}
				{#if group.kind === 'property'}
					<div class="empty-state">
						No home or vehicles added yet. Add your house and paid-off cars so Net Worth reflects your true equity alongside your mortgage.
					</div>
				{:else}
					<div class="empty-state">No accounts in this group yet.</div>
				{/if}
			{:else}
				<div class="stack" style="gap: 10px;">
					{#each group.list as acc (acc.id)}
						{@const holdings = holdingsByAccount[acc.id] ?? []}
						<div class="acct-row">
							<div class="row-between">
								<div>
									<div class="row" style="gap: 8px;">
										<span class="badge badge-sky">{acc.code}</span>
										<strong>{acc.name}</strong>
										{#if acc.institution_name}
											<span class="dim" style="font-size: 12px;">{acc.institution_name}</span>
										{/if}
										{#if acc.interest_rate}
											<span class="badge badge-amber num">
												{fmtPct(Number(acc.interest_rate) * 100, 2)} APR
											</span>
										{/if}
										{#if !acc.include_in_net_worth}
											<span class="badge">Excluded from NW</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px; margin-top: 3px;">
										Last synced: {fmtDateTime(acc.last_synced_at)}
										{#if acc.credit_limit}
											· Limit <span class="num">{fmtMoney(acc.credit_limit, true)}</span>
										{/if}
										{#if acc.notes}
											· {acc.notes}
										{/if}
									</div>
								</div>

								<div class="row">
									{#if editingId === acc.id}
										<input
											type="number"
											step="0.01"
											class="num"
											style="width: 130px; text-align: right;"
											bind:value={editBalanceVal}
										/>
										<button
											type="button"
											class="btn btn-primary btn-xs"
											disabled={savingBalance}
											onclick={() => saveBalance(acc)}
										>
											Save
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => (editingId = null)}
										>
											Cancel
										</button>
									{:else}
										<strong
											class="num"
											style="font-size: 17px;"
											class:pos={acc.is_asset}
											class:neg={!acc.is_asset}
										>
											{fmtMoney(Math.abs(acc.current_balance))}
										</strong>
										<button
											type="button"
											class="btn btn-xs"
											onclick={() => openEditAccount(acc)}
										>
											Rename / Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => startEditBalance(acc)}
										>
											Balance
										</button>
										{#if ['investment', 'retirement'].includes(acc.account_type)}
											<button
												type="button"
												class="btn btn-xs"
												onclick={() => loadHoldings(acc.id)}
											>
												Holdings ({holdings.length})
											</button>
										{/if}
										<button
											type="button"
											class="btn btn-ghost btn-xs hide-btn"
											title="Hide account and automatically skip it on future SimpleFIN syncs"
											disabled={hidingId === acc.id}
											onclick={() => hideAccount(acc)}
										>
											{hidingId === acc.id ? 'Hiding…' : 'Hide'}
										</button>
									{/if}
								</div>
							</div>

							{#if holdings.length > 0}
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
						</div>
					{/each}
				</div>
			{/if}
		</section>
	{/each}

	{#if hiddenAccounts.length > 0}
		<section class="card hidden-drawer">
			<div class="row-between" style="align-items: center;">
				<div>
					<h3 class="card-title" style="margin: 0;">
						Hidden / Ignored Accounts ({hiddenAccounts.length})
					</h3>
					<p class="card-subtitle" style="margin: 3px 0 0;">
						Excluded from Net Worth, Dashboard, Ledger, Debt Payoff, and skipped automatically on future SimpleFIN syncs.
					</p>
				</div>
				<button
					type="button"
					class="btn btn-sm"
					onclick={() => (showHidden = !showHidden)}
				>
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
											· Last synced before hiding: {fmtDateTime(acc.last_synced_at)}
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
{/if}

{#if editModalAcc}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={saveEditAccount}>
			<div class="modal-header">
				<h3 class="modal-title">Rename &amp; Edit Account</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (editModalAcc = null)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="e-code">Short Code (used on Monthly Bills)</label>
					<input id="e-code" type="text" required placeholder="e.g. WF-J, WF-CC" bind:value={editCode} />
				</div>
				<div class="field">
					<label for="e-type">Account / Asset Type</label>
					<select id="e-type" bind:value={editType}>
						<option value="checking">Checking</option>
						<option value="savings">Savings</option>
						<option value="credit_card">Credit Card</option>
						<option value="investment">Investment</option>
						<option value="retirement">Retirement / 401(k)</option>
						<option value="real_estate">Real Estate / Home</option>
						<option value="vehicle">Vehicle (Car / Truck / Trailer)</option>
						<option value="mortgage">Mortgage</option>
						<option value="loan">Student / Personal / Auto Loan</option>
						<option value="cash">Cash</option>
						<option value="other">Other Asset</option>
					</select>
				</div>
			</div>
			<div class="field">
				<label for="e-name">Friendly Display Name</label>
				<input id="e-name" type="text" required placeholder="e.g. Primary Residence or Wells Fargo Joint Checking" bind:value={editName} />
			</div>
			{#if isEditPhysicalAsset}
				<div class="field">
					<label for="e-bal">Estimated Market Value ($)</label>
					<input id="e-bal" type="number" step="0.01" bind:value={editBal} />
				</div>
			{:else}
				<div class="form-row-3">
					<div class="field">
						<label for="e-bal">Current Balance ($)</label>
						<input id="e-bal" type="number" step="0.01" bind:value={editBal} />
					</div>
					<div class="field">
						<label for="e-lim">Credit Limit ($)</label>
						<input id="e-lim" type="number" step="0.01" bind:value={editLimit} />
					</div>
					<div class="field">
						<label for="e-apr">APR (%)</label>
						<input id="e-apr" type="number" step="0.01" placeholder="e.g. 6.25" bind:value={editApr} />
					</div>
				</div>
			{/if}
			<div class="field">
				<label for="e-notes">Notes</label>
				<input id="e-notes" type="text" bind:value={editNotes} />
			</div>
			<label class="row" style="gap: 8px; cursor: pointer; font-size: 13.5px;">
				<input type="checkbox" bind:checked={editIncludeNw} style="width: auto;" />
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

{#if showAddModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
		<form class="modal" onsubmit={createAccount}>
			<div class="modal-header">
				<h3 class="modal-title">
					{isAddPhysicalAsset ? 'Add Home, Vehicle or Physical Asset' : 'Add Account'}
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
						placeholder={isAddPhysicalAsset ? 'e.g. HOME, JEEP, CAR-1' : 'e.g. WF-J, CHASE, FID-401K'}
						bind:value={accCode}
					/>
				</div>
				<div class="field">
					<label for="a-type">Account / Asset Type</label>
					<select id="a-type" bind:value={accType}>
						<option value="real_estate">Real Estate / Home</option>
						<option value="vehicle">Vehicle (Car / Truck / Trailer)</option>
						<option value="checking">Checking</option>
						<option value="savings">Savings</option>
						<option value="credit_card">Credit Card</option>
						<option value="investment">Investment</option>
						<option value="retirement">Retirement / 401(k)</option>
						<option value="mortgage">Mortgage</option>
						<option value="loan">Student / Auto Loan</option>
						<option value="cash">Cash</option>
						<option value="other">Other Asset</option>
					</select>
				</div>
			</div>
			<div class="field">
				<label for="a-name">{isAddPhysicalAsset ? 'Asset Name' : 'Account Name'}</label>
				<input
					id="a-name"
					type="text"
					required
					placeholder={isAddPhysicalAsset ? 'e.g. Primary Residence, 2022 Jeep Wrangler (Paid Off)' : 'e.g. Wells Fargo Joint Checking'}
					bind:value={accName}
				/>
			</div>
			{#if isAddPhysicalAsset}
				<div class="field">
					<label for="a-bal">Estimated Market Value ($)</label>
					<MoneyInput id="a-bal" mode="currency" decimals={0} placeholder="650,000" bind:value={accBalance} />
				</div>
			{:else}
				<div class="form-row-3">
					<div class="field">
						<label for="a-bal">Current Balance ($)</label>
						<MoneyInput id="a-bal" mode="currency" decimals={2} placeholder="0.00" bind:value={accBalance} />
					</div>
					<div class="field">
						<label for="a-lim">Credit Limit ($)</label>
						<input id="a-lim" type="number" step="0.01" bind:value={accCreditLimit} />
					</div>
					<div class="field">
						<label for="a-apr">APR (%)</label>
						<input id="a-apr" type="number" step="0.01" placeholder="e.g. 6.25" bind:value={accApr} />
					</div>
				</div>
			{/if}
			<div class="field">
				<label for="a-notes">Notes</label>
				<input
					id="a-notes"
					type="text"
					placeholder={isAddPhysicalAsset ? 'e.g. Zillow estimate or KBB private-party value' : ''}
					bind:value={accNotes}
				/>
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showAddModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingAcc}>
					{savingAcc ? 'Saving…' : isAddPhysicalAsset ? 'Add to Net Worth' : 'Create Account'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.acct-row {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 13px 15px;
	}

	.hide-btn {
		color: var(--muted);
	}

	.hide-btn:hover {
		color: var(--red, #f87171);
	}

	.hidden-drawer {
		border-style: dashed;
		opacity: 0.92;
	}

	.hidden-row {
		opacity: 0.85;
	}
</style>
