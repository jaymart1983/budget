<script lang="ts">
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtDateTime,
		fmtMoney,
		fmtSignedMoney,
		type Account,
		type AccountExplorerResponse,
		type AccountSourceSnapshot,
		type AccountSourceTransaction
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface Props {
		account: Account | null;
		initialTab?: 'overview' | 'explorer';
		onClose: () => void;
		onUpdateBalance?: (acc: Account) => void;
		onEdit?: (acc: Account) => void;
		onUpdateAi?: (acc: Account) => void;
		onVisibilityChange?: (acc: Account, vis: string) => void;
		onSynced?: () => void;
	}

	let {
		account,
		initialTab = 'overview',
		onClose,
		onUpdateBalance,
		onEdit,
		onUpdateAi,
		onVisibilityChange,
		onSynced
	}: Props = $props();

	let activeTab = $state<'overview' | 'explorer'>('overview');
	let sourceMode = $state<'simplefin' | 'plaid' | 'all'>('all');
	let searchQuery = $state('');
	let loading = $state(false);
	let syncing = $state(false);
	let explorerData = $state<AccountExplorerResponse | null>(null);
	let expandedRawTxId = $state<number | null>(null);

	let connectedSources = $derived.by<('simplefin' | 'plaid')[]>(() => {
		if (explorerData?.connected_sources && explorerData.connected_sources.length > 0) {
			return explorerData.connected_sources;
		}
		if (account?.connected_sources && account.connected_sources.length > 0) {
			return account.connected_sources;
		}
		const list: ('simplefin' | 'plaid')[] = [];
		if (account?.is_simplefin || (account?.is_synced && !account?.is_plaid)) list.push('simplefin');
		if (account?.is_plaid) list.push('plaid');
		return list;
	});

	let hasExplorer = $derived(
		connectedSources.length > 0 ||
			Boolean(explorerData?.snapshots?.simplefin || explorerData?.snapshots?.plaid)
	);
	let hasBothSources = $derived(
		connectedSources.includes('simplefin') && connectedSources.includes('plaid')
	);

	let visibleSnapshotEntries = $derived.by<Array<{ key: 'simplefin' | 'plaid'; snap: AccountSourceSnapshot | null }>>(() => {
		const snaps = explorerData?.snapshots ?? {};
		if (sourceMode === 'simplefin') {
			return [{ key: 'simplefin', snap: snaps.simplefin ?? null }];
		}
		if (sourceMode === 'plaid') {
			return [{ key: 'plaid', snap: snaps.plaid ?? null }];
		}
		const keys: ('simplefin' | 'plaid')[] = [];
		if (connectedSources.includes('simplefin') || snaps.simplefin) keys.push('simplefin');
		if (connectedSources.includes('plaid') || snaps.plaid) keys.push('plaid');
		if (keys.length === 0) return [];
		return keys.map((k) => ({ key: k, snap: snaps[k] ?? null }));
	});

	let visibleTxs = $derived.by<AccountSourceTransaction[]>(() => {
		const list = explorerData?.transactions ?? [];
		const q = searchQuery.trim().toLowerCase();
		if (!q) return list;
		return list.filter((tx) => {
			if (tx.obfuscated) {
				return (
					(tx.category || '').toLowerCase().includes(q) ||
					(tx.posted_date || '').includes(q) ||
					String(Math.abs(tx.amount)).includes(q)
				);
			}
			return (
				(tx.merchant_name || '').toLowerCase().includes(q) ||
				(tx.description || '').toLowerCase().includes(q) ||
				(tx.category || '').toLowerCase().includes(q) ||
				(tx.posted_date || '').includes(q) ||
				String(Math.abs(tx.amount)).includes(q)
			);
		});
	});

	async function loadExplorer(accId: number, src: 'simplefin' | 'plaid' | 'all') {
		loading = true;
		try {
			const res = await apiFetch<AccountExplorerResponse>(
				`/api/accounts/${accId}/explorer?source=${encodeURIComponent(src)}&limit=250`
			);
			explorerData = res;
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to load Account Explorer data',
				'err'
			);
		} finally {
			loading = false;
		}
	}

	async function triggerRefreshSource() {
		if (!account) return;
		syncing = true;
		try {
			const res = await apiFetch<{
				ok: boolean;
				synced?: { plaid_error?: string; simplefin_error?: string };
			}>(`/api/accounts/${account.id}/explorer/sync`, {
				method: 'POST',
				body: JSON.stringify({ source: sourceMode })
			});
			const errs = [res.synced?.plaid_error, res.synced?.simplefin_error].filter(Boolean);
			if (errs.length > 0) {
				appState.notify(`Sync completed with warning: ${errs.join(' · ')}`, 'err');
			} else {
				appState.notify('Refreshed source data cleanly');
			}
			appState.bumpDataVersion();
			await loadExplorer(account.id, sourceMode);
			onSynced?.();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to refresh source', 'err');
		} finally {
			syncing = false;
		}
	}

	function selectSource(next: 'simplefin' | 'plaid' | 'all') {
		sourceMode = next;
		expandedRawTxId = null;
		if (account) {
			void loadExplorer(account.id, next);
		}
	}

	function prettyJSON(obj: unknown): string {
		try {
			return JSON.stringify(obj ?? {}, null, 2);
		} catch {
			return '{}';
		}
	}

	$effect(() => {
		if (!account) {
			explorerData = null;
			return;
		}
		expandedRawTxId = null;
		searchQuery = '';
		const srcs = account.connected_sources ?? [];
		const canExplore =
			srcs.length > 0 || Boolean(account.is_simplefin || account.is_plaid || account.is_synced);
		activeTab = initialTab === 'explorer' && canExplore ? 'explorer' : 'overview';
		if (srcs.includes('simplefin') && srcs.includes('plaid')) {
			sourceMode = 'all';
		} else if (srcs.includes('plaid') || account.is_plaid) {
			sourceMode = 'plaid';
		} else if (srcs.includes('simplefin') || account.is_simplefin || account.is_synced) {
			sourceMode = 'simplefin';
		} else {
			sourceMode = 'all';
		}
		if (canExplore) {
			void loadExplorer(account.id, sourceMode);
		}
	});
