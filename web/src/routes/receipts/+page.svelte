<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import {
		apiFetch,
		ApiError,
		fmtDate,
		fmtMoney,
		type Receipt,
		type ReceiptItemSearchResult
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	let receipts = $state<Receipt[]>([]);
	let selectedReceipt = $state<Receipt | null>(null);
	let loading = $state(true);
	let uploading = $state(false);
	let uploadError = $state('');
	let fileInputEl = $state<HTMLInputElement | null>(null);

	// Line-item search & unit-price tracker
	let itemQuery = $state('');
	let searchingItems = $state(false);
	let itemResults = $state<ReceiptItemSearchResult[]>([]);
	let hasSearchedItems = $state(false);

	let captureHighlight = $derived($page.url.searchParams.get('capture') === '1');

	async function loadReceipts() {
		loading = true;
		try {
			const res = await apiFetch<{ items?: Receipt[] } | Receipt[]>('/api/receipts');
			receipts = Array.isArray(res) ? res : (res.items ?? []);
			if (!selectedReceipt && receipts.length > 0) {
				selectedReceipt = receipts[0];
			} else if (selectedReceipt) {
				const refreshed = receipts.find((r) => r.id === selectedReceipt?.id);
				if (refreshed) selectedReceipt = refreshed;
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load receipts', 'err');
		} finally {
			loading = false;
		}
	}

	async function handlePhotoSelected(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		if (!file) return;
		uploading = true;
		uploadError = '';
		try {
			const fd = new FormData();
			fd.append('file', file);
			const parsed = await apiFetch<Receipt>('/api/receipts/upload', {
				method: 'POST',
				body: fd
			});
			selectedReceipt = parsed;
			appState.notify(
				`Parsed ${parsed.merchant_name} (${parsed.items?.length ?? 0} line items)`
			);
			await loadReceipts();
		} catch (err) {
			uploadError =
				err instanceof ApiError
					? err.detail
					: 'Receipt upload failed. Verify GEMINI_API_KEY in Settings.';
			appState.notify(uploadError, 'err');
		} finally {
			uploading = false;
			input.value = '';
		}
	}

	async function searchLineItems(e?: SubmitEvent) {
		e?.preventDefault();
		const q = itemQuery.trim();
		if (!q) {
			itemResults = [];
			hasSearchedItems = false;
			return;
		}
		searchingItems = true;
		hasSearchedItems = true;
		try {
			const res = await apiFetch<
				{ items?: ReceiptItemSearchResult[] } | ReceiptItemSearchResult[]
			>(`/api/receipts/items/search?q=${encodeURIComponent(q)}`);
			itemResults = Array.isArray(res) ? res : (res.items ?? []);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Item search failed', 'err');
		} finally {
			searchingItems = false;
		}
	}

	async function deleteReceipt(id: number) {
		try {
			await apiFetch(`/api/receipts/${id}`, { method: 'DELETE' });
			if (selectedReceipt?.id === id) selectedReceipt = null;
			appState.notify('Receipt deleted');
			await loadReceipts();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete receipt', 'err');
		}
	}

	let itemSearchStats = $derived.by(() => {
		if (itemResults.length === 0) return null;
		const totalSpent = itemResults.reduce((s, i) => s + Number(i.line_total || 0), 0);
		const priced = itemResults
			.map((i) => Number(i.unit_price ?? i.line_total))
			.filter((n) => Number.isFinite(n) && n > 0);
		const avgUnit = priced.length ? priced.reduce((s, n) => s + n, 0) / priced.length : 0;
		const minUnit = priced.length ? Math.min(...priced) : 0;
		const maxUnit = priced.length ? Math.max(...priced) : 0;
		return { totalSpent, avgUnit, minUnit, maxUnit, count: itemResults.length };
	});

	$effect(() => {
		if (appState.dataVersion > 0) {
			void loadReceipts();
		}
	});

	onMount(() => {
		void loadReceipts();
	});
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Receipts &amp; Line-Item Intelligence</h2>
		<p class="card-subtitle">Snap grocery/Costco receipts with Gemini Vision &amp; track unit prices across stores</p>
	</div>
	<button type="button" class="btn btn-primary btn-sm" onclick={() => fileInputEl?.click()}>
		📷 Snap / Upload Receipt
	</button>
</div>

<div class="grid-2">
	<!-- Camera / Photo Upload Card -->
	<section class="card upload-card" class:highlight={captureHighlight}>
		<div class="card-header">
			<div>
				<h3 class="card-title">Snap or Upload Receipt Photo</h3>
				<p class="card-subtitle">Parsed immediately with Gemini Vision into itemized rows &amp; auto-matched to ledger</p>
			</div>
			{#if uploading}
				<span class="badge badge-amber">Parsing with Gemini…</span>
			{/if}
		</div>

		<input
			bind:this={fileInputEl}
			type="file"
			accept="image/*"
			capture="environment"
			class="sr-file"
			onchange={handlePhotoSelected}
		/>

		<button
			type="button"
			class="dropzone"
			disabled={uploading}
			onclick={() => fileInputEl?.click()}
		>
			<div style="font-size: 28px;">🧾</div>
			<strong>{uploading ? 'Extracting line items via Gemini Vision…' : 'Tap to Open Camera or Pick Receipt Photo'}</strong>
			<span class="muted" style="font-size: 12.5px;">JPG, PNG, HEIC · Automatically detects merchant, tax, tip &amp; every SKU</span>
		</button>

		{#if uploadError}
			<div class="banner banner-red" style="margin-top: 10px;">{uploadError}</div>
		{/if}
	</section>

	<!-- Line-Item Search & Unit-Price Tracker -->
	<section class="card">
		<div class="card-header">
			<div>
				<h3 class="card-title">Line-Item Search &amp; Unit-Price Tracker</h3>
				<p class="card-subtitle">Compare prices over time across Costco, grocery &amp; retail receipts</p>
			</div>
		</div>

		<form class="row" onsubmit={searchLineItems}>
			<input
				type="search"
				placeholder='Search e.g. "milk", "coffee", "chicken", "eggs"…'
				bind:value={itemQuery}
				style="flex: 1;"
			/>
			<button type="submit" class="btn btn-primary btn-sm" disabled={searchingItems}>
				{searchingItems ? 'Searching…' : 'Track'}
			</button>
		</form>

		<div class="row" style="margin-top: 8px; gap: 6px;">
			{#each ['milk', 'coffee', 'chicken', 'eggs', 'berries'] as quick (quick)}
				<button
					type="button"
					class="chip"
					onclick={() => {
						itemQuery = quick;
						void searchLineItems();
					}}
				>
					{quick}
				</button>
			{/each}
		</div>

		{#if itemSearchStats}
			<div class="stats-strip num">
				<div>
					<span class="dim">Purchases</span>
					<strong>{itemSearchStats.count}</strong>
				</div>
				<div>
					<span class="dim">Total Spent</span>
					<strong>{fmtMoney(itemSearchStats.totalSpent)}</strong>
				</div>
				<div>
					<span class="dim">Avg Unit</span>
					<strong class="pos">{fmtMoney(itemSearchStats.avgUnit)}</strong>
				</div>
				<div>
					<span class="dim">Low / High</span>
					<strong>{fmtMoney(itemSearchStats.minUnit)} – {fmtMoney(itemSearchStats.maxUnit)}</strong>
				</div>
			</div>
		{/if}

		{#if hasSearchedItems}
			{#if itemResults.length === 0}
				<div class="empty-state" style="margin-top: 12px;">No matching line items found for "{itemQuery}".</div>
			{:else}
				<div class="table-wrap" style="margin-top: 10px; max-height: 240px; overflow-y: auto;">
					<table>
						<thead>
							<tr>
								<th>Date</th>
								<th>Store</th>
								<th>Item</th>
								<th class="right">Unit</th>
								<th class="right">Total</th>
							</tr>
						</thead>
						<tbody>
							{#each itemResults as row (row.id)}
								<tr>
									<td class="num muted" style="white-space: nowrap;">{fmtDate(row.receipt_date)}</td>
									<td>{row.merchant_name}</td>
									<td>{row.item_name || row.raw_name}</td>
									<td class="right num">
										{row.unit_price != null ? fmtMoney(row.unit_price) : '—'}
									</td>
									<td class="right num" style="font-weight: 600;">{fmtMoney(row.line_total)}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		{/if}
	</section>
</div>

<!-- Receipt List & Detail Split -->
<section class="receipt-split">
	<div class="card">
		<div class="card-header">
			<h3 class="card-title">Receipts ({receipts.length})</h3>
		</div>
		{#if loading && receipts.length === 0}
			<p class="muted">Loading receipts…</p>
		{:else if receipts.length === 0}
			<div class="empty-state">No receipts captured yet. Snap your first receipt above!</div>
		{:else}
			<div class="stack" style="gap: 8px;">
				{#each receipts as r (r.id)}
					<button
						type="button"
						class="receipt-row"
						class:active={selectedReceipt?.id === r.id}
						onclick={() => (selectedReceipt = r)}
					>
						<div class="row-between" style="width: 100%;">
							<strong>{r.merchant_name}</strong>
							<strong class="num">{fmtMoney(r.total)}</strong>
						</div>
						<div class="row-between" style="width: 100%; font-size: 12px;">
							<span class="muted num">{fmtDate(r.receipt_date)} · {r.items?.length ?? 0} items</span>
							<span
								class="badge"
								class:badge-green={Boolean(r.matched_transaction_id)}
								class:badge-amber={!r.matched_transaction_id}
							>
								{r.matched_transaction_id ? 'Matched Tx' : r.status}
							</span>
						</div>
					</button>
				{/each}
			</div>
		{/if}
	</div>

	<div class="card">
		{#if selectedReceipt}
			<div class="card-header">
				<div>
					<h3 class="card-title">{selectedReceipt.merchant_name}</h3>
					<p class="card-subtitle num">
						{fmtDate(selectedReceipt.receipt_date)}
						{#if selectedReceipt.payment_method}
							· {selectedReceipt.payment_method}
							{#if selectedReceipt.card_last4} ••••{selectedReceipt.card_last4}{/if}
						{/if}
					</p>
				</div>
				<div class="row">
					{#if selectedReceipt.matched_transaction_id}
						<span class="badge badge-green">Matched Tx #{selectedReceipt.matched_transaction_id}</span>
					{/if}
					<button
						type="button"
						class="btn btn-danger btn-xs"
						onclick={() => selectedReceipt && deleteReceipt(selectedReceipt.id)}
					>
						Delete
					</button>
				</div>
			</div>

			<div class="totals-bar num">
				<div>
					<span class="dim">Subtotal</span>
					<strong>{selectedReceipt.subtotal != null ? fmtMoney(selectedReceipt.subtotal) : '—'}</strong>
				</div>
				<div>
					<span class="dim">Tax</span>
					<strong>{selectedReceipt.tax != null ? fmtMoney(selectedReceipt.tax) : '—'}</strong>
				</div>
				<div>
					<span class="dim">Tip</span>
					<strong>{selectedReceipt.tip != null ? fmtMoney(selectedReceipt.tip) : '—'}</strong>
				</div>
				<div>
					<span class="dim">Total</span>
					<strong class="pos" style="font-size: 17px;">{fmtMoney(selectedReceipt.total)}</strong>
				</div>
			</div>

			{#if !selectedReceipt.items || selectedReceipt.items.length === 0}
				<div class="empty-state" style="margin-top: 12px;">No line items stored on this receipt.</div>
			{:else}
				<div class="table-wrap" style="margin-top: 12px;">
					<table>
						<thead>
							<tr>
								<th>Item</th>
								<th>Category</th>
								<th class="right">Qty</th>
								<th class="right">Unit Price</th>
								<th class="right">Total</th>
							</tr>
						</thead>
						<tbody>
							{#each selectedReceipt.items as item (item.id)}
								<tr>
									<td>
										<div style="font-weight: 600;">{item.normalized_name || item.raw_name}</div>
										{#if item.normalized_name && item.raw_name !== item.normalized_name}
											<div class="dim mono" style="font-size: 11px;">{item.raw_name}</div>
										{/if}
									</td>
									<td><span class="badge">{item.category_name || item.category_hint || 'Item'}</span></td>
									<td class="right num">{item.quantity} {item.unit}</td>
									<td class="right num">{item.unit_price != null ? fmtMoney(item.unit_price) : '—'}</td>
									<td class="right num" style="font-weight: 700;">{fmtMoney(item.line_total)}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		{:else}
			<div class="empty-state">Select a receipt on the left to inspect every line item.</div>
		{/if}
	</div>
</section>

<style>
	.sr-file {
		position: absolute;
		width: 1px;
		height: 1px;
		opacity: 0;
		pointer-events: none;
	}

	.upload-card.highlight {
		border-color: var(--emerald-border);
		box-shadow: 0 0 0 2px rgba(16, 185, 129, 0.2), var(--shadow);
	}

	.dropzone {
		width: 100%;
		padding: 26px 16px;
		border-radius: 12px;
		border: 1.5px dashed var(--emerald-border);
		background: rgba(16, 185, 129, 0.06);
		color: var(--text);
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 6px;
		cursor: pointer;
		font-family: var(--font-sans);
		text-align: center;
	}

	.dropzone:hover:not(:disabled) {
		background: rgba(16, 185, 129, 0.12);
	}

	.stats-strip,
	.totals-bar {
		display: grid;
		grid-template-columns: repeat(4, minmax(0, 1fr));
		gap: 10px;
		margin-top: 12px;
		padding: 11px 12px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
	}

	.stats-strip div,
	.totals-bar div {
		display: flex;
		flex-direction: column;
		gap: 2px;
		font-size: 12px;
	}

	.receipt-split {
		display: grid;
		grid-template-columns: 340px 1fr;
		gap: 16px;
		align-items: start;
	}

	@media (max-width: 920px) {
		.receipt-split {
			grid-template-columns: 1fr;
		}
		.stats-strip,
		.totals-bar {
			grid-template-columns: repeat(2, 1fr);
		}
	}

	.receipt-row {
		width: 100%;
		text-align: left;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 11px 12px;
		color: var(--text);
		font-family: var(--font-sans);
		display: flex;
		flex-direction: column;
		gap: 5px;
		cursor: pointer;
	}

	.receipt-row.active {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}
</style>
