<script lang="ts">
	import { apiFetch } from '../api.js';

	interface GmailStatus {
		connected: boolean;
		oauth_ready: boolean;
		callback_url: string;
		account?: {
			email: string;
			connected_at: string;
		};
	}

	interface Props {
		nextPath?: string;
	}

	let { nextPath = '/settings' }: Props = $props();

	let status = $state<GmailStatus | null>(null);
	let loading = $state(true);
	let testTo = $state('');
	let testMsg = $state('');
	let feedback = $state('');

	async function loadStatus() {
		loading = true;
		try {
			status = await apiFetch<GmailStatus>('/api/comms/gmail/status');
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Unable to load Gmail status';
		} finally {
			loading = false;
		}
	}

	async function disconnect() {
		await apiFetch('/api/comms/gmail/disconnect', { method: 'POST' });
		feedback = 'Disconnected Gmail account.';
		await loadStatus();
	}

	async function sendTest(e: SubmitEvent) {
		e.preventDefault();
		if (!testTo.trim()) return;
		feedback = 'Sending test email…';
		try {
			await apiFetch('/api/comms/send', {
				method: 'POST',
				body: JSON.stringify({
					channel: 'email',
					to: testTo.trim(),
					subject: 'Test Email from Connected Account',
					body: testMsg.trim() || 'Hello! Your connected email integration is working.'
				})
			});
			feedback = `Sent test email to ${testTo.trim()}`;
			testMsg = '';
		} catch (err) {
			feedback = err instanceof Error ? err.message : 'Failed to send test email';
		}
	}

	$effect(() => {
		void loadStatus();
	});
</script>

<section class="mwap-card gmail-card">
	<div class="head">
		<div>
			<h3>Connect Personal or Work Gmail</h3>
			<p class="muted">
				Link a Gmail account (for example <code>example@gmail.com</code>) to send reminders and
				replies directly from your own inbox, or leave disconnected to use the app's built-in email address.
			</p>
		</div>
		{#if !loading && status}
			{#if status.connected && status.account}
				<span class="pill connected">Connected: {status.account.email}</span>
			{:else}
				<span class="pill">Not Connected</span>
			{/if}
		{/if}
	</div>

	{#if !loading && status}
		<div class="actions">
			{#if status.connected}
				<a
					class="mwap-btn"
					href="/api/comms/gmail/connect?next={encodeURIComponent(nextPath)}"
				>
					Switch Gmail Account
				</a>
				<button type="button" class="mwap-btn" onclick={disconnect}>Disconnect Gmail</button>
			{:else}
				<a
					class="mwap-btn mwap-btn-primary"
					href="/api/comms/gmail/connect?next={encodeURIComponent(nextPath)}"
				>
					Connect Gmail
				</a>
			{/if}
		</div>

		{#if status.callback_url}
			<p class="muted small">
				Google OAuth Redirect URI required in GCP Console: <code>{status.callback_url}</code>
			</p>
		{/if}

		{#if status.connected}
			<form class="test-row" onsubmit={sendTest}>
				<input
					type="email"
					class="mwap-input"
					required
					placeholder="Recipient email for quick test…"
					bind:value={testTo}
				/>
				<input
					type="text"
					class="mwap-input"
					placeholder="Optional test message…"
					bind:value={testMsg}
				/>
				<button type="submit" class="mwap-btn mwap-btn-primary">Send Test</button>
			</form>
		{/if}
	{/if}

	{#if feedback}
		<p class="muted">{feedback}</p>
	{/if}
</section>

<style>
	.gmail-card {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}
	.head {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		align-items: flex-start;
		gap: 0.75rem;
	}
	.head h3 {
		margin: 0 0 0.25rem;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.test-row {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		padding-top: 0.5rem;
		border-top: 1px solid var(--border);
	}
	.test-row input {
		flex: 1;
		min-width: 180px;
	}
	.pill {
		font-size: 0.8rem;
		padding: 0.2rem 0.6rem;
		border-radius: 999px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}
	.pill.connected {
		border-color: var(--accent);
		font-weight: 600;
	}
	.small {
		font-size: 0.8rem;
	}
	.muted {
		color: var(--text-muted);
		font-size: 0.88rem;
		margin: 0;
	}
</style>