</script>

{#if account}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="Account Details and Data Explorer"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget) onClose();
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape') onClose();
		}}
	>
		<div class="explorer-modal stack" style="gap: 14px;">
			<!-- Modal Header -->
			<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
				<div class="stack" style="gap: 4px;">
					<div class="row" style="gap: 6px; flex-wrap: wrap; align-items: center;">
						<span class="badge badge-sky">{account.code}</span>
						<h3 style="margin: 0; font-size: 18px;">{account.name}</h3>
						{#if account.last_four}
							<span class="dim mono" style="font-size: 12px;">••••{account.last_four}</span>
						{/if}
						{#if connectedSources.includes('simplefin')}
							<span class="badge badge-green">SimpleFIN</span>
						{/if}
						{#if connectedSources.includes('plaid')}
							<span class="badge badge-sky">Plaid</span>
						{/if}
						{#if connectedSources.length === 0}
							<span class="badge">Manual</span>
						{/if}
					</div>
					<span class="dim" style="font-size: 12px;">
						{account.institution_name || 'Manual'} · {account.account_type}
						{#if account.last_synced_at} · Last synced {fmtDateTime(account.last_synced_at)}{/if}
					</span>
				</div>
				<button type="button" class="btn btn-ghost btn-xs" onclick={onClose}>Close</button>
			</div>

			<!-- Tab Strip -->
			<div class="tab-strip" role="tablist">
				<button
					type="button"
					role="tab"
					aria-selected={activeTab === 'overview'}
					class="tab-pill"
					class:active={activeTab === 'overview'}
					onclick={() => (activeTab = 'overview')}
				>
					Overview / Settings
				</button>
				{#if hasExplorer}
					<button
						type="button"
						role="tab"
						aria-selected={activeTab === 'explorer'}
						class="tab-pill"
						class:active={activeTab === 'explorer'}
						onclick={() => {
							activeTab = 'explorer';
							if (!explorerData && account) void loadExplorer(account.id, sourceMode);
						}}
					>
						Explorer
						{#if hasBothSources}
							<span class="badge badge-sky" style="font-size: 10px; margin-left: 4px;">
								2 Sources
							</span>
						{/if}
					</button>
				{/if}
			</div>

			{#if activeTab === 'overview'}
				<!-- Overview / Settings Tab -->
				<div class="overview-grid">
					<div class="ov-card">
						<span class="dim" style="font-size: 12px;">Current Balance</span>
						<strong
							class="num"
							class:pos={account.is_asset}
							class:neg={!account.is_asset}
							style="font-size: 22px;"
						>
							{fmtMoney(account.is_asset ? account.current_balance : Math.abs(account.current_balance))}
						</strong>
						{#if account.balance_clarity}
							<span class="dim" style="font-size: 12px;">
								{account.balance_clarity.balance_subtitle}
							</span>
						{/if}
					</div>
					<div class="ov-card">
						<span class="dim" style="font-size: 12px;">Available Balance</span>
						<strong class="num" style="font-size: 18px;">
							{account.balance_clarity?.available_balance != null
								? fmtMoney(account.balance_clarity.available_balance)
								: account.available_balance != null
									? fmtMoney(account.available_balance)
									: '—'}
						</strong>
						<span class="dim" style="font-size: 12px;">
							Pending: {fmtMoney(account.balance_clarity?.pending_total ?? account.pending_total ?? 0)}
						</span>
					</div>
					<div class="ov-card">
						<span class="dim" style="font-size: 12px;">Household Visibility</span>
						{#if account.is_owner !== false && onVisibilityChange}
							<select
								class="input"
								aria-label="Account visibility"
								value={account.visibility || 'full'}
								onchange={(e) =>
									account &&
									onVisibilityChange?.(account, (e.currentTarget as HTMLSelectElement).value)}
							>
								<option value="full">Full (Household)</option>
								<option value="obfuscated">Obfuscated (Blur Merchants)</option>
								<option value="balance_only">Balance Only (Hide Txs)</option>
							</select>
						{:else}
							<strong style="font-size: 14px; text-transform: capitalize;">
								{(account.visibility || 'full').replace('_', ' ')}
							</strong>
						{/if}
					</div>
				</div>

				<div class="row" style="gap: 8px; flex-wrap: wrap;">
					{#if onUpdateBalance}
						<button
							type="button"
							class="btn btn-sm"
							onclick={() => {
								const a = account;
								onClose();
								if (a) onUpdateBalance?.(a);
							}}
						>
							Update Balance
						</button>
					{/if}
					{#if onEdit}
						<button
							type="button"
							class="btn btn-sm"
							onclick={() => {
								const a = account;
								onClose();
								if (a) onEdit?.(a);
							}}
						>
							Edit Account Settings
						</button>
					{/if}
					{#if onUpdateAi}
						<button
							type="button"
							class="btn btn-primary btn-sm"
							onclick={() => {
								const a = account;
								onClose();
								if (a) onUpdateAi?.(a);
							}}
						>
							Update from Statement
						</button>
					{/if}
					{#if hasExplorer}
						<button
							type="button"
							class="btn btn-ghost btn-sm"
							onclick={() => (activeTab = 'explorer')}
						>
							Open Data Explorer →
						</button>
					{/if}
				</div>
			{:else}
				<!-- Explorer Tab -->
				<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
					<div class="source-seg" role="group" aria-label="Explorer source selector">
						{#if connectedSources.includes('simplefin') || explorerData?.snapshots?.simplefin}
							<button
								type="button"
								class="seg-btn"
								class:active={sourceMode === 'simplefin'}
								onclick={() => selectSource('simplefin')}
							>
								SimpleFIN
							</button>
						{/if}
						{#if connectedSources.includes('plaid') || explorerData?.snapshots?.plaid}
							<button
								type="button"
								class="seg-btn"
								class:active={sourceMode === 'plaid'}
								onclick={() => selectSource('plaid')}
							>
								Plaid
							</button>
						{/if}
						{#if hasBothSources || (explorerData?.snapshots?.simplefin && explorerData?.snapshots?.plaid)}
							<button
								type="button"
								class="seg-btn"
								class:active={sourceMode === 'all'}
								onclick={() => selectSource('all')}
							>
								Side-by-Side
							</button>
						{/if}
					</div>

					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<input
							class="input explorer-search"
							type="search"
							placeholder="Filter pulled transactions…"
							bind:value={searchQuery}
						/>
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={syncing || loading}
							onclick={triggerRefreshSource}
						>
							{syncing ? 'Syncing…' : 'Sync Now'}
						</button>
					</div>
				</div>

				{#if loading && !explorerData}
					<p class="muted" style="margin: 0;">Loading source snapshots &amp; pulled transactions…</p>
				{:else}
					<!-- Balance Comparison Card(s) -->
					<div
						class="snapshot-grid"
						class:two-col={visibleSnapshotEntries.length >= 2}
					>
						{#each visibleSnapshotEntries as entry (entry.key)}
							{@const snap = entry.snap}
							<div class="snap-card stack" style="gap: 8px;">
								<div class="row-between">
									<span class={entry.key === 'plaid' ? 'badge badge-sky' : 'badge badge-green'}>
										{entry.key === 'plaid' ? 'Plaid' : 'SimpleFIN'}
									</span>
									{#if snap?.synced_at}
										<span class="dim" style="font-size: 11.5px;">
											Synced {fmtDateTime(snap.synced_at)}
										</span>
									{:else}
										<span class="dim" style="font-size: 11.5px;">Not synced yet</span>
									{/if}
								</div>

								{#if snap}
									<div class="snap-metrics">
										<div>
											<span class="dim">Current</span>
											<strong class="num">
												{snap.balance_current != null ? fmtMoney(snap.balance_current) : '—'}
											</strong>
										</div>
										<div>
											<span class="dim">Available</span>
											<strong class="num">
												{snap.balance_available != null ? fmtMoney(snap.balance_available) : '—'}
											</strong>
										</div>
										<div>
											<span class="dim">Pending Total</span>
											<strong class="num">{fmtMoney(snap.pending_total ?? 0)}</strong>
										</div>
										<div>
											<span class="dim">Pending Included?</span>
											<strong>{snap.balance_includes_pending ? 'Yes' : 'No (Posted)'}</strong>
										</div>
									</div>

									<details class="raw-json-details">
										<summary>Raw JSON Payload</summary>
										<pre class="raw-json-pre">{prettyJSON(snap.raw_payload)}</pre>
									</details>
								{:else}
									<p class="dim" style="margin: 0; font-size: 12px;">
										Click <strong>Sync Now</strong> to pull the latest {entry.key === 'plaid' ? 'Plaid' : 'SimpleFIN'} balance snapshot and transactions.
									</p>
								{/if}
							</div>
						{/each}
					</div>

					<!-- Pulled Transactions Table -->
					{#if explorerData?.transactions_hidden}
						<div class="banner banner-amber" style="font-size: 12.5px;">
							This account is set to <strong>Balance Only</strong> by its owner. Balance comparison
							is visible, while individual pulled transactions are hidden.
						</div>
					{:else if visibleTxs.length === 0}
						<div class="empty-state">
							No pulled source transactions recorded yet for this selection. Click
							<strong>Sync Now</strong> to populate raw source data.
						</div>
					{:else}
						<div class="explorer-table-wrap">
							<table class="explorer-table">
								<thead>
									<tr>
										<th>Date</th>
										{#if sourceMode === 'all'}
											<th>Source</th>
										{/if}
										<th>Merchant / Description</th>
										<th class="right">Amount</th>
										<th>Status</th>
										<th class="right">Raw</th>
									</tr>
								</thead>
								<tbody>
									{#each visibleTxs as tx (tx.id)}
										<tr>
											<td class="num muted" style="white-space: nowrap;">
												{fmtDate(tx.posted_date)}
											</td>
											{#if sourceMode === 'all'}
												<td>
													<span class={tx.source === 'plaid' ? 'badge badge-sky' : 'badge badge-green'}>
														{tx.source === 'plaid' ? 'Plaid' : 'SimpleFIN'}
													</span>
												</td>
											{/if}
											<td>
												{#if tx.obfuscated}
													<span class="obfuscated-pill" title="Obfuscated by account owner">
														••••••••••
													</span>
												{:else}
													<div style="font-weight: 600;">{tx.merchant_name || tx.description}</div>
													{#if tx.description && tx.description !== tx.merchant_name}
														<div class="dim" style="font-size: 11.5px;">{tx.description}</div>
													{/if}
												{/if}
												{#if tx.category}
													<span class="dim" style="font-size: 11px;">{tx.category}</span>
												{/if}
											</td>
											<td
												class="right num"
												class:pos={tx.amount > 0}
												class:neg={tx.amount < 0}
												style="font-weight: 600; white-space: nowrap;"
											>
												{fmtSignedMoney(tx.amount)}
											</td>
											<td>
												<div class="row" style="gap: 4px; flex-wrap: wrap;">
													{#if tx.pending}
														<span class="badge badge-amber">Pending</span>
													{/if}
													{#if tx.matched_transaction_id}
														<span class="badge badge-green" title="Linked / deduplicated in main ledger">
															Matched #{tx.matched_transaction_id}
														</span>
													{:else}
														<span class="badge">Unmatched</span>
													{/if}
												</div>
											</td>
											<td class="right">
												<button
													type="button"
													class="btn btn-ghost btn-xs"
													onclick={() =>
														(expandedRawTxId = expandedRawTxId === tx.id ? null : tx.id)}
												>
													{expandedRawTxId === tx.id ? 'Hide' : 'JSON'}
												</button>
											</td>
										</tr>
										{#if expandedRawTxId === tx.id}
											<tr>
												<td colspan={sourceMode === 'all' ? 6 : 5} style="padding: 6px 10px;">
													<pre class="raw-json-pre">{prettyJSON(tx.raw_payload)}</pre>
												</td>
											</tr>
										{/if}
									{/each}
								</tbody>
							</table>
						</div>
					{/if}
				{/if}
			{/if}
		</div>
	</div>
{/if}

<style>
	.modal-backdrop {
		position: fixed;
		inset: 0;
		z-index: 920;
		background: rgba(15, 23, 42, 0.6);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
	}
	.explorer-modal {
		width: min(980px, 96vw);
		max-height: 90dvh;
		overflow-y: auto;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 14px;
		padding: 18px;
	}
	.tab-strip {
		display: flex;
		gap: 6px;
		border-bottom: 1px solid var(--border);
		padding-bottom: 8px;
	}
	.tab-pill {
		background: transparent;
		border: 1px solid var(--border);
		color: var(--text);
		border-radius: 8px;
		padding: 6px 12px;
		font-size: 13px;
		font-weight: 600;
		cursor: pointer;
	}
	.tab-pill.active {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
		color: var(--emerald-bright);
	}
	.overview-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
		gap: 10px;
	}
	.ov-card {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
	}
	.source-seg {
		display: inline-flex;
		border: 1px solid var(--border);
		border-radius: 8px;
		overflow: hidden;
	}
	.seg-btn {
		background: transparent;
		border: 0;
		padding: 5px 11px;
		font-size: 12.5px;
		font-weight: 600;
		color: var(--text);
		cursor: pointer;
	}
	.seg-btn + .seg-btn {
		border-left: 1px solid var(--border);
	}
	.seg-btn.active {
		background: var(--emerald-bg);
		color: var(--emerald-bright);
	}
	.explorer-search {
		font-size: 12.5px;
		padding: 5px 9px;
		min-width: 190px;
	}
	.snapshot-grid {
		display: grid;
		grid-template-columns: 1fr;
		gap: 10px;
	}
	.snapshot-grid.two-col {
		grid-template-columns: repeat(auto-fit, minmax(300px, 1fr));
	}
	.snap-card {
		padding: 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--bg-subtle, rgba(128, 128, 128, 0.04));
	}
	.snap-metrics {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 8px;
		font-size: 12.5px;
	}
	.snap-metrics > div {
		display: flex;
		flex-direction: column;
		gap: 2px;
	}
	.raw-json-details summary {
		cursor: pointer;
		font-size: 12px;
		color: var(--text-muted, var(--text));
		user-select: none;
	}
	.raw-json-pre {
		margin: 6px 0 0;
		padding: 8px 10px;
		border-radius: 8px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		font-family: var(--font-mono, monospace);
		font-size: 11px;
		max-height: 220px;
		overflow: auto;
		white-space: pre-wrap;
		word-break: break-word;
	}
	.explorer-table-wrap {
		width: 100%;
		overflow-x: auto;
		border: 1px solid var(--border);
		border-radius: 10px;
	}
	.explorer-table {
		width: 100%;
		border-collapse: collapse;
		font-size: 12.5px;
	}
	.explorer-table th,
	.explorer-table td {
		padding: 7px 9px;
		border-bottom: 1px solid var(--border);
		text-align: left;
		vertical-align: top;
	}
	.explorer-table th.right,
	.explorer-table td.right {
		text-align: right;
	}
</style>
