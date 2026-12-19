<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { apiFetch, ApiError, type AuthMeResponse } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	let loading = $state(true);
	let devLoginEnabled = $state(false);
	let googleConfigured = $state(true);
	let showDeviceCode = $state(false);
	let deviceCode = $state('');
	let devEmail = $state('demo@localhost');
	let busy = $state(false);
	let errorMsg = $state('');

	let nextPath = $derived.by(() => {
		const raw = $page.url.searchParams.get('next') ?? '/';
		if (raw.startsWith('/') && !raw.startsWith('//')) return raw;
		return '/';
	});

	let googleStartHref = $derived(`/auth/google/start?next=${encodeURIComponent(nextPath)}`);

	onMount(async () => {
		const errParam = $page.url.searchParams.get('error');
		if (errParam) {
			errorMsg =
				errParam === 'forbidden'
					? 'That Google account is not on the household allowlist.'
					: `Sign-in error: ${errParam}`;
		}
		try {
			const data = await apiFetch<AuthMeResponse>('/api/auth/me', { skipAuthRedirect: true });
			devLoginEnabled = Boolean(data.dev_login_enabled);
			googleConfigured = data.google_configured ?? true;
			appState.devLoginEnabled = devLoginEnabled;
			if (data.authenticated && data.user) {
				appState.user = data.user;
				appState.authChecked = true;
				await goto(nextPath, { replaceState: true });
				return;
			}
		} catch {
			// Stay on login page
		} finally {
			loading = false;
		}
	});

	async function redeemDeviceCode(e: SubmitEvent) {
		e.preventDefault();
		const trimmed = deviceCode.trim();
		if (!trimmed) return;
		busy = true;
		errorMsg = '';
		try {
			await apiFetch('/api/auth/device-code/redeem', {
				method: 'POST',
				skipAuthRedirect: true,
				body: JSON.stringify({ code: trimmed })
			});
			const me = await apiFetch<AuthMeResponse>('/api/auth/me', { skipAuthRedirect: true });
			if (me.authenticated && me.user) {
				appState.user = me.user;
				appState.authChecked = true;
				await goto(nextPath, { replaceState: true });
				return;
			}
			errorMsg = 'Device code accepted, but session could not be established.';
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Invalid or expired device code.';
		} finally {
			busy = false;
		}
	}

	async function handleDevLogin() {
		busy = true;
		errorMsg = '';
		try {
			await apiFetch('/auth/dev-login', {
				method: 'POST',
				skipAuthRedirect: true,
				body: JSON.stringify({ email: devEmail.trim() || 'dev@localhost' })
			});
			const me = await apiFetch<AuthMeResponse>('/api/auth/me', { skipAuthRedirect: true });
			if (me.authenticated && me.user) {
				appState.user = me.user;
				appState.authChecked = true;
				await goto(nextPath, { replaceState: true });
				return;
			}
			errorMsg = 'Local dev sign-in did not establish a session.';
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Local dev sign-in failed.';
		} finally {
			busy = false;
		}
	}
</script>

<div class="login-page">
	<div class="login-card">
		<div class="login-brand">
			<img src="/icons/icon.svg" alt="Household Budget" width="52" height="52" />
			<div>
				<h1>Household Budget</h1>
				<p class="muted">Private finances, bills, receipts &amp; Gemini coach</p>
			</div>
		</div>

		{#if errorMsg}
			<div class="banner banner-red">{errorMsg}</div>
		{/if}

		{#if loading}
			<p class="muted" style="text-align: center; padding: 14px 0;">Checking session…</p>
		{:else}
			<div class="stack">
				{#if googleConfigured}
					<a class="btn btn-primary google-btn" href={googleStartHref}>
						<svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true">
							<path
								fill="currentColor"
								d="M21.35 11.1h-9.18v2.98h5.27c-.23 1.48-1.71 4.35-5.27 4.35-3.17 0-5.76-2.62-5.76-5.85s2.59-5.85 5.76-5.85c1.81 0 3.02.77 3.71 1.43l2.53-2.44C16.79 4.21 14.69 3.3 12.17 3.3 7.1 3.3 3 7.4 3 12.58s4.1 9.28 9.17 9.28c5.29 0 8.8-3.72 8.8-8.96 0-.6-.06-1.06-.15-1.8z"
							/>
						</svg>
						<span>Sign in with Google</span>
					</a>
				{/if}

				<div class="divider"><span>iOS Home Screen PWA</span></div>

				<button
					type="button"
					class="btn"
					onclick={() => (showDeviceCode = !showDeviceCode)}
				>
					{showDeviceCode ? 'Hide 1-Time Device Code' : 'Sign in with 1-Time Device Code'}
				</button>

				{#if showDeviceCode}
					<form class="stack device-box" onsubmit={redeemDeviceCode}>
						<p class="muted" style="margin: 0; font-size: 12.5px;">
							Generate a 2-minute sign-in code in <strong>Settings</strong> on a signed-in browser tab, then enter it here.
						</p>
						<div class="field">
							<label for="device-code">1-Time Device Code</label>
							<input
								id="device-code"
								type="text"
								placeholder="e.g. ABCD-EFGH"
								autocomplete="one-time-code"
								bind:value={deviceCode}
								required
							/>
						</div>
						<button type="submit" class="btn btn-primary" disabled={busy}>
							{busy ? 'Verifying…' : 'Redeem Code & Sign In'}
						</button>
					</form>
				{/if}

				{#if devLoginEnabled}
					<div class="divider"><span>Localhost Development Only</span></div>
					<div class="stack device-box">
						<div class="field">
							<label for="dev-email">Local Dev Account Email</label>
							<input id="dev-email" type="text" bind:value={devEmail} />
						</div>
						<button type="button" class="btn" disabled={busy} onclick={handleDevLogin}>
							{busy ? 'Signing in…' : 'Local Dev Sign-In'}
						</button>
					</div>
				{/if}
			</div>
		{/if}

		<p class="login-footnote">
			Restricted to allowlisted household Google accounts. Sessions use secure HttpOnly cookies.
		</p>
	</div>
</div>

<style>
	.login-page {
		min-height: 100dvh;
		display: grid;
		place-items: center;
		padding: 20px;
	}

	.login-card {
		width: 100%;
		max-width: 420px;
		background: var(--surface);
		border: 1px solid var(--border-strong);
		border-radius: var(--radius-lg);
		padding: 28px 26px;
		box-shadow: var(--shadow);
		display: flex;
		flex-direction: column;
		gap: 18px;
	}

	.login-brand {
		display: flex;
		align-items: center;
		gap: 14px;
	}

	.login-brand h1 {
		margin: 0;
		font-size: 20px;
		letter-spacing: -0.02em;
	}

	.login-brand p {
		margin: 2px 0 0;
		font-size: 13px;
	}

	.google-btn {
		width: 100%;
		padding: 12px 16px;
		font-size: 15px;
	}

	.divider {
		display: flex;
		align-items: center;
		gap: 10px;
		color: var(--text-dim);
		font-size: 11.5px;
		text-transform: uppercase;
		letter-spacing: 0.06em;
	}

	.divider::before,
	.divider::after {
		content: '';
		flex: 1;
		height: 1px;
		background: var(--border);
	}

	.device-box {
		padding: 12px;
		border-radius: 12px;
		background: rgba(11, 19, 36, 0.7);
		border: 1px solid var(--border);
	}

	.login-footnote {
		margin: 4px 0 0;
		font-size: 12px;
		color: var(--text-dim);
		text-align: center;
	}
</style>
