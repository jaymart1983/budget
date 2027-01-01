<script lang="ts">
	import { apiFetch, ApiError, type Account } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface SuggestedMatch {
		account_id: number;
		code: string;
		name: string;
		institution_name: string;
		account_type: string;
		score: number;
		match_reason: string;
	}

	interface FieldDiff {
		field: string;
		label: string;
		current_value: unknown;
		extracted_value: unknown;
		changed: boolean;
		confidence: string;
		source_note: string;
	}

	interface ParseResponse {
		ok: boolean;
		files_processed: number;
		file_names: string[];
		summary: string;
		recommended_mode: 'create' | 'update';
		suggested_match: SuggestedMatch | null;
		fields: Record<string, unknown>;
		confidence: Record<string, string>;
		source_notes: Record<string, string>;
		field_diffs: FieldDiff[];
	}

	interface Props {
		open: boolean;
		accounts: Account[];
		targetAccount?: Account | null;
		onClose: () => void;
		onApplied: () => void | Promise<void>;
	}

	let { open, accounts, targetAccount = null, onClose, onApplied }: Props = $props();

	let files = $state<File[]>([]);
	let hint = $state('');
	let parsing = $state(false);
	let applying = $state(false);
	let errorMsg = $state('');

	let parsed = $state<ParseResponse | null>(null);
	let mode = $state<'create' | 'update'>('create');
	let selectedAccountId = $state<number>(0);
	let editableFields = $state<Record<string, string>>({});
	let checkedFields = $state<Record<string, boolean>>({});
	let enableEstimatePI = $state(true);

	const allFieldMeta: Array<{
		key: string;
		label: string;
		inputType: 'text' | 'number' | 'date' | 'select_type' | 'select_loan';
	}> = [
		{ key: 'account_name', label: 'Account Name', inputType: 'text' },
		{ key: 'institution', label: 'Institution', inputType: 'text' },
		{ key: 'account_type', label: 'Account Type', inputType: 'select_type' },
		{ key: 'loan_type', label: 'Loan Type', inputType: 'select_loan' },
		{ key: 'last_four', label: 'Last 4 Digits', inputType: 'text' },
		{ key: 'current_balance', label: 'Current Balance ($)', inputType: 'number' },
		{ key: 'apr_pct', label: 'APR (%)', inputType: 'number' },
		{ key: 'monthly_payment', label: 'Monthly Payment ($)', inputType: 'number' },
		{ key: 'last_principal_amount', label: 'Last Principal Paid ($)', inputType: 'number' },
		{ key: 'last_interest_amount', label: 'Last Interest Paid ($)', inputType: 'number' },
		{ key: 'escrow_monthly', label: 'Monthly Escrow ($)', inputType: 'number' },
		{ key: 'original_principal', label: 'Original Principal ($)', inputType: 'number' },
		{ key: 'term_months', label: 'Term (Months)', inputType: 'number' },
		{ key: 'payoff_date', label: 'Payoff Date', inputType: 'date' },
		{ key: 'next_due_date', label: 'Next Due Date', inputType: 'date' },
		{ key: 'statement_date', label: 'Statement Date', inputType: 'date' },
		{ key: 'notes', label: 'Notes', inputType: 'text' }
	];

	const numericFieldKeys = new Set([
		'current_balance',
		'apr_pct',
		'monthly_payment',
		'last_principal_amount',
		'last_interest_amount',
		'escrow_monthly',
		'original_principal',
		'term_months'
	]);

	$effect(() => {
		if (open) {
			errorMsg = '';
			if (!parsed) {
				mode = targetAccount ? 'update' : 'create';
				selectedAccountId = targetAccount ? targetAccount.id : 0;
			}
		} else {
			files = [];
			hint = '';
			parsed = null;
			errorMsg = '';
			editableFields = {};
			checkedFields = {};
		}
	});

	function handleFilePick(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const picked = Array.from(input.files ?? []);
		if (picked.length === 0) return;
		const combined = [...files, ...picked].slice(0, 5);
		if (files.length + picked.length > 5) {
			appState.notify('Up to 5 files can be parsed at once.', 'info');
		}
		files = combined;
		input.value = '';
	}

	function removeFile(idx: number) {
		files = files.filter((_, i) => i !== idx);
	}

	function currentValFor(acc: Account | null, key: string): string {
		if (!acc) return '—';
		const p = acc.debt_profile;
		switch (key) {
			case 'account_name':
				return acc.name || '—';
			case 'institution':
				return acc.institution_name || '—';
			case 'account_type':
				return acc.account_type || '—';
			case 'loan_type':
				return p?.loan_type || '—';
			case 'last_four':
				return acc.last_four || '—';
			case 'current_balance':
				return `$${Math.abs(Number(acc.current_balance ?? 0)).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
			case 'apr_pct': {
				const apr = p?.apr ?? acc.interest_rate ?? 0;
				const pct = apr > 0 && apr < 1 ? apr * 100 : apr;
				return pct > 0 ? `${pct.toFixed(2)}%` : '—';
			}
			case 'monthly_payment':
				return p?.scheduled_payment ? `$${Number(p.scheduled_payment).toFixed(2)}` : '—';
			case 'last_principal_amount':
				return p?.last_principal_amount != null ? `$${Number(p.last_principal_amount).toFixed(2)}` : '—';
			case 'last_interest_amount':
				return p?.last_interest_amount != null ? `$${Number(p.last_interest_amount).toFixed(2)}` : '—';
			case 'escrow_monthly':
				return p?.escrow_monthly ? `$${Number(p.escrow_monthly).toFixed(2)}` : '—';
			case 'original_principal':
				return p?.original_principal ? `$${Number(p.original_principal).toFixed(2)}` : '—';
			case 'term_months':
				return p?.term_months ? `${p.term_months} mo` : '—';
			case 'payoff_date':
				return p?.payoff_date ? String(p.payoff_date).slice(0, 10) : '—';
			case 'next_due_date':
				return p?.next_due_date ? String(p.next_due_date).slice(0, 10) : '—';
			case 'statement_date':
				return p?.last_statement_date ? String(p.last_statement_date).slice(0, 10) : '—';
			case 'notes':
				return acc.notes || '—';
			default:
				return '—';
		}
	}

	let activeExistingAccount = $derived(
		mode === 'update' ? (accounts.find((a) => a.id === selectedAccountId) ?? null) : null
	);

	let visibleFieldMeta = $derived(
		allFieldMeta.filter((m) => {
			if (!parsed) return false;
			const val = editableFields[m.key];
			const hasExtracted = val !== undefined && val !== '';
			const isCore = ['account_name', 'institution', 'account_type', 'current_balance', 'apr_pct', 'monthly_payment'].includes(m.key);
			return hasExtracted || (mode === 'create' && isCore);
		})
	);

	async function runParse() {
		if (files.length === 0) {
			errorMsg = 'Choose 1 to 5 screenshots (PNG/JPG/WebP) or PDF statements first.';
			return;
		}
		parsing = true;
		errorMsg = '';
		try {
			const form = new FormData();
			for (const f of files) {
				form.append('files', f, f.name);
			}
			if (targetAccount?.id) {
				form.append('account_id', String(targetAccount.id));
			}
			if (hint.trim()) {
				form.append('hint', hint.trim());
			}

			const res = await apiFetch<ParseResponse>('/api/accounts/ai-parse', {
				method: 'POST',
				body: form
			});
			parsed = res;

			if (targetAccount) {
				mode = 'update';
				selectedAccountId = targetAccount.id;
			} else if (res.suggested_match) {
				mode = 'update';
				selectedAccountId = res.suggested_match.account_id;
			} else {
				mode = 'create';
				selectedAccountId = 0;
			}

			const nextEdit: Record<string, string> = {};
			const nextChecked: Record<string, boolean> = {};
			for (const meta of allFieldMeta) {
				const v = res.fields?.[meta.key];
				if (v !== undefined && v !== null && String(v).trim() !== '') {
					nextEdit[meta.key] = String(v);
					nextChecked[meta.key] = true;
				} else {
					nextEdit[meta.key] = '';
					nextChecked[meta.key] = false;
				}
			}
			editableFields = nextEdit;
			checkedFields = nextChecked;
			enableEstimatePI = ['loan', 'mortgage'].includes(String(res.fields?.account_type ?? targetAccount?.account_type ?? ''));
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to parse files with AI.';
		} finally {
			parsing = false;
		}
	}

	async function applyChanges() {
		if (!parsed) return;
		if (mode === 'update' && !selectedAccountId) {
			errorMsg = 'Select an existing account to update, or switch to Create New Account.';
			return;
		}
		if (mode === 'create' && !editableFields.account_name?.trim()) {
			errorMsg = 'Account Name is required to create a new account.';
			return;
		}

		applying = true;
		errorMsg = '';
		try {
			const selectedKeys: string[] = [];
			const payloadFields: Record<string, unknown> = {
				estimate_pi_enabled: enableEstimatePI
			};

			for (const meta of allFieldMeta) {
				if (!checkedFields[meta.key]) continue;
				const raw = (editableFields[meta.key] ?? '').trim();
				if (!raw) continue;
				selectedKeys.push(meta.key);
				if (numericFieldKeys.has(meta.key)) {
					const num = Number(raw);
					if (Number.isFinite(num)) {
						payloadFields[meta.key] = num;
					}
				} else {
					payloadFields[meta.key] = raw;
				}
			}

			if (selectedKeys.length === 0) {
				errorMsg = 'Check at least one field to apply.';
				applying = false;
				return;
			}

			await apiFetch('/api/accounts/ai-apply', {
				method: 'POST',
				body: JSON.stringify({
					mode,
					account_id: mode === 'update' ? selectedAccountId : 0,
					selected_fields: selectedKeys,
					fields: payloadFields
				})
			});

			appState.notify(
				mode === 'create'
					? `Created account "${editableFields.account_name}" from AI statement`
					: `Updated account & saved balance snapshot`
			);
			await onApplied();
			onClose();
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to apply extracted changes.';
		} finally {
			applying = false;
		}
	}
</script>

{#if open}
	<div
		class="modal-backdrop"
		role="dialog"
		aria-modal="true"
		aria-label="AI Account Builder and Statement Updater"
		tabindex="-1"
		onclick={(e) => {
			if (e.target === e.currentTarget && !parsing && !applying) onClose();
		}}
		onkeydown={(e) => {
			if (e.key === 'Escape' && !parsing && !applying) onClose();
		}}
	>
		<div class="modal-panel ai-modal-panel stack">
			<div class="row-between">
				<div>
					<h3 style="margin: 0; font-size: 18px;">
						{targetAccount ? `Update "${targetAccount.name}" with AI` : 'Import / Update Account with AI'}
					</h3>
					<p class="muted" style="margin: 4px 0 0; font-size: 13px;">
						Upload 1–5 screenshots (PNG, JPG, WebP) or PDF statements to extract balances, APR, P&amp;I splits, and loan terms.
					</p>
				</div>
				<button type="button" class="btn btn-ghost btn-xs" onclick={onClose} disabled={parsing || applying}>
					✕
				</button>
			</div>

			{#if errorMsg}
				<div class="banner banner-amber" role="alert">{errorMsg}</div>
			{/if}

			{#if !parsed}
				<div class="stack" style="gap: 12px;">
					<label class="dropzone">
						<input
							type="file"
							accept="image/png,image/jpeg,image/webp,application/pdf"
							multiple
							onchange={handleFilePick}
							style="display: none;"
						/>
						<strong>Choose 1–5 Statement PDFs or Portal Screenshots</strong>
						<span class="muted" style="font-size: 12.5px;">
							PNG, JPG, WebP, or PDF (up to 15 MB per file). Combine multiple pages or screenshots for full loan terms.
						</span>
					</label>

					{#if files.length > 0}
						<div class="file-list">
							{#each files as f, idx (f.name + '-' + idx)}
								<div class="file-chip">
									<span class="truncate">{f.name}</span>
									<span class="dim num" style="font-size: 11px;">
										{(f.size / 1024).toFixed(0)} KB
									</span>
									<button type="button" class="btn btn-ghost btn-xs" onclick={() => removeFile(idx)}>
										×
									</button>
								</div>
							{/each}
						</div>
					{/if}

					<label class="stack" style="gap: 4px;">
						<span class="muted" style="font-size: 12.5px;">Optional context hint</span>
						<input
							type="text"
							class="input"
							placeholder="e.g. Auto loan payoff quote + monthly statement screenshot"
							bind:value={hint}
						/>
					</label>

					<div class="row" style="justify-content: flex-end; gap: 8px; padding-top: 6px;">
						<button type="button" class="btn btn-ghost" onclick={onClose} disabled={parsing}>
							Cancel
						</button>
						<button
							type="button"
							class="btn btn-primary"
							onclick={runParse}
							disabled={parsing || files.length === 0}
						>
							{parsing ? `Analyzing ${files.length} file(s) with Gemini…` : `Extract with AI (${files.length})`}
						</button>
					</div>
				</div>
			{:else}
				<div class="stack" style="gap: 12px;">
					<div class="summary-strip">
						<div style="font-size: 13px; line-height: 1.45;">
							<strong>AI Summary:</strong> {parsed.summary}
						</div>
						{#if parsed.suggested_match}
							<div class="muted" style="font-size: 12px; margin-top: 4px;">
								Suggested match: <strong>{parsed.suggested_match.name}</strong> ({parsed.suggested_match.institution_name}) — {parsed.suggested_match.match_reason}
							</div>
						{/if}
					</div>

					<!-- Create vs Update Mode Picker -->
					<div class="mode-bar">
						<div class="row" style="gap: 8px;">
							<button
								type="button"
								class={mode === 'update' ? 'btn btn-primary btn-xs' : 'btn btn-xs'}
								onclick={() => (mode = 'update')}
							>
								Update Existing Account
							</button>
							<button
								type="button"
								class={mode === 'create' ? 'btn btn-primary btn-xs' : 'btn btn-xs'}
								onclick={() => (mode = 'create')}
							>
								Create New Account
							</button>
						</div>

						{#if mode === 'update'}
							<select
								class="input"
								style="max-width: 320px;"
								aria-label="Target account to update"
								bind:value={selectedAccountId}
							>
								<option value={0}>Select account…</option>
								{#each accounts as acc (acc.id)}
									<option value={acc.id}>
										{acc.name} ({acc.institution_name || 'Manual'}{acc.last_four ? ` · ••••${acc.last_four}` : ''})
									</option>
								{/each}
							</select>
						{/if}
					</div>

					<!-- Side-by-Side Current -> New Diff Table -->
					<div class="diff-table-wrap">
						<table class="diff-table">
							<thead>
								<tr>
									<th style="width: 32px;">Use</th>
									<th>Field</th>
									{#if mode === 'update'}
										<th>Current</th>
									{/if}
									<th>New AI Extracted (Editable)</th>
									<th>Confidence</th>
								</tr>
							</thead>
							<tbody>
								{#each visibleFieldMeta as meta (meta.key)}
									{@const conf = parsed.confidence?.[meta.key] ?? 'medium'}
									{@const srcNote = parsed.source_notes?.[meta.key] ?? ''}
									<tr>
										<td>
											<input
												type="checkbox"
												aria-label={`Apply ${meta.label}`}
												bind:checked={checkedFields[meta.key]}
											/>
										</td>
										<td>
											<div style="font-weight: 600; font-size: 13px;">{meta.label}</div>
											{#if srcNote}
												<div class="dim" style="font-size: 11px;">{srcNote}</div>
											{/if}
										</td>
										{#if mode === 'update'}
											<td class="muted num" style="font-size: 12.5px;">
												{currentValFor(activeExistingAccount, meta.key)}
											</td>
										{/if}
										<td>
											{#if meta.inputType === 'select_type'}
												<select class="input input-sm" bind:value={editableFields[meta.key]}>
													<option value="checking">Checking</option>
													<option value="savings">Savings</option>
													<option value="cash">Cash</option>
													<option value="credit_card">Credit Card</option>
													<option value="loan">Loan</option>
													<option value="mortgage">Mortgage</option>
													<option value="investment">Investment / Brokerage</option>
													<option value="retirement">Retirement (401k/IRA/HSA)</option>
													<option value="other">Other</option>
												</select>
											{:else if meta.inputType === 'select_loan'}
												<select class="input input-sm" bind:value={editableFields[meta.key]}>
													<option value="other">Other</option>
													<option value="auto">Auto Loan</option>
													<option value="mortgage">Mortgage</option>
													<option value="personal">Personal Loan</option>
													<option value="student">Student Loan</option>
													<option value="heloc">HELOC</option>
													<option value="credit_card">Credit Card</option>
												</select>
											{:else if meta.inputType === 'date'}
												<input type="date" class="input input-sm" bind:value={editableFields[meta.key]} />
											{:else if meta.inputType === 'number'}
												<input type="number" step="any" class="input input-sm num" bind:value={editableFields[meta.key]} />
											{:else}
												<input type="text" class="input input-sm" bind:value={editableFields[meta.key]} />
											{/if}
										</td>
										<td>
											<span
												class={conf === 'high'
													? 'badge badge-green'
													: conf === 'low'
														? 'badge badge-amber'
														: 'badge'}
											>
												{conf}
											</span>
										</td>
									</tr>
								{/each}
							</tbody>
						</table>
					</div>

					{#if ['loan', 'mortgage'].includes(editableFields.account_type || activeExistingAccount?.account_type || '')}
						<label class="row" style="gap: 8px; font-size: 13px;">
							<input type="checkbox" bind:checked={enableEstimatePI} />
							<span>Enable automatic Principal &amp; Interest estimation for this loan</span>
						</label>
					{/if}

					<div class="row-between" style="padding-top: 6px; border-top: 1px solid var(--border);">
						<button type="button" class="btn btn-ghost btn-sm" onclick={() => (parsed = null)} disabled={applying}>
							← Upload Different Files
						</button>
						<div class="row" style="gap: 8px;">
							<button type="button" class="btn btn-ghost" onclick={onClose} disabled={applying}>
								Cancel
							</button>
							<button type="button" class="btn btn-primary" onclick={applyChanges} disabled={applying}>
								{applying
									? 'Saving…'
									: mode === 'create'
										? 'Create Account & Save Snapshot'
										: 'Apply Checked Fields'}
							</button>
						</div>
					</div>
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.modal-backdrop {
		position: fixed;
		inset: 0;
		z-index: 60;
		background: rgba(2, 6, 23, 0.72);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
		overflow-y: auto;
	}
	.ai-modal-panel {
		width: min(820px, 100%);
		max-height: 90dvh;
		overflow-y: auto;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: var(--r-lg, 14px);
		padding: 20px;
		gap: 14px;
	}
	.dropzone {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		text-align: center;
		gap: 6px;
		padding: 24px 16px;
		border-radius: 12px;
		border: 1.5px dashed var(--border);
		background: var(--surface-raised, rgba(255, 255, 255, 0.02));
		cursor: pointer;
	}
	.dropzone:hover {
		border-color: var(--accent);
	}
	.file-list {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
	}
	.file-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 4px 8px 4px 10px;
		border-radius: 999px;
		border: 1px solid var(--border);
		background: var(--surface-raised, transparent);
		font-size: 12.5px;
		max-width: 260px;
	}
	.truncate {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.summary-strip {
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--surface-raised, transparent);
	}
	.mode-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
	}
	.diff-table-wrap {
		overflow-x: hidden;
		border: 1px solid var(--border);
		border-radius: 10px;
	}
	.diff-table {
		width: 100%;
		table-layout: fixed;
		border-collapse: collapse;
		font-size: 13px;
	}
	.diff-table th,
	.diff-table td {
		padding: 8px 8px;
		border-bottom: 1px solid var(--border);
		text-align: left;
		vertical-align: middle;
		overflow-wrap: anywhere;
	}
	.diff-table th {
		font-size: 11.5px;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}
	.diff-table tr:last-child td {
		border-bottom: none;
	}
	.input-sm {
		padding: 5px 8px;
		font-size: 13px;
		width: 100%;
		min-width: 0;
	}
</style>
