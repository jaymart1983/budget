<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { SignInCard } from '@mwap/ui';
	import { apiFetch, type AuthMeResponse } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	let loading = $state(true);
	let devLoginEnabled = $state(false);
	let turnstileSiteKey = $state<string | undefined>(undefined);
	let errorMsg = $state('');

	let nextPath = $derived.by(() => {
		const raw = $page.url.searchParams.get('next') ?? '/';
		if (raw.startsWith('/') && !raw.startsWith('//')) return raw;
		return '/';
	});

	onMount(async () => {
		const errParam = $page.url.searchParams.get('error');
		if (errParam) {
			errorMsg =
				errParam === 'forbidden'
					? 'That Google account is not on the household allowlist.'
					: `Sign-in error: ${errParam}`;
		}
		try {
			const data = await apiFetch<AuthMeResponse>('/api/me', { skipAuthRedirect: true });
			devLoginEnabled = Boolean(data.dev_login);
			appState.devLoginEnabled = devLoginEnabled;
			appState.turnstileEnabled = Boolean(data.turnstile_enabled);
			appState.turnstileSiteKey = data.turnstile_site_key ?? '';
			turnstileSiteKey = data.turnstile_enabled ? (data.turnstile_site_key ?? '') : '';
			appState.ssoEnabled = Boolean(data.sso_enabled);
			if (data.profile_fields) {
				appState.profileFields = data.profile_fields;
			}
			if (data.authenticated && data.user) {
				appState.user = data.user;
				appState.authChecked = true;
				await goto(nextPath, { replaceState: true });
				return;
			}
		} catch {
			// Fall back to SignInCard's own /auth/config fetch when /api/me is unavailable.
			turnstileSiteKey = undefined;
		} finally {
			loading = false;
		}
	});

	async function handleDevSignedIn() {
		try {
			const me = await apiFetch<AuthMeResponse>('/api/me', { skipAuthRedirect: true });
			if (me.authenticated && me.user) {
				appState.user = me.user;
				appState.ssoEnabled = Boolean(me.sso_enabled);
				if (me.profile_fields) {
					appState.profileFields = me.profile_fields;
				}
				appState.authChecked = true;
				await goto(nextPath, { replaceState: true });
				return;
			}
			errorMsg = 'Local dev sign-in did not establish a session.';
		} catch {
			errorMsg = 'Local dev sign-in failed.';
		}
	}
</script>

{#if loading}
	<div class="login-splash">
		<img src="/logo.svg" alt="Household Budget" width="48" height="48" />
		<p class="muted">Checking session…</p>
	</div>
{:else}
	<SignInCard
		appName="Household Budget"
		tagline="Private finances, bills, receipts & Gemini coach"
		logoSrc="/logo.svg"
		{nextPath}
		error={errorMsg}
		devLogin={devLoginEnabled}
		{turnstileSiteKey}
		onDevSignedIn={handleDevSignedIn}
		onSignedIn={handleDevSignedIn}
	/>
{/if}

<style>
	.login-splash {
		min-height: 100dvh;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 12px;
	}
</style>
