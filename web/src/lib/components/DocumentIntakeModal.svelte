<script lang="ts">
	import { apiFetch, ApiError, fmtMoney } from '$lib/api';
	import { appState, type IntakeHint } from '$lib/state.svelte';

	interface IntakeDoc {
		id: number;
		source: string;
		hint_type: string;
		detected_type: string;
		filename: string;
		status: 'queued' | 'processing' | 'needs_review' | 'applied' | 'failed';
		extracted_json: Record<string, unknown>;
		confidence?: number | null;
		error_message?: string;
		user_instructions?: string;
	}

	let selectedFile = $state<File | null>(null);
	let hintType = $state<IntakeHint>('auto');
	let userInstructions = $state('');
	let uploading = $state(false);
	let confirming = $state(false);
	let activeDoc = $state<IntakeDoc | null>(null);
	let errorMsg = $state('');
	let pollTimer: number | null = null;
	let cameraInput = $state<HTMLInputElement | null>(null);
	let fileInput = $state<HTMLInputElement | null>(null);

	$effect(() => {
		if (appState.intakeOpen) {
			hintType = appState.intakeHint;
			errorMsg = '';
		} else {
			stopPolling();
		}
	});

	function stopPolling() {
		if (pollTimer !== null && typeof window !== 'undefined') {
			window.clearInterval(pollTimer);
			pollTimer = null;
		}
	}

	function resetModal() {
		stopPolling();
		selectedFile = null;
		userInstructions = '';
		activeDoc = null;
		errorMsg = '';
		uploading = false;
		confirming = false;
	}

	function close() {
		resetModal();
		appState.closeIntake();
	}

	async function startUpload(source: 'camera' | 'upload') {
		if (!selectedFile) return;
		uploading = true;
		errorMsg = '';
		try {
			const fd = new FormData();
			fd.append('file', selectedFile);
			fd.append('hint_type', hintType);
			fd.append('source', source);
			fd.append('user_instructions', userInstructions.trim());

			const res = await apiFetch<{ document: IntakeDoc }>('/api/intake/upload', {
				method: 'POST',
				body: fd
			});
			activeDoc = res.document;
			if (activeDoc.status === 'queued' || activeDoc.status === 'processing') {
				beginPolling(activeDoc.id);
			}
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Upload failed.';
		} finally {
			uploading = false;
		}
	}

	function beginPolling(docId: number) {
		stopPolling();
		if (typeof window === 'undefined') return;
		let attempts = 0;
		pollTimer = window.setInterval(async () => {
			attempts += 1;
			try {
				const res = await apiFetch<{ document: IntakeDoc }>(`/api/intake/documents/${docId}`);
				activeDoc = res.document;
				if (
					activeDoc.status === 'needs_review' ||
					activeDoc.status === 'applied' ||
					activeDoc.status === 'failed' ||
					attempts >= 45
				) {
					stopPolling();
				}
			} catch {
				if (attempts >= 45) stopPolling();
			}
		}, 1500);
	}

	async function confirmAndSave() {
		if (!activeDoc) return;
		confirming = true;
		errorMsg = '';
		try {
			await apiFetch(`/api/intake/documents/${activeDoc.id}/confirm`, {
				method: 'POST',
				body: JSON.stringify({ overrides: {} })
			});
			appState.notify('Document imported and saved!');
			appState.bumpDataVersion();
			close();
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to save extracted data.';
		} finally {
			confirming = false;
		}
	}

	async function reprocessWithInstructions() {
		if (!activeDoc) return;
		errorMsg = '';
		try {
			const res = await apiFetch<{ document: IntakeDoc }>(
				`/api/intake/documents/${activeDoc.id}/reprocess`,
				{
					method: 'POST',
					body: JSON.stringify({
						hint_type: hintType,
						user_instructions: userInstructions.trim()
					})
				}
			);
			activeDoc = res.document;
			beginPolling(activeDoc.id);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to reprocess.';
		}
	}

	function handleFilePick(files: FileList | null, source: 'camera' | 'upload') {
		const f = files?.[0] ?? null;
		if (!f) return;
		selectedFile = f;
		if (source === 'camera') {
			void startUpload('camera');
		}
	}

	function titleForHint(h: IntakeHint): string {
		if (h === 'paystub') return 'Import Paystub (Camera / PDF)';
		if (h === 'receipt') return 'Scan Receipt (Camera / Photo)';
		if (h === 'tax_form') return 'Import Tax Form (W-2 / 1099 / 1098)';
		if (h === 'bill_statement') return 'Import Bill Statement';
		return 'AI Document Scanner (Paystub · Receipt · Tax Form · Bill)';
	}

	function numField(obj: Record<string, unknown>, key: string): number | null {
		const v = obj[key];
		if (v === null || v === undefined || v === '') return null;
		const n = Number(v);
		return Number.isFinite(n) ? n : null;
	}
