<script lang="ts">
	import { onMount } from 'svelte';
	import { AiChatComposer, type AiComposerModel } from '@mwap/ui';
	import { apiFetch, ApiError, fmtDateTime, fmtMoney, fmtSignedMoney, type Account } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	const composerModels: AiComposerModel[] = [
		{ id: 'gemini-3.8-flash', label: 'Budget AI', tier: 'Gemini' }
	];

	interface ImportFileSummary {
		filename: string;
		mime_type: string;
		extension: string;
		size_bytes: number;
		parse_mode: string;
		preview: string;
		row_count?: number;
	}

	interface ProposedChange {
		id: string;
		selected: boolean;
		target_section: 'ledger' | 'accounts' | 'income_taxes' | 'debts_assets' | 'retirement' | 'budget' | string;
		action: string;
		title: string;
		description: string;
		amount: number;
		date?: string;
		account_name?: string;
		category_name?: string;
		fields?: Record<string, unknown>;
	}

	interface ChatMessage {
		role: 'user' | 'assistant' | string;
		content: string;
		timestamp: string;
	}

	interface ImportSession {
		id: number;
		title: string;
		status: 'review' | 'applied' | 'dismissed' | string;
		doc_class: string;
		target_section: string;
		files_json: ImportFileSummary[];
		summary: string;
		proposed_changes_json: ProposedChange[];
		messages_json: ChatMessage[];
		applied_result_json?: {
			applied_count: number;
			details: string[];
			applied_at: string;
		} | null;
		created_at: string;
		updated_at: string;
	}

	const ACCEPTED_EXTENSIONS =
		'.png,.jpg,.jpeg,.webp,.heic,.heif,.pdf,.csv,.tsv,.ofx,.qfx,.docx,.xlsx,.xls,.txt';

	const DOC_CLASS_LABELS: Record<string, string> = {
		paystub_tax: 'Paystub / Tax Form',
		bank_statement: 'Bank / Credit Card Statement',
		loan_mortgage: 'Loan / Mortgage Statement',
		retirement_investment: '401(k) / Investment Statement',
		receipt: 'Receipt',
		transactions_csv_ofx: 'CSV / OFX Transactions',
		budget_sheet: 'Budget Sheet',
		general: 'Financial Document'
	};

	const SECTION_OPTIONS = [
		{ value: 'ledger', label: 'Ledger' },
		{ value: 'accounts', label: 'Accounts' },
		{ value: 'income_taxes', label: 'Income & Taxes' },
		{ value: 'debts_assets', label: 'Debts & Assets' },
		{ value: 'retirement', label: 'Retirement & Goals' },
		{ value: 'budget', label: 'Budget' }
	];

	let accounts = $state<Account[]>([]);
	let sessions = $state<ImportSession[]>([]);
	let activeSession = $state<ImportSession | null>(null);
	let draftChanges = $state<ProposedChange[]>([]);
	let defaultAccountId = $state('');

	// Upload zone state
	let queuedFiles = $state<File[]>([]);
	let uploadPrompt = $state('');
	let dragOver = $state(false);
	let analyzing = $state(false);
	let fileInputEl: HTMLInputElement | null = $state(null);

	// Chat state
	let chatInput = $state('');
	let sendingChat = $state(false);
	let applying = $state(false);
	let errorMsg = $state('');

	let selectedCount = $derived(draftChanges.filter((c) => c.selected).length);

	function selectSession(s: ImportSession) {
		activeSession = s;
		draftChanges = (s.proposed_changes_json ?? []).map((c) => ({ ...c }));
		errorMsg = '';
	}

	async function loadInitial() {
		try {
			const [sessRes, acctRes] = await Promise.all([
				apiFetch<{ sessions?: ImportSession[] }>('/api/import/sessions'),
				apiFetch<{ accounts?: Account[]; items?: Account[] }>('/api/accounts')
			]);
			sessions = sessRes.sessions ?? [];
			accounts = acctRes.accounts ?? acctRes.items ?? [];
			if (!defaultAccountId) {
				const chk = accounts.find((a) => a.account_type === 'checking');
				if (chk) defaultAccountId = String(chk.id);
			}
			if (sessions.length > 0 && !activeSession) {
				selectSession(sessions[0]);
			}
		} catch {
			// Non-fatal on initial load
		}
	}

	onMount(() => {
		void loadInitial();
	});

	function handleFilePick(files: FileList | null) {
		if (!files || files.length === 0) return;
		const next = [...queuedFiles];
		for (const f of Array.from(files)) {
			if (!next.some((x) => x.name === f.name && x.size === f.size)) {
				next.push(f);
			}
		}
		queuedFiles = next;
	}

	function handleDrop(e: DragEvent) {
		e.preventDefault();
		dragOver = false;
		handleFilePick(e.dataTransfer?.files ?? null);
	}

	function removeQueuedFile(idx: number) {
		queuedFiles = queuedFiles.filter((_, i) => i !== idx);
	}

	async function analyzeFiles() {
		if (queuedFiles.length === 0) return;
		analyzing = true;
		errorMsg = '';
		try {
			const form = new FormData();
			for (const f of queuedFiles) {
				form.append('files', f, f.name);
			}
			if (uploadPrompt.trim()) {
				form.append('prompt', uploadPrompt.trim());
			}
			const res = await apiFetch<{ session: ImportSession }>('/api/import/analyze', {
				method: 'POST',
				body: form
			});
			queuedFiles = [];
			uploadPrompt = '';
			sessions = [res.session, ...sessions.filter((s) => s.id !== res.session.id)];
			selectSession(res.session);
			appState.notify(`Analyzed "${res.session.title}"`);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to analyze uploaded file(s).';
		} finally {
			analyzing = false;
		}
	}

	async function sendChatFromComposer(payload: { text: string; attachments: File[]; model: string }) {
		const msg = payload.text.trim();
		if (!activeSession || !msg || sendingChat) return;
		sendingChat = true;
		errorMsg = '';
		chatInput = '';
		try {
			const res = await apiFetch<{ session: ImportSession }>(
				`/api/import/sessions/${activeSession.id}/chat`,
				{
					method: 'POST',
					body: JSON.stringify({
						message: msg,
						proposed_changes: draftChanges
					})
				}
			);
			sessions = [res.session, ...sessions.filter((s) => s.id !== res.session.id)];
			selectSession(res.session);
		} catch (err) {
			chatInput = msg;
			errorMsg = err instanceof ApiError ? err.detail : 'AI chat request failed.';
		} finally {
			sendingChat = false;
		}
	}

	function addManualProposedRow() {
		const id = `manual_${Date.now().toString(36)}`;
		draftChanges = [
			...draftChanges,
			{
				id,
				selected: true,
				target_section: activeSession?.target_section || 'ledger',
				action: activeSession?.target_section === 'budget' ? 'create_budget_item' : 'create_transaction',
				title: 'New Imported Item',
				description: '',
				amount: 0,
				date: new Date().toISOString().slice(0, 10),
				account_name: accounts.find((a) => String(a.id) === defaultAccountId)?.name ?? '',
				category_name: ''
			}
		];
	}

	function removeProposedRow(id: string) {
		draftChanges = draftChanges.filter((c) => c.id !== id);
	}

	async function applySelectedChanges() {
		if (!activeSession || selectedCount === 0 || applying) return;
		if (
			!confirm(
				`Apply ${selectedCount} selected ${selectedCount === 1 ? 'update' : 'updates'} to your household budget database?`
			)
		) {
			return;
		}
		applying = true;
		errorMsg = '';
		try {
			const res = await apiFetch<{
				ok: boolean;
				applied_count: number;
				details: string[];
				session: ImportSession;
			}>(`/api/import/sessions/${activeSession.id}/apply`, {
				method: 'POST',
				body: JSON.stringify({
					changes: draftChanges,
					default_account_id: defaultAccountId ? Number(defaultAccountId) : null
				})
			});
			sessions = [res.session, ...sessions.filter((s) => s.id !== res.session.id)];
			selectSession(res.session);
			appState.bumpDataVersion();
			appState.notify(`Applied ${res.applied_count} update(s) cleanly`);
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to apply selected updates.';
		} finally {
			applying = false;
		}
	}

	async function deleteSession(sid: number) {
		try {
			await apiFetch(`/api/import/sessions/${sid}`, { method: 'DELETE' });
			sessions = sessions.filter((s) => s.id !== sid);
			if (activeSession?.id === sid) {
				activeSession = sessions[0] ?? null;
				draftChanges = activeSession ? (activeSession.proposed_changes_json ?? []).map((c) => ({ ...c })) : [];
			}
			appState.notify('Import session removed');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Could not delete session', 'err');
		}
	}

	function fmtBytes(n: number): string {
		if (n < 1024) return `${n} B`;
		if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
		return `${(n / (1024 * 1024)).toFixed(1)} MB`;
	}
