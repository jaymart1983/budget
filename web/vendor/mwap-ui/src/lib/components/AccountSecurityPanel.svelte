<script lang="ts">
	import {
		apiFetch,
		ApiError,
		type PasskeyCredential,
		type SecurityOverviewResponse
	} from '../api.js';
	import {
		isWebAuthnSupported,
		prepareCreationOptions,
		serializeRegistrationCredential
	} from '../webauthn.js';

	interface Props {
		autoLoad?: boolean;
		onChanged?: () => void;
	}

	let { autoLoad = true, onChanged }: Props = $props();

	let loading = $state(false);
	let security = $state<SecurityOverviewResponse | null>(null);
	let statusMsg = $state('');
	let errorMsg = $state('');

	// Passkey state
	let passkeyLabel = $state('');
	let addingPasskey = $state(false);
	let deletingPasskeyId = $state<string | null>(null);
	const webauthnSupported = $derived(isWebAuthnSupported());

	// TOTP setup state
	interface TotpBeginResponse {
		secret: string;
		otpauth_uri: string;
		qr_svg: string;
		issuer: string;
		digits: number;
		period: number;
	}
	let totpSetup = $state<TotpBeginResponse | null>(null);
	let totpCode = $state('');
	let totpBusy = $state(false);
	let recoveryCodes = $state<string[]>([]);
	let copiedSecret = $state(false);
	let copiedCodes = $state(false);

	const qrDataUri = $derived(
		totpSetup?.qr_svg ? `data:image/svg+xml;utf8,${encodeURIComponent(totpSetup.qr_svg)}` : ''
	);

	function formatShortDate(iso?: string | null): string {
		if (!iso) return 'Never';
		try {
			const d = new Date(iso);
			if (Number.isNaN(d.getTime())) return 'Never';
			return d.toLocaleDateString(undefined, { month: 'short', day: 'numeric', year: 'numeric' });
		} catch {
			return 'Never';
		}
	}

	async function loadSecurity() {
		if (typeof window === 'undefined') return;
		loading = true;
		try {
			security = await apiFetch<SecurityOverviewResponse>('/api/me/security');
		} catch {
			// Gracefully degrade if endpoint unavailable on older server.
		} finally {
			loading = false;
		}
	}

	$effect(() => {
		if (!autoLoad || typeof window === 'undefined') return;
		void loadSecurity();
	});

	async function handleAddPasskey(event?: SubmitEvent) {
		event?.preventDefault();
		if (addingPasskey) return;
		if (!webauthnSupported) {
			errorMsg = 'Passkeys are not supported in this browser.';
			return;
		}
		addingPasskey = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const begin = await apiFetch<{
				challenge_id: string;
				publicKey: Parameters<typeof prepareCreationOptions>[0];
			}>('/api/me/passkeys/begin', { method: 'POST' });

			const created = (await navigator.credentials.create({
				publicKey: prepareCreationOptions(begin.publicKey)
			})) as PublicKeyCredential | null;

			if (!created) {
				errorMsg = 'Passkey registration was cancelled.';
				return;
			}

			const res = await apiFetch<{ passkey: PasskeyCredential }>('/api/me/passkeys/finish', {
				method: 'POST',
				body: JSON.stringify({
					challenge_id: begin.challenge_id,
					label: passkeyLabel.trim(),
					credential: serializeRegistrationCredential(created)
				})
			});

			passkeyLabel = '';
			statusMsg = `Passkey "${res.passkey?.label || 'Passkey'}" saved.`;
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			if (err instanceof DOMException && (err.name === 'NotAllowedError' || err.name === 'AbortError')) {
				errorMsg = 'Passkey registration was cancelled.';
			} else if (err instanceof ApiError) {
				errorMsg = err.message || 'Could not save passkey.';
			} else {
				errorMsg = err instanceof Error ? err.message : 'Could not save passkey.';
			}
		} finally {
			addingPasskey = false;
		}
	}

	async function handleRemovePasskey(id: string) {
		if (deletingPasskeyId) return;
		deletingPasskeyId = id;
		errorMsg = '';
		statusMsg = '';
		try {
			await apiFetch(`/api/me/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' });
			statusMsg = 'Passkey removed.';
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Could not remove passkey.';
		} finally {
			deletingPasskeyId = null;
		}
	}

	async function handleStartTotp() {
		if (totpBusy) return;
		totpBusy = true;
		errorMsg = '';
		statusMsg = '';
		recoveryCodes = [];
		copiedSecret = false;
		try {
			totpSetup = await apiFetch<TotpBeginResponse>('/api/me/totp/begin', { method: 'POST' });
			totpCode = '';
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Could not start authenticator setup.';
		} finally {
			totpBusy = false;
		}
	}

	async function handleConfirmTotp(event: SubmitEvent) {
		event.preventDefault();
		if (totpBusy) return;
		const cleanCode = totpCode.replace(/\D/g, '');
		if (!/^\d{6}$/.test(cleanCode)) {
			errorMsg = 'Please enter the 6-digit code from your authenticator app.';
			return;
		}
		totpBusy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; recovery_codes: string[] }>('/api/me/totp/confirm', {
				method: 'POST',
				body: JSON.stringify({ code: cleanCode })
			});
			totpSetup = null;
			totpCode = '';
			recoveryCodes = res.recovery_codes || [];
			statusMsg = 'Authenticator app enabled. Save your one-time recovery codes below.';
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			errorMsg =
				err instanceof ApiError && err.message === 'invalid_totp_code'
					? 'That 6-digit code did not match. Check your authenticator app and try again.'
					: err instanceof Error
						? err.message
						: 'Could not verify authenticator code.';
		} finally {
			totpBusy = false;
		}
	}

	async function handleDisableTotp() {
		if (totpBusy) return;
		totpBusy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			await apiFetch('/api/me/totp', { method: 'DELETE' });
			totpSetup = null;
			recoveryCodes = [];
			statusMsg = 'Authenticator app removed.';
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Could not remove authenticator app.';
		} finally {
			totpBusy = false;
		}
	}

	async function copyText(text: string, kind: 'secret' | 'codes') {
		try {
			await navigator.clipboard.writeText(text);
			if (kind === 'secret') copiedSecret = true;
			else copiedCodes = true;
		} catch {
			// Ignore clipboard failures in restricted contexts.
		}
	}
</script>

<div class="sec-panel">
	<h3 class="sec-heading">Sign-In &amp; Security</h3>

	{#if statusMsg}
		<div class="sec-feedback ok" role="status">{statusMsg}</div>
	{/if}
	{#if errorMsg}
		<div class="sec-feedback danger" role="alert">{errorMsg}</div>
	{/if}

	{#if loading && !security}
		<p class="sec-muted">Loading security settings…</p>
	{:else if security}
		<div class="sec-summary" aria-label="Linked sign-in methods">
			<span class="mwap-pill">Google: {security.has_google ? 'Linked' : 'Not linked'}</span>
			{#if security.password_auth_enabled || security.has_password}
				<span class="mwap-pill">Password: {security.has_password ? 'Set' : 'Not set'}</span>
			{/if}
			{#if security.passkey_available}
				<span class="mwap-pill">Passkeys: {security.passkeys.length}</span>
			{/if}
			{#if security.totp_available}
				<span class="mwap-pill">Authenticator: {security.totp_enabled ? 'Enabled' : 'Off'}</span>
			{/if}
		</div>

		{#if security.passkey_available}
			<section class="sec-block" aria-labelledby="mwap-sec-passkeys">
				<h4 id="mwap-sec-passkeys" class="sec-subheading">Passkeys</h4>
				<p class="sec-muted">
					Sign in with one tap using Bitwarden, Touch ID, Face ID, or a hardware security key.
				</p>

				<form class="passkey-add-row" onsubmit={handleAddPasskey}>
					<input
						type="text"
						class="mwap-input passkey-label-input"
						maxlength="64"
						placeholder="Label (e.g. Bitwarden, MacBook)"
						aria-label="Passkey label"
						bind:value={passkeyLabel}
					/>
					<button
						type="submit"
						class="mwap-btn mwap-btn-primary sec-btn"
						disabled={addingPasskey || !webauthnSupported}
					>
						{addingPasskey ? 'Adding…' : '+ Add Passkey'}
					</button>
				</form>

				{#if !webauthnSupported}
					<p class="sec-muted">This browser does not support WebAuthn passkeys.</p>
				{/if}

				{#if security.passkeys.length > 0}
					<ul class="passkey-list">
						{#each security.passkeys as pk (pk.id)}
							<li class="passkey-item">
								<div class="passkey-meta">
									<strong class="passkey-name">{pk.label || 'Passkey'}</strong>
									<span class="passkey-dates">
										Created {formatShortDate(pk.created_at)} · Last used {formatShortDate(pk.last_used_at)}
									</span>
								</div>
								<button
									type="button"
									class="mwap-btn sec-btn"
									disabled={deletingPasskeyId === pk.id}
									onclick={() => handleRemovePasskey(pk.id)}
								>
									{deletingPasskeyId === pk.id ? 'Removing…' : 'Remove'}
								</button>
							</li>
						{/each}
					</ul>
				{:else}
					<p class="sec-muted">No passkeys saved yet.</p>
				{/if}
			</section>
		{/if}

		{#if security.totp_available}
			<section class="sec-block" aria-labelledby="mwap-sec-totp">
				<h4 id="mwap-sec-totp" class="sec-subheading">Authenticator App (TOTP)</h4>

				{#if security.totp_enabled}
					<p class="sec-muted">
						Enabled on {formatShortDate(security.totp_verified_at)} · {security.recovery_codes_remaining} recovery code{security.recovery_codes_remaining === 1 ? '' : 's'} remaining.
					</p>
					<div class="sec-row">
						<button
							type="button"
							class="mwap-btn mwap-btn-danger sec-btn"
							disabled={totpBusy}
							onclick={handleDisableTotp}
						>
							{totpBusy ? 'Removing…' : 'Remove Authenticator App'}
						</button>
					</div>
				{:else if totpSetup}
					<div class="totp-setup">
						<p class="sec-muted">
							Scan this QR code with your authenticator app (Bitwarden, Google Authenticator, 1Password, or Authy), then enter the 6-digit code below.
						</p>
						{#if qrDataUri}
							<div class="totp-qr-wrap">
								<img
									src={qrDataUri}
									alt="Authenticator QR code"
									width="220"
									height="220"
									class="totp-qr-img"
								/>
							</div>
						{/if}
						<div class="totp-secret-row">
							<code class="totp-secret">{totpSetup.secret}</code>
							<button
								type="button"
								class="mwap-btn sec-btn"
								onclick={() => totpSetup && copyText(totpSetup.secret, 'secret')}
							>
								{copiedSecret ? 'Copied' : 'Copy secret'}
							</button>
						</div>
						<form class="totp-confirm-form" onsubmit={handleConfirmTotp}>
							<label for="mwap-totp-setup-code" class="sec-label">6-Digit Code</label>
							<div class="sec-row">
								<input
									id="mwap-totp-setup-code"
									type="text"
									class="mwap-input totp-code-input"
									inputmode="numeric"
									autocomplete="one-time-code"
									maxlength="12"
									placeholder="123456"
									required
									bind:value={totpCode}
								/>
								<button type="submit" class="mwap-btn mwap-btn-primary sec-btn" disabled={totpBusy}>
									{totpBusy ? 'Verifying…' : 'Verify & Enable'}
								</button>
								<button
									type="button"
									class="mwap-btn sec-btn"
									disabled={totpBusy}
									onclick={() => {
										totpSetup = null;
										totpCode = '';
									}}
								>
									Cancel
								</button>
							</div>
						</form>
					</div>
				{:else}
					<p class="sec-muted">
						Use any 6-digit TOTP authenticator app to sign in without a password.
					</p>
					<div class="sec-row">
						<button
							type="button"
							class="mwap-btn sec-btn"
							disabled={totpBusy}
							onclick={handleStartTotp}
						>
							{totpBusy ? 'Preparing…' : 'Set up Authenticator App'}
						</button>
					</div>
				{/if}

				{#if recoveryCodes.length > 0}
					<div class="recovery-box">
						<p class="recovery-title">One-Time Recovery Codes (shown once)</p>
						<p class="sec-muted">
							Store these codes in a safe place. Each code can be used once if you lose access to your authenticator app.
						</p>
						<ul class="recovery-grid">
							{#each recoveryCodes as code (code)}
								<li class="recovery-code"><code>{code}</code></li>
							{/each}
						</ul>
						<button
							type="button"
							class="mwap-btn sec-btn"
							onclick={() => copyText(recoveryCodes.join('\n'), 'codes')}
						>
							{copiedCodes ? 'Copied recovery codes' : 'Copy all codes'}
						</button>
					</div>
				{/if}
			</section>
		{/if}
	{/if}
</div>

<style>
	.sec-panel {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-4);
		min-width: 0;
		max-width: 100%;
		padding-top: var(--sp-3);
		border-top: 1px solid var(--border-subtle);
	}
	.sec-heading {
		margin: 0;
		font-size: var(--text-md);
	}
	.sec-subheading {
		margin: 0;
		font-size: var(--text-sm);
		font-weight: 700;
	}
	.sec-muted {
		margin: 0;
		font-size: var(--text-sm);
		color: var(--text-muted);
	}
	.sec-label {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.sec-feedback {
		box-sizing: border-box;
		padding: var(--sp-3);
		border-radius: var(--r-md);
		font-size: var(--text-sm);
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.sec-feedback.ok {
		background: var(--ok-bg);
		color: var(--ok);
		border: 1px solid var(--ok);
	}
	.sec-feedback.danger {
		background: var(--danger-bg);
		color: var(--danger);
		border: 1px solid var(--danger);
	}
	.sec-summary {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.sec-block {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-3);
		padding: var(--sp-3);
		border: 1px solid var(--border-subtle);
		border-radius: var(--r-md);
		background: var(--surface-subtle);
		min-width: 0;
		max-width: 100%;
	}
	.passkey-add-row,
	.sec-row,
	.totp-secret-row {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
	.passkey-label-input {
		box-sizing: border-box;
		flex: 1 1 200px;
		min-width: 0;
		max-width: 100%;
	}
	.sec-btn {
		box-sizing: border-box;
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		font-size: var(--text-sm);
	}
	.passkey-list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--sp-2);
	}
	.passkey-item {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2);
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-sm);
		background: var(--surface);
		border: 1px solid var(--border-subtle);
		min-width: 0;
	}
	.passkey-meta {
		display: grid;
		gap: 2px;
		min-width: 0;
	}
	.passkey-name {
		font-size: var(--text-sm);
		overflow-wrap: anywhere;
	}
	.passkey-dates {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.totp-setup {
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
	}
	.totp-qr-wrap {
		display: inline-flex;
		justify-self: start;
		padding: var(--sp-2);
		border-radius: var(--r-md);
		background: #ffffff;
		border: 1px solid var(--border);
	}
	.totp-qr-img {
		display: block;
		width: 200px;
		height: 200px;
		max-width: 100%;
	}
	.totp-secret {
		font-family: var(--font-mono);
		font-size: var(--text-xs);
		padding: var(--sp-2);
		border-radius: var(--r-sm);
		background: var(--surface);
		border: 1px solid var(--border-subtle);
		overflow-wrap: anywhere;
		word-break: break-all;
	}
	.totp-confirm-form {
		display: grid;
		gap: var(--sp-2);
	}
	.totp-code-input {
		box-sizing: border-box;
		width: 160px;
		max-width: 100%;
		font-family: var(--font-mono);
		letter-spacing: 0.2em;
		text-align: center;
	}
	.recovery-box {
		display: grid;
		gap: var(--sp-2);
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--surface);
		border: 1px solid var(--border);
	}
	.recovery-title {
		margin: 0;
		font-size: var(--text-sm);
		font-weight: 700;
	}
	.recovery-grid {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(120px, 1fr));
		gap: var(--sp-2);
	}
	.recovery-code {
		padding: var(--sp-2);
		border-radius: var(--r-sm);
		background: var(--surface-subtle);
		border: 1px solid var(--border-subtle);
		text-align: center;
		font-family: var(--font-mono);
		font-size: var(--text-sm);
	}
</style>
