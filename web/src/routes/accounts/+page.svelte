<script lang="ts">
	import { onMount } from 'svelte';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtPct,
		type Account
	} from '$lib/api';
	import AccountAiModal from '$lib/components/AccountAiModal.svelte';
	import AccountExplorerModal from '$lib/components/AccountExplorerModal.svelte';
	import PlaidConnectPanel from '$lib/components/PlaidConnectPanel.svelte';
	import { appState } from '$lib/state.svelte';

	interface PhysicalAssetOption {
		id: number;
		code: string;
		name: string;
		account_type: string;
		asset_class: string;
		current_balance: number;
	}

	interface AccountsSummary {
		cash_total: number;
		credit_cards_total: number;
		loans_total: number;
		investments_total: number;
		total_financial_assets: number;
		total_financial_debt: number;
		net_financial_position: number;
		synced_count: number;
		manual_count: number;
		monthly_pi_principal_est: number;
		monthly_pi_interest_est: number;
		monthly_escrow_est: number;
	}

	interface IntegrationsStatus {
		simplefin_configured?: boolean;
		last_simplefin_sync_at?: string | null;
		last_sync_status?: string | null;
	}

	let accounts = $state<Account[]>([]);
	let hiddenAccounts = $state<Account[]>([]);
	let physicalAssets = $state<PhysicalAssetOption[]>([]);
	let summary = $state<AccountsSummary>({
		cash_total: 0,
		credit_cards_total: 0,
		loans_total: 0,
		investments_total: 0,
		total_financial_assets: 0,
		total_financial_debt: 0,
		net_financial_position: 0,
		synced_count: 0,
		manual_count: 0,
		monthly_pi_principal_est: 0,
		monthly_pi_interest_est: 0,
		monthly_escrow_est: 0
	});
	let sfStatus = $state<IntegrationsStatus>({});
	let loading = $state(true);
	let syncingSf = $state(false);
	let showArchived = $state(false);
	let expandedSchedule = $state<Record<number, boolean>>({});
	let busyId = $state<number | null>(null);

	// AI Modal
	let aiModalOpen = $state(false);
	// Account Detail & Data Explorer Modal
	let explorerAccount = $state<Account | null>(null);
	let explorerInitialTab = $state<'overview' | 'explorer'>('overview');

	function openAccountModal(acc: Account, tab: 'overview' | 'explorer' = 'overview') {
		explorerAccount = acc;
		explorerInitialTab = tab;
	}
	let aiTargetAccount = $state<Account | null>(null);

	// Balance Update Modal
	let balanceModalAcc = $state<Account | null>(null);
	let balAmount = $state('');
	let balAsOfDate = $state('');
	let balNotes = $state('');
	let savingBalance = $state(false);

	// Add / Edit Financial Account + Loan Terms Modal
	let formOpen = $state(false);
	let editingAcc = $state<Account | null>(null);
	let fCode = $state('');
	let fName = $state('');
	let fInstitution = $state('');
	let fType = $state<Account['account_type']>('checking');
	let fLastFour = $state('');
	let fBalance = $state('0');
	let fCreditLimit = $state('');
	let fIncludeNW = $state(true);
	let fNotes = $state('');
	// Loan terms & linked physical asset
	let fLoanType = $state<'mortgage' | 'auto' | 'personal' | 'student' | 'heloc' | 'credit_card' | 'other'>('auto');
	let fAprPct = $state('');
	let fMonthlyPayment = $state('');
	let fOriginalPrincipal = $state('');
	let fTermMonths = $state('');
	let fOriginationDate = $state('');
	let fNextDueDate = $state('');
	let fEscrowMonthly = $state('');
	let fExtraPrincipal = $state('');
	let fLastStatementDate = $state('');
	let fEstimatePI = $state(false);
	let fLinkedAssetId = $state<string>('');
	let savingForm = $state(false);

	// Grouped strictly by financial type (physical assets are excluded by API + UI guard)
	let financialAccounts = $derived(
		accounts.filter((a) => a.account_type !== 'real_estate' && a.account_type !== 'vehicle')
	);
	let cashAccounts = $derived(
		financialAccounts.filter((a) => ['checking', 'savings', 'cash'].includes(a.account_type))
	);
	let creditCardAccounts = $derived(
		financialAccounts.filter((a) => a.account_type === 'credit_card')
	);
	let loanAccounts = $derived(
		financialAccounts.filter((a) => ['mortgage', 'loan'].includes(a.account_type))
	);
	let investmentAccounts = $derived(
		financialAccounts.filter((a) => ['investment', 'retirement', 'other'].includes(a.account_type))
	);

	let isFormLiability = $derived(['mortgage', 'loan', 'credit_card'].includes(fType));

	async function loadAccounts() {
		loading = true;
		try {
			const [acctRes, statusRes] = await Promise.all([
				apiFetch<{
					accounts?: Account[];
					items?: Account[];
					hidden_accounts?: Account[];
					summary?: AccountsSummary;
					physical_assets?: PhysicalAssetOption[];
				}>('/api/accounts'),
				apiFetch<IntegrationsStatus>('/api/settings/status').catch(() => ({}))
			]);
			accounts = acctRes.accounts ?? acctRes.items ?? [];
			hiddenAccounts = acctRes.hidden_accounts ?? [];
			physicalAssets = acctRes.physical_assets ?? [];
			if (acctRes.summary) {
				summary = acctRes.summary;
			}
			sfStatus = statusRes;
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load accounts', 'err');
		} finally {
			loading = false;
		}
	}

	async function triggerSyncNow() {
		syncingSf = true;
		try {
			await apiFetch('/api/sync/simplefin', { method: 'POST' });
			appState.notify('SimpleFIN sync completed');
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'SimpleFIN sync failed', 'err');
		} finally {
			syncingSf = false;
		}
	}

	function openAddModal(defaultType: Account['account_type'] = 'checking') {
		editingAcc = null;
		fCode = '';
		fName = '';
		fInstitution = '';
		fType = defaultType;
		fLastFour = '';
		fBalance = '0';
		fCreditLimit = '';
		fIncludeNW = true;
		fNotes = '';
		fLoanType = defaultType === 'mortgage' ? 'mortgage' : defaultType === 'credit_card' ? 'credit_card' : 'auto';
		fAprPct = '';
		fMonthlyPayment = '';
		fOriginalPrincipal = '';
		fTermMonths = '';
		fOriginationDate = '';
		fNextDueDate = '';
		fEscrowMonthly = '';
		fExtraPrincipal = '';
		fLastStatementDate = '';
		fEstimatePI = defaultType === 'loan' || defaultType === 'mortgage';
		fLinkedAssetId = '';
		formOpen = true;
	}

	function openEditModal(acc: Account) {
		editingAcc = acc;
		fCode = acc.code;
		fName = acc.name;
		fInstitution = acc.institution_name || 'Manual';
		fType = acc.account_type;
		fLastFour = acc.last_four || '';
		fBalance = String(acc.is_asset ? acc.current_balance : Math.abs(acc.current_balance));
		fCreditLimit = acc.credit_limit != null ? String(acc.credit_limit) : '';
		fIncludeNW = acc.include_in_net_worth;
		fNotes = acc.notes || '';
		const dp = acc.debt_profile;
		fLoanType =
			dp?.loan_type ??
			(acc.account_type === 'mortgage'
				? 'mortgage'
				: acc.account_type === 'credit_card'
					? 'credit_card'
					: 'auto');
		const rawApr = dp?.apr ?? acc.interest_rate ?? 0;
		const normApr = rawApr > 0 && rawApr < 1 ? rawApr * 100 : rawApr;
		fAprPct = normApr > 0 ? String(Number(normApr.toFixed(3))) : '';
		fMonthlyPayment = dp?.scheduled_payment ? String(dp.scheduled_payment) : '';
		fOriginalPrincipal = dp?.original_principal ? String(dp.original_principal) : '';
		fTermMonths = dp?.term_months ? String(dp.term_months) : '';
		fOriginationDate = dp?.origination_date ? String(dp.origination_date).slice(0, 10) : '';
		fNextDueDate = dp?.next_due_date ? String(dp.next_due_date).slice(0, 10) : '';
		fEscrowMonthly = dp?.escrow_monthly ? String(dp.escrow_monthly) : '';
		fExtraPrincipal = dp?.extra_principal_monthly ? String(dp.extra_principal_monthly) : '';
		fLastStatementDate = dp?.last_statement_date ? String(dp.last_statement_date).slice(0, 10) : '';
		fEstimatePI = Boolean(dp?.estimate_pi_enabled);
		fLinkedAssetId = acc.linked_asset_id ? String(acc.linked_asset_id) : '';
		formOpen = true;
	}

	async function saveAccountForm(e: SubmitEvent) {
		e.preventDefault();
		const cleanName = fName.trim();
		const cleanCode = (fCode.trim() || cleanName.slice(0, 10).replace(/[^A-Za-z0-9]+/g, '-')).toUpperCase();
		if (!cleanName || !cleanCode) {
			appState.notify('Account Name and Short Code are required.', 'err');
			return;
		}
		savingForm = true;
		try {
			const balNum = Number(fBalance) || 0;
			const linkedAssetNum = fLinkedAssetId ? Number(fLinkedAssetId) : null;
			const aprNum = fAprPct !== '' ? Number(fAprPct) : null;

			let savedId: number;
			if (!editingAcc) {
				const created = await apiFetch<{ account: Account }>('/api/accounts', {
					method: 'POST',
					body: JSON.stringify({
						code: cleanCode,
						name: cleanName,
						institution_name: fInstitution.trim() || 'Manual',
						account_type: fType,
						last_four: fLastFour.trim(),
						current_balance: balNum,
						credit_limit: fCreditLimit !== '' ? Number(fCreditLimit) : null,
						interest_rate: aprNum,
						include_in_net_worth: fIncludeNW,
						linked_asset_id: isFormLiability ? linkedAssetNum : null,
						notes: fNotes.trim()
					})
				});
				savedId = created.account.id;
			} else {
				await apiFetch(`/api/accounts/${editingAcc.id}`, {
					method: 'PATCH',
					body: JSON.stringify({
						code: cleanCode,
						name: cleanName,
						institution_name: fInstitution.trim() || 'Manual',
						account_type: fType,
						last_four: fLastFour.trim(),
						current_balance: balNum,
						credit_limit: fCreditLimit !== '' ? Number(fCreditLimit) : null,
						interest_rate: aprNum,
						include_in_net_worth: fIncludeNW,
						linked_asset_id: isFormLiability ? linkedAssetNum : null,
						notes: fNotes.trim()
					})
				});
				savedId = editingAcc.id;
			}

			if (isFormLiability) {
				await apiFetch(`/api/wealth/debts/${savedId}/profile`, {
					method: 'PUT',
					body: JSON.stringify({
						loan_type: fLoanType,
						apr_pct: aprNum ?? 0,
						monthly_payment: fMonthlyPayment !== '' ? Number(fMonthlyPayment) : 0,
						original_principal: fOriginalPrincipal !== '' ? Number(fOriginalPrincipal) : null,
						term_months: fTermMonths !== '' ? Number(fTermMonths) : null,
						origination_date: fOriginationDate || null,
						next_due_date: fNextDueDate || null,
						escrow_monthly: fEscrowMonthly !== '' ? Number(fEscrowMonthly) : 0,
						extra_principal_monthly: fExtraPrincipal !== '' ? Number(fExtraPrincipal) : 0,
						last_statement_date: fLastStatementDate || null,
						estimate_pi_enabled: fEstimatePI,
						has_linked_asset: true,
						linked_asset_id: linkedAssetNum,
						notes: fNotes.trim()
					})
				});
			}

			appState.notify(editingAcc ? `Updated "${cleanName}"` : `Added "${cleanName}"`);
			formOpen = false;
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save account', 'err');
		} finally {
			savingForm = false;
		}
	}

	function openBalanceModal(acc: Account) {
		balanceModalAcc = acc;
		balAmount = String(acc.is_asset ? acc.current_balance : Math.abs(acc.current_balance));
		balAsOfDate = new Date().toISOString().slice(0, 10);
		balNotes = '';
	}

	async function saveBalanceUpdate(e: SubmitEvent) {
		e.preventDefault();
		if (!balanceModalAcc) return;
		savingBalance = true;
		try {
			await apiFetch(`/api/accounts/${balanceModalAcc.id}/balance`, {
				method: 'POST',
				body: JSON.stringify({
					current_balance: Number(balAmount) || 0,
					as_of_date: balAsOfDate,
					notes: balNotes.trim()
				})
			});
			appState.notify(`Recorded balance update for "${balanceModalAcc.name}"`);
			balanceModalAcc = null;
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update balance', 'err');
		} finally {
			savingBalance = false;
		}
	}

	async function toggleEstimatePI(acc: Account) {
		busyId = acc.id;
		try {
			const dp = acc.debt_profile;
			const nextEnabled = !Boolean(dp?.estimate_pi_enabled);
			const rawApr = dp?.apr ?? acc.interest_rate ?? 0;
			const aprPct = rawApr > 0 && rawApr < 1 ? rawApr * 100 : rawApr;
			await apiFetch(`/api/wealth/debts/${acc.id}/profile`, {
				method: 'PUT',
				body: JSON.stringify({
					loan_type: dp?.loan_type ?? (acc.account_type === 'mortgage' ? 'mortgage' : 'other'),
					apr_pct: aprPct,
					monthly_payment: dp?.scheduled_payment ?? 0,
					original_principal: dp?.original_principal ?? null,
					term_months: dp?.term_months ?? null,
					origination_date: dp?.origination_date ? String(dp.origination_date).slice(0, 10) : null,
					next_due_date: dp?.next_due_date ? String(dp.next_due_date).slice(0, 10) : null,
					escrow_monthly: dp?.escrow_monthly ?? 0,
					pmi_monthly: dp?.pmi_monthly ?? 0,
					extra_principal_monthly: dp?.extra_principal_monthly ?? 0,
					last_statement_date: dp?.last_statement_date ? String(dp.last_statement_date).slice(0, 10) : null,
					estimate_pi_enabled: nextEnabled,
					auto_amortize: Boolean(dp?.auto_amortize),
					tax_interest_category: dp?.tax_interest_category ?? 'none',
					notes: dp?.notes ?? ''
				})
			});
			appState.notify(
				nextEnabled
					? `Enabled automatic P&I estimation for ${acc.name}`
					: `Disabled automatic P&I estimation for ${acc.name}`
			);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to toggle P&I estimation', 'err');
		} finally {
			busyId = null;
		}
	}

	async function quickLinkAsset(acc: Account, assetIdStr: string) {
		busyId = acc.id;
		try {
			const assetId = assetIdStr ? Number(assetIdStr) : null;
			await apiFetch(`/api/accounts/${acc.id}/link-asset`, {
				method: 'PUT',
				body: JSON.stringify({ asset_account_id: assetId })
			});
			appState.notify(assetId ? `Linked ${acc.name} to physical asset` : `Unlinked physical asset from ${acc.name}`);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update asset link', 'err');
		} finally {
			busyId = null;
		}
	}

	async function archiveAccount(acc: Account) {
		busyId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}`, { method: 'DELETE' });
			appState.notify(`Archived "${acc.name}"`);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to archive account', 'err');
		} finally {
			busyId = null;
		}
	}

	async function restoreAccount(acc: Account) {
		busyId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}/restore`, { method: 'POST' });
			appState.notify(`Restored "${acc.name}"`);
			await loadAccounts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to restore account', 'err');
		} finally {
			busyId = null;
		}
	}

	async function updateAccountVisibility(acc: Account, vis: string) {
		busyId = acc.id;
		try {
			await apiFetch(`/api/accounts/${acc.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ visibility: vis })
			});
			const label =
				vis === 'obfuscated' ? 'Obfuscated' : vis === 'balance_only' ? 'Balance' : 'Full';
			appState.notify(`Set "${acc.name}" visibility to ${label}`);
			appState.bumpDataVersion();
			await loadAccounts();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to update account visibility',
				'err'
			);
		} finally {
			busyId = null;
		}
	}

	function openAiForAccount(acc: Account | null) {
		aiTargetAccount = acc;
		aiModalOpen = true;
	}

	function toggleSchedule(id: number) {
		expandedSchedule = { ...expandedSchedule, [id]: !expandedSchedule[id] };
	}

	onMount(() => {
		void loadAccounts();
	});
</script>

<div class="stack" style="gap: 18px;">
	<!-- Top Hero & Actions -->
	<div class="row-between" style="flex-wrap: wrap; gap: 12px;">
		<div>
			<h2 style="margin: 0; font-size: 22px;">Financial Accounts</h2>
			<p class="muted" style="margin: 4px 0 0; font-size: 13.5px;">
				Single source of truth for synced &amp; manual accounts feeding Ledger, Income, Debts &amp; Assets, and Retirement &amp; Goals.
				Physical assets (homes &amp; vehicles) live exclusively on <a href="/net-worth">Assets &amp; Debts</a>.
			</p>
		</div>
		<div class="row" style="gap: 8px; flex-wrap: wrap;">
			<button type="button" class="btn btn-primary btn-sm" onclick={() => openAiForAccount(null)}>
				✨ Import / Update Account with AI
			</button>
			<button type="button" class="btn btn-sm" onclick={() => openAddModal('checking')}>
				+ Add Manual Account
			</button>
		</div>
	</div>

	<!-- KPI Strip -->
	<section class="grid-kpi">
		<div class="kpi-card accent">
			<span class="kpi-label">Net Financial Position</span>
			<span class="kpi-value num">{fmtMoney(summary.net_financial_position, true)}</span>
			<span class="kpi-meta muted">
				{summary.synced_count} synced · {summary.manual_count} manual
			</span>
		</div>
		<div class="kpi-card">
			<span class="kpi-label">Cash &amp; Investments</span>
			<span class="kpi-value num pos">{fmtMoney(summary.total_financial_assets, true)}</span>
			<span class="kpi-meta muted num">
				Cash {fmtMoney(summary.cash_total, true)} · Inv {fmtMoney(summary.investments_total, true)}
			</span>
		</div>
		<div class="kpi-card">
			<span class="kpi-label">Credit Cards &amp; Loans</span>
			<span class="kpi-value num neg">{fmtMoney(summary.total_financial_debt, true)}</span>
			<span class="kpi-meta muted num">
				Cards {fmtMoney(summary.credit_cards_total, true)} · Loans {fmtMoney(summary.loans_total, true)}
			</span>
		</div>
		<div class="kpi-card">
			<span class="kpi-label">Est. Monthly Loan P&amp;I</span>
			<span class="kpi-value num">
				{fmtMoney(summary.monthly_pi_principal_est + summary.monthly_pi_interest_est, true)}
			</span>
			<span class="kpi-meta muted num">
				P {fmtMoney(summary.monthly_pi_principal_est, true)} · I {fmtMoney(summary.monthly_pi_interest_est, true)}
				{#if summary.monthly_escrow_est > 0}
					· Esc {fmtMoney(summary.monthly_escrow_est, true)}
				{/if}
			</span>
		</div>
	</section>

	<!-- Connected Services / SimpleFIN Status Bar -->
	<section class="card sync-bar">
		<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
			<div class="row" style="gap: 10px; flex-wrap: wrap;">
				<strong>Connected Services (SimpleFIN)</strong>
				<span class={sfStatus.simplefin_configured ? 'badge badge-green' : 'badge badge-amber'}>
					{sfStatus.simplefin_configured ? 'Connected' : 'Not Connected'}
				</span>
				{#if sfStatus.last_simplefin_sync_at}
					<span class="muted" style="font-size: 12.5px;">
						Last synced: {fmtDateTime(sfStatus.last_simplefin_sync_at)}
					</span>
				{/if}
			</div>
			<div class="row" style="gap: 8px;">
				<button
					type="button"
					class="btn btn-xs"
					disabled={syncingSf || !sfStatus.simplefin_configured}
					onclick={triggerSyncNow}
				>
					{syncingSf ? 'Syncing…' : 'Sync Now'}
				</button>
				<a class="btn btn-ghost btn-xs" href="/settings">Connection Settings</a>
			</div>
		</div>
	</section>

	<!-- Plaid Direct Bank Sync (Sandbox-First, Production-Ready) -->
	<PlaidConnectPanel existingAccounts={accounts} onChanged={loadAccounts} />

	{#if loading && financialAccounts.length === 0}
		<div class="card"><p class="muted" style="margin: 0;">Loading financial accounts…</p></div>
	{:else}
		<!-- 1. Cash & Banking -->
		<section class="card stack" style="gap: 10px;">
			<div class="card-header" style="margin-bottom: 0;">
				<div>
					<h3 class="card-title">Cash &amp; Checking / Savings ({cashAccounts.length})</h3>
					<p class="card-subtitle">Checking, savings, and liquid cash accounts</p>
				</div>
				<div class="row" style="gap: 10px;">
					<button type="button" class="btn btn-ghost btn-xs" onclick={() => openAddModal('checking')}>
						+ Add Cash
					</button>
					<strong class="num pos">{fmtMoney(summary.cash_total)}</strong>
				</div>
			</div>

			{#if cashAccounts.length === 0}
				<div class="empty-state">No checking or savings accounts yet. Sync SimpleFIN or add a manual account.</div>
			{:else}
				<div class="stack" style="gap: 8px;">
					{#each cashAccounts as acc (acc.id)}
						<article class="acct-card">
							<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
								<div class="stack" style="gap: 4px;">
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<span class="badge badge-sky">{acc.code}</span>
										<button
											type="button"
											class="acct-name-btn"
											title="Open Account Details &amp; Data Explorer"
											onclick={() => openAccountModal(acc, 'overview')}
										>
											{acc.name}
										</button>
										{#if acc.last_four}
											<span class="dim mono" style="font-size: 12px;">••••{acc.last_four}</span>
										{/if}
										{#if acc.is_simplefin || (acc.is_synced && !acc.is_plaid)}
											<span class="badge badge-green">SimpleFIN</span>
										{/if}
										{#if acc.is_plaid}
											<span class="badge badge-sky">Plaid</span>
										{/if}
										{#if !acc.is_simplefin && !acc.is_plaid && !acc.is_synced}
											<span class="badge">Manual</span>
										{/if}
										{#if acc.has_explorer || acc.is_simplefin || acc.is_plaid || acc.is_synced}
											<button
												type="button"
												class="btn btn-ghost btn-xs explorer-btn"
												onclick={() => openAccountModal(acc, 'explorer')}
											>
												Explorer
											</button>
										{/if}
										{#if acc.is_owner !== false}
											<select
												class="input vis-select"
												aria-label={`Visibility for ${acc.name}`}
												disabled={busyId === acc.id}
												value={acc.visibility || 'full'}
												onchange={(e) =>
													updateAccountVisibility(acc, (e.currentTarget as HTMLSelectElement).value)}
											>
												<option value="full">Full</option>
												<option value="obfuscated">Obfuscated</option>
												<option value="balance_only">Balance</option>
											</select>
										{:else if acc.transactions_hidden}
											<span class="badge badge-amber">Balance</span>
										{:else if acc.visibility === 'obfuscated'}
											<span class="badge badge-violet">Obfuscated</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px;">
										{acc.institution_name || 'Manual'} · {acc.account_type}
										{#if acc.last_synced_at} · Synced {fmtDateTime(acc.last_synced_at)}{/if}
									</div>
									{#if acc.module_badges && acc.module_badges.length > 0}
										<div class="row" style="gap: 4px; flex-wrap: wrap;">
											{#each acc.module_badges as mod (mod)}
												<span class="mod-pill">{mod}</span>
											{/each}
										</div>
									{/if}
								</div>

								<div class="stack" style="align-items: flex-end; gap: 4px;">
									<strong class="num pos" style="font-size: 18px;">{fmtMoney(acc.current_balance)}</strong>
									{#if acc.balance_clarity}
										<div class="dim num" style="font-size: 11.5px; text-align: right;">
											{acc.balance_clarity.balance_subtitle}
											{#if acc.balance_clarity.available_balance != null}
												· Avail {fmtMoney(acc.balance_clarity.available_balance)}
											{/if}
										</div>
									{/if}
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<button type="button" class="btn btn-xs" onclick={() => openBalanceModal(acc)}>
											Update Balance
										</button>
										<button type="button" class="btn btn-xs" onclick={() => openAiForAccount(acc)}>
											Update from Statement
										</button>
										<button type="button" class="btn btn-ghost btn-xs" onclick={() => openEditModal(acc)}>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											disabled={busyId === acc.id}
											onclick={() => archiveAccount(acc)}
										>
											Archive
										</button>
									</div>
								</div>
							</div>
						</article>
					{/each}
				</div>
			{/if}
		</section>

		<!-- 2. Credit Cards -->
		<section class="card stack" style="gap: 10px;">
			<div class="card-header" style="margin-bottom: 0;">
				<div>
					<h3 class="card-title">Credit Cards ({creditCardAccounts.length})</h3>
					<p class="card-subtitle">Revolving credit cards with limits and APR tracking</p>
				</div>
				<div class="row" style="gap: 10px;">
					<button type="button" class="btn btn-ghost btn-xs" onclick={() => openAddModal('credit_card')}>
						+ Add Card
					</button>
					<strong class="num neg">{fmtMoney(summary.credit_cards_total)}</strong>
				</div>
			</div>

			{#if creditCardAccounts.length === 0}
				<div class="empty-state">No credit card accounts yet.</div>
			{:else}
				<div class="stack" style="gap: 8px;">
					{#each creditCardAccounts as acc (acc.id)}
						<article class="acct-card">
							<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
								<div class="stack" style="gap: 4px;">
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<span class="badge badge-violet">{acc.code}</span>
										<button
											type="button"
											class="acct-name-btn"
											title="Open Account Details &amp; Data Explorer"
											onclick={() => openAccountModal(acc, 'overview')}
										>
											{acc.name}
										</button>
										{#if acc.last_four}
											<span class="dim mono" style="font-size: 12px;">••••{acc.last_four}</span>
										{/if}
										{#if acc.is_simplefin || (acc.is_synced && !acc.is_plaid)}
											<span class="badge badge-green">SimpleFIN</span>
										{/if}
										{#if acc.is_plaid}
											<span class="badge badge-sky">Plaid</span>
										{/if}
										{#if !acc.is_simplefin && !acc.is_plaid && !acc.is_synced}
											<span class="badge">Manual</span>
										{/if}
										{#if acc.has_explorer || acc.is_simplefin || acc.is_plaid || acc.is_synced}
											<button
												type="button"
												class="btn btn-ghost btn-xs explorer-btn"
												onclick={() => openAccountModal(acc, 'explorer')}
											>
												Explorer
											</button>
										{/if}
										{#if acc.is_owner !== false}
											<select
												class="input vis-select"
												aria-label={`Visibility for ${acc.name}`}
												disabled={busyId === acc.id}
												value={acc.visibility || 'full'}
												onchange={(e) =>
													updateAccountVisibility(acc, (e.currentTarget as HTMLSelectElement).value)}
											>
												<option value="full">Full</option>
												<option value="obfuscated">Obfuscated</option>
												<option value="balance_only">Balance</option>
											</select>
										{:else if acc.transactions_hidden}
											<span class="badge badge-amber">Balance</span>
										{:else if acc.visibility === 'obfuscated'}
											<span class="badge badge-violet">Obfuscated</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px;">
										{acc.institution_name || 'Manual'}
										{#if acc.credit_limit} · Limit {fmtMoney(acc.credit_limit, true)}{/if}
										{#if acc.loan_estimate?.apr_pct} · {fmtPct(acc.loan_estimate.apr_pct, 2)} APR{/if}
									</div>
									{#if acc.module_badges && acc.module_badges.length > 0}
										<div class="row" style="gap: 4px; flex-wrap: wrap;">
											{#each acc.module_badges as mod (mod)}
												<span class="mod-pill">{mod}</span>
											{/each}
										</div>
									{/if}
								</div>

								<div class="stack" style="align-items: flex-end; gap: 4px;">
									<strong class="num neg" style="font-size: 18px;">
										{fmtMoney(Math.abs(acc.current_balance))}
									</strong>
									{#if acc.balance_clarity}
										<div class="dim num" style="font-size: 11.5px; text-align: right;">
											{acc.balance_clarity.balance_subtitle}
											{#if acc.balance_clarity.available_balance != null}
												· Avail Credit {fmtMoney(acc.balance_clarity.available_balance)}
											{/if}
										</div>
									{/if}
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<button type="button" class="btn btn-xs" onclick={() => openBalanceModal(acc)}>
											Update Balance
										</button>
										<button type="button" class="btn btn-xs" onclick={() => openAiForAccount(acc)}>
											Update from Statement
										</button>
										<button type="button" class="btn btn-ghost btn-xs" onclick={() => openEditModal(acc)}>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											disabled={busyId === acc.id}
											onclick={() => archiveAccount(acc)}
										>
											Archive
										</button>
									</div>
								</div>
							</div>
						</article>
					{/each}
				</div>
			{/if}
		</section>

		<!-- 3. Loans & Debts (with Linked Asset + P&I Amortization Estimator) -->
		<section class="card stack" style="gap: 12px;">
			<div class="card-header" style="margin-bottom: 0;">
				<div>
					<h3 class="card-title">Loans &amp; Debts ({loanAccounts.length})</h3>
					<p class="card-subtitle">
						Mortgages, auto loans, personal loans, student loans, and HELOCs with asset equity linking &amp; automatic P&amp;I amortization
					</p>
				</div>
				<div class="row" style="gap: 10px;">
					<button type="button" class="btn btn-ghost btn-xs" onclick={() => openAddModal('loan')}>
						+ Add Loan
					</button>
					<strong class="num neg">{fmtMoney(summary.loans_total)}</strong>
				</div>
			</div>

			{#if loanAccounts.length === 0}
				<div class="empty-state">
					No loans or mortgages yet. Click <strong>+ Add Loan</strong> or <strong>Import / Update Account with AI</strong> to scan a loan statement or portal screenshot.
				</div>
			{:else}
				<div class="stack" style="gap: 12px;">
					{#each loanAccounts as acc (acc.id)}
						<article class="acct-card loan-card stack" style="gap: 10px;">
							<div class="row-between" style="flex-wrap: wrap; gap: 8px; align-items: flex-start;">
								<div class="stack" style="gap: 4px;">
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<span class="badge badge-amber">{acc.code}</span>
										<button
											type="button"
											class="acct-name-btn"
											style="font-size: 16px;"
											title="Open Account Details &amp; Data Explorer"
											onclick={() => openAccountModal(acc, 'overview')}
										>
											{acc.name}
										</button>
										{#if acc.last_four}
											<span class="dim mono" style="font-size: 12px;">••••{acc.last_four}</span>
										{/if}
										{#if acc.is_simplefin || (acc.is_synced && !acc.is_plaid)}
											<span class="badge badge-green">SimpleFIN</span>
										{/if}
										{#if acc.is_plaid}
											<span class="badge badge-sky">Plaid</span>
										{/if}
										{#if !acc.is_simplefin && !acc.is_plaid && !acc.is_synced}
											<span class="badge">Manual</span>
										{/if}
										{#if acc.has_explorer || acc.is_simplefin || acc.is_plaid || acc.is_synced}
											<button
												type="button"
												class="btn btn-ghost btn-xs explorer-btn"
												onclick={() => openAccountModal(acc, 'explorer')}
											>
												Explorer
											</button>
										{/if}
										{#if acc.is_owner !== false}
											<select
												class="input vis-select"
												aria-label={`Visibility for ${acc.name}`}
												disabled={busyId === acc.id}
												value={acc.visibility || 'full'}
												onchange={(e) =>
													updateAccountVisibility(acc, (e.currentTarget as HTMLSelectElement).value)}
											>
												<option value="full">Full</option>
												<option value="obfuscated">Obfuscated</option>
												<option value="balance_only">Balance</option>
											</select>
										{:else if acc.transactions_hidden}
											<span class="badge badge-amber">Balance</span>
										{:else if acc.visibility === 'obfuscated'}
											<span class="badge badge-violet">Obfuscated</span>
										{/if}
										{#if acc.debt_profile?.loan_type && acc.debt_profile.loan_type !== 'other'}
											<span class="badge">{acc.debt_profile.loan_type}</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px;">
										{acc.institution_name || 'Manual'}
										{#if acc.loan_estimate?.apr_pct} · {fmtPct(acc.loan_estimate.apr_pct, 2)} APR{/if}
										{#if acc.loan_estimate?.monthly_payment} · {fmtMoney(acc.loan_estimate.monthly_payment)}/mo{/if}
										{#if acc.debt_profile?.last_statement_date}
											· Statement {fmtDate(acc.debt_profile.last_statement_date)}
										{/if}
									</div>
									{#if acc.module_badges && acc.module_badges.length > 0}
										<div class="row" style="gap: 4px; flex-wrap: wrap;">
											{#each acc.module_badges as mod (mod)}
												<span class="mod-pill">{mod}</span>
											{/each}
										</div>
									{/if}
								</div>

								<div class="stack" style="align-items: flex-end; gap: 6px;">
									<strong class="num neg" style="font-size: 20px;">
										{fmtMoney(Math.abs(acc.current_balance))}
									</strong>
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<button type="button" class="btn btn-primary btn-xs" onclick={() => openAiForAccount(acc)}>
											Update from Statement / Screenshot
										</button>
										<button type="button" class="btn btn-xs" onclick={() => openBalanceModal(acc)}>
											Update Balance
										</button>
										<button type="button" class="btn btn-ghost btn-xs" onclick={() => openEditModal(acc)}>
											Edit Loan Terms
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											disabled={busyId === acc.id}
											onclick={() => archiveAccount(acc)}
										>
											Archive
										</button>
									</div>
								</div>
							</div>

							<!-- Linked Physical Asset Row -->
							<div class="loan-link-bar">
								<div class="row" style="gap: 8px; flex-wrap: wrap;">
									<span class="muted" style="font-size: 12px; font-weight: 600;">Linked Asset:</span>
									{#if acc.linked_asset}
										<a class="badge badge-sky" href="/net-worth" style="text-decoration: none;">
											{acc.linked_asset.name} · Value {fmtMoney(acc.linked_asset.current_balance, true)}
										</a>
										<span
											class={acc.linked_asset.net_equity >= 0 ? 'badge badge-green num' : 'badge badge-amber num'}
										>
											Net Equity: {fmtMoney(acc.linked_asset.net_equity, true)}
										</span>
									{:else}
										<span class="dim" style="font-size: 12px;">Not linked to a home or vehicle</span>
									{/if}
								</div>
								<select
									class="input link-select"
									aria-label={`Link physical asset for ${acc.name}`}
									disabled={busyId === acc.id}
									value={acc.linked_asset_id ? String(acc.linked_asset_id) : ''}
									onchange={(e) => quickLinkAsset(acc, (e.currentTarget as HTMLSelectElement).value)}
								>
									<option value="">No linked physical asset</option>
									{#each physicalAssets as pa (pa.id)}
										<option value={String(pa.id)}>
											{pa.name} ({fmtMoney(pa.current_balance, true)})
										</option>
									{/each}
								</select>
							</div>

							<!-- Generalized P&I Estimation Strip & 12-Month Drawer -->
							<div class="pi-box stack" style="gap: 8px;">
								<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
									<label class="row" style="gap: 8px; font-size: 12.5px; cursor: pointer;">
										<input
											type="checkbox"
											checked={Boolean(acc.debt_profile?.estimate_pi_enabled)}
											disabled={busyId === acc.id}
											onchange={() => toggleEstimatePI(acc)}
										/>
										<strong>Estimate Principal &amp; Interest automatically</strong>
									</label>

									{#if acc.loan_estimate?.has_sufficient_terms && acc.loan_estimate.schedule_12m.length > 0}
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											onclick={() => toggleSchedule(acc.id)}
										>
											{expandedSchedule[acc.id] ? 'Hide 12-Month Amortization ▲' : 'Next 12 Months Amortization ▼'}
										</button>
									{/if}
								</div>

								{#if acc.loan_estimate?.has_sufficient_terms}
									{#if acc.loan_estimate.negative_amortization}
										<div class="banner banner-amber" style="font-size: 12.5px;">
											Scheduled P&amp;I payment does not cover monthly interest ({fmtMoney(acc.loan_estimate.next_payment_interest)}). Increase payment or review APR/escrow in Edit Loan Terms.
										</div>
									{:else}
										<div class="pi-metrics">
											<div>
												<span class="dim">Next Principal</span>
												<strong class="num pos">{fmtMoney(acc.loan_estimate.next_payment_principal)}</strong>
											</div>
											<div>
												<span class="dim">Next Interest</span>
												<strong class="num neg">{fmtMoney(acc.loan_estimate.next_payment_interest)}</strong>
											</div>
											{#if acc.loan_estimate.next_payment_escrow > 0}
												<div>
													<span class="dim">Escrow / PMI</span>
													<strong class="num">{fmtMoney(acc.loan_estimate.next_payment_escrow)}</strong>
												</div>
											{/if}
											<div>
												<span class="dim">Est. Payoff</span>
												<strong class="num">
													{acc.loan_estimate.estimated_payoff_date ? fmtDate(acc.loan_estimate.estimated_payoff_date) : '—'}
												</strong>
											</div>
											<div>
												<span class="dim">Remaining</span>
												<strong class="num">{acc.loan_estimate.remaining_months} mo</strong>
											</div>
											<div>
												<span class="dim">Remaining Interest</span>
												<strong class="num neg">{fmtMoney(acc.loan_estimate.total_remaining_interest, true)}</strong>
											</div>
										</div>
									{/if}

									{#if expandedSchedule[acc.id] && acc.loan_estimate.schedule_12m.length > 0}
										<div class="sched-wrap">
											<table class="sched-table">
												<thead>
													<tr>
														<th>#</th>
														<th>Date</th>
														<th>Payment</th>
														<th>Principal</th>
														<th>Interest</th>
														{#if acc.loan_estimate.next_payment_escrow > 0}
															<th>Escrow</th>
														{/if}
														<th>End Balance</th>
													</tr>
												</thead>
												<tbody>
													{#each acc.loan_estimate.schedule_12m as row (row.month_index)}
														<tr>
															<td class="num dim">{row.month_index}</td>
															<td class="num">{fmtDate(row.payment_date)}</td>
															<td class="num">{fmtMoney(row.payment)}</td>
															<td class="num pos">{fmtMoney(row.principal)}</td>
															<td class="num neg">{fmtMoney(row.interest)}</td>
															{#if acc.loan_estimate.next_payment_escrow > 0}
																<td class="num">{fmtMoney(row.escrow)}</td>
															{/if}
															<td class="num">{fmtMoney(row.ending_balance)}</td>
														</tr>
													{/each}
												</tbody>
											</table>
										</div>
									{/if}
								{:else}
									<div class="dim" style="font-size: 12px;">
										Add APR &amp; Monthly Payment (or upload a statement screenshot) to unlock Principal/Interest estimation and payoff schedule.
									</div>
								{/if}
							</div>
						</article>
					{/each}
				</div>
			{/if}
		</section>

		<!-- 4. Investments & Retirement -->
		<section class="card stack" style="gap: 10px;">
			<div class="card-header" style="margin-bottom: 0;">
				<div>
					<h3 class="card-title">Investments &amp; Retirement ({investmentAccounts.length})</h3>
					<p class="card-subtitle">Brokerage, 401(k), IRA, HSA, and other financial accounts</p>
				</div>
				<div class="row" style="gap: 10px;">
					<button type="button" class="btn btn-ghost btn-xs" onclick={() => openAddModal('retirement')}>
						+ Add Investment
					</button>
					<strong class="num pos">{fmtMoney(summary.investments_total)}</strong>
				</div>
			</div>

			{#if investmentAccounts.length === 0}
				<div class="empty-state">No investment or retirement accounts yet.</div>
			{:else}
				<div class="stack" style="gap: 8px;">
					{#each investmentAccounts as acc (acc.id)}
						<article class="acct-card">
							<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
								<div class="stack" style="gap: 4px;">
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<span class="badge badge-green">{acc.code}</span>
										<button
											type="button"
											class="acct-name-btn"
											title="Open Account Details &amp; Data Explorer"
											onclick={() => openAccountModal(acc, 'overview')}
										>
											{acc.name}
										</button>
										{#if acc.last_four}
											<span class="dim mono" style="font-size: 12px;">••••{acc.last_four}</span>
										{/if}
										{#if acc.is_simplefin || (acc.is_synced && !acc.is_plaid)}
											<span class="badge badge-green">SimpleFIN</span>
										{/if}
										{#if acc.is_plaid}
											<span class="badge badge-sky">Plaid</span>
										{/if}
										{#if !acc.is_simplefin && !acc.is_plaid && !acc.is_synced}
											<span class="badge">Manual</span>
										{/if}
										{#if acc.has_explorer || acc.is_simplefin || acc.is_plaid || acc.is_synced}
											<button
												type="button"
												class="btn btn-ghost btn-xs explorer-btn"
												onclick={() => openAccountModal(acc, 'explorer')}
											>
												Explorer
											</button>
										{/if}
										{#if acc.is_owner !== false}
											<select
												class="input vis-select"
												aria-label={`Visibility for ${acc.name}`}
												disabled={busyId === acc.id}
												value={acc.visibility || 'full'}
												onchange={(e) =>
													updateAccountVisibility(acc, (e.currentTarget as HTMLSelectElement).value)}
											>
												<option value="full">Full</option>
												<option value="obfuscated">Obfuscated</option>
												<option value="balance_only">Balance</option>
											</select>
										{:else if acc.transactions_hidden}
											<span class="badge badge-amber">Balance</span>
										{:else if acc.visibility === 'obfuscated'}
											<span class="badge badge-violet">Obfuscated</span>
										{/if}
									</div>
									<div class="dim" style="font-size: 12px;">
										{acc.institution_name || 'Manual'} · {acc.account_type}
										{#if acc.last_synced_at} · Synced {fmtDateTime(acc.last_synced_at)}{/if}
									</div>
									{#if acc.module_badges && acc.module_badges.length > 0}
										<div class="row" style="gap: 4px; flex-wrap: wrap;">
											{#each acc.module_badges as mod (mod)}
												<span class="mod-pill">{mod}</span>
											{/each}
										</div>
									{/if}
								</div>

								<div class="stack" style="align-items: flex-end; gap: 4px;">
									<strong class="num pos" style="font-size: 18px;">{fmtMoney(acc.current_balance)}</strong>
									{#if acc.balance_clarity}
										<div class="dim num" style="font-size: 11.5px; text-align: right;">
											{acc.balance_clarity.balance_subtitle}
											{#if acc.balance_clarity.available_balance != null}
												· Avail {fmtMoney(acc.balance_clarity.available_balance)}
											{/if}
										</div>
									{/if}
									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<button type="button" class="btn btn-xs" onclick={() => openBalanceModal(acc)}>
											Update Balance
										</button>
										<button type="button" class="btn btn-xs" onclick={() => openAiForAccount(acc)}>
											Update from Statement
										</button>
										<button type="button" class="btn btn-ghost btn-xs" onclick={() => openEditModal(acc)}>
											Edit
										</button>
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											disabled={busyId === acc.id}
											onclick={() => archiveAccount(acc)}
										>
											Archive
										</button>
									</div>
								</div>
							</div>
						</article>
					{/each}
				</div>
			{/if}
		</section>

		<!-- 5. Archived / Hidden Financial Accounts Toggle -->
		<section class="card stack" style="gap: 10px;">
			<div class="row-between">
				<div>
					<h3 class="card-title" style="margin: 0;">Archived / Hidden Accounts ({hiddenAccounts.length})</h3>
					<p class="card-subtitle" style="margin: 2px 0 0;">
						Excluded from balances, budgets, and future syncs
					</p>
				</div>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showArchived = !showArchived)}>
					{showArchived ? 'Hide ▲' : 'Show ▼'}
				</button>
			</div>

			{#if showArchived}
				{#if hiddenAccounts.length === 0}
					<div class="dim" style="font-size: 13px;">No archived financial accounts.</div>
				{:else}
					<div class="stack" style="gap: 8px;">
						{#each hiddenAccounts as acc (acc.id)}
							<div class="acct-card row-between" style="opacity: 0.8;">
								<div>
									<div class="row" style="gap: 6px;">
										<span class="badge">{acc.code}</span>
										<strong>{acc.name}</strong>
										<span class="dim" style="font-size: 12px;">{acc.institution_name || 'Manual'} · {acc.account_type}</span>
									</div>
								</div>
								<div class="row" style="gap: 10px;">
									<span class="num muted">{fmtMoney(acc.current_balance)}</span>
									<button
										type="button"
										class="btn btn-xs"
										disabled={busyId === acc.id}
										onclick={() => restoreAccount(acc)}
									>
										Restore
									</button>
								</div>
							</div>
						{/each}
					</div>
				{/if}
			{/if}
		</section>
	{/if}
</div>

<!-- Add / Edit Account + Loan Terms Modal -->
{#if formOpen}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label={editingAcc ? 'Edit Account' : 'Add Financial Account'}
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget && !savingForm) formOpen = false;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape' && !savingForm) formOpen = false;
		}}
	>
		<form class="modal-panel stack" onsubmit={saveAccountForm}>
			<div class="row-between">
				<h3 style="margin: 0;">{editingAcc ? `Edit "${editingAcc.name}"` : 'Add Manual Financial Account'}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (formOpen = false)}>✕</button>
			</div>

			<div class="form-grid">
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Account Name *</span>
					<input type="text" class="input" required placeholder="e.g. Sample Auto Loan" bind:value={fName} />
				</label>
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Short Code *</span>
					<input type="text" class="input" required placeholder="e.g. AUTO-1" bind:value={fCode} />
				</label>
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Institution</span>
					<input type="text" class="input" placeholder="e.g. Sample Credit Union" bind:value={fInstitution} />
				</label>
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Account Type</span>
					<select class="input" bind:value={fType}>
						<option value="checking">Checking</option>
						<option value="savings">Savings</option>
						<option value="cash">Cash</option>
						<option value="credit_card">Credit Card</option>
						<option value="loan">Loan (Auto / Personal / Student / HELOC)</option>
						<option value="mortgage">Mortgage</option>
						<option value="investment">Investment / Brokerage</option>
						<option value="retirement">Retirement (401k / IRA / HSA)</option>
						<option value="other">Other Financial</option>
					</select>
				</label>
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Current Balance ($)</span>
					<input type="number" step="0.01" class="input num" bind:value={fBalance} />
				</label>
				<label class="stack" style="gap: 4px;">
					<span class="muted" style="font-size: 12px;">Last 4 Digits</span>
					<input type="text" maxlength="4" class="input mono" placeholder="4821" bind:value={fLastFour} />
				</label>
				{#if fType === 'credit_card'}
					<label class="stack" style="gap: 4px;">
						<span class="muted" style="font-size: 12px;">Credit Limit ($)</span>
						<input type="number" step="0.01" class="input num" bind:value={fCreditLimit} />
					</label>
				{/if}
			</div>

			{#if isFormLiability}
				<div class="loan-terms-box stack" style="gap: 10px;">
					<strong style="font-size: 13.5px;">Loan Terms, P&amp;I Estimation &amp; Linked Physical Asset</strong>
					<div class="form-grid">
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Loan Type</span>
							<select class="input" bind:value={fLoanType}>
								<option value="auto">Auto Loan</option>
								<option value="mortgage">Mortgage</option>
								<option value="personal">Personal Loan</option>
								<option value="student">Student Loan</option>
								<option value="heloc">HELOC</option>
								<option value="credit_card">Credit Card</option>
								<option value="other">Other</option>
							</select>
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Linked Physical Asset</span>
							<select class="input" bind:value={fLinkedAssetId}>
								<option value="">None</option>
								{#each physicalAssets as pa (pa.id)}
									<option value={String(pa.id)}>
										{pa.name} ({fmtMoney(pa.current_balance, true)})
									</option>
								{/each}
							</select>
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">APR (%)</span>
							<input type="number" step="0.001" class="input num" placeholder="5.99" bind:value={fAprPct} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Monthly Payment ($)</span>
							<input type="number" step="0.01" class="input num" placeholder="525.00" bind:value={fMonthlyPayment} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Original Principal ($)</span>
							<input type="number" step="0.01" class="input num" bind:value={fOriginalPrincipal} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Term (Months)</span>
							<input type="number" class="input num" placeholder="60" bind:value={fTermMonths} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Monthly Escrow ($)</span>
							<input type="number" step="0.01" class="input num" placeholder="0" bind:value={fEscrowMonthly} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Extra Principal / Mo ($)</span>
							<input type="number" step="0.01" class="input num" placeholder="0" bind:value={fExtraPrincipal} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Origination Date</span>
							<input type="date" class="input" bind:value={fOriginationDate} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Next Due Date</span>
							<input type="date" class="input" bind:value={fNextDueDate} />
						</label>
						<label class="stack" style="gap: 4px;">
							<span class="muted" style="font-size: 12px;">Last Statement Date</span>
							<input type="date" class="input" bind:value={fLastStatementDate} />
						</label>
					</div>
					<label class="row" style="gap: 8px; font-size: 13px;">
						<input type="checkbox" bind:checked={fEstimatePI} />
						<span>Estimate Principal &amp; Interest automatically</span>
					</label>
				</div>
			{/if}

			<label class="stack" style="gap: 4px;">
				<span class="muted" style="font-size: 12px;">Notes</span>
				<input type="text" class="input" bind:value={fNotes} />
			</label>

			<label class="row" style="gap: 8px; font-size: 13px;">
				<input type="checkbox" bind:checked={fIncludeNW} />
				<span>Include in Net Worth totals</span>
			</label>

			<div class="row" style="justify-content: flex-end; gap: 8px;">
				<button type="button" class="btn btn-ghost" onclick={() => (formOpen = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingForm}>
					{savingForm ? 'Saving…' : editingAcc ? 'Save Changes' : 'Add Account'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Record Manual Balance Update Modal -->
{#if balanceModalAcc}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Record Balance Update"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget && !savingBalance) balanceModalAcc = null;
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape' && !savingBalance) balanceModalAcc = null;
		}}
	>
		<form class="modal-panel stack" style="max-width: 440px;" onsubmit={saveBalanceUpdate}>
			<div class="row-between">
				<h3 style="margin: 0;">Update Balance — {balanceModalAcc.name}</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (balanceModalAcc = null)}>✕</button>
			</div>
			<label class="stack" style="gap: 4px;">
				<span class="muted" style="font-size: 12px;">Current Balance ($)</span>
				<input type="number" step="0.01" required class="input num" bind:value={balAmount} />
			</label>
			<label class="stack" style="gap: 4px;">
				<span class="muted" style="font-size: 12px;">As-Of Date (Snapshot)</span>
				<input type="date" class="input" bind:value={balAsOfDate} />
			</label>
			<label class="stack" style="gap: 4px;">
				<span class="muted" style="font-size: 12px;">Note (optional)</span>
				<input type="text" class="input" placeholder="Monthly statement check" bind:value={balNotes} />
			</label>
			<div class="row" style="justify-content: flex-end; gap: 8px;">
				<button type="button" class="btn btn-ghost" onclick={() => (balanceModalAcc = null)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={savingBalance}>
					{savingBalance ? 'Saving…' : 'Save Balance Snapshot'}
				</button>
			</div>
		</form>
	</div>
{/if}

<!-- Multi-File AI Account Builder / Statement Updater Modal -->
<AccountAiModal
	open={aiModalOpen}
	accounts={financialAccounts}
	targetAccount={aiTargetAccount}
	onClose={() => {
		aiModalOpen = false;
		aiTargetAccount = null;
	}}
	onApplied={loadAccounts}
/>

<!-- Unified SimpleFIN + Plaid Account Detail & Data Explorer Modal -->
<AccountExplorerModal
	account={explorerAccount}
	initialTab={explorerInitialTab}
	onClose={() => (explorerAccount = null)}
	onUpdateBalance={openBalanceModal}
	onEdit={openEditModal}
	onUpdateAi={openAiForAccount}
	onVisibilityChange={updateAccountVisibility}
	onSynced={loadAccounts}
/>

<style>
	.sync-bar {
		padding: 12px 16px;
	}
	.acct-card {
		padding: 14px 16px;
		border-radius: 12px;
		border: 1px solid var(--border);
		background: var(--surface-raised, transparent);
	}
	.acct-name-btn {
		background: transparent;
		border: 0;
		padding: 0;
		color: inherit;
		font: inherit;
		font-weight: 700;
		cursor: pointer;
		text-align: left;
	}
	.acct-name-btn:hover {
		text-decoration: underline;
	}
	.explorer-btn {
		padding: 2px 7px;
		font-size: 11.5px;
	}
	.mod-pill {
		font-size: 11px;
		padding: 2px 7px;
		border-radius: 999px;
		border: 1px solid var(--border);
		color: var(--text-muted);
	}
	.loan-link-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 10px;
		border-radius: 8px;
		border: 1px solid var(--border);
		background: var(--surface);
	}
	.link-select {
		max-width: 260px;
		padding: 4px 8px;
		font-size: 12.5px;
	}
	.pi-box {
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--surface);
	}
	.pi-metrics {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(115px, 1fr));
		gap: 10px;
	}
	.pi-metrics > div {
		display: flex;
		flex-direction: column;
		gap: 2px;
		font-size: 12px;
	}
	.pi-metrics strong {
		font-size: 14.5px;
	}
	.sched-wrap {
		overflow-x: hidden;
		border-top: 1px solid var(--border);
		padding-top: 8px;
	}
	.sched-table {
		width: 100%;
		table-layout: fixed;
		border-collapse: collapse;
		font-size: 12px;
	}
	.sched-table th,
	.sched-table td {
		padding: 5px 6px;
		border-bottom: 1px solid var(--border);
		text-align: right;
		overflow-wrap: anywhere;
	}
	.sched-table th:first-child,
	.sched-table td:first-child,
	.sched-table th:nth-child(2),
	.sched-table td:nth-child(2) {
		text-align: left;
	}
	.modal-backdrop {
		position: fixed;
		inset: 0;
		z-index: 55;
		background: rgba(2, 6, 23, 0.72);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		overflow-y: auto;
	}
	.modal-panel {
		width: min(680px, 100%);
		max-height: 90dvh;
		overflow-y: auto;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 14px;
		padding: 20px;
		gap: 14px;
	}
	.form-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
		gap: 10px;
	}
	.loan-terms-box {
		padding: 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--surface-raised, transparent);
	}
	.vis-select {
		font-size: 11.5px;
		padding: 2px 6px;
		height: auto;
		width: auto;
		max-width: 132px;
	}
</style>