</script>

{#if appState.intakeOpen}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label={titleForHint(hintType)}>
		<div class="modal modal-lg">
			<div class="modal-header">
				<div>
					<h3 class="modal-title">{titleForHint(hintType)}</h3>
					<p class="muted" style="margin: 2px 0 0; font-size: 12.5px;">
						Snap a photo with your phone camera or upload a PDF/image. Background AI parses &amp; routes it automatically.
					</p>
				</div>
				<button type="button" class="btn btn-ghost btn-xs" onclick={close}>✕</button>
			</div>

			{#if errorMsg}
				<div class="banner banner-red">{errorMsg}</div>
			{/if}

			{#if !activeDoc}
				<div class="field">
					<label for="intake-hint">Document Type</label>
					<select id="intake-hint" bind:value={hintType}>
						<option value="auto">Auto-Detect (Paystub, Receipt, W-2/1099, Bill)</option>
						<option value="paystub">Paystub (UKG / Workday / Employer)</option>
						<option value="receipt">Receipt (Store / Restaurant / Pharmacy)</option>
						<option value="tax_form">Tax Form (W-2, 1099-INT/DIV/NEC/B, 1098, 5498-SA)</option>
						<option value="bill_statement">Utility / Telecom / Loan Statement</option>
					</select>
				</div>

				<div class="field">
					<label for="intake-instructions">Optional AI Instructions</label>
					<textarea
						id="intake-instructions"
						rows="2"
						placeholder="e.g. Workday bonus stub — ignore employer HSA column, or tag pharmacy items HSA-eligible"
						bind:value={userInstructions}
					></textarea>
				</div>

				<div class="capture-grid">
					<input
						bind:this={cameraInput}
						type="file"
						accept="image/*"
						capture="environment"
						style="display: none;"
						onchange={(e) => handleFilePick((e.currentTarget as HTMLInputElement).files, 'camera')}
					/>
					<input
						bind:this={fileInput}
						type="file"
						accept="image/*,.pdf"
						style="display: none;"
						onchange={(e) => handleFilePick((e.currentTarget as HTMLInputElement).files, 'upload')}
					/>
					<button
						type="button"
						class="capture-btn primary"
						disabled={uploading}
						onclick={() => cameraInput?.click()}
					>
						<span style="font-size: 20px;">📷</span>
						<strong>Take Photo (Camera)</strong>
						<span class="dim" style="font-size: 11.5px;">Snap UKG / Workday screen or receipt</span>
					</button>
					<button
						type="button"
						class="capture-btn"
						disabled={uploading}
						onclick={() => fileInput?.click()}
					>
						<span style="font-size: 20px;">📄</span>
						<strong>Upload PDF / Image</strong>
						<span class="dim" style="font-size: 11.5px;">PDF, PNG, JPEG, WebP up to 15 MB</span>
					</button>
				</div>

				{#if selectedFile}
					<div class="banner banner-sky">
						<span>Selected: <strong>{selectedFile.name}</strong> ({Math.round(selectedFile.size / 1024)} KB)</span>
						<button
							type="button"
							class="btn btn-primary btn-sm"
							disabled={uploading}
							onclick={() => startUpload('upload')}
						>
							{uploading ? 'Uploading…' : 'Upload & Parse with AI'}
						</button>
					</div>
				{/if}
			{:else}
				<div class="stack">
					<div class="row-between">
						<div class="row" style="gap: 8px;">
							<span class="badge badge-sky">{activeDoc.detected_type || activeDoc.hint_type}</span>
							<span
								class="badge"
								class:badge-amber={activeDoc.status === 'queued' || activeDoc.status === 'processing'}
								class:badge-green={activeDoc.status === 'needs_review' || activeDoc.status === 'applied'}
								class:badge-red={activeDoc.status === 'failed'}
							>
								{activeDoc.status.replaceAll('_', ' ')}
							</span>
						</div>
						<span class="dim" style="font-size: 12px;">{activeDoc.filename}</span>
					</div>

					{#if activeDoc.status === 'queued' || activeDoc.status === 'processing'}
						<div class="banner banner-sky">
							<span>Background AI worker is reading your document… This usually takes 3–8 seconds.</span>
						</div>
					{:else if activeDoc.status === 'failed'}
						<div class="banner banner-red">
							<span>{activeDoc.error_message || 'AI parsing failed. Check your Gemini API Key in Settings → AI & MCP.'}</span>
						</div>
						<div class="field">
							<label for="retry-inst">Adjust instructions &amp; retry</label>
							<textarea id="retry-inst" rows="2" bind:value={userInstructions}></textarea>
						</div>
						<div class="row">
							<button type="button" class="btn btn-sm" onclick={reprocessWithInstructions}>Retry Parse</button>
							<button type="button" class="btn btn-ghost btn-sm" onclick={resetModal}>Pick Another File</button>
						</div>
					{:else if activeDoc.status === 'needs_review'}
						{@const ex = activeDoc.extracted_json || {}}
						<div class="review-box">
							{#if activeDoc.detected_type === 'paystub'}
								<div class="row-between" style="margin-bottom: 8px;">
									<strong>{String(ex.earner_name || 'Earner')} — {String(ex.employer_name || 'Employer')}</strong>
									<span class="muted num">{String(ex.pay_date || '')}</span>
								</div>
								<div class="grid-3 num" style="gap: 8px;">
									<div class="mini-stat"><span class="dim">Current Gross</span><strong>{fmtMoney(numField(ex, 'gross_pay') ?? 0)}</strong></div>
									<div class="mini-stat"><span class="dim">Current Taxes</span><strong class="neg">{fmtMoney((numField(ex, 'federal_tax_withheld') ?? 0) + (numField(ex, 'state_tax_withheld') ?? 0) + (numField(ex, 'social_security_tax') ?? 0) + (numField(ex, 'medicare_tax') ?? 0))}</strong></div>
									<div class="mini-stat"><span class="dim">Current Net</span><strong class="pos">{fmtMoney(numField(ex, 'net_pay') ?? 0)}</strong></div>
								</div>
								{#if numField(ex, 'ytd_gross') !== null || (Array.isArray(ex.lines) && ex.lines.length > 0)}
									<div class="grid-3 num" style="gap: 8px; margin-top: 8px;">
										<div class="mini-stat"><span class="dim">YTD Gross</span><strong>{numField(ex, 'ytd_gross') !== null ? fmtMoney(numField(ex, 'ytd_gross') ?? 0) : '—'}</strong></div>
										<div class="mini-stat"><span class="dim">YTD Federal</span><strong class="neg">{numField(ex, 'ytd_federal_tax') !== null ? fmtMoney(numField(ex, 'ytd_federal_tax') ?? 0) : '—'}</strong></div>
										<div class="mini-stat"><span class="dim">YTD State</span><strong class="neg">{numField(ex, 'ytd_state_tax') !== null ? fmtMoney(numField(ex, 'ytd_state_tax') ?? 0) : '—'}</strong></div>
									</div>
									{#if Array.isArray(ex.lines)}
										<p class="muted" style="margin: 6px 0 0; font-size: 12px;">
											Extracted <strong>{ex.lines.length}</strong> detailed line items ({ex.lines.filter((l) => l && typeof l === 'object' && Number((l as Record<string, unknown>).ytd_amount ?? 0) > 0).length} with YTD amounts).
										</p>
									{/if}
								{/if}
							{:else if activeDoc.detected_type === 'receipt'}
								<div class="row-between">
									<strong>{String(ex.merchant_name || 'Receipt')}</strong>
									<strong class="num">{fmtMoney(numField(ex, 'total') ?? 0)}</strong>
								</div>
								<p class="muted" style="margin: 4px 0 0; font-size: 12.5px;">
									{String(ex.receipt_date || '')} · {Array.isArray(ex.items) ? `${ex.items.length} line items` : 'Ready to save'}
								</p>
							{:else if activeDoc.detected_type === 'tax_form'}
								<div class="row-between">
									<strong>{String(ex.form_type || 'Tax Form')} — {String(ex.issuer_name || '')}</strong>
									<span class="badge badge-violet">{String(ex.tax_year || '')}</span>
								</div>
							{:else}
								<div class="row-between" style="margin-bottom: 6px;">
									<strong>{String(ex.provider_name || 'Bill Statement')}</strong>
									<strong class="num">{fmtMoney(numField(ex, 'total_amount') ?? 0)}</strong>
								</div>
								{#if ex.is_loan_statement || numField(ex, 'principal_balance') !== null || numField(ex, 'monthly_escrow') !== null}
									<div class="grid-3 num" style="gap: 8px; margin-top: 8px;">
										<div class="mini-stat">
											<span class="dim">Principal Balance</span>
											<strong>{numField(ex, 'principal_balance') !== null ? fmtMoney(numField(ex, 'principal_balance') ?? 0) : '—'}</strong>
										</div>
										<div class="mini-stat">
											<span class="dim">P &amp; I</span>
											<strong>
												{fmtMoney(numField(ex, 'monthly_principal') ?? 0)} / {fmtMoney(numField(ex, 'monthly_interest') ?? 0)}
											</strong>
										</div>
										<div class="mini-stat">
											<span class="dim">Escrow{numField(ex, 'monthly_pmi') ? ' + PMI' : ''}</span>
											<strong>{fmtMoney((numField(ex, 'monthly_escrow') ?? 0) + (numField(ex, 'monthly_pmi') ?? 0))}</strong>
										</div>
									</div>
									<p class="muted" style="margin: 6px 0 0; font-size: 12px;">
										{#if numField(ex, 'interest_rate_apr')}APR: <strong>{numField(ex, 'interest_rate_apr')}%</strong> · {/if}
										{#if numField(ex, 'escrow_balance') !== null}Escrow Bal: <strong>{fmtMoney(numField(ex, 'escrow_balance') ?? 0)}</strong> · {/if}
										Confirming will auto-reconcile your matching loan balance &amp; PITI auto-amortization.
									</p>
								{/if}
							{/if}

							<details style="margin-top: 10px;">
								<summary class="dim" style="font-size: 12px; cursor: pointer;">View extracted JSON</summary>
								<pre class="json-preview">{JSON.stringify(ex, null, 2)}</pre>
							</details>
						</div>

						<div class="modal-footer">
							<button type="button" class="btn" onclick={resetModal}>Scan Another</button>
							<button type="button" class="btn btn-primary" disabled={confirming} onclick={confirmAndSave}>
								{confirming ? 'Saving…' : 'Confirm & Save to App'}
							</button>
						</div>
					{/if}
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.capture-grid {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 10px;
	}

	@media (max-width: 560px) {
		.capture-grid {
			grid-template-columns: 1fr;
		}
	}

	.capture-btn {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 4px;
		padding: 18px 14px;
		border-radius: 12px;
		border: 1px dashed var(--border-strong);
		background: var(--surface-2);
		color: var(--text);
		cursor: pointer;
		font-family: var(--font-sans);
		transition: border-color 0.15s ease, background 0.15s ease;
	}

	.capture-btn:hover {
		background: var(--surface-hover);
		border-color: var(--emerald);
	}

	.capture-btn.primary {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}

	.review-box {
		background: var(--surface-2);
		border: 1px solid var(--border-strong);
		border-radius: 12px;
		padding: 14px;
	}

	.mini-stat {
		display: flex;
		flex-direction: column;
		gap: 2px;
		background: var(--surface-solid);
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 8px 10px;
		font-size: 13px;
	}

	.json-preview {
		margin: 8px 0 0;
		padding: 10px;
		background: var(--bg);
		border: 1px solid var(--border);
		border-radius: 8px;
		font-family: var(--font-mono);
		font-size: 11.5px;
		overflow-x: auto;
		max-height: 220px;
	}
</style>
