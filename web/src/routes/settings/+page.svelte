<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/stores';
	import { ProfileSettingsPanel } from '@mwap/ui';
	import {
		apiFetch,
		ApiError,
		copyText,
		fmtDateTime,
		fmtMoney,
		type Account,
		type McpSettingsOverview,
		type OAuthClient,
		type PersonalAccessToken,
		type SyncRun
	} from '$lib/api';
	import { appState, THEMES, type ThemeId } from '$lib/state.svelte';
	import CategoryManager from '$lib/components/CategoryManager.svelte';
	import PlaidConnectPanel from '$lib/components/PlaidConnectPanel.svelte';
	import HouseholdManager from '$lib/components/HouseholdManager.svelte';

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
	let activeTab = $state<'profile' | 'connections' | 'ai' | 'categories' | 'household'>('connections');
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

	// MWAP Connected AI & MCP Clients + PATs
	let mcpEndpointUrl = $state('');
	let oauthClients = $state<OAuthClient[]>([]);
	let pats = $state<PersonalAccessToken[]>([]);
	let revokingClientId = $state<string | null>(null);
	let revokingPatId = $state<string | null>(null);
	let showStaticClientModal = $state(false);
	let newClientName = $state('Gemini App');
	let newClientRedirects = $state(
		'https://oauth-redirect.googleusercontent.com/r/\nhttps://oauth-redirect.googleusercontent.com/a/'
	);
	let creatingStaticClient = $state(false);
	let oneTimeClientCreds = $state<{
		client_id: string;
		client_secret?: string | null;
		client_name: string;
	} | null>(null);

	let patName = $state('');
	let patScopeRead = $state(true);
	let patScopeWrite = $state(false);
	let patExpiryDays = $state(90);
	let mintingPat = $state(false);
	let oneTimePat = $state<string | null>(null);

	// Household & Appearance
	let allAccounts = $state<Account[]>([]);
	let primaryCheckingIds = $state<number[]>([]);
	let autoCreateMonthlyBudget = $state(true);
	let savingPrefs = $state(false);

	// Active Sessions
	let signingOutAll = $state(false);

	let isAdmin = $derived(appState.user?.role === 'admin');

	let checkingAccounts = $derived(
		allAccounts.filter((a) => a.is_active && a.account_type === 'checking')
	);

	let mcpUrl = $derived.by(() => {
		if (mcpEndpointUrl) return mcpEndpointUrl;
		if (status.mcp_url) return status.mcp_url;
		if (status.mcp_endpoint_url) return status.mcp_endpoint_url;
		const base =
			status.app_public_origin ||
			status.public_origin ||
			appState.publicOrigin ||
			(typeof window !== 'undefined' ? window.location.origin : '');
		return `${base.replace(/\/$/, '')}/mcp`;
	});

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
			const [stRes, mcpRes, runsRes, gmailRes, aiRes, prefRes, acctRes] = await Promise.all([
				apiFetch<IntegrationsStatus>('/api/settings/status').catch(() => status),
				apiFetch<McpSettingsOverview>('/api/settings/mcp').catch(
					(): McpSettingsOverview => ({ mcp_url: mcpEndpointUrl, clients: [], pats: [] })
				),
				apiFetch<{ items?: SyncRun[]; runs?: SyncRun[] } | SyncRun[]>('/api/sync/runs').catch(
					() => []
				),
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

			status = stRes;
			mcpEndpointUrl = mcpRes.mcp_url || '';
			oauthClients = Array.isArray(mcpRes.clients) ? mcpRes.clients : [];
			pats = Array.isArray(mcpRes.pats) ? mcpRes.pats : [];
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
			}>('/api/settings/gmail/sync', { method: 'POST' });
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

	async function createStaticClient(e: SubmitEvent) {
		e.preventDefault();
		const redirectUris = newClientRedirects
			.split('\n')
			.map((s) => s.trim())
			.filter(Boolean);
		if (!newClientName.trim() || redirectUris.length === 0) {
			appState.notify('Provide a client name and at least one redirect URI', 'err');
			return;
		}
		creatingStaticClient = true;
		try {
			const res = await apiFetch<{
				client_id: string;
				client_secret: string;
				client_name: string;
			}>('/api/settings/mcp/static-clients', {
				method: 'POST',
				body: JSON.stringify({
					client_name: newClientName.trim(),
					redirect_uris: redirectUris
				})
			});
			oneTimeClientCreds = {
				client_id: res.client_id,
				client_name: res.client_name || newClientName.trim(),
				client_secret: res.client_secret
			};
			showStaticClientModal = false;
			appState.notify('Static OAuth client created — copy Client ID & Secret now');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create static client', 'err');
		} finally {
			creatingStaticClient = false;
		}
	}

	async function revokeClient(client: OAuthClient) {
		revokingClientId = client.client_id;
		try {
			await apiFetch(`/api/settings/mcp/clients/${encodeURIComponent(client.client_id)}`, {
				method: 'DELETE'
			});
			appState.notify(`Disconnected ${client.client_name}`);
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to disconnect client', 'err');
		} finally {
			revokingClientId = null;
		}
	}

	async function mintPat(e: SubmitEvent) {
		e.preventDefault();
		const scopes: string[] = [];
		if (patScopeRead) scopes.push('read');
		if (patScopeWrite) scopes.push('write');
		if (scopes.length === 0) {
			appState.notify('Select at least one scope', 'err');
			return;
		}
		mintingPat = true;
		try {
			const res = await apiFetch<{ pat?: PersonalAccessToken; token: string }>(
				'/api/settings/mcp/pats',
				{
					method: 'POST',
					body: JSON.stringify({
						name: patName.trim(),
						scopes,
						expiry_days: Number(patExpiryDays) || 0
					})
				}
			);
			oneTimePat = res.token;
			patName = '';
			appState.notify('Personal Access Token created — copy it now');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create PAT', 'err');
		} finally {
			mintingPat = false;
		}
	}

	async function revokePat(id: string) {
		revokingPatId = id;
		try {
			await apiFetch(`/api/settings/mcp/pats/${encodeURIComponent(id)}`, { method: 'DELETE' });
			appState.notify('Personal Access Token revoked');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to revoke PAT', 'err');
		} finally {
			revokingPatId = null;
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

	async function handleSignOutCurrent() {
		try {
			await apiFetch('/auth/logout', { method: 'POST', skipAuthRedirect: true });
		} catch {
			// Ignore logout error and redirect to login
		} finally {
			appState.user = null;
			await goto('/login', { replaceState: true });
		}
	}

	async function signOutAllDevices() {
		signingOutAll = true;
		try {
			await apiFetch('/auth/logout-all', { method: 'POST' });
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
		const hash = $page.url.hash;
		if (
			tabParam === 'profile' ||
			tabParam === 'connections' ||
			tabParam === 'ai' ||
			tabParam === 'categories' ||
			tabParam === 'household'
		) {
			activeTab = tabParam;
		} else if (hash === '#categories') {
			activeTab = 'categories';
		} else if (hash === '#profile' || hash === '#account' || hash === '#notifications') {
			activeTab = 'profile';
		}
		if (hash === '#profile' || hash === '#account' || hash === '#notifications') {
			const targetId = hash.slice(1);
			void tick().then(() => {
				if (typeof document !== 'undefined') {
					document.getElementById(targetId)?.scrollIntoView({ behavior: 'smooth', block: 'start' });
				}
			});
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

<!-- 4-Tab Switcher -->
<div class="tabs" role="tablist" aria-label="Settings Sections">
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'profile'}
		class="tab-btn"
		class:active={activeTab === 'profile'}
		onclick={() => (activeTab = 'profile')}
	>
		Profile &amp; Account
	</button>
	<button
		type="button"
		role="tab"
		aria-selected={activeTab === 'connections'}
		class="tab-btn"
		class:active={activeTab === 'connections'}
		onclick={() => (activeTab = 'connections')}
	>
		Connections (Plaid, SimpleFIN &amp; Gmail)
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
		aria-selected={activeTab === 'categories'}
		class="tab-btn"
		class:active={activeTab === 'categories'}
		onclick={() => (activeTab = 'categories')}
	>
		Categories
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

{#if activeTab === 'profile'}
	<!-- ===================================================================== -->
	<!-- TAB 0: PROFILE, AVATAR & ACCOUNT (platform/v0.9.1)                    -->
	<!-- ===================================================================== -->
	<ProfileSettingsPanel
		user={appState.user}
		enabledFields={appState.profileFields}
		onUpdated={(updated) => {
			appState.user = updated;
			appState.notify('Profile updated');
		}}
		onLogout={handleSignOutCurrent}
		onLogoutAll={signOutAllDevices}
	/>

	<section id="notifications" class="card stack">
		<div>
			<h3 class="card-title">Notifications</h3>
			<p class="card-subtitle">
				Bill drift alerts, SimpleFIN sync updates, and AI financial insights appear in your Dashboard and live activity stream.
			</p>
		</div>
		<div class="banner">
			<div class="stack" style="gap: 3px; font-size: 12.5px;">
				<strong>Live Household Updates Active</strong>
				<span class="muted">
					Signed in as {appState.user?.email} · Real-time SSE updates and in-app insights are enabled automatically for your session.
				</span>
			</div>
		</div>
	</section>
{:else if activeTab === 'connections'}
	<!-- ===================================================================== -->
	<!-- TAB 1: CONNECTIONS (PLAID + SIMPLEFIN + DUAL GMAIL)                   -->
	<!-- ===================================================================== -->

	<!-- Plaid Direct Bank Sync (Sandbox-First, Production-Ready) -->
	<PlaidConnectPanel existingAccounts={allAccounts} compact={true} onChanged={loadSettings} />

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

	<!-- Connected AI & MCP Clients -->
	<section class="card stack" aria-label="Connected AI and MCP clients">
		<div class="row-between">
			<div>
				<h3 class="card-title">Connected AI &amp; MCP Clients</h3>
				<p class="card-subtitle">
					Add the MCP Endpoint URL below in Gemini, Claude, or Antigravity to trigger always-on 1-click OAuth 2.1 approval — no manual registration window required
				</p>
			</div>
			<div class="row">
				<span class="badge badge-green">1-Click DCR Ready</span>
				{#if isAdmin}
					<button
						type="button"
						class="btn btn-sm"
						onclick={() => (showStaticClientModal = true)}
					>
						+ Mint Static Client
					</button>
				{/if}
			</div>
		</div>

		<div class="row-between secret-box">
			<div style="min-width: 0;">
				<span class="dim" style="font-size: 11px; display: block;">MCP STREAMABLE HTTP ENDPOINT</span>
				<span class="mono" style="font-size: 12.5px; word-break: break-all;">{mcpUrl}</span>
			</div>
			<button type="button" class="btn btn-xs" onclick={() => doCopy(mcpUrl, 'MCP URL')}>
				Copy URL
			</button>
		</div>

		<div class="dim" style="font-size: 12.5px; line-height: 1.5;">
			Includes self-documenting guide (<code>get_app_guide</code>), full read/write tools (rename/hide accounts, check off bills, categorize transactions, create rules &amp; scenarios, ingest receipts), and interactive <strong>MCP Apps</strong> widgets:
		</div>
		<div class="row" style="gap: 6px; flex-wrap: wrap;">
			<span class="badge badge-sky">ui://budget/dashboard</span>
			<span class="badge badge-sky">ui://budget/bills</span>
			<span class="badge badge-sky">ui://budget/debt-planner</span>
		</div>

		{#if oneTimeClientCreds}
			<div class="banner banner-green">
				<div class="stack" style="width: 100%; gap: 8px;">
					<div class="row-between">
						<strong>One-Time Static Client Credentials for {oneTimeClientCreds.client_name}</strong>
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

		<div>
			<strong style="font-size: 13px;">Approved OAuth Clients</strong>
			{#if oauthClients.length === 0}
				<div class="empty-state" style="margin-top: 8px;">
					No connected OAuth clients yet. Add the MCP URL above in Gemini, Claude, or Antigravity to trigger 1-click approval.
				</div>
			{:else}
				<div class="table-wrap" style="margin-top: 8px;">
					<table>
						<thead>
							<tr>
								<th>Client Name</th>
								<th>Mode</th>
								<th>Client ID</th>
								<th>Approved</th>
								<th>Last Used</th>
								<th class="right">Action</th>
							</tr>
						</thead>
						<tbody>
							{#each oauthClients as c (c.client_id)}
								<tr>
									<td><strong>{c.client_name}</strong></td>
									<td>
										<span class="badge badge-sky">
											{(c.registration_mode || 'dcr').toUpperCase()}
										</span>
									</td>
									<td class="mono" style="font-size: 12px;">{c.client_id}</td>
									<td class="muted num">{fmtDateTime(c.approved_at ?? c.created_at)}</td>
									<td class="muted num">{fmtDateTime(c.last_used_at)}</td>
									<td class="right">
										<button
											type="button"
											class="btn btn-danger btn-xs"
											disabled={revokingClientId === c.client_id}
											onclick={() => revokeClient(c)}
										>
											{revokingClientId === c.client_id ? 'Revoking…' : 'Revoke'}
										</button>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</div>
	</section>

	<!-- Personal Access Tokens (PATs) -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Personal Access Tokens (PATs)</h3>
			<p class="card-subtitle">Revocable <code>budget_pat_…</code> tokens for Antigravity, CLI tools, and automation</p>
		</div>

		<form class="stack" onsubmit={mintPat}>
			<div class="form-row">
				<div class="field">
					<label for="pat-name">Token Name</label>
					<input id="pat-name" type="text" required placeholder="e.g. Antigravity CLI" bind:value={patName} />
				</div>
				<div class="field">
					<label for="pat-exp">Expiry</label>
					<select id="pat-exp" bind:value={patExpiryDays}>
						<option value={30}>30 days</option>
						<option value={90}>90 days</option>
						<option value={365}>365 days</option>
						<option value={0}>No expiry</option>
					</select>
				</div>
			</div>
			<div class="row">
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={patScopeRead} />
					<span class="mono">read</span>
				</label>
				<label class="checkbox-row">
					<input type="checkbox" bind:checked={patScopeWrite} />
					<span class="mono">write</span>
				</label>
			</div>
			<div>
				<button type="submit" class="btn btn-primary btn-sm" disabled={mintingPat}>
					{mintingPat ? 'Creating…' : 'Create PAT'}
				</button>
			</div>
		</form>

		{#if oneTimePat}
			<div class="banner banner-green" role="status">
				<div class="stack" style="width: 100%; gap: 6px;">
					<div class="row-between">
						<strong>Copy your new token now — it will not be shown again</strong>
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
							<th>Expires</th>
							<th class="right">Action</th>
						</tr>
					</thead>
					<tbody>
						{#each pats as p (p.id)}
							<tr>
								<td><strong>{p.name}</strong></td>
								<td class="mono">{p.display_prefix}</td>
								<td>
									<div class="row" style="gap: 4px;">
										{#each p.scopes as sc (sc)}
											<span class="badge mono">{sc}</span>
										{/each}
									</div>
								</td>
								<td class="muted num">{fmtDateTime(p.last_used_at)}</td>
								<td class="muted num">{p.expires_at ? fmtDateTime(p.expires_at) : 'Never'}</td>
								<td class="right">
									{#if p.revoked_at}
										<span class="badge badge-red">Revoked</span>
									{:else}
										<button
											type="button"
											class="btn btn-danger btn-xs"
											disabled={revokingPatId === p.id}
											onclick={() => revokePat(p.id)}
										>
											{revokingPatId === p.id ? 'Revoking…' : 'Revoke'}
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
{:else if activeTab === 'categories'}
	<!-- ===================================================================== -->
	<!-- TAB 3B: MANAGE CATEGORIES                                             -->
	<!-- ===================================================================== -->
	<CategoryManager />
{:else}
	<!-- ===================================================================== -->
	<!-- TAB 3: HOUSEHOLD & APPEARANCE                                         -->
	<!-- ===================================================================== -->

	<!-- Independent Users + Configurable Household & Members -->
	<HouseholdManager />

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

	<!-- Active Sessions -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Active Sessions</h3>
			<p class="card-subtitle">
				Manage your authenticated browser sessions across desktop and mobile devices
			</p>
		</div>

		<div class="banner">
			<div class="stack" style="gap: 3px; font-size: 12.5px;">
				<strong>Signed in as {appState.user?.display_name || appState.user?.email}</strong>
				<span class="muted">
					Email: {appState.user?.email} · Role: {appState.user?.role} · Federated Google OIDC + HttpOnly session cookie
				</span>
			</div>
		</div>

		<div class="row">
			<button
				type="button"
				class="btn btn-danger btn-sm"
				disabled={signingOutAll}
				onclick={signOutAllDevices}
			>
				{signingOutAll ? 'Signing out…' : 'Sign Out All Devices'}
			</button>
		</div>
	</section>
{/if}

<!-- Admin-Only Static OAuth Client Modal -->
{#if showStaticClientModal && isAdmin}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Mint Static OAuth Client">
		<form class="modal" onsubmit={createStaticClient}>
			<div class="modal-header">
				<h3 class="modal-title">Mint Static OAuth 2.1 Client (Admin)</h3>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showStaticClientModal = false)}>✕</button>
			</div>
			<p class="card-subtitle" style="margin: 0;">
				Most MCP clients connect automatically via 1-click DCR. Use static clients only for manual connectors that require a pre-minted Client ID &amp; Secret.
			</p>
			<div class="field">
				<label for="oc-name">Client Name</label>
				<input id="oc-name" type="text" required bind:value={newClientName} />
			</div>
			<div class="field">
				<label for="oc-redir">Allowed Redirect URIs (one per line)</label>
				<textarea id="oc-redir" rows="3" required bind:value={newClientRedirects}></textarea>
			</div>
			<div class="modal-footer">
				<button type="button" class="btn" onclick={() => (showStaticClientModal = false)}>Cancel</button>
				<button type="submit" class="btn btn-primary" disabled={creatingStaticClient}>
					{creatingStaticClient ? 'Minting…' : 'Mint Static Client'}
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