</script>

<div class="import-page stack" style="gap: 16px;">
	<!-- Header + Dropzone Card -->
	<section class="card">
		<div class="card-header">
			<div>
				<h2 class="card-title" style="font-size: 19px;">Unified AI Document &amp; Data Import</h2>
				<p class="card-subtitle">
					Drop ANY file — PDF, image/screenshot, CSV, OFX/QFX, DOCX, XLSX/XLS, or TXT. AI classifies it,
					extracts structured updates, and chats with you before applying changes.
				</p>
			</div>
		</div>

		<div
			class="dropzone"
			class:drag-over={dragOver}
			role="button"
			tabindex="0"
			aria-label="Drop files or click to select"
			ondragover={(e) => {
				e.preventDefault();
				dragOver = true;
			}}
			ondragleave={() => (dragOver = false)}
			ondrop={handleDrop}
			onclick={() => fileInputEl?.click()}
			onkeydown={(e) => {
				if (e.key === 'Enter' || e.key === ' ') {
					e.preventDefault();
					fileInputEl?.click();
				}
			}}
		>
			<input
				bind:this={fileInputEl}
				type="file"
				multiple
				accept={ACCEPTED_EXTENSIONS}
				style="display: none;"
				onchange={(e) => handleFilePick((e.currentTarget as HTMLInputElement).files)}
			/>
			<div class="dropzone-icon" aria-hidden="true">⬆</div>
			<div style="font-weight: 700; font-size: 14.5px;">
				Drag &amp; drop files here, or click to browse
			</div>
			<div class="dim" style="font-size: 12px; margin-top: 4px;">
				Supports PNG, JPG, WEBP, HEIC, PDF, CSV, OFX, QFX, DOCX, XLSX/XLS, and TXT (multi-file supported)
			</div>
		</div>

		{#if queuedFiles.length > 0}
			<div class="queued-box stack" style="gap: 10px; margin-top: 12px;">
				<div class="row" style="gap: 8px; flex-wrap: wrap;">
					{#each queuedFiles as f, idx (`${f.name}-${f.size}`)}
						<div class="file-chip">
							<strong>{f.name}</strong>
							<span class="dim num">{fmtBytes(f.size)}</span>
							<button
								type="button"
								class="btn btn-ghost btn-xs neg"
								aria-label="Remove {f.name}"
								onclick={() => removeQueuedFile(idx)}
							>
								×
							</button>
						</div>
					{/each}
				</div>

				<div class="row" style="gap: 8px; flex-wrap: wrap;">
					<input
						type="text"
						style="flex: 1; min-width: 220px;"
						placeholder="Optional instructions (e.g. 'Import into Primary Checking' or 'Extract mortgage APR & escrow')…"
						bind:value={uploadPrompt}
					/>
					<button
						type="button"
						class="btn btn-primary"
						disabled={analyzing}
						onclick={analyzeFiles}
					>
						{analyzing ? 'Analyzing with AI…' : `Analyze ${queuedFiles.length} ${queuedFiles.length === 1 ? 'File' : 'Files'}`}
					</button>
				</div>
			</div>
		{/if}
	</section>

	{#if errorMsg}
		<div class="banner banner-red" role="alert">{errorMsg}</div>
	{/if}

	<!-- Main Split Workspace: Parsed Summary & Proposed Changes (Left) + Interactive AI Chat (Right) -->
	{#if activeSession}
		<div class="import-workspace">
			<!-- LEFT: Parsed Summary & Editable Proposed Changes -->
			<section class="card stack" style="gap: 14px; min-width: 0;">
				<div class="row-between" style="gap: 10px; flex-wrap: wrap; align-items: flex-start;">
					<div style="min-width: 0;">
						<div class="row" style="gap: 6px; flex-wrap: wrap;">
							<h3 class="card-title" style="margin: 0;">{activeSession.title}</h3>
							<span class="badge badge-sky">
								{DOC_CLASS_LABELS[activeSession.doc_class] ?? activeSession.doc_class}
							</span>
							<span
								class="badge"
								class:badge-green={activeSession.status === 'applied'}
								class:badge-amber={activeSession.status === 'review'}
							>
								{activeSession.status === 'applied' ? 'Applied' : 'Ready to Review'}
							</span>
						</div>
						<div class="dim" style="font-size: 12px; margin-top: 3px;">
							Target: <strong>{SECTION_OPTIONS.find((s) => s.value === activeSession?.target_section)?.label ?? activeSession.target_section}</strong>
							· Updated {fmtDateTime(activeSession.updated_at)}
						</div>
					</div>
					<button
						type="button"
						class="btn btn-ghost btn-xs neg"
						onclick={() => activeSession && deleteSession(activeSession.id)}
					>
						Delete Session
					</button>
				</div>

				<!-- Uploaded Files Summary -->
				{#if (activeSession.files_json ?? []).length > 0}
					<div class="row" style="gap: 6px; flex-wrap: wrap;">
						{#each activeSession.files_json as f (f.filename)}
							<span class="badge">
								{f.filename} · {f.parse_mode.toUpperCase()} ({fmtBytes(f.size_bytes)})
							</span>
						{/each}
					</div>
				{/if}

				{#if activeSession.applied_result_json}
					<div class="banner banner-green">
						<div>
							<strong>
								Applied {activeSession.applied_result_json.applied_count} update(s)
							</strong>
							<div style="font-size: 12px; margin-top: 2px;">
								{(activeSession.applied_result_json.details ?? []).slice(0, 4).join(' · ')}
							</div>
						</div>
					</div>
				{/if}

				<!-- Editable Proposed Changes Table -->
				<div class="row-between" style="gap: 8px; flex-wrap: wrap;">
					<strong style="font-size: 13.5px;">
						Proposed Changes ({selectedCount} / {draftChanges.length} selected)
					</strong>
					<div class="row" style="gap: 6px;">
						<select
							aria-label="Default target account"
							style="width: auto; max-width: 210px; font-size: 12px; padding: 4px 8px;"
							bind:value={defaultAccountId}
						>
							<option value="">Auto-pick account</option>
							{#each accounts as a (a.id)}
								<option value={String(a.id)}>{a.name}</option>
							{/each}
						</select>
						<button type="button" class="btn btn-xs" onclick={addManualProposedRow}>
							+ Add Row
						</button>
					</div>
				</div>

				{#if draftChanges.length === 0}
					<div class="empty-state" style="padding: 18px;">
						No structured rows proposed yet. Ask AI in the chat panel on the right (for example,
						&ldquo;Extract all line items into Budget&rdquo; or &ldquo;Update my mortgage balance&rdquo;), or click
						<strong>+ Add Row</strong>.
					</div>
				{:else}
					<div class="table-wrap">
						<table>
							<colgroup>
								<col style="width: 7%;" />
								<col style="width: 20%;" />
								<col style="width: 31%;" />
								<col style="width: 18%;" />
								<col style="width: 16%;" />
								<col style="width: 8%;" />
							</colgroup>
							<thead>
								<tr>
									<th>On</th>
									<th>Section</th>
									<th>Title / Details</th>
									<th>Date / Acct</th>
									<th class="right">Amount</th>
									<th class="right">Del</th>
								</tr>
							</thead>
							<tbody>
								{#each draftChanges as chg (chg.id)}
									<tr>
										<td>
											<input type="checkbox" bind:checked={chg.selected} aria-label="Select {chg.title}" />
										</td>
										<td>
											<select
												aria-label="Target section for {chg.title}"
												style="font-size: 12px; padding: 4px 6px;"
												bind:value={chg.target_section}
											>
												{#each SECTION_OPTIONS as opt (opt.value)}
													<option value={opt.value}>{opt.label}</option>
												{/each}
											</select>
										</td>
										<td>
											<input
												type="text"
												style="font-size: 12.5px; padding: 4px 6px; margin-bottom: 3px;"
												bind:value={chg.title}
											/>
											{#if chg.category_name}
												<div class="dim" style="font-size: 11px;">Cat: {chg.category_name}</div>
											{/if}
										</td>
										<td>
											<div class="num" style="font-size: 11.5px;">{chg.date || '—'}</div>
											<div class="dim" style="font-size: 11px;">{chg.account_name || 'Default acct'}</div>
										</td>
										<td class="right">
											<input
												type="number"
												step="0.01"
												class="num"
												style="text-align: right; font-size: 12.5px; padding: 4px 6px;"
												bind:value={chg.amount}
											/>
										</td>
										<td class="right">
											<button
												type="button"
												class="btn btn-ghost btn-xs neg"
												title="Remove row"
												onclick={() => removeProposedRow(chg.id)}
											>
												×
											</button>
										</td>
									</tr>
								{/each}
							</tbody>
						</table>
					</div>
				{/if}

				<div class="row-between" style="padding-top: 8px; border-top: 1px solid var(--border); gap: 8px; flex-wrap: wrap;">
					<span class="dim num" style="font-size: 12px;">
						Selected sum:
						<strong>
							{fmtSignedMoney(draftChanges.filter((c) => c.selected).reduce((s, c) => s + Number(c.amount || 0), 0))}
						</strong>
					</span>
					<button
						type="button"
						class="btn btn-primary"
						disabled={applying || selectedCount === 0}
						onclick={applySelectedChanges}
					>
						{applying
							? 'Applying…'
							: `Apply ${selectedCount} Selected ${selectedCount === 1 ? 'Change' : 'Changes'}`}
					</button>
				</div>
			</section>

			<!-- RIGHT: Interactive AI Chat Thread -->
			<aside class="card chat-panel" aria-label="Interactive AI Import Chat">
				<div class="card-header" style="margin-bottom: 8px;">
					<div>
						<h3 class="card-title" style="font-size: 15px;">Interactive AI Chat</h3>
						<p class="card-subtitle">Clarify, adjust amounts/accounts, or remap sections</p>
					</div>
				</div>

				<div class="chat-thread">
					{#each activeSession.messages_json ?? [] as m, idx (`${m.timestamp}-${idx}`)}
						<div class="chat-bubble" class:user={m.role === 'user'} class:assistant={m.role !== 'user'}>
							<div class="chat-role">
								{m.role === 'user' ? 'You' : 'Budget AI'}
							</div>
							<div class="chat-body">{m.content}</div>
						</div>
					{/each}
				</div>

				<div class="composer-wrap">
					<AiChatComposer
						bind:value={chatInput}
						placeholder="Ask AI to adjust rows, change category/account, or explain…"
						loading={sendingChat}
						models={composerModels}
						allowAttachments={false}
						ariaLabel="Ask Budget AI about imported items"
						onSend={sendChatFromComposer}
					/>
				</div>
			</aside>
		</div>
	{/if}

	<!-- Recent Import Sessions Strip -->
	{#if sessions.length > 0}
		<section class="card card-compact">
			<div class="row-between" style="margin-bottom: 8px;">
				<strong style="font-size: 13px;">Recent Import Sessions ({sessions.length})</strong>
			</div>
			<div class="sessions-strip">
				{#each sessions as s (s.id)}
					<button
						type="button"
						class="session-pill"
						class:active={activeSession?.id === s.id}
						onclick={() => selectSession(s)}
					>
						<span class="session-pill-title">{s.title}</span>
						<span class="badge" class:badge-green={s.status === 'applied'}>
							{s.status}
						</span>
					</button>
				{/each}
			</div>
		</section>
	{/if}
</div>

<style>
	.dropzone {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		text-align: center;
		padding: 28px 18px;
		border-radius: 14px;
		border: 2px dashed var(--border-strong);
		background: var(--bg-soft);
		cursor: pointer;
		transition: border-color 140ms ease, background 140ms ease;
	}

	.dropzone:hover,
	.dropzone.drag-over {
		border-color: var(--accent);
		background: color-mix(in srgb, var(--accent) 8%, var(--bg-soft));
	}

	.dropzone-icon {
		width: 40px;
		height: 40px;
		border-radius: 10px;
		display: grid;
		place-items: center;
		font-size: 18px;
		font-weight: 700;
		background: var(--surface);
		border: 1px solid var(--border);
		margin-bottom: 8px;
	}

	.file-chip {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		padding: 5px 10px;
		border-radius: 999px;
		border: 1px solid var(--border-strong);
		background: var(--bg-soft);
		font-size: 12.5px;
	}

	.import-workspace {
		display: grid;
		grid-template-columns: minmax(0, 1.45fr) minmax(300px, 0.95fr);
		gap: 14px;
		align-items: start;
	}

	.chat-panel {
		display: flex;
		flex-direction: column;
		gap: 10px;
		min-height: 460px;
		max-height: 680px;
		position: sticky;
		top: 12px;
	}

	.chat-thread {
		flex: 1;
		overflow-y: auto;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding-right: 4px;
	}

	.chat-bubble {
		padding: 10px 12px;
		border-radius: 12px;
		border: 1px solid var(--border);
		font-size: 13px;
		line-height: 1.45;
		white-space: pre-wrap;
	}

	.chat-bubble.assistant {
		background: var(--bg-soft);
		align-self: flex-start;
		max-width: 96%;
	}

	.chat-bubble.user {
		background: color-mix(in srgb, var(--accent) 12%, var(--surface));
		border-color: color-mix(in srgb, var(--accent) 35%, var(--border));
		align-self: flex-end;
		max-width: 92%;
	}

	.chat-role {
		font-size: 10.5px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-muted);
		margin-bottom: 3px;
	}

	.chat-form {
		display: flex;
		gap: 8px;
		padding-top: 8px;
		border-top: 1px solid var(--border);
	}

	.chat-form input {
		flex: 1;
		min-width: 0;
	}

	.sessions-strip {
		display: flex;
		gap: 8px;
		flex-wrap: wrap;
	}

	.session-pill {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		padding: 6px 10px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--bg-soft);
		color: var(--text);
		font-size: 12.5px;
		cursor: pointer;
	}

	.session-pill.active {
		border-color: var(--accent);
		background: var(--surface);
		font-weight: 600;
	}

	.session-pill-title {
		max-width: 200px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	@media (max-width: 960px) {
		.import-workspace {
			grid-template-columns: 1fr;
		}
		.chat-panel {
			position: static;
			min-height: 360px;
		}
	}
</style>
