<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/stores';
	import {
		apiFetch,
		ApiError,
		copyText,
		fmtDateTime,
		fmtMoney,
		type Account,
		type OAuthClient,
		type PersonalAccessToken,
		type SyncRun
	} from '$lib/api';
	import { appState, THEMES, type ThemeId } from '$lib/state.svelte';

	// -------------------------------------------------------------------------
	// Types
	// -------------------------------------------------------------------------
	interface IntegrationsStatus {
		simplefin_configured: boolean;
		gemini_configured?: boolean;
		gemini_model?: string;
		public_origin?: string;
		app_public_origin?: string;
		mcp_url?: string;
		mcp_endpoint_url?: string;
		recent_sync_runs?: SyncRun[];
		registration_window?: {
			is_open: boolean;
			expires_at?: string | null;
			max_clients?: number;
			registered_count?: number;
		};
	}

	interface PendingDeviceApproval {
		id: number;
		user_code: string;
		client_name: string;
		requested_scopes: string[];
		client_ip: string;
		created_at: string;
		expires_at: string;
	}

	interface GmailSlotRecord {
		id: number;
		account_slot: 1 | 2;
		email_address: string;
		display_label: string;
		auth_mode: 'imap_app_password' | 'gmail_oauth';
		has_credentials: boolean;
		gmail_label: string;
		search_query: string;
		is_enabled: boolean;
		last_synced_at?: string | null;
		last_error: string;
	}

	interface GmailMessageRecord {
		id: number;
		connection_id: number;
		account_slot: number;
		email_address: string;
		subject: string;
		sender: string;
		received_at?: string | null;
		intake_document_id?: number | null;
		status: string;
		created_at: string;
	}

	interface GmailFormState {
		configured: boolean;
		has_credentials: boolean;
		email_address: string;
		display_label: string;
		auth_mode: 'imap_app_password' | 'gmail_oauth';
		secret: string;
		gmail_label: string;
		search_query: string;
		is_enabled: boolean;
		last_synced_at: string | null;
		last_error: string;
	}

	interface AiSettingsState {
		gemini_configured: boolean;
		key_source: 'database' | 'env_or_file' | 'none' | string;
		gemini_model: string;
		default_model: string;
		available_models: string[];
	}

	// -------------------------------------------------------------------------
	// Tab & Core State
	// -------------------------------------------------------------------------
	let activeTab = $state<'connections' | 'ai' | 'household'>('connections');
	let loading = $state(true);

	// SimpleFIN & Integrations
	let status = $state<IntegrationsStatus>({ simplefin_configured: false });
	let syncRuns = $state<SyncRun[]>([]);
	let sfSetupToken = $state('');
	let claimingSf = $state(false);
	let syncingSf = $state(false);

	// Dual-Account Gmail (Slots 1 & 2)
	function blankGmailSlot(slot: 1 | 2): GmailFormState {
		return {
			configured: false,
			has_credentials: false,
			email_address: '',
			display_label: slot === 1 ? 'Primary Gmail' : 'Spouse Gmail',
			auth_mode: 'imap_app_password',
			secret: '',
			gmail_label: 'Budget',
			search_query: '',
			is_enabled: true,
			last_synced_at: null,
			last_error: ''
		};
	}

	let gmailSlot1 = $state<GmailFormState>(blankGmailSlot(1));
	let gmailSlot2 = $state<GmailFormState>(blankGmailSlot(2));
	let gmailMessages = $state<GmailMessageRecord[]>([]);
	let savingGmailSlot = $state<number | null>(null);
	let testingGmailSlot = $state<number | null>(null);
	let deletingGmailSlot = $state<number | null>(null);
	let syncingGmail = $state(false);
	let gmailTestResult = $state<Record<number, { ok: boolean; detail: string; count?: number | null }>>({});

	// Internal Worker AI (Gemini API Key)
	let aiSettings = $state<AiSettingsState>({
		gemini_configured: false,
		key_source: 'none',
		gemini_model: 'gemini-3.8-flash',
		default_model: 'gemini-3.8-flash',
		available_models: ['gemini-3.8-flash', 'gemini-3.5-flash-lite', 'gemini-3.5-flash', 'gemini-4-hydrogen', 'gemini-4-neon']
	});
	let aiKeyInput = $state('');
	let aiModelInput = $state('gemini-3.8-flash');
	let savingAi = $state(false);
	let clearingAi = $state(false);

	// MCP OAuth 2.1 Clients, 1-Click Approvals & PATs (100% preserved)
	let oauthClients = $state<OAuthClient[]>([]);
	let pendingDevices = $state<PendingDeviceApproval[]>([]);
	let pats = $state<PersonalAccessToken[]>([]);
	let busyApprovalId = $state<number | null>(null);
	let quickSetupGeminiBusy = $state(false);
	let showOAuthModal = $state(false);
	let newClientName = $state('Gemini App');
	let newClientKind = $state<'gemini' | 'claude' | 'public' | 'mcp_other'>('gemini');
	let newClientRedirects = $state(
		'https://oauth-redirect.googleusercontent.com/r/\nhttps://oauth-redirect.googleusercontent.com/a/'
	);
	let creatingClient = $state(false);
	let oneTimeClientCreds = $state<{
		client_id: string;
		client_secret?: string | null;
		client_name: string;
	} | null>(null);
	let togglingDcr = $state(false);

	let patName = $state('');
	let patScopeRead = $state(true);
	let patScopeWrite = $state(false);
	let patExpiryDays = $state('90');
	let mintingPat = $state(false);
	let oneTimePat = $state<string | null>(null);

	// Household & Appearance
	let allAccounts = $state<Account[]>([]);
	let primaryCheckingIds = $state<number[]>([]);
	let autoCreateMonthlyBudget = $state(true);
	let savingPrefs = $state(false);

	// iOS Standalone PWA Device Code & Sessions
	let deviceCodeOut = $state<{ code: string; expires_at?: string } | null>(null);
	let generatingCode = $state(false);
	let signingOutAll = $state(false);

	let checkingAccounts = $derived(
		allAccounts.filter((a) => a.is_active && a.account_type === 'checking')
	);

	let mcpUrl = $derived.by(() => {
		if (status.mcp_url) return status.mcp_url;
		if (status.mcp_endpoint_url) return status.mcp_endpoint_url;
		const base =
			status.app_public_origin ||
			status.public_origin ||
			appState.publicOrigin ||
			(typeof window !== 'undefined' ? window.location.origin : '');
		return `${base.replace(/\/$/, '')}/mcp`;
	});

	let approveUrl = $derived(`${mcpUrl}/approve`);

	// -------------------------------------------------------------------------
	// Data Loading
	// -------------------------------------------------------------------------
	function hydrateGmailSlot(slotNum: 1 | 2, records: GmailSlotRecord[]): GmailFormState {
		const hit = records.find((r) => r.account_slot === slotNum);
		if (!hit) return blankGmailSlot(slotNum);
		return {
			configured: true,
			has_credentials: Boolean(hit.has_credentials),
			email_address: hit.email_address,
			display_label: hit.display_label || (slotNum === 1 ? 'Primary Gmail' : 'Spouse Gmail'),
			auth_mode: hit.auth_mode === 'gmail_oauth' ? 'gmail_oauth' : 'imap_app_password',
			secret: '',
			gmail_label: hit.gmail_label || 'Budget',
			search_query: hit.search_query || '',
			is_enabled: Boolean(hit.is_enabled),
			last_synced_at: hit.last_synced_at ?? null,
			last_error: hit.last_error || ''
		};
	}

	async function loadSettings() {
		loading = true;
		try {
			const [stRes, clientsRes, patsRes, runsRes, approvalsRes, gmailRes, aiRes, prefRes, acctRes] =
				await Promise.all([
					apiFetch<IntegrationsStatus>('/api/settings/status').catch(() => status),
					apiFetch<
						| {
								clients?: OAuthClient[];
								items?: OAuthClient[];
								registration_window?: IntegrationsStatus['registration_window'];
						  }
						| OAuthClient[]
					>('/api/settings/oauth-clients').catch(() => []),
					apiFetch<
						{ pats?: PersonalAccessToken[]; items?: PersonalAccessToken[] } | PersonalAccessToken[]
					>('/api/settings/pats').catch(() => []),
					apiFetch<{ items?: SyncRun[]; runs?: SyncRun[] } | SyncRun[]>('/api/sync/runs').catch(
						() => []
					),
					apiFetch<{ pending_device_requests?: PendingDeviceApproval[] }>(
						'/api/settings/mcp-approvals'
					).catch(() => ({ pending_device_requests: [] })),
					apiFetch<{ slots?: GmailSlotRecord[]; recent_messages?: GmailMessageRecord[] }>(
						'/api/settings/gmail'
					).catch(() => ({ slots: [], recent_messages: [] })),
					apiFetch<AiSettingsState>('/api/settings/ai').catch(() => aiSettings),
					apiFetch<{
						primary_checking_account_ids?: number[];
						default_theme?: string;
						auto_create_monthly_budget?: boolean;
					}>('/api/settings/preferences').catch(
						(): {
							primary_checking_account_ids?: number[];
							default_theme?: string;
							auto_create_monthly_budget?: boolean;
						} => ({})
					),
					apiFetch<{ items?: Account[] } | Account[]>('/api/accounts').catch(() => [])
				]);

			const regWin =
				!Array.isArray(clientsRes) && clientsRes.registration_window
					? clientsRes.registration_window
					: stRes.registration_window;
			status = { ...stRes, registration_window: regWin };
			oauthClients = Array.isArray(clientsRes)
				? clientsRes
				: (clientsRes.clients ?? clientsRes.items ?? []);
			pats = Array.isArray(patsRes) ? patsRes : (patsRes.pats ?? patsRes.items ?? []);
			pendingDevices = approvalsRes.pending_device_requests ?? [];
			syncRuns =
				stRes.recent_sync_runs ??
				(Array.isArray(runsRes) ? runsRes : (runsRes.runs ?? runsRes.items ?? []));

			const gmailSlots = gmailRes.slots ?? [];
			gmailSlot1 = hydrateGmailSlot(1, gmailSlots);
			gmailSlot2 = hydrateGmailSlot(2, gmailSlots);
			gmailMessages = gmailRes.recent_messages ?? [];

			aiSettings = {
				gemini_configured: Boolean(aiRes.gemini_configured),
				key_source: aiRes.key_source ?? 'none',
				gemini_model: aiRes.gemini_model || 'gemini-3.8-flash',
				default_model: aiRes.default_model || 'gemini-3.8-flash',
				available_models:
					aiRes.available_models && aiRes.available_models.length > 0
						? aiRes.available_models
						: ['gemini-3.8-flash', 'gemini-3.5-flash-lite', 'gemini-3.5-flash', 'gemini-4-hydrogen', 'gemini-4-neon']
			};
			aiModelInput = aiSettings.gemini_model;

			primaryCheckingIds = Array.isArray(prefRes.primary_checking_account_ids)
				? prefRes.primary_checking_account_ids.map(Number)
				: [];
			autoCreateMonthlyBudget = prefRes.auto_create_monthly_budget ?? true;

			allAccounts = Array.isArray(acctRes) ? acctRes : (acctRes.items ?? []);
		} finally {
			loading = false;
		}
	}

	// -------------------------------------------------------------------------
	// Tab 1 Actions: SimpleFIN & Gmail
	// -------------------------------------------------------------------------
	async function claimSimpleFin(e: SubmitEvent) {
		e.preventDefault();
		if (!sfSetupToken.trim()) return;
		claimingSf = true;
		try {
			await apiFetch('/api/settings/simplefin/claim', {
				method: 'POST',
				body: JSON.stringify({ setup_token: sfSetupToken.trim() })
			});
			sfSetupToken = '';
			appState.notify('SimpleFIN connected securely');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to claim SimpleFIN token', 'err');
		} finally {
			claimingSf = false;
		}
	}

	async function triggerSync() {
		syncingSf = true;
		try {
			await apiFetch('/api/sync/simplefin', { method: 'POST' });
			appState.notify('SimpleFIN sync finished');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Sync failed', 'err');
		} finally {
			syncingSf = false;
		}
	}

	function getSlotState(slotNum: 1 | 2): GmailFormState {
		return slotNum === 1 ? gmailSlot1 : gmailSlot2;
	}

	async function saveGmailSlot(slotNum: 1 | 2, e: SubmitEvent) {
		e.preventDefault();
		const s = getSlotState(slotNum);
		if (!s.email_address.trim()) {
			appState.notify('Enter a Gmail email address first.', 'err');
			return;
		}
		if (!s.configured && !s.secret.trim()) {
			appState.notify('Enter an App Password or OAuth Refresh Token for new Gmail slots.', 'err');
			return;
		}
		savingGmailSlot = slotNum;
		try {
			await apiFetch(`/api/settings/gmail/${slotNum}`, {
				method: 'PUT',
				body: JSON.stringify({
					email_address: s.email_address.trim(),
					display_label: s.display_label.trim(),
					auth_mode: s.auth_mode,
					secret: s.secret.trim() ? s.secret.trim() : null,
					gmail_label: s.gmail_label.trim() || 'Budget',
					search_query: s.search_query.trim(),
					is_enabled: s.is_enabled
				})
			});
			appState.notify(`Saved Gmail Slot ${slotNum} (${s.email_address.trim()})`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : `Failed to save Gmail Slot ${slotNum}`, 'err');
		} finally {
			savingGmailSlot = null;
		}
	}

	async function testGmailSlot(slotNum: 1 | 2) {
		const s = getSlotState(slotNum);
		testingGmailSlot = slotNum;
		try {
			const res = await apiFetch<{
				ok: boolean;
				detail: string;
				message_count?: number | null;
			}>(`/api/settings/gmail/${slotNum}/test`, {
				method: 'POST',
				body: JSON.stringify({
					email_address: s.email_address.trim() || null,
					auth_mode: s.auth_mode,
					secret: s.secret.trim() || null,
					gmail_label: s.gmail_label.trim() || 'Budget'
				})
			});
			gmailTestResult = {
				...gmailTestResult,
				[slotNum]: { ok: res.ok, detail: res.detail, count: res.message_count }
			};
			appState.notify(
				res.ok
					? `Slot ${slotNum} connected (${res.message_count ?? 0} messages in label)`
					: `Slot ${slotNum} test failed: ${res.detail}`,
				res.ok ? 'ok' : 'err'
			);
		} catch (err) {
			const detail = err instanceof ApiError ? err.detail : 'Connection test failed';
			gmailTestResult = { ...gmailTestResult, [slotNum]: { ok: false, detail } };
			appState.notify(detail, 'err');
		} finally {
			testingGmailSlot = null;
		}
	}

	async function deleteGmailSlot(slotNum: 1 | 2) {
		deletingGmailSlot = slotNum;
		try {
			await apiFetch(`/api/settings/gmail/${slotNum}`, { method: 'DELETE' });
			appState.notify(`Removed Gmail Slot ${slotNum}`);
			const nextTests = { ...gmailTestResult };
			delete nextTests[slotNum];
			gmailTestResult = nextTests;
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove Gmail slot', 'err');
		} finally {
			deletingGmailSlot = null;
		}
	}

	async function syncGmailNow() {
		syncingGmail = true;
		try {
			const res = await apiFetch<{
				ok: boolean;
				messages_ingested?: number;
				documents_created?: number;
				connections_checked?: number;
			}>('/api/settings/gmail/sync-now', { method: 'POST' });
			appState.notify(
				`Gmail sync checked ${res.connections_checked ?? 0} account(s): ${res.messages_ingested ?? 0} message(s), ${res.documents_created ?? 0} intake doc(s) queued`,
				res.ok ? 'ok' : 'info'
			);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Gmail sync failed', 'err');
		} finally {
			syncingGmail = false;
		}
	}

	// -------------------------------------------------------------------------
	// Tab 2 Actions: Internal Worker AI & MCP (100% preserved)
	// -------------------------------------------------------------------------
	async function saveAiSettings(e: SubmitEvent) {
		e.preventDefault();
		savingAi = true;
		try {
			await apiFetch('/api/settings/ai', {
				method: 'PUT',
				body: JSON.stringify({
					gemini_api_key: aiKeyInput.trim() ? aiKeyInput.trim() : null,
					gemini_model: aiModelInput
				})
			});
			aiKeyInput = '';
			appState.notify('Saved Internal Worker AI configuration');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save AI settings', 'err');
		} finally {
			savingAi = false;
		}
	}

	async function clearAiKey() {
		clearingAi = true;
		try {
			await apiFetch('/api/settings/ai', {
				method: 'PUT',
				body: JSON.stringify({ clear: true, gemini_model: aiModelInput })
			});
			aiKeyInput = '';
			appState.notify('Cleared saved Gemini API key from database');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to clear Gemini key', 'err');
		} finally {
			clearingAi = false;
		}
	}

	async function approveDeviceRequest(req: PendingDeviceApproval) {
		busyApprovalId = req.id;
		try {
			const res = await apiFetch<{ token?: string }>(`/api/settings/mcp-approvals/${req.id}/approve`, {
				method: 'POST',
				body: JSON.stringify({ scopes: req.requested_scopes })
			});
			if (res.token) {
				oneTimePat = res.token;
			}
			appState.notify(`Approved ${req.client_name} — MCP key created automatically`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to approve MCP request', 'err');
		} finally {
			busyApprovalId = null;
		}
	}

	async function denyDeviceRequest(req: PendingDeviceApproval) {
		busyApprovalId = req.id;
		try {
			await apiFetch(`/api/settings/mcp-approvals/${req.id}/deny`, { method: 'POST' });
			appState.notify(`Denied ${req.client_name}`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to deny MCP request', 'err');
		} finally {
			busyApprovalId = null;
		}
	}

	async function quickSetupGeminiOAuth() {
		quickSetupGeminiBusy = true;
		try {
			const res = await apiFetch<{
				client?: { client_id: string; client_name: string };
				client_id?: string;
				client_secret?: string | null;
			}>('/api/settings/oauth-clients', {
				method: 'POST',
				body: JSON.stringify({
					client_name: 'Gemini App',
					confidential: true,
					redirect_uris: [
						'https://oauth-redirect.googleusercontent.com/r/',
						'https://oauth-redirect.googleusercontent.com/a/'
					]
				})
			});
			oneTimeClientCreds = {
				client_id: res.client?.client_id ?? res.client_id ?? '',
				client_name: res.client?.client_name ?? 'Gemini App',
				client_secret: res.client_secret ?? null
			};
			appState.notify('Gemini OAuth 2.1 keys created — copy Client ID & Secret below');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create Gemini client', 'err');
		} finally {
			quickSetupGeminiBusy = false;
		}
	}

	async function createOAuthClient(e: SubmitEvent) {
		e.preventDefault();
		creatingClient = true;
		try {
			const redirectUris = newClientRedirects
				.split('\n')
				.map((s) => s.trim())
				.filter(Boolean);
			const res = await apiFetch<{
				client?: { client_id: string; client_name: string };
				client_id?: string;
				client_name?: string;
				client_secret?: string | null;
			}>('/api/settings/oauth-clients', {
				method: 'POST',
				body: JSON.stringify({
					client_name: newClientName.trim(),
					client_kind: newClientKind,
					confidential: newClientKind !== 'public' && newClientKind !== 'claude',
					redirect_uris: redirectUris
				})
			});
			oneTimeClientCreds = {
				client_id: res.client?.client_id ?? res.client_id ?? '',
				client_name: res.client?.client_name ?? res.client_name ?? newClientName.trim(),
				client_secret: res.client_secret ?? null
			};
			showOAuthModal = false;
			appState.notify('OAuth 2.1 client created — copy secret now');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create OAuth client', 'err');
		} finally {
			creatingClient = false;
		}
	}

	async function resetClientSecret(client: OAuthClient) {
		try {
			const res = await apiFetch<{ client_id: string; client_secret: string }>(
				`/api/settings/oauth-clients/${encodeURIComponent(client.client_id)}/reset-secret`,
				{ method: 'POST' }
			);
			oneTimeClientCreds = {
				client_id: res.client_id,
				client_secret: res.client_secret,
				client_name: client.client_name
			};
			appState.notify('Client secret rotated — copy new secret now');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to reset secret', 'err');
		}
	}

	async function revokeClientTokens(client: OAuthClient) {
		try {
			await apiFetch(
				`/api/settings/oauth-clients/${encodeURIComponent(client.client_id)}/revoke`,
				{ method: 'POST' }
			);
			appState.notify(`Revoked active tokens for ${client.client_name}`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to revoke tokens', 'err');
		}
	}

	async function toggleClientStatus(client: OAuthClient) {
		const nextStatus = client.status === 'active' ? 'disabled' : 'active';
		try {
			await apiFetch(`/api/settings/oauth-clients/${encodeURIComponent(client.client_id)}/status`, {
				method: 'POST',
				body: JSON.stringify({ status: nextStatus })
			});
			appState.notify(`${client.client_name} ${nextStatus}`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update client', 'err');
		}
	}

	async function deleteClient(client: OAuthClient) {
		try {
			await apiFetch(`/api/settings/oauth-clients/${encodeURIComponent(client.client_id)}`, {
				method: 'DELETE'
			});
			appState.notify(`Deleted ${client.client_name}`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete client', 'err');
		}
	}

	async function toggleRegistrationWindow(open: boolean) {
		togglingDcr = true;
		try {
			await apiFetch('/api/settings/oauth-register-window', {
				method: 'POST',
				body: JSON.stringify({ action: open ? 'open' : 'close', minutes: 15, max_clients: 1 })
			});
			appState.notify(
				open ? 'Dynamic registration open for 15 minutes' : 'Dynamic registration closed'
			);
			await loadSettings();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to toggle registration window',
				'err'
			);
		} finally {
			togglingDcr = false;
		}
	}

	async function mintPat(e: SubmitEvent) {
		e.preventDefault();
		const scopes: string[] = [];
		if (patScopeRead) scopes.push('budget:read');
		if (patScopeWrite) scopes.push('budget:write');
		if (scopes.length === 0) {
			appState.notify('Select at least one scope', 'err');
			return;
		}
		mintingPat = true;
		try {
			const res = await apiFetch<{ token: string }>('/api/settings/pats', {
				method: 'POST',
				body: JSON.stringify({
					name: patName.trim(),
					scopes,
					expires_days: patExpiryDays ? Number(patExpiryDays) : null
				})
			});
			oneTimePat = res.token;
			patName = '';
			appState.notify('Personal Access Token minted — copy it now');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to mint PAT', 'err');
		} finally {
			mintingPat = false;
		}
	}

	async function revokePat(id: number) {
		try {
			await apiFetch(`/api/settings/pats/${id}`, { method: 'DELETE' });
			appState.notify('Personal Access Token revoked');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to revoke PAT', 'err');
		}
	}

	// -------------------------------------------------------------------------
	// Tab 3 Actions: Themes, Primary Checking Preferences & Sessions
	// -------------------------------------------------------------------------
	async function selectThemeCard(id: ThemeId) {
		appState.applyTheme(id);
		const themeObj = THEMES.find((t) => t.id === id);
		try {
			await apiFetch('/api/settings/preferences', {
				method: 'PUT',
				body: JSON.stringify({ default_theme: id })
			});
			appState.notify(`Applied "${themeObj?.name ?? id}" theme`);
		} catch {
			// LocalStorage already applied the exact theme
			appState.notify(`Applied "${themeObj?.name ?? id}" theme`);
		}
	}

	function toggleCheckingId(accId: number) {
		if (primaryCheckingIds.includes(accId)) {
			primaryCheckingIds = primaryCheckingIds.filter((id) => id !== accId);
		} else {
			primaryCheckingIds = [...primaryCheckingIds, accId];
		}
	}

	async function saveHouseholdPreferences(e: SubmitEvent) {
		e.preventDefault();
		savingPrefs = true;
		try {
			await apiFetch('/api/settings/preferences', {
				method: 'PUT',
				body: JSON.stringify({
					primary_checking_account_ids: primaryCheckingIds,
					auto_create_monthly_budget: autoCreateMonthlyBudget
				})
			});
			appState.notify('Household budget preferences saved');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save preferences', 'err');
		} finally {
			savingPrefs = false;
		}
	}

	async function generateDeviceCode() {
		generatingCode = true;
		try {
			deviceCodeOut = await apiFetch<{ code: string; expires_in?: number; expires_at?: string }>(
				'/api/auth/device-code',
				{ method: 'POST' }
			);
			appState.notify('2-minute iOS sign-in code generated');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to generate device code', 'err');
		} finally {
			generatingCode = false;
		}
	}

	async function signOutAllDevices() {
		signingOutAll = true;
		try {
			await apiFetch('/api/auth/logout-all', { method: 'POST' });
			appState.user = null;
			await goto('/login', { replaceState: true });
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to revoke sessions', 'err');
		} finally {
			signingOutAll = false;
		}
	}

	async function doCopy(value: string, label: string) {
		const ok = await copyText(value);
		appState.notify(ok ? `Copied ${label}` : 'Clipboard copy blocked', ok ? 'ok' : 'err');
	}

	$effect(() => {
		const tabParam = $page.url.searchParams.get('tab');
		if (tabParam === 'connections' || tabParam === 'ai' || tabParam === 'household') {
			activeTab = tabParam;
		}
	});

	onMount(() => {
		void loadSettings();
	});
</script>

<!-- Page Header -->
<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Settings, Connections &amp; AI</h2>
		<p class="card-subtitle">
			SimpleFIN &amp; dual Gmail ingestion, 1-Click MCP &amp; Worker Gemini AI, and Household themes &amp; budget accounts
		</p>
	</div>
	<button type="button" class="btn btn-sm" onclick={loadSettings}>Refresh</button>
</div>

<!-- 3-Tab Switcher -->
<div class="tabs" role="tablist" aria-label="Settings Sections">
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'connections'}
		class="tab-btn"
		class:active={activeTab === 'connections'}
		onclick={() => (activeTab = 'connections')}
	>
		Connections (SimpleFIN &amp; Gmail)
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'ai'}
		class="tab-btn"
		class:active={activeTab === 'ai'}
		onclick={() => (activeTab = 'ai')}
	>
		AI &amp; MCP
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'household'}
		class="tab-btn"
		class:active={activeTab === 'household'}
		onclick={() => (activeTab = 'household')}
	>
		Household &amp; Appearance
	</button>
</div>

{#if loading}
	<div class="card"><p class="muted" style="margin: 0;">Loading settings…</p></div>
{/if}

{#if activeTab === 'connections'}
	<!-- ===================================================================== -->
	<!-- TAB 1: CONNECTIONS (SIMPLEFIN + DUAL GMAIL)                           -->
	<!-- ===================================================================== -->

	<!-- SimpleFIN Bank Sync -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">SimpleFIN Bank Sync</h3>
				<p class="card-subtitle">
					Automated Wells Fargo, Chase, Capital One &amp; Fidelity read-only bank and investment sync
				</p>
			</div>
			<span
				class="badge"
				class:badge-green={status.simplefin_configured}
				class:badge-amber={!status.simplefin_configured}
			>
				{status.simplefin_configured ? 'Connected' : 'Not Connected'}
			</span>
		</div>

		<form class="stack" onsubmit={claimSimpleFin}>
			<div class="field">
				<label for="sf-tok">One-Time SimpleFIN Setup Token (Base64)</label>
				<input
					id="sf-tok"
					type="password"
					placeholder="Paste setup token from beta-bridge.simplefin.org…"
					bind:value={sfSetupToken}
				/>
			</div>
			<div class="row">
				<button
					type="submit"
					class="btn btn-primary btn-sm"
					disabled={claimingSf || !sfSetupToken.trim()}
				>
					{claimingSf ? 'Claiming…' : 'Claim & Save Token'}
				</button>
				<button
					type="button"
					class="btn btn-sm"
					disabled={syncingSf || !status.simplefin_configured}
					onclick={triggerSync}
				>
					{syncingSf ? 'Syncing…' : 'Sync Now'}
				</button>
			</div>
		</form>

		{#if syncRuns.length > 0}
			<div>
				<strong style="font-size: 12.5px; color: var(--text-muted);">Recent SimpleFIN Sync Runs</strong>
				<div class="table-wrap" style="margin-top: 6px;">
					<table>
						<thead>
							<tr>
								<th>Started</th>
								<th>Status</th>
								<th class="right">Accounts</th>
								<th class="right">+Transactions</th>
								<th class="right">Bills Matched</th>
							</tr>
						</thead>
						<tbody>
							{#each syncRuns.slice(0, 6) as run (run.id)}
								<tr>
									<td class="num muted">{fmtDateTime(run.started_at)}</td>
									<td>
										<span
											class="badge"
											class:badge-green={run.status === 'succeeded'}
											class:badge-red={run.status === 'failed'}
											class:badge-amber={run.status === 'running'}
										>
											{run.status}
										</span>
									</td>
									<td class="right num">{run.accounts_synced}</td>
									<td class="right num">{run.transactions_added}</td>
									<td class="right num">{run.bills_matched}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			</div>
		{/if}
	</section>

	<!-- Gmail Accounts (Up to 2 Household Accounts) -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">Gmail Accounts (Up to 2 Household Accounts)</h3>
				<p class="card-subtitle">
					Automatically ingest paystubs, receipts, utility statements, and tax forms tagged with your Gmail label (default <code>Budget</code>)
				</p>
			</div>
			<button
				type="button"
				class="btn btn-primary btn-sm"
				disabled={syncingGmail || (!gmailSlot1.configured && !gmailSlot2.configured)}
				onclick={syncGmailNow}
			>
				{syncingGmail ? 'Syncing Gmail…' : 'Sync Gmail Now'}
			</button>
		</div>

		<div class="grid-2">
			{#each ([{ num: 1 as const, state: gmailSlot1 }, { num: 2 as const, state: gmailSlot2 }]) as slot (slot.num)}
				{@const testRes = gmailTestResult[slot.num]}
				<form class="gmail-slot-card stack" onsubmit={(e) => saveGmailSlot(slot.num, e)}>
					<div class="row-between">
						<div>
							<strong style="font-size: 14.5px;">Gmail Slot {slot.num}</strong>
							{#if slot.state.last_synced_at}
								<div class="dim" style="font-size: 11.5px;">
									Last synced: {fmtDateTime(slot.state.last_synced_at)}
								</div>
							{/if}
						</div>
						<span
							class="badge"
							class:badge-green={slot.state.configured && slot.state.is_enabled}
							class:badge-amber={slot.state.configured && !slot.state.is_enabled}
						>
							{!slot.state.configured
								? 'Not Configured'
								: slot.state.is_enabled
									? 'Connected'
									: 'Paused'}
						</span>
					</div>

					<div class="field">
						<label for={`gm-mode-${slot.num}`}>Connection Mode</label>
						<select id={`gm-mode-${slot.num}`} bind:value={slot.state.auth_mode}>
							<option value="imap_app_password">Label-Scoped IMAP + App Password (Recommended)</option>
							<option value="gmail_oauth">Gmail API OAuth (Refresh Token)</option>
						</select>
					</div>

					<div class="form-row">
						<div class="field">
							<label for={`gm-email-${slot.num}`}>Gmail Address</label>
							<input
								id={`gm-email-${slot.num}`}
								type="text"
								placeholder="user@example.com"
								bind:value={slot.state.email_address}
							/>
						</div>
						<div class="field">
							<label for={`gm-disp-${slot.num}`}>Friendly Label</label>
							<input
								id={`gm-disp-${slot.num}`}
								type="text"
								placeholder="e.g. Primary Gmail"
								bind:value={slot.state.display_label}
							/>
						</div>
					</div>

					<div class="form-row">
						<div class="field">
							<label for={`gm-lbl-${slot.num}`}>Gmail Label to Watch</label>
							<input
								id={`gm-lbl-${slot.num}`}
								type="text"
								placeholder="Budget"
								bind:value={slot.state.gmail_label}
							/>
						</div>
						<div class="field">
							<label for={`gm-q-${slot.num}`}>Optional Search Query</label>
							<input
								id={`gm-q-${slot.num}`}
								type="text"
								placeholder="e.g. has:attachment"
								bind:value={slot.state.search_query}
							/>
						</div>
					</div>

					<div class="field">
						<label for={`gm-sec-${slot.num}`}>
							{slot.state.auth_mode === 'imap_app_password'
								? 'Google 16-Char App Password'
								: 'OAuth Refresh Token (or JSON)'}
							{#if slot.state.has_credentials}
								<span class="pos"> (saved — leave blank to keep)</span>
							{/if}
						</label>
						<input
							id={`gm-sec-${slot.num}`}
							type="password"
							placeholder={slot.state.auth_mode === 'imap_app_password'
								? 'xxxx xxxx xxxx xxxx'
								: '1//0g...'}
							bind:value={slot.state.secret}
						/>
					</div>

					<label class="checkbox-row">
						<input type="checkbox" bind:checked={slot.state.is_enabled} />
						<span>Enable background polling for Slot {slot.num}</span>
					</label>

					{#if slot.state.last_error}
						<div class="banner banner-red" style="font-size: 12px;">
							<span>Last error: {slot.state.last_error}</span>
						</div>
					{/if}

					{#if testRes}
						<div class="banner" class:banner-green={testRes.ok} class:banner-red={!testRes.ok} style="font-size: 12px;">
							<span>
								{testRes.detail}
								{#if testRes.ok && testRes.count != null}
									({testRes.count} messages in label)
								{/if}
							</span>
						</div>
					{/if}

					<div class="row" style="gap: 6px; margin-top: auto;">
						<button
							type="submit"
							class="btn btn-primary btn-xs"
							disabled={savingGmailSlot === slot.num}
						>
							{savingGmailSlot === slot.num ? 'Saving…' : 'Save'}
						</button>
						<button
							type="button"
							class="btn btn-xs"
							disabled={testingGmailSlot === slot.num}
							onclick={() => testGmailSlot(slot.num)}
						>
							{testingGmailSlot === slot.num ? 'Testing…' : 'Test Connection'}
						</button>
						{#if slot.state.configured}
							<button
								type="button"
								class="btn btn-danger btn-xs"
								style="margin-left: auto;"
								disabled={deletingGmailSlot === slot.num}
								onclick={() => deleteGmailSlot(slot.num)}
							>
								{deletingGmailSlot === slot.num ? 'Removing…' : 'Remove'}
							</button>
						{/if}
					</div>
				</form>
			{/each}
		</div>

		{#if gmailMessages.length > 0}
			<div>
				<strong style="font-size: 12.5px; color: var(--text-muted);">
					Recent Ingested Gmail Messages ({gmailMessages.length})
				</strong>
				<div class="table-wrap" style="margin-top: 6px;">
					<table>
						<thead>
							<tr>
								<th>Slot</th>
								<th>Subject</th>
								<th>Sender</th>
								<th>Received</th>
								<th>Status</th>
							</tr>
						</thead>
						<tbody>
							{#each gmailMessages as msg (msg.id)}
								<tr>
									<td><span class="badge badge-sky">Slot {msg.account_slot}</span></td>
									<td>
										<strong>{msg.subject || '(No subject)'}</strong>
										{#if msg.intake_document_id}
											<a href="/ledger?tab=docs" style="margin-left: 6px; font-size: 11.5px;">
												View Doc #{msg.intake_document_id}
											</a>
										{/if}
									</td>
									<td class="muted" style="font-size: 12.5px;">{msg.sender}</td>
									<td class="num muted">{fmtDateTime(msg.received_at ?? msg.created_at)}</td>
									<td><span class="badge badge-green">{msg.status}</span></td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			</div>
		{/if}
	</section>
{:else if activeTab === 'ai'}
	<!-- ===================================================================== -->
	<!-- TAB 2: AI & MCP (INTERNAL WORKER GEMINI + 100% EXISTING MCP UI)       -->
	<!-- ===================================================================== -->

	<!-- Internal Worker AI (Gemini API Key) -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">Internal Worker AI (Gemini API Key)</h3>
				<p class="card-subtitle">
					Encrypted at rest — runs strictly in the background worker for camera/PDF/Gmail document parsing, monthly budget reviews, tax strategy audits, retirement alignment, and monthly asset valuations (zero Cloudflare 502 timeouts!)
				</p>
			</div>
			<span
				class="badge"
				class:badge-green={aiSettings.gemini_configured}
				class:badge-amber={!aiSettings.gemini_configured}
			>
				{#if aiSettings.gemini_configured}
					Configured ({aiSettings.key_source === 'database' ? 'Database' : 'Env/File'})
				{:else}
					Not Configured
				{/if}
			</span>
		</div>

		<form class="stack" onsubmit={saveAiSettings}>
			<div class="form-row">
				<div class="field">
					<label for="ai-key">
						Gemini API Key
						{#if aiSettings.gemini_configured}
							<span class="pos"> (active — leave blank to keep current key)</span>
						{/if}
					</label>
					<input
						id="ai-key"
						type="password"
						placeholder="AIzaSy…"
						bind:value={aiKeyInput}
					/>
				</div>
				<div class="field">
					<label for="ai-model">Worker Gemini Model</label>
					<select id="ai-model" bind:value={aiModelInput}>
						{#each aiSettings.available_models as mod (mod)}
							<option value={mod}>{mod}</option>
						{/each}
					</select>
				</div>
			</div>
			<div class="row">
				<button type="submit" class="btn btn-primary btn-sm" disabled={savingAi}>
					{savingAi ? 'Saving…' : 'Save AI Settings'}
				</button>
				{#if aiSettings.key_source === 'database'}
					<button
						type="button"
						class="btn btn-danger btn-sm"
						disabled={clearingAi}
						onclick={clearAiKey}
					>
						{clearingAi ? 'Clearing…' : 'Clear Saved Key'}
					</button>
				{/if}
			</div>
		</form>
	</section>

	<!-- Interactive MCP Apps Summary -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">Gemini &amp; Claude via 1-Click MCP &amp; Interactive Apps</h3>
				<p class="card-subtitle">
					Connect Gemini App, Claude, or Antigravity directly to your live ledger over Streamable HTTP MCP
				</p>
			</div>
			<span class="badge badge-green">MCP Ready</span>
		</div>

		<div class="grid-2" style="gap: 10px;">
			<div class="row-between secret-box">
				<div style="min-width: 0;">
					<span class="dim" style="font-size: 11px; display: block;">MCP STREAMABLE HTTP ENDPOINT</span>
					<span class="mono" style="font-size: 12.5px; word-break: break-all;">{mcpUrl}</span>
				</div>
				<button type="button" class="btn btn-xs" onclick={() => doCopy(mcpUrl, 'MCP URL')}>Copy</button>
			</div>
			<div class="row-between secret-box">
				<div style="min-width: 0;">
					<span class="dim" style="font-size: 11px; display: block;">1-CLICK DEVICE APPROVAL PAGE (ZERO MANUAL KEYS)</span>
					<a href="/mcp/approve" class="mono" style="font-size: 12.5px; word-break: break-all;">{approveUrl}</a>
				</div>
				<button type="button" class="btn btn-xs" onclick={() => doCopy(approveUrl, 'Approval URL')}>Copy</button>
			</div>
		</div>

		<div class="dim" style="font-size: 12.5px; line-height: 1.5;">
			Includes self-documenting guide (<code>get_app_guide</code>), full read/write tools (rename/hide accounts, check off bills, categorize transactions, create rules &amp; scenarios, ingest receipts), and interactive <strong>MCP Apps</strong> widgets:
		</div>
		<div class="row" style="gap: 6px; flex-wrap: wrap;">
			<span class="badge badge-sky">ui://budget/dashboard</span>
			<span class="badge badge-sky">ui://budget/bills</span>
			<span class="badge badge-sky">ui://budget/debt-planner</span>
		</div>
	</section>

	<!-- Gemini App / Claude MCP OAuth 2.1 Clients & 1-Click Device Approvals -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">OAuth 2.1 Clients &amp; 1-Click Device Approvals</h3>
				<p class="card-subtitle">
					Clicking <strong>Approve</strong> on <code>/authorize</code> or <code>/mcp/approve</code> automatically activates the client and creates its scoped keys
				</p>
			</div>
			<div class="row">
				<button
					type="button"
					class="btn btn-primary btn-sm"
					disabled={quickSetupGeminiBusy}
					onclick={quickSetupGeminiOAuth}
				>
					{quickSetupGeminiBusy ? 'Creating…' : '✦ 1-Click Gemini OAuth Keys'}
				</button>
				<button
					type="button"
					class="btn btn-sm"
					disabled={togglingDcr}
					onclick={() => toggleRegistrationWindow(!status.registration_window?.is_open)}
				>
					{status.registration_window?.is_open
						? 'Close Dynamic Registration'
						: 'Open 15-Min Dynamic Registration'}
				</button>
				<button type="button" class="btn btn-sm" onclick={() => (showOAuthModal = true)}>
					+ Custom OAuth Client
				</button>
			</div>
		</div>

		{#if pendingDevices.length > 0}
			<div class="banner banner-amber">
				<div class="stack" style="width: 100%; gap: 8px;">
					<strong>Pending 1-Click MCP Approvals ({pendingDevices.length})</strong>
					{#each pendingDevices as req (req.id)}
						<div class="row-between secret-box">
							<div>
								<strong>{req.client_name}</strong>
								<span class="badge badge-sky mono" style="margin-left: 6px;">{req.user_code}</span>
								<div class="dim" style="font-size: 12px; margin-top: 2px;">
									Scopes: {req.requested_scopes.join(', ')} · Expires {fmtDateTime(req.expires_at)}
								</div>
							</div>
							<div class="row" style="gap: 6px;">
								<button
									type="button"
									class="btn btn-primary btn-xs"
									disabled={busyApprovalId === req.id}
									onclick={() => approveDeviceRequest(req)}
								>
									{busyApprovalId === req.id ? 'Creating Key…' : 'Approve & Create Key'}
								</button>
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									disabled={busyApprovalId === req.id}
									onclick={() => denyDeviceRequest(req)}
								>
									Deny
								</button>
							</div>
						</div>
					{/each}
				</div>
			</div>
		{/if}

		{#if status.registration_window?.is_open}
			<div class="banner banner-amber">
				<span>
					Dynamic Client Registration (<code>/register</code>) is temporarily OPEN until
					<strong>{fmtDateTime(status.registration_window.expires_at)}</strong>.
					Approving the client on the consent screen automatically activates it in 1 click.
				</span>
			</div>
		{/if}

		{#if oneTimeClientCreds}
			<div class="banner banner-green">
				<div class="stack" style="width: 100%; gap: 8px;">
					<div class="row-between">
						<strong>One-Time OAuth Credentials for {oneTimeClientCreds.client_name}</strong>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => (oneTimeClientCreds = null)}>
							Dismiss
						</button>
					</div>
					<div class="row-between secret-box">
						<span>Client ID: {oneTimeClientCreds.client_id}</span>
						<button
							type="button"
							class="btn btn-xs"
							onclick={() => oneTimeClientCreds && doCopy(oneTimeClientCreds.client_id, 'Client ID')}
						>
							Copy
						</button>
					</div>
					{#if oneTimeClientCreds.client_secret}
						<div class="row-between secret-box">
							<span>Client Secret: {oneTimeClientCreds.client_secret}</span>
							<button
								type="button"
								class="btn btn-xs"
								onclick={() =>
									oneTimeClientCreds?.client_secret &&
									doCopy(oneTimeClientCreds.client_secret, 'Client Secret')}
							>
								Copy
							</button>
						</div>
					{/if}
				</div>
			</div>
		{/if}

		{#if oauthClients.length === 0}
			<div class="empty-state">
				No OAuth 2.1 MCP clients configured yet. Click <strong>✦ 1-Click Gemini OAuth Keys</strong> above, or let any CLI/agent start a 1-click approval via <code>POST /mcp/device</code>.
			</div>
		{:else}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th>Client Name</th>
							<th>Kind</th>
							<th>Client ID</th>
							<th>Status</th>
							<th>Last Used</th>
							<th class="right">Actions</th>
						</tr>
					</thead>
					<tbody>
						{#each oauthClients as c (c.client_id)}
							<tr>
								<td><strong>{c.client_name}</strong></td>
								<td><span class="badge badge-sky">{c.client_kind}</span></td>
								<td class="mono" style="font-size: 12px;">{c.client_id}</td>
								<td>
									<span
										class="badge"
										class:badge-green={c.status === 'active'}
										class:badge-amber={c.status === 'pending'}
										class:badge-red={c.status === 'disabled'}
									>
										{c.status}
									</span>
								</td>
								<td class="muted num">{fmtDateTime(c.last_used_at)}</td>
								<td class="right">
									<div class="row" style="justify-content: flex-end; gap: 6px;">
										{#if c.status === 'pending'}
											<button
												type="button"
												class="btn btn-primary btn-xs"
												onclick={() => toggleClientStatus(c)}
											>
												Approve
											</button>
										{:else}
											<button type="button" class="btn btn-xs" onclick={() => toggleClientStatus(c)}>
												{c.status === 'active' ? 'Disable' : 'Enable'}
											</button>
										{/if}
										<button type="button" class="btn btn-xs" onclick={() => resetClientSecret(c)}>
											Reset Secret
										</button>
										<button type="button" class="btn btn-xs" onclick={() => revokeClientTokens(c)}>
											Revoke
										</button>
										<button type="button" class="btn btn-danger btn-xs" onclick={() => deleteClient(c)}>
											Delete
										</button>
									</div>
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</section>

	<!-- Personal Access Tokens (PATs) -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Personal Access Tokens (Bearer PATs)</h3>
			<p class="card-subtitle">Revocable <code>bg_pat_…</code> tokens for Antigravity, CLI tools, and automation</p>
		</div>

		<form class="stack" onsubmit={mintPat}>
			<div class="form-row">
				<div class="field">
					<label for="pat-name">Token Name</label>
					<input id="pat-name" type="text" required placeholder="e.g. Antigravity CLI" bind:value={patName} />
				</div>
				<div class="field">
					<label for="pat-exp">Expires in Days (blank = never)</label>
					<input id="pat-exp" type="number" min="1" max="365" bind:value={patExpiryDays} />
				</div>
			</div>
			<div class="row">
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={patScopeRead} />
					<span class="mono">budget:read</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={patScopeWrite} />
					<span class="mono">budget:write</span>
				</label>
			</div>
			<div>
				<button type="submit" class="btn btn-primary btn-sm" disabled={mintingPat}>
					{mintingPat ? 'Minting…' : 'Mint Personal Access Token'}
				</button>
			</div>
		</form>

		{#if oneTimePat}
			<div class="banner banner-green">
				<div class="stack" style="width: 100%; gap: 6px;">
					<div class="row-between">
						<strong>Copy Token Now (shown once)</strong>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => (oneTimePat = null)}>
							Dismiss
						</button>
					</div>
					<div class="row-between secret-box">
						<span>{oneTimePat}</span>
						<button type="button" class="btn btn-xs" onclick={() => oneTimePat && doCopy(oneTimePat, 'PAT')}>
							Copy
						</button>
					</div>
				</div>
			</div>
		{/if}

		{#if pats.length > 0}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th>Name</th>
							<th>Prefix</th>
							<th>Scopes</th>
							<th>Last Used</th>
							<th class="right">Action</th>
						</tr>
					</thead>
					<tbody>
						{#each pats as p (p.id)}
							<tr>
								<td><strong>{p.name}</strong></td>
								<td class="mono">{p.token_prefix}…</td>
								<td>
									<div class="row" style="gap: 4px;">
										{#each p.scopes as sc (sc)}
											<span class="badge mono">{sc}</span>
										{/each}
									</div>
								</td>
								<td class="muted num">{fmtDateTime(p.last_used_at)}</td>
								<td class="right">
									{#if p.revoked_at}
										<span class="badge badge-red">Revoked</span>
									{:else}
										<button type="button" class="btn btn-danger btn-xs" onclick={() => revokePat(p.id)}>
											Revoke
										</button>
									{/if}
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
	</section>
{:else}
	<!-- ===================================================================== -->
	<!-- TAB 3: HOUSEHOLD & APPEARANCE                                         -->
	<!-- ===================================================================== -->

	<!-- Theme Picker Gallery -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Appearance &amp; Color Theme</h3>
			<p class="card-subtitle">
				Choose from 5 crafted dark and light themes — applies immediately across desktop and mobile PWA
			</p>
		</div>

		<div class="theme-gallery">
			{#each THEMES as t (t.id)}
				{@const selected = appState.theme === t.id}
				<button
					type="button"
					class="theme-card"
					class:selected
					aria-pressed={selected}
					onclick={() => selectThemeCard(t.id)}
				>
					<div
						class="theme-preview"
						style:background={t.swatchBg}
						style:border-color={t.swatchAccent}
					>
						<div class="preview-bar" style:background={t.themeColor}>
							<span class="preview-pill" style:background={t.swatchAccent}></span>
							<span class="preview-line" style:background={t.mode === 'light' ? 'rgba(15,23,42,0.18)' : 'rgba(255,255,255,0.22)'}></span>
						</div>
						<div class="preview-body">
							<span class="preview-chip" style:background={t.swatchAccent}></span>
							<span class="preview-block" style:background={t.mode === 'light' ? 'rgba(15,23,42,0.08)' : 'rgba(255,255,255,0.08)'}></span>
						</div>
					</div>
					<div class="row-between" style="width: 100%; margin-top: 8px;">
						<div style="text-align: left;">
							<strong style="font-size: 13.5px; display: block;">{t.name}</strong>
							<span class="dim" style="font-size: 11.5px;">
								{t.mode === 'light' ? 'Light theme' : 'Dark theme'}
							</span>
						</div>
						{#if selected}
							<span class="badge badge-green">Active</span>
						{/if}
					</div>
				</button>
			{/each}
		</div>
	</section>

	<!-- Primary Budget Checking Accounts & Budget Preferences -->
	<form class="card stack" onsubmit={saveHouseholdPreferences}>
		<div>
			<h3 class="card-title">Primary Budget Checking Account(s)</h3>
			<p class="card-subtitle">
				Select which checking account balances feed the <strong>End-of-Month Surplus</strong> formula on your Monthly Budget sheet (leave all unchecked to sum every active checking account)
			</p>
		</div>

		{#if checkingAccounts.length === 0}
			<div class="empty-state">
				No active checking accounts found yet. Connect SimpleFIN or add a checking account on the <a href="/net-worth">Assets &amp; Debts</a> page.
			</div>
		{:else}
			<div class="checking-grid">
				{#each checkingAccounts as acct (acct.id)}
					{@const checked = primaryCheckingIds.includes(acct.id)}
					<label class="checking-card" class:selected={checked}>
						<input
							type="checkbox"
							checked={checked}
							onchange={() => toggleCheckingId(acct.id)}
						/>
						<div style="min-width: 0; flex: 1;">
							<div class="row" style="gap: 6px;">
								<span class="badge badge-sky">{acct.code}</span>
								<strong>{acct.name}</strong>
							</div>
							<div class="dim" style="font-size: 12px; margin-top: 2px;">
								{acct.institution_name || 'Manual'}
							</div>
						</div>
						<strong class="num pos">{fmtMoney(acct.current_balance)}</strong>
					</label>
				{/each}
			</div>
		{/if}

		<label class="checkbox-row">
			<input type="checkbox" bind:checked={autoCreateMonthlyBudget} />
			<span>Automatically initialize each new month's budget sheet from Main Budget templates</span>
		</label>

		<div>
			<button type="submit" class="btn btn-primary btn-sm" disabled={savingPrefs}>
				{savingPrefs ? 'Saving…' : 'Save Household Preferences'}
			</button>
		</div>
	</form>

	<!-- iOS Standalone PWA Device Code & Sessions -->
	<section class="card stack">
		<div>
			<h3 class="card-title">iOS Standalone PWA &amp; Active Sessions</h3>
			<p class="card-subtitle">
				Generate a 2-minute one-time code if iOS Home-Screen PWA isolates Safari cookies
			</p>
		</div>

		<div class="row">
			<button
				type="button"
				class="btn btn-primary btn-sm"
				disabled={generatingCode}
				onclick={generateDeviceCode}
			>
				{generatingCode ? 'Generating…' : 'Generate 2-Min Device Code'}
			</button>
			<button
				type="button"
				class="btn btn-danger btn-sm"
				disabled={signingOutAll}
				onclick={signOutAllDevices}
			>
				{signingOutAll ? 'Signing out…' : 'Sign Out All Devices'}
			</button>
		</div>

		{#if deviceCodeOut}
			<div class="banner banner-green">
				<div class="stack" style="width: 100%; gap: 6px;">
					<span class="muted" style="font-size: 12px;">
						Enter this code in the standalone PWA login screen within 2 minutes:
					</span>
					<div class="row-between secret-box">
						<strong style="font-size: 20px; letter-spacing: 0.12em;">{deviceCodeOut.code}</strong>
						<button
							type="button"
							class="btn btn-xs"
							onclick={() => deviceCodeOut && doCopy(deviceCodeOut.code, 'Device Code')}
						>
							Copy
						</button>
					</div>
				</div>
			</div>
		{/if}

		<div class="banner">
			<div class="stack" style="gap: 3px; font-size: 12.5px;">
				<strong>Signed in as {appState.user?.display_name || appState.user?.email}</strong>
				<span class="muted">
					Email: {appState.user?.email} · Role: {appState.user?.role} · Federated Google OIDC + HttpOnly session cookie
				</span>
			</div>
		</div>
	</section>
{/if}

<!-- Add OAuth Client Modal -->
{#if showOAuthModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Add OAuth Client">
		<form class="modal" onsubmit={createOAuthClient}>
			<div class="modal-header">
				<h3 class="modal-title">Add OAuth 2.1 MCP Client</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showOAuthModal = false)}>✕</button>
			</div>
			<div class="form-row">
				<div class="field">
					<label for="oc-name">Client Name</label>
					<input id="oc-name" type="text" required bind:value={newClientName} />
				</div>
				<div class="field">
					<label for="oc-kind">Client Kind</label>
					<select id="oc-kind" bind:value={newClientKind}>
						<option value="gemini">Gemini App (Confidential)</option>
						<option value="claude">Claude (Pinned CIMD)</option>
						<option value="mcp_other">Other MCP Client (Confidential)</option>
						<option value="public">Public PKCE Client</option>
					</select>
				</div>
			</div>
			<div class="field">
				<label for="oc-redir">Allowed Redirect URIs / Prefixes (one per line)</label>
				<textarea id="oc-redir" rows="3" bind:value={newClientRedirects}></textarea>
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showOAuthModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={creatingClient}>
					{creatingClient ? 'Creating…' : 'Create Client'}
				</button>
			</div>
		</form>
	</div>
{/if}

<style>
	.gmail-slot-card {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 14px 16px;
	}

	.theme-gallery {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(210px, 1fr));
		gap: 12px;
	}

	.theme-card {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 13px;
		padding: 10px;
		cursor: pointer;
		color: var(--text);
		font-family: var(--font-sans);
		transition: border-color 0.14s ease, transform 0.1s ease, background 0.14s ease;
	}

	.theme-card:hover {
		background: var(--surface-hover);
		border-color: var(--border-strong);
	}

	.theme-card.selected {
		border-color: var(--emerald);
		box-shadow: 0 0 0 2px var(--emerald-bg);
	}

	.theme-preview {
		height: 76px;
		border-radius: 9px;
		border: 2px solid;
		overflow: hidden;
		display: flex;
		flex-direction: column;
	}

	.preview-bar {
		height: 22px;
		padding: 5px 8px;
		display: flex;
		align-items: center;
		gap: 6px;
	}

	.preview-pill {
		width: 10px;
		height: 10px;
		border-radius: 999px;
	}

	.preview-line {
		height: 6px;
		width: 48%;
		border-radius: 999px;
	}

	.preview-body {
		flex: 1;
		padding: 8px;
		display: flex;
		align-items: flex-end;
		gap: 8px;
	}

	.preview-chip {
		width: 34%;
		height: 18px;
		border-radius: 6px;
	}

	.preview-block {
		flex: 1;
		height: 30px;
		border-radius: 6px;
	}

	.checking-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
		gap: 10px;
	}

	.checking-card {
		display: flex;
		align-items: center;
		gap: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 11px;
		padding: 11px 13px;
		cursor: pointer;
		transition: border-color 0.14s ease, background 0.14s ease;
	}

	.checking-card.selected {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}

	.checking-card input[type='checkbox'] {
		width: 17px;
		height: 17px;
		accent-color: var(--emerald);
		flex-shrink: 0;
	}
</style>
