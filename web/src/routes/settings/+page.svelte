<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import {
		apiFetch,
		ApiError,
		copyText,
		fmtDateTime,
		type OAuthClient,
		type PersonalAccessToken,
		type SyncRun
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface IntegrationsStatus {
		simplefin_configured: boolean;
		gemini_configured: boolean;
		gemini_model: string;
		public_origin?: string;
		mcp_url?: string;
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

	let status = $state<IntegrationsStatus>({
		simplefin_configured: false,
		gemini_configured: false,
		gemini_model: 'gemini-3.5-flash'
	});
	let syncRuns = $state<SyncRun[]>([]);
	let oauthClients = $state<OAuthClient[]>([]);
	let pendingDevices = $state<PendingDeviceApproval[]>([]);
	let pats = $state<PersonalAccessToken[]>([]);
	let loading = $state(true);
	let busyApprovalId = $state<number | null>(null);
	let quickSetupGeminiBusy = $state(false);

	// SimpleFIN
	let sfSetupToken = $state('');
	let claimingSf = $state(false);
	let syncingSf = $state(false);

	// Gemini API
	let geminiKey = $state('');
	let geminiModel = $state('gemini-3.5-flash');
	let savingGemini = $state(false);

	// OAuth 2.1 Clients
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

	// Personal Access Tokens
	let patName = $state('');
	let patScopeRead = $state(true);
	let patScopeWrite = $state(false);
	let patExpiryDays = $state('90');
	let mintingPat = $state(false);
	let oneTimePat = $state<string | null>(null);

	// iOS Standalone PWA Device Code
	let deviceCodeOut = $state<{ code: string; expires_at?: string } | null>(null);
	let generatingCode = $state(false);
	let signingOutAll = $state(false);

	let mcpUrl = $derived.by(() => {
		if (status.mcp_url) return status.mcp_url;
		const base =
			status.public_origin ||
			appState.publicOrigin ||
			(typeof window !== 'undefined' ? window.location.origin : '');
		return `${base.replace(/\/$/, '')}/mcp`;
	});

	let approveUrl = $derived(`${mcpUrl}/approve`);

	async function loadSettings() {
		loading = true;
		try {
			const [stRes, clientsRes, patsRes, runsRes, approvalsRes] = await Promise.all([
				apiFetch<IntegrationsStatus>('/api/settings/status').catch(() => status),
				apiFetch<{
					clients?: OAuthClient[];
					items?: OAuthClient[];
					registration_window?: IntegrationsStatus['registration_window'];
				} | OAuthClient[]>('/api/settings/oauth-clients').catch(() => []),
				apiFetch<{ pats?: PersonalAccessToken[]; items?: PersonalAccessToken[] } | PersonalAccessToken[]>(
					'/api/settings/pats'
				).catch(() => []),
				apiFetch<{ items?: SyncRun[]; runs?: SyncRun[] } | SyncRun[]>('/api/sync/runs').catch(() => []),
				apiFetch<{ pending_device_requests?: PendingDeviceApproval[] }>(
					'/api/settings/mcp-approvals'
				).catch(() => ({ pending_device_requests: [] }))
			]);
			const regWin =
				!Array.isArray(clientsRes) && clientsRes.registration_window
					? clientsRes.registration_window
					: stRes.registration_window;
			status = { ...stRes, registration_window: regWin };
			if (stRes.gemini_model) geminiModel = stRes.gemini_model;
			oauthClients = Array.isArray(clientsRes)
				? clientsRes
				: (clientsRes.clients ?? clientsRes.items ?? []);
			pats = Array.isArray(patsRes) ? patsRes : (patsRes.pats ?? patsRes.items ?? []);
			pendingDevices = approvalsRes.pending_device_requests ?? [];
			syncRuns =
				stRes.recent_sync_runs ??
				(Array.isArray(runsRes) ? runsRes : (runsRes.runs ?? runsRes.items ?? []));
		} finally {
			loading = false;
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

	async function saveGeminiConfig(e: SubmitEvent) {
		e.preventDefault();
		savingGemini = true;
		try {
			await apiFetch('/api/settings/gemini', {
				method: 'POST',
				body: JSON.stringify({
					api_key: geminiKey.trim() || undefined,
					model: geminiModel
				})
			});
			geminiKey = '';
			appState.notify('Gemini API settings saved');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save Gemini settings', 'err');
		} finally {
			savingGemini = false;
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
			appState.notify(open ? 'Dynamic registration open for 15 minutes' : 'Dynamic registration closed');
			await loadSettings();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to toggle registration window', 'err');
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

	onMount(() => {
		void loadSettings();
	});
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Settings, Integrations &amp; Gemini MCP</h2>
		<p class="card-subtitle">SimpleFIN bank sync, Gemini API key, OAuth 2.1 MCP clients, PATs &amp; iOS PWA auth</p>
	</div>
	<button type="button" class="btn btn-sm" onclick={loadSettings}>Refresh</button>
</div>

{#if loading}
	<div class="card"><p class="muted" style="margin: 0;">Loading settings…</p></div>
{/if}

<div class="grid-2">
	<!-- SimpleFIN Bank Sync -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">SimpleFIN Bank Sync</h3>
				<p class="card-subtitle">Automated Wells Fargo, Chase, Capital One &amp; Fidelity read-only sync</p>
			</div>
			<span class="badge" class:badge-green={status.simplefin_configured} class:badge-amber={!status.simplefin_configured}>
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
				<button type="submit" class="btn btn-primary btn-sm" disabled={claimingSf || !sfSetupToken.trim()}>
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
				<strong style="font-size: 12.5px; color: var(--text-muted);">Recent Sync Runs</strong>
				<div class="table-wrap" style="margin-top: 6px;">
					<table>
						<thead>
							<tr>
								<th>Started</th>
								<th>Status</th>
								<th class="right">Accts</th>
								<th class="right">+Tx</th>
							</tr>
						</thead>
						<tbody>
							{#each syncRuns.slice(0, 5) as run (run.id)}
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
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			</div>
		{/if}
	</section>

	<!-- Gemini API Key -->
	<section class="card stack">
		<div class="row-between">
			<div>
				<h3 class="card-title">Gemini API (Receipt Vision &amp; Coach)</h3>
				<p class="card-subtitle">Powers camera receipt parsing, chat coach &amp; automated insights</p>
			</div>
			<span class="badge" class:badge-green={status.gemini_configured} class:badge-amber={!status.gemini_configured}>
				{status.gemini_configured ? 'Configured' : 'Key Required'}
			</span>
		</div>

		<form class="stack" onsubmit={saveGeminiConfig}>
			<div class="field">
				<label for="gem-key">GEMINI_API_KEY (encrypted at rest in DB)</label>
				<input
					id="gem-key"
					type="password"
					placeholder={status.gemini_configured ? '•••••••• (leave blank to keep current key)' : 'AIza...'}
					bind:value={geminiKey}
				/>
			</div>
			<div class="field">
				<label for="gem-model">Gemini Model</label>
				<select id="gem-model" bind:value={geminiModel}>
					<option value="gemini-3.5-flash">gemini-3.5-flash (Recommended — fast &amp; accurate)</option>
					<option value="gemini-3.5-flash-lite">gemini-3.5-flash-lite (Fastest &amp; lowest cost)</option>
					<option value="gemini-flash-latest">gemini-flash-latest (Auto-tracks latest Flash)</option>
					<option value="gemini-pro-latest">gemini-pro-latest (Deepest financial reasoning)</option>
					<option value="gemini-3.1-pro-preview">gemini-3.1-pro-preview</option>
				</select>
			</div>
			<div>
				<button type="submit" class="btn btn-primary btn-sm" disabled={savingGemini}>
					{savingGemini ? 'Saving…' : 'Save Gemini Settings'}
				</button>
			</div>
		</form>
	</section>
</div>

<!-- Gemini App / Claude MCP OAuth 2.1 Clients & 1-Click Device Approvals -->
<section class="card stack">
	<div class="row-between">
		<div>
			<h3 class="card-title">Gemini App &amp; Claude MCP (1-Click Approval + OAuth 2.1)</h3>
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
				Dynamic Client Registration (`/register`) is temporarily OPEN until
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

<div class="grid-2">
	<!-- Personal Access Tokens (PATs) -->
	<section class="card stack">
		<div>
			<h3 class="card-title">Personal Access Tokens (Bearer PATs)</h3>
			<p class="card-subtitle">Revocable `bg_pat_…` tokens for Antigravity, CLI tools, and automation</p>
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

	<!-- iOS Standalone PWA Device Code & Sessions -->
	<section class="card stack">
		<div>
			<h3 class="card-title">iOS Standalone PWA &amp; Sessions</h3>
			<p class="card-subtitle">Generate a 2-minute 1-time code if iOS Home-Screen PWA isolates Safari cookies</p>
		</div>

		<div class="row">
			<button type="button" class="btn btn-primary btn-sm" disabled={generatingCode} onclick={generateDeviceCode}>
				{generatingCode ? 'Generating…' : 'Generate 2-Min Device Code'}
			</button>
			<button type="button" class="btn btn-danger btn-sm" disabled={signingOutAll} onclick={signOutAllDevices}>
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
</div>

<!-- Add OAuth Client Modal -->
{#if showOAuthModal}
	<div class="modal-backdrop" role="dialog" aria-modal="true">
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
