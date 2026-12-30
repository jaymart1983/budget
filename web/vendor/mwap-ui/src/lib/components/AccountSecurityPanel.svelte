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
		onToast?: (message: string, tone: 'ok' | 'danger') => void;
	}

	let { autoLoad = true, onChanged, onToast }: Props = $props();

	let loading = $state(false);
	let security = $state<SecurityOverviewResponse | null>(null);
	let localNotice = $state<{ message: string; tone: 'ok' | 'danger' } | null>(null);
	let noticeTimer: ReturnType<typeof setTimeout> | null = null;

	// Passkey state — inline label form stays collapsed until "+ Add Passkey" is clicked
	let showAddPasskeyForm = $state(false);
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

	function emitNotice(message: string, tone: 'ok' | 'danger') {
		if (onToast) {
			onToast(message, tone);
			return;
		}
		localNotice = { message, tone };
		if (noticeTimer) clearTimeout(noticeTimer);
		noticeTimer = setTimeout(() => {
			localNotice = null;
		}, 4500);
	}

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

	$effect(() => {
		return () => {
			if (noticeTimer) clearTimeout(noticeTimer);
		};
	});

	async function handleAddPasskey(event?: SubmitEvent) {
		event?.preventDefault();
		if (addingPasskey) return;
		if (!webauthnSupported) {
			emitNotice('Passkeys are not supported in this browser.', 'danger');
			return;
		}
		addingPasskey = true;
		try {
			const begin = await apiFetch<{
				challenge_id: string;
				publicKey: Parameters<typeof prepareCreationOptions>[0];
			}>('/api/me/passkeys/begin', { method: 'POST' });

			const created = (await navigator.credentials.create({
				publicKey: prepareCreationOptions(begin.publicKey)
			})) as PublicKeyCredential | null;

			if (!created) {
				emitNotice('Passkey registration was cancelled.', 'danger');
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
			showAddPasskeyForm = false;
			emitNotice(`Passkey "${res.passkey?.label || 'Passkey'}" added.`, 'ok');
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			if (err instanceof DOMException && (err.name === 'NotAllowedError' || err.name === 'AbortError')) {
				emitNotice('Passkey registration was cancelled.', 'danger');
			} else if (err instanceof ApiError) {
				emitNotice(err.message || 'Could not save passkey.', 'danger');
			} else {
				emitNotice(err instanceof Error ? err.message : 'Could not save passkey.', 'danger');
			}
		} finally {
			addingPasskey = false;
		}
	}

	async function handleRemovePasskey(id: string) {
		if (deletingPasskeyId) return;
		deletingPasskeyId = id;
		try {
			await apiFetch(`/api/me/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' });
			emitNotice('Passkey removed.', 'ok');
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			emitNotice(err instanceof Error ? err.message : 'Could not remove passkey.', 'danger');
		} finally {
			deletingPasskeyId = null;
		}
	}

	async function handleStartTotp() {
		if (totpBusy) return;
		totpBusy = true;
		recoveryCodes = [];
		copiedSecret = false;
		try {
			totpSetup = await apiFetch<TotpBeginResponse>('/api/me/totp/begin', { method: 'POST' });
			totpCode = '';
		} catch (err) {
			emitNotice(err instanceof Error ? err.message : 'Could not start authenticator setup.', 'danger');
		} finally {
			totpBusy = false;
		}
	}

	async function handleConfirmTotp(event: SubmitEvent) {
		event.preventDefault();
		if (totpBusy) return;
		const cleanCode = totpCode.replace(/\D/g, '');
		if (!/^\d{6}$/.test(cleanCode)) {
			emitNotice('Please enter the 6-digit code from your authenticator app.', 'danger');
			return;
		}
		totpBusy = true;
		try {
			const res = await apiFetch<{ ok: boolean; recovery_codes: string[] }>('/api/me/totp/confirm', {
				method: 'POST',
				body: JSON.stringify({ code: cleanCode })
			});
			totpSetup = null;
			totpCode = '';
			recoveryCodes = res.recovery_codes || [];
			emitNotice('Authenticator app enabled. Save your recovery codes below.', 'ok');
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			const msg =
				err instanceof ApiError && err.message === 'invalid_totp_code'
					? 'That 6-digit code did not match. Check your authenticator app and try again.'
					: err instanceof Error
						? err.message
						: 'Could not verify authenticator code.';
			emitNotice(msg, 'danger');
		} finally {
			totpBusy = false;
		}
	}

	async function handleDisableTotp() {
		if (totpBusy) return;
		totpBusy = true;
		try {
			await apiFetch('/api/me/totp', { method: 'DELETE' });
			totpSetup = null;
			recoveryCodes = [];
			emitNotice('Authenticator app removed.', 'ok');
			await loadSecurity();
			onChanged?.();
		} catch (err) {
			emitNotice(err instanceof Error ? err.message : 'Could not remove authenticator app.', 'danger');
		} finally {
			totpBusy = false;
		}
	}

	async function copyText(text: string, kind: 'secret' | 'codes') {
		try {
			await navigator.clipboard.writeText(text);
			if (kind === 'secret') copiedSecret = true;
			else copiedCodes = true;
			emitNotice(kind === 'secret' ? 'Setup key copied.' : 'Recovery codes copied.', 'ok');
		} catch {
			// Ignore clipboard failures in restricted contexts.
		}
	}
</script>

<div class="sec-root">
	{#if localNotice}
		<div
			class="sec-inline-toast"
			class:is-ok={localNotice.tone === 'ok'}
			class:is-danger={localNotice.tone === 'danger'}
			role={localNotice.tone === 'danger' ? 'alert' : 'status'}
		>
			<span>{localNotice.message}</span>
		</div>
	{/if}

	{#if loading && !security}
		<p class="sec-muted">Loading security settings…</p>
	{:else if security}
		<!-- Sign-In Methods Overview Row -->
		<section class="sec-row-section" aria-label="Sign-in methods overview">
			<div class="sec-overview-badges">
				<span class="method-badge" class:is-active={security.has_google}>
					<svg width="14" height="14" viewBox="0 0 18 18" fill="none" aria-hidden="true">
						<path fill="#4285F4" d="M17.64 9.205c0-.639-.057-1.252-.164-1.841H9v3.481h4.844a4.14 4.14 0 0 1-1.796 2.716v2.259h2.908c1.702-1.567 2.684-3.875 2.684-6.615Z" />
						<path fill="#34A853" d="M9 18c2.43 0 4.467-.806 5.956-2.18l-2.908-2.259c-.806.54-1.837.86-3.048.86-2.344 0-4.328-1.584-5.036-3.711H.957v2.332A8.997 8.997 0 0 0 9 18Z" />
						<path fill="#FBBC05" d="M3.964 10.71A5.41 5.41 0 0 1 3.682 9c0-.593.102-1.17.282-1.71V4.958H.957A8.996 8.996 0 0 0 0 9c0 1.452.348 2.827.957 4.042l3.007-2.332Z" />
						<path fill="#EA4335" d="M9 3.58c1.321 0 2.508.454 3.44 1.345l2.582-2.58C13.463.891 11.426 0 9 0A8.997 8.997 0 0 0 .957 4.958L3.964 7.29C4.672 5.163 6.656 3.58 9 3.58Z" />
					</svg>
					<span>Google</span>
					<strong class="badge-state">{security.has_google ? 'Connected' : 'Not linked'}</strong>
				</span>

				{#if security.passkey_available}
					<span class="method-badge" class:is-active={security.passkeys.length > 0}>
						<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<circle cx="8" cy="15" r="4" />
							<path d="M10.85 12.15 19 4" />
							<path d="m18 5 2 2" />
						</svg>
						<span>Passkeys</span>
						<strong class="badge-state">{security.passkeys.length}</strong>
					</span>
				{/if}

				{#if security.totp_available}
					<span class="method-badge" class:is-active={security.totp_enabled}>
						<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
						</svg>
						<span>Authenticator</span>
						<strong class="badge-state">{security.totp_enabled ? 'Active' : 'Off'}</strong>
					</span>
				{/if}

				{#if security.password_auth_enabled || security.has_password}
					<span class="method-badge" class:is-active={security.has_password}>
						<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<rect x="3" y="11" width="18" height="11" rx="2" />
							<path d="M7 11V7a5 5 0 0 1 10 0v4" />
						</svg>
						<span>Password</span>
						<strong class="badge-state">{security.has_password ? 'Set' : 'Not set'}</strong>
					</span>
				{/if}
			</div>
		</section>

		<!-- Passkeys Section -->
		{#if security.passkey_available}
			<section class="sec-row-section" aria-labelledby="mwap-sec-passkeys">
				<div class="sec-row-header">
					<div class="sec-title-group">
						<span class="sec-icon-wrap" aria-hidden="true">
							<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
								<circle cx="8" cy="15" r="4" />
								<path d="M10.85 12.15 19 4" />
								<path d="m18 5 2 2" />
								<path d="m15 8 2 2" />
							</svg>
						</span>
						<div class="sec-title-copy">
							<h3 id="mwap-sec-passkeys" class="sec-subheading">Passkeys</h3>
							<p class="sec-muted">
								One-tap sign-in with Bitwarden, Touch ID, Face ID, or a security key.
							</p>
						</div>
					</div>
					<button
						type="button"
						class="mwap-btn sec-btn"
						disabled={addingPasskey || !webauthnSupported}
						onclick={() => {
							showAddPasskeyForm = !showAddPasskeyForm;
						}}
					>
						+ Add Passkey
					</button>
				</div>

				{#if !webauthnSupported}
					<p class="sec-muted sec-indent">This browser does not support WebAuthn passkeys.</p>
				{/if}

				{#if showAddPasskeyForm}
					<form class="sec-inline-form" onsubmit={handleAddPasskey}>
						<input
							type="text"
							class="mwap-input passkey-label-input"
							maxlength="64"
							placeholder="Label (optional, e.g. Bitwarden, MacBook)"
							aria-label="Passkey label"
							bind:value={passkeyLabel}
						/>
						<div class="sec-inline-actions">
							<button
								type="submit"
								class="mwap-btn mwap-btn-primary sec-btn"
								disabled={addingPasskey || !webauthnSupported}
							>
								{addingPasskey ? 'Waiting…' : 'Continue'}
							</button>
							<button
								type="button"
								class="mwap-btn sec-btn"
								disabled={addingPasskey}
								onclick={() => {
									showAddPasskeyForm = false;
									passkeyLabel = '';
								}}
							>
								Cancel
							</button>
						</div>
					</form>
				{/if}

				{#if security.passkeys.length > 0}
					<ul class="cred-list">
						{#each security.passkeys as pk (pk.id)}
							<li class="cred-row">
								<div class="cred-lead">
									<span class="cred-icon" aria-hidden="true">
										<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
											<circle cx="8" cy="15" r="4" />
											<path d="M10.85 12.15 19 4" />
											<path d="m18 5 2 2" />
										</svg>
									</span>
									<div class="cred-meta">
										<strong class="cred-name">{pk.label || 'Passkey'}</strong>
										<span class="cred-dates">
											Created {formatShortDate(pk.created_at)} · Last used {formatShortDate(pk.last_used_at)}
										</span>
									</div>
								</div>
								<button
									type="button"
									class="ghost-danger-btn"
									disabled={deletingPasskeyId === pk.id}
									onclick={() => handleRemovePasskey(pk.id)}
								>
									{deletingPasskeyId === pk.id ? 'Removing…' : 'Remove'}
								</button>
							</li>
						{/each}
					</ul>
				{:else if !showAddPasskeyForm}
					<p class="sec-empty">No passkeys registered yet.</p>
				{/if}
			</section>
		{/if}

		<!-- Authenticator App (TOTP) Section -->
		{#if security.totp_available}
			<section class="sec-row-section" aria-labelledby="mwap-sec-totp">
				<div class="sec-row-header">
					<div class="sec-title-group">
						<span class="sec-icon-wrap" aria-hidden="true">
							<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
								<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
								<path d="m9 12 2 2 4-4" />
							</svg>
						</span>
						<div class="sec-title-copy">
							<div class="sec-title-line">
								<h3 id="mwap-sec-totp" class="sec-subheading">Authenticator App (TOTP)</h3>
								<span class="status-pill" class:is-active={security.totp_enabled}>
									{security.totp_enabled ? 'Active' : 'Off'}
								</span>
							</div>
							{#if security.totp_enabled}
								<p class="sec-muted">
									Enabled {formatShortDate(security.totp_verified_at)} · {security.recovery_codes_remaining} recovery code{security.recovery_codes_remaining === 1 ? '' : 's'} remaining
								</p>
							{:else}
								<p class="sec-muted">
									Use any 6-digit TOTP authenticator app to sign in without a password.
								</p>
							{/if}
						</div>
					</div>

					{#if security.totp_enabled}
						<button
							type="button"
							class="ghost-danger-btn"
							disabled={totpBusy}
							onclick={handleDisableTotp}
						>
							{totpBusy ? 'Removing…' : 'Remove'}
						</button>
					{:else if !totpSetup}
						<button
							type="button"
							class="mwap-btn sec-btn"
							disabled={totpBusy}
							onclick={handleStartTotp}
						>
							{totpBusy ? 'Preparing…' : 'Set up Authenticator App'}
						</button>
					{/if}
				</div>

				{#if totpSetup}
					<div class="totp-setup">
						<p class="sec-muted">
							Scan this QR code with Bitwarden, Google Authenticator, 1Password, or Authy, then confirm with a 6-digit code.
						</p>
						<div class="totp-setup-grid">
							{#if qrDataUri}
								<div class="totp-qr-wrap">
									<img
										src={qrDataUri}
										alt="Authenticator QR code"
										width="200"
										height="200"
										class="totp-qr-img"
									/>
								</div>
							{/if}
							<div class="totp-setup-steps">
								<div class="totp-secret-block">
									<span class="sec-label">Manual setup key</span>
									<div class="totp-secret-row">
										<code class="totp-secret">{totpSetup.secret}</code>
										<button
											type="button"
											class="mwap-btn sec-btn"
											onclick={() => totpSetup && copyText(totpSetup.secret, 'secret')}
										>
											{copiedSecret ? 'Copied' : 'Copy'}
										</button>
									</div>
								</div>

								<form class="totp-confirm-form" onsubmit={handleConfirmTotp}>
									<label for="mwap-totp-setup-code" class="sec-label">6-Digit Code</label>
									<div class="sec-inline-actions">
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
						</div>
					</div>
				{/if}

				{#if recoveryCodes.length > 0}
					<div class="recovery-box">
						<div class="recovery-header">
							<div>
								<p class="recovery-title">One-Time Recovery Codes (shown once)</p>
								<p class="sec-muted">
									Store these in a safe place. Each code works once if you lose your authenticator app.
								</p>
							</div>
							<button
								type="button"
								class="mwap-btn sec-btn"
								onclick={() => copyText(recoveryCodes.join('\n'), 'codes')}
							>
								{copiedCodes ? 'Copied' : 'Copy all'}
							</button>
						</div>
						<ul class="recovery-grid">
							{#each recoveryCodes as code (code)}
								<li class="recovery-code"><code>{code}</code></li>
							{/each}
						</ul>
					</div>
				{/if}
			</section>
		{/if}
	{/if}
</div>

<style>
	.sec-root {
		box-sizing: border-box;
		display: grid;
		min-width: 0;
		max-width: 100%;
		width: 100%;
	}
	.sec-inline-toast {
		padding: var(--sp-2) var(--sp-3);
		margin-bottom: var(--sp-3);
		border-radius: var(--r-md);
		font-size: var(--text-sm);
		font-weight: 600;
		border: 1px solid var(--border-subtle);
	}
	.sec-inline-toast.is-ok {
		background: var(--ok-bg);
		color: var(--ok);
		border-color: var(--ok);
	}
	.sec-inline-toast.is-danger {
		background: var(--danger-bg);
		color: var(--danger);
		border-color: var(--danger);
	}
	.sec-row-section {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-3);
		padding-block: var(--sp-4);
		border-bottom: 1px solid var(--border-subtle);
		min-width: 0;
		max-width: 100%;
	}
	.sec-row-section:first-child {
		padding-top: 0;
	}
	.sec-overview-badges {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		min-width: 0;
	}
	.method-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 5px 10px;
		border-radius: var(--r-pill);
		border: 1px solid var(--border-subtle);
		background: var(--surface);
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.method-badge.is-active {
		border-color: color-mix(in oklab, var(--ok) 45%, var(--border-subtle));
		background: var(--ok-bg);
		color: var(--text);
	}
	.badge-state {
		font-weight: 600;
		color: var(--text);
	}
	.method-badge.is-active .badge-state {
		color: var(--ok);
	}
	.sec-row-header {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-3);
		min-width: 0;
	}
	.sec-title-group {
		display: flex;
		align-items: flex-start;
		gap: var(--sp-3);
		flex: 1 1 240px;
		min-width: 0;
	}
	.sec-icon-wrap {
		width: 36px;
		height: 36px;
		border-radius: var(--r-md);
		border: 1px solid var(--border-subtle);
		background: var(--surface);
		color: var(--text-muted);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex-shrink: 0;
	}
	.sec-title-copy {
		display: grid;
		gap: 2px;
		min-width: 0;
	}
	.sec-title-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
	}
	.sec-subheading {
		margin: 0;
		font-size: var(--text-base);
		font-weight: 600;
		color: var(--text);
	}
	.sec-muted,
	.sec-empty {
		margin: 0;
		font-size: var(--text-sm);
		color: var(--text-muted);
	}
	.sec-empty {
		padding-inline-start: calc(36px + var(--sp-3));
	}
	.sec-indent {
		padding-inline-start: calc(36px + var(--sp-3));
	}
	.status-pill {
		display: inline-flex;
		align-items: center;
		padding: 2px 8px;
		border-radius: var(--r-pill);
		font-size: var(--text-xs);
		font-weight: 600;
		background: var(--surface-subtle);
		color: var(--text-muted);
		border: 1px solid var(--border-subtle);
	}
	.status-pill.is-active {
		background: var(--ok-bg);
		color: var(--ok);
		border-color: color-mix(in oklab, var(--ok) 45%, var(--border-subtle));
	}
	.sec-btn {
		box-sizing: border-box;
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		font-size: var(--text-sm);
	}
	.ghost-danger-btn {
		box-sizing: border-box;
		min-height: var(--touch);
		padding: 0 var(--sp-3);
		border-radius: var(--r-md);
		border: 1px solid transparent;
		background: transparent;
		color: var(--danger);
		font-size: var(--text-sm);
		font-weight: 600;
		cursor: pointer;
		transition: background var(--dur-fast) var(--ease-out), border-color var(--dur-fast) var(--ease-out);
	}
	.ghost-danger-btn:hover:not(:disabled) {
		background: var(--danger-bg);
		border-color: color-mix(in oklab, var(--danger) 35%, transparent);
	}
	.ghost-danger-btn:disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}
	.sec-inline-form {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		padding-inline-start: calc(36px + var(--sp-3));
		min-width: 0;
		max-width: 100%;
	}
	.passkey-label-input {
		box-sizing: border-box;
		flex: 1 1 220px;
		min-width: 0;
		max-width: 100%;
	}
	.sec-inline-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
	}
	.cred-list {
		list-style: none;
		margin: 0;
		padding: 0;
		padding-inline-start: calc(36px + var(--sp-3));
		display: grid;
	}
	.cred-row {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2);
		padding-block: var(--sp-2);
		border-top: 1px solid var(--border-subtle);
		min-width: 0;
	}
	.cred-lead {
		display: flex;
		align-items: center;
		gap: var(--sp-3);
		min-width: 0;
	}
	.cred-icon {
		color: var(--text-muted);
		display: inline-flex;
		flex-shrink: 0;
	}
	.cred-meta {
		display: grid;
		gap: 2px;
		min-width: 0;
	}
	.cred-name {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
		overflow-wrap: anywhere;
	}
	.cred-dates {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.totp-setup {
		display: grid;
		gap: var(--sp-3);
		padding-inline-start: calc(36px + var(--sp-3));
		min-width: 0;
	}
	.totp-setup-grid {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		gap: var(--sp-4);
		min-width: 0;
	}
	.totp-qr-wrap {
		display: inline-flex;
		padding: var(--sp-2);
		border-radius: var(--r-md);
		background: #ffffff;
		border: 1px solid var(--border-subtle);
		flex-shrink: 0;
	}
	.totp-qr-img {
		display: block;
		width: 184px;
		height: 184px;
		max-width: 100%;
	}
	.totp-setup-steps {
		flex: 1 1 240px;
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
	}
	.totp-secret-block,
	.totp-confirm-form {
		display: grid;
		gap: var(--sp-2);
		min-width: 0;
	}
	.sec-label {
		font-size: var(--text-xs);
		font-weight: 600;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}
	.totp-secret-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
	}
	.totp-secret {
		font-family: var(--font-mono);
		font-size: var(--text-xs);
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-sm);
		background: var(--code-bg);
		border: 1px solid var(--border-subtle);
		overflow-wrap: anywhere;
		word-break: break-all;
	}
	.totp-code-input {
		box-sizing: border-box;
		width: 150px;
		max-width: 100%;
		font-family: var(--font-mono);
		letter-spacing: 0.2em;
		text-align: center;
	}
	.recovery-box {
		display: grid;
		gap: var(--sp-3);
		margin-inline-start: calc(36px + var(--sp-3));
		padding-top: var(--sp-3);
		border-top: 1px solid var(--border-subtle);
		min-width: 0;
	}
	.recovery-header {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		justify-content: space-between;
		gap: var(--sp-2);
	}
	.recovery-title {
		margin: 0 0 2px;
		font-size: var(--text-sm);
		font-weight: 700;
		color: var(--text);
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
		background: var(--code-bg);
		border: 1px solid var(--border-subtle);
		text-align: center;
		font-family: var(--font-mono);
		font-size: var(--text-sm);
	}

	@media (max-width: 640px) {
		.sec-empty,
		.sec-indent,
		.sec-inline-form,
		.cred-list,
		.totp-setup {
			padding-inline-start: 0;
		}
		.recovery-box {
			margin-inline-start: 0;
		}
	}
</style>
