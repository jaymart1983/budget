<script lang="ts">
	import { apiFetch } from '../api.js';

	interface OAuthClientInfo {
		client_id: string;
		client_name: string;
		registration_mode: string;
		approved_at?: string;
		last_used_at?: string;
	}

	interface PatInfo {
		id: string;
		name: string;
		display_prefix: string;
		scopes: string[];
		last_used_at?: string;
		expires_at?: string;
	}

	interface OverviewResponse {
		mcp_url: string;
		clients: OAuthClientInfo[];
		pats: PatInfo[];
	}

	let overview = $state<OverviewResponse | null>(null);
	let loading = $state(true);
	let errorMsg = $state('');
	let patName = $state('');
	let patWrite = $state(false);
	let patExpiryDays = $state(90);
	let createdToken = $state('');
	let copied = $state('');

	async function load() {
		loading = true;
		errorMsg = '';
		try {
			overview = await apiFetch<OverviewResponse>('/api/settings/mcp');
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Failed to load MCP settings';
		} finally {
			loading = false;
		}
	}

	$effect(() => {
		void load();
	});

	async function copyText(val: string, label: string) {
		try {
			await navigator.clipboard.writeText(val);
			copied = label;
			setTimeout(() => (copied = ''), 2000);
		} catch {
			// Clipboard unavailable.
		}
	}

	async function revokeClient(id: string) {
		await apiFetch(`/api/settings/mcp/clients/${encodeURIComponent(id)}`, { method: 'DELETE' });
		await load();
	}

	async function createPAT(e: SubmitEvent) {
		e.preventDefault();
		if (!patName.trim()) return;
		const scopes = patWrite ? ['read', 'write'] : ['read'];
		const res = await apiFetch<{ token: string }>('/api/settings/mcp/pats', {
			method: 'POST',
			body: JSON.stringify({ name: patName.trim(), scopes, expiry_days: patExpiryDays })
		});
		createdToken = res.token;
		patName = '';
		await load();
	}

	async function revokePAT(id: string) {
		await apiFetch(`/api/settings/mcp/pats/${encodeURIComponent(id)}`, { method: 'DELETE' });
		await load();
	}
</script>

<section class="mwap-card" aria-label="Connected AI and MCP clients">
	<h2 style="margin-block-start:0;font-size:var(--text-lg);">Connected AI &amp; MCP Clients</h2>

	{#if loading}
		<p style="color:var(--text-muted);">Loading connection settings…</p>
	{:else if errorMsg}
		<p class="mwap-pill danger" role="alert">{errorMsg}</p>
	{:else if overview}
		<div class="row">
			<div>
				<div class="label">MCP Endpoint URL</div>
				<code>{overview.mcp_url}</code>
			</div>
			<button type="button" class="mwap-btn" onclick={() => copyText(overview!.mcp_url, 'url')}>
				{copied === 'url' ? 'Copied' : 'Copy URL'}
			</button>
		</div>

		<h3>Approved OAuth Clients</h3>
		{#if overview.clients.length === 0}
			<p style="color:var(--text-muted);">No connected OAuth clients yet. Add the MCP URL above in Gemini, Claude, or Antigravity to trigger 1-click approval.</p>
		{:else}
			<div class="list">
				{#each overview.clients as c}
					<div class="row">
						<div>
							<strong>{c.client_name}</strong>
							<div class="meta">{c.registration_mode.toUpperCase()} · {c.client_id}</div>
						</div>
						<button type="button" class="mwap-btn mwap-btn-danger" onclick={() => revokeClient(c.client_id)}>
							Revoke
						</button>
					</div>
				{/each}
			</div>
		{/if}

		<h3>Personal Access Tokens (PATs)</h3>
		<form class="pat-form" onsubmit={createPAT}>
			<input class="mwap-input" placeholder="Token label (e.g. Antigravity CLI)" bind:value={patName} required />
			<label class="chk">
				<input type="checkbox" bind:checked={patWrite} />
				<span>Allow write access</span>
			</label>
			<select class="mwap-input" bind:value={patExpiryDays} aria-label="Token expiry">
				<option value={30}>30 days</option>
				<option value={90}>90 days</option>
				<option value={365}>365 days</option>
				<option value={0}>No expiry</option>
			</select>
			<button type="submit" class="mwap-btn mwap-btn-primary">Create PAT</button>
		</form>

		{#if createdToken}
			<div class="token-box" role="status">
				<strong>Copy your new token now — it will not be shown again:</strong>
				<div class="row">
					<code style="word-break:break-all;">{createdToken}</code>
					<button type="button" class="mwap-btn mwap-btn-primary" onclick={() => copyText(createdToken, 'pat')}>
						{copied === 'pat' ? 'Copied' : 'Copy'}
					</button>
				</div>
			</div>
		{/if}

		{#if overview.pats.length > 0}
			<div class="list">
				{#each overview.pats as pat}
					<div class="row">
						<div>
							<strong>{pat.name}</strong> <code>{pat.display_prefix}</code>
							<div class="meta">Scopes: {pat.scopes.join(', ')}</div>
						</div>
						<button type="button" class="mwap-btn mwap-btn-danger" onclick={() => revokePAT(pat.id)}>
							Revoke
						</button>
					</div>
				{/each}
			</div>
		{/if}
	{/if}
</section>

<style>
	h3 {
		margin-block: var(--sp-5) var(--sp-2);
		font-size: var(--text-base);
	}
	.label {
		font-size: var(--text-xs);
		color: var(--text-muted);
		font-weight: 600;
	}
	.meta {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-3);
		padding-block: var(--sp-2);
		border-bottom: 1px solid var(--border-subtle);
	}
	.list {
		display: grid;
		gap: var(--sp-1);
	}
	.pat-form {
		display: grid;
		gap: var(--sp-2);
		grid-template-columns: 1fr auto auto auto;
		align-items: center;
		margin-block: var(--sp-3);
	}
	@media (max-width: 720px) {
		.pat-form {
			grid-template-columns: 1fr;
		}
	}
	.chk {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--text-sm);
	}
	.token-box {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--ok-bg);
		color: var(--ok);
		margin-block: var(--sp-3);
	}
</style>
