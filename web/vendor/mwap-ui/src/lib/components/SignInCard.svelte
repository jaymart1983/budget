<script lang="ts">
	import {
		apiFetch,
		ApiError,
		buildGoogleStartHref,
		resolveSignInNextPath,
		type AuthConfigResponse,
		type SessionUser
	} from '../api.js';
	import { themeStore } from '../theme.svelte.js';

	interface TurnstileAPI {
		render: (
			container: HTMLElement,
			options: {
				sitekey: string;
				theme?: 'light' | 'dark' | 'auto';
				callback?: (token: string) => void;
				'expired-callback'?: () => void;
				'error-callback'?: () => void;
			}
		) => string;
		reset: (widgetId?: string) => void;
		remove: (widgetId: string) => void;
	}

	type PasswordMode = 'login' | 'register' | 'verify' | 'forgot' | 'reset';

	interface Props {
		appName: string;
		tagline?: string;
		logoSrc?: string;
		nextPath?: string;
		error?: string;
		devLogin?: boolean;
		turnstileSiteKey?: string;
		publicSignup?: boolean;
		passwordAuthEnabled?: boolean;
		autoFetchAuthConfig?: boolean;
		onDevSignedIn?: () => void;
		onSignedIn?: (user?: SessionUser, next?: string) => void;
	}

	const DEFAULT_ALLOWLIST_TAGLINE = 'Sign in with your allowlisted Google account to continue.';
	const DEFAULT_PUBLIC_SIGNUP_TAGLINE = 'Sign in or register with your Google account to get started.';

	let {
		appName,
		tagline = DEFAULT_ALLOWLIST_TAGLINE,
		logoSrc = '/logo.svg',
		nextPath = '/',
		error = '',
		devLogin = false,
		turnstileSiteKey,
		publicSignup,
		passwordAuthEnabled,
		autoFetchAuthConfig = true,
		onDevSignedIn,
		onSignedIn
	}: Props = $props();

	const AUTH_ERROR_MESSAGES: Record<string, string> = {
		state_expired: 'Your sign-in session expired or was already completed. Please sign in again.',
		nonce_failed: 'Sign-in verification could not be confirmed. Please try signing in again.',
		cancelled: 'Google sign-in was cancelled. You can try again below.',
		denied: 'Access denied: this Google account is not allowlisted for this app.',
		verify_failed: 'Google authentication could not be verified. Please try signing in again.'
	};

	const PASSWORD_ERROR_MESSAGES: Record<string, string> = {
		invalid_credentials: 'Invalid email or password. Please check your details and try again.',
		turnstile_failed: 'Human verification failed. Please complete the check and try again.',
		rate_limited: 'Too many attempts. Please wait a minute and try again.',
		invalid_email: 'Please enter a valid email address.',
		invalid_password: 'Password must be between 10 and 128 characters.',
		missing_verification: 'Please enter the 6-digit verification code from your email.',
		invalid_or_expired_verification: 'That verification link or code is invalid or expired. Please request a new email.',
		verification_locked: 'Too many incorrect codes. Please request a new verification email.',
		account_inactive: 'This account is inactive. Please contact an administrator.',
		email_sender_not_configured: 'Email delivery is not configured on this server yet.',
		password_auth_disabled: 'Email and password sign-in is disabled for this app.'
	};

	function mapAllowlistedAuthError(code: string): string {
		const norm = code.trim().toLowerCase();
		return Object.prototype.hasOwnProperty.call(AUTH_ERROR_MESSAGES, norm)
			? AUTH_ERROR_MESSAGES[norm]
			: '';
	}

	function mapPasswordError(err: unknown, fallback: string): string {
		if (err instanceof ApiError) {
			const norm = err.message.trim().toLowerCase();
			if (Object.prototype.hasOwnProperty.call(PASSWORD_ERROR_MESSAGES, norm)) {
				return PASSWORD_ERROR_MESSAGES[norm];
			}
			return err.message || fallback;
		}
		return err instanceof Error ? err.message : fallback;
	}

	let busy = $state(false);
	let errorMsg = $state('');
	let statusMsg = $state('');
	let rawUrlAuthError = $state('');
	let urlAuthError = $state('');
	let fetchedSiteKey = $state('');
	let fetchedPublicSignup = $state(false);
	let fetchedPasswordAuth = $state(false);
	let turnstileToken = $state('');
	let turnstileError = $state('');
	let turnstileLoading = $state(false);
	let turnstileEl: HTMLDivElement | undefined = $state();
	let widgetId = $state<string | null>(null);

	// Opt-in Email + Password state
	let mode = $state<PasswordMode>('login');
	let email = $state('');
	let displayName = $state('');
	let password = $state('');
	let confirmPassword = $state('');
	let verifToken = $state('');
	let verifCode = $state('');

	$effect(() => {
		if (typeof window === 'undefined') return;
		const params = new URLSearchParams(window.location.search);
		const rawCode = (params.get('auth_error') || '').trim();
		rawUrlAuthError = rawCode;
		urlAuthError = mapAllowlistedAuthError(rawCode);

		const action = (params.get('auth_action') || '').trim().toLowerCase();
		if (action === 'verify' || action === 'reset') {
			mode = action;
			const linkToken = (params.get('token') || '').trim();
			const linkEmail = (params.get('email') || '').trim();
			if (linkToken) verifToken = linkToken;
			if (linkEmail) email = linkEmail;
		}
	});

	const effectiveSiteKey = $derived(
		turnstileSiteKey !== undefined ? turnstileSiteKey.trim() : fetchedSiteKey.trim()
	);
	const publicSignupEnabled = $derived(
		publicSignup !== undefined ? Boolean(publicSignup) : fetchedPublicSignup
	);
	const effectivePasswordAuth = $derived(
		passwordAuthEnabled !== undefined ? Boolean(passwordAuthEnabled) : fetchedPasswordAuth
	);
	const effectiveTagline = $derived(
		publicSignupEnabled && (!tagline || tagline === DEFAULT_ALLOWLIST_TAGLINE)
			? DEFAULT_PUBLIC_SIGNUP_TAGLINE
			: tagline
	);
	const buttonLabel = $derived(publicSignupEnabled ? 'Continue with Google' : 'Sign in with Google');
	const turnstileRequired = $derived(effectiveSiteKey.length > 0);
	const resolvedNextPath = $derived(resolveSignInNextPath(nextPath));
	const startHref = $derived(buildGoogleStartHref(resolvedNextPath));
	const propError = $derived.by(() => {
		const trimmed = error.trim();
		if (!trimmed) return '';
		const mapped = mapAllowlistedAuthError(trimmed);
		if (mapped) return mapped;
		// Never reflect untrusted raw ?auth_error= query text forwarded by a host layout.
		if (rawUrlAuthError && trimmed === rawUrlAuthError) return '';
		return trimmed;
	});
	const activeError = $derived(errorMsg || turnstileError || urlAuthError || propError);

	function getTurnstile(): TurnstileAPI | undefined {
		if (typeof window === 'undefined') return undefined;
		return (window as unknown as { turnstile?: TurnstileAPI }).turnstile;
	}

	function loadTurnstileScript(): Promise<TurnstileAPI> {
		const existing = getTurnstile();
		if (existing) return Promise.resolve(existing);

		return new Promise((resolve, reject) => {
			if (typeof document === 'undefined') {
				reject(new Error('Document unavailable'));
				return;
			}
			const scriptId = 'mwap-cf-turnstile-script';
			let script = document.getElementById(scriptId) as HTMLScriptElement | null;

			const finish = () => {
				const api = getTurnstile();
				if (api) resolve(api);
				else reject(new Error('Turnstile failed to initialize'));
			};

			if (script) {
				if (getTurnstile()) {
					finish();
					return;
				}
				script.addEventListener('load', finish, { once: true });
				script.addEventListener('error', () => reject(new Error('Turnstile script failed to load')), { once: true });
				return;
			}

			script = document.createElement('script');
			script.id = scriptId;
			script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit';
			script.async = true;
			script.defer = true;
			script.addEventListener('load', finish, { once: true });
			script.addEventListener('error', () => reject(new Error('Turnstile script failed to load')), { once: true });
			document.head.appendChild(script);
		});
	}

	function resetTurnstile() {
		turnstileToken = '';
		turnstileError = '';
		const api = getTurnstile();
		if (api && widgetId) {
			try {
				api.reset(widgetId);
			} catch {
				// Widget will re-render if needed.
			}
		}
	}

	function switchMode(nextMode: PasswordMode) {
		mode = nextMode;
		errorMsg = '';
		statusMsg = '';
		password = '';
		confirmPassword = '';
		if (nextMode !== 'verify' && nextMode !== 'reset') {
			verifToken = '';
			verifCode = '';
		}
	}

	function finishPasswordSignIn(user?: SessionUser, next?: string) {
		const target = resolveSignInNextPath(next || resolvedNextPath);
		if (onSignedIn) {
			onSignedIn(user, target);
			return;
		}
		if (typeof window !== 'undefined') {
			window.location.assign(target || '/');
		}
	}

	$effect(() => {
		if (
			(turnstileSiteKey !== undefined && publicSignup !== undefined && passwordAuthEnabled !== undefined) ||
			!autoFetchAuthConfig ||
			typeof window === 'undefined'
		) {
			return;
		}
		let cancelled = false;
		apiFetch<AuthConfigResponse>('/auth/config')
			.then((cfg) => {
				if (cancelled) return;
				if (turnstileSiteKey === undefined && cfg.turnstile_enabled && cfg.turnstile_site_key) {
					fetchedSiteKey = cfg.turnstile_site_key;
				}
				if (publicSignup === undefined && typeof cfg.public_signup_enabled === 'boolean') {
					fetchedPublicSignup = cfg.public_signup_enabled;
				}
				if (passwordAuthEnabled === undefined && typeof cfg.password_auth_enabled === 'boolean') {
					fetchedPasswordAuth = cfg.password_auth_enabled;
				}
			})
			.catch(() => {
				// Optional enhancement; silently skip when endpoint is unavailable.
			});
		return () => {
			cancelled = true;
		};
	});

	$effect(() => {
		const sitekey = effectiveSiteKey;
		const container = turnstileEl;
		const theme = themeStore.scheme === 'system' ? themeStore.systemResolved : themeStore.scheme;
		if (!sitekey || !container) {
			turnstileToken = '';
			turnstileError = '';
			return;
		}

		let cancelled = false;
		let mountedWidgetId: string | null = null;
		turnstileLoading = true;
		turnstileToken = '';
		turnstileError = '';

		loadTurnstileScript()
			.then((api) => {
				if (cancelled || !container) return;
				mountedWidgetId = api.render(container, {
					sitekey,
					theme,
					callback: (token: string) => {
						if (cancelled) return;
						turnstileToken = token;
						turnstileError = '';
					},
					'expired-callback': () => {
						if (cancelled) return;
						turnstileToken = '';
						turnstileError = 'Human verification expired. Please complete the check again.';
					},
					'error-callback': () => {
						if (cancelled) return;
						turnstileToken = '';
						turnstileError = 'Human verification encountered an error. Click retry to try again.';
					}
				});
				widgetId = mountedWidgetId;
			})
			.catch(() => {
				if (!cancelled) {
					turnstileError = 'Unable to load human verification widget. Check your connection and retry.';
				}
			})
			.finally(() => {
				if (!cancelled) {
					turnstileLoading = false;
				}
			});

		return () => {
			cancelled = true;
			if (mountedWidgetId) {
				try {
					getTurnstile()?.remove(mountedWidgetId);
				} catch {
					// Ignore cleanup errors on already-removed widgets.
				}
			}
			if (widgetId === mountedWidgetId) {
				widgetId = null;
			}
		};
	});

	async function handlePasswordLogin(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		busy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; user?: SessionUser; next?: string }>('/auth/password/login', {
				method: 'POST',
				body: JSON.stringify({
					email: email.trim(),
					password,
					turnstile_token: turnstileToken,
					next: resolvedNextPath
				})
			});
			finishPasswordSignIn(res.user, res.next);
		} catch (err) {
			errorMsg = mapPasswordError(err, 'Sign-in failed. Please try again.');
			resetTurnstile();
		} finally {
			busy = false;
		}
	}

	async function handlePasswordRegister(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		busy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; message?: string }>('/auth/password/register', {
				method: 'POST',
				body: JSON.stringify({
					email: email.trim(),
					display_name: displayName.trim(),
					turnstile_token: turnstileToken
				})
			});
			verifToken = '';
			verifCode = '';
			password = '';
			confirmPassword = '';
			mode = 'verify';
			statusMsg = res.message || 'Check your email for your verification link or 6-digit code.';
			resetTurnstile();
		} catch (err) {
			errorMsg = mapPasswordError(err, 'Unable to send verification email.');
			resetTurnstile();
		} finally {
			busy = false;
		}
	}

	async function handlePasswordVerify(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		const cleanCode = verifCode.replace(/\D/g, '');
		if (!verifToken.trim() && !/^\d{6}$/.test(cleanCode)) {
			errorMsg = 'Please enter the 6-digit verification code from your email.';
			return;
		}
		if (password.length < 10) {
			errorMsg = 'Password must be at least 10 characters.';
			return;
		}
		if (password !== confirmPassword) {
			errorMsg = 'Passwords do not match.';
			return;
		}
		busy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; user?: SessionUser; next?: string }>('/auth/password/verify', {
				method: 'POST',
				body: JSON.stringify({
					email: email.trim(),
					token: verifToken.trim(),
					code: verifToken.trim() ? '' : cleanCode,
					password,
					display_name: displayName.trim(),
					next: resolvedNextPath
				})
			});
			finishPasswordSignIn(res.user, res.next);
		} catch (err) {
			errorMsg = mapPasswordError(err, 'Could not verify your account.');
		} finally {
			busy = false;
		}
	}

	async function handlePasswordForgot(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		busy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; message?: string }>('/auth/password/forgot', {
				method: 'POST',
				body: JSON.stringify({
					email: email.trim(),
					turnstile_token: turnstileToken
				})
			});
			verifToken = '';
			verifCode = '';
			password = '';
			confirmPassword = '';
			mode = 'reset';
			statusMsg = res.message || 'Check your email for your reset link or 6-digit code.';
			resetTurnstile();
		} catch (err) {
			errorMsg = mapPasswordError(err, 'Unable to send password reset email.');
			resetTurnstile();
		} finally {
			busy = false;
		}
	}

	async function handlePasswordReset(event: SubmitEvent) {
		event.preventDefault();
		if (busy) return;
		const cleanCode = verifCode.replace(/\D/g, '');
		if (!verifToken.trim() && !/^\d{6}$/.test(cleanCode)) {
			errorMsg = 'Please enter the 6-digit verification code from your email.';
			return;
		}
		if (password.length < 10) {
			errorMsg = 'Password must be at least 10 characters.';
			return;
		}
		if (password !== confirmPassword) {
			errorMsg = 'Passwords do not match.';
			return;
		}
		busy = true;
		errorMsg = '';
		statusMsg = '';
		try {
			const res = await apiFetch<{ ok: boolean; user?: SessionUser; next?: string }>('/auth/password/reset', {
				method: 'POST',
				body: JSON.stringify({
					email: email.trim(),
					token: verifToken.trim(),
					code: verifToken.trim() ? '' : cleanCode,
					password,
					next: resolvedNextPath
				})
			});
			finishPasswordSignIn(res.user, res.next);
		} catch (err) {
			errorMsg = mapPasswordError(err, 'Could not reset your password.');
		} finally {
			busy = false;
		}
	}

	async function handleDevLogin() {
		busy = true;
		errorMsg = '';
		try {
			await apiFetch('/auth/dev/login', {
				method: 'POST',
				body: JSON.stringify({ email: 'dev@localhost', display_name: 'Local Developer', role: 'admin' })
			});
			onDevSignedIn?.();
		} catch (e) {
			errorMsg = e instanceof Error ? e.message : 'Dev sign-in failed';
		} finally {
			busy = false;
		}
	}

	const passwordSubmitBlocked = $derived((turnstileRequired && !turnstileToken) || busy);
</script>

<div class="signin-wrap">
	<section class="mwap-card signin-card" aria-labelledby="mwap-signin-title">
		<header class="signin-brand">
			{#if logoSrc}
				<img src={logoSrc} alt="" width="48" height="48" class="signin-logo" />
			{/if}
			<h1 id="mwap-signin-title" class="signin-title">{appName}</h1>
			{#if effectiveTagline}
				<p class="signin-tagline">{effectiveTagline}</p>
			{/if}
		</header>

		{#if statusMsg}
			<div class="signin-status" role="status">
				{statusMsg}
			</div>
		{/if}

		{#if activeError}
			<div class="signin-alert" role="alert">
				{activeError}
			</div>
		{/if}

		<div class="signin-actions">
			{#if turnstileRequired}
				<div class="turnstile-box">
					<div bind:this={turnstileEl} class="turnstile-widget" aria-label="Human verification"></div>
					{#if turnstileLoading}
						<p class="turnstile-status">Loading human verification…</p>
					{:else if turnstileError}
						<button type="button" class="mwap-btn turnstile-retry" onclick={resetTurnstile}>
							Retry verification
						</button>
					{/if}
				</div>

				<form method="POST" action="/auth/google/start" class="signin-form">
					<input type="hidden" name="next" value={resolvedNextPath} />
					<input type="hidden" name="cf-turnstile-response" value={turnstileToken} />

					<button
						type="submit"
						class="mwap-btn mwap-btn-primary signin-google"
						disabled={!turnstileToken || busy}
					>
						<span class="google-badge" aria-hidden="true">
							<svg width="18" height="18" viewBox="0 0 18 18" fill="none">
								<path fill="#4285F4" d="M17.64 9.205c0-.639-.057-1.252-.164-1.841H9v3.481h4.844a4.14 4.14 0 0 1-1.796 2.716v2.259h2.908c1.702-1.567 2.684-3.875 2.684-6.615Z" />
								<path fill="#34A853" d="M9 18c2.43 0 4.467-.806 5.956-2.18l-2.908-2.259c-.806.54-1.837.86-3.048.86-2.344 0-4.328-1.584-5.036-3.711H.957v2.332A8.997 8.997 0 0 0 9 18Z" />
								<path fill="#FBBC05" d="M3.964 10.71A5.41 5.41 0 0 1 3.682 9c0-.593.102-1.17.282-1.71V4.958H.957A8.996 8.996 0 0 0 0 9c0 1.452.348 2.827.957 4.042l3.007-2.332Z" />
								<path fill="#EA4335" d="M9 3.58c1.321 0 2.508.454 3.44 1.345l2.582-2.58C13.463.891 11.426 0 9 0A8.997 8.997 0 0 0 .957 4.958L3.964 7.29C4.672 5.163 6.656 3.58 9 3.58Z" />
							</svg>
						</span>
						<span>{buttonLabel}</span>
					</button>
				</form>
			{:else}
				<a href={startHref} class="mwap-btn mwap-btn-primary signin-google">
					<span class="google-badge" aria-hidden="true">
						<svg width="18" height="18" viewBox="0 0 18 18" fill="none">
							<path fill="#4285F4" d="M17.64 9.205c0-.639-.057-1.252-.164-1.841H9v3.481h4.844a4.14 4.14 0 0 1-1.796 2.716v2.259h2.908c1.702-1.567 2.684-3.875 2.684-6.615Z" />
							<path fill="#34A853" d="M9 18c2.43 0 4.467-.806 5.956-2.18l-2.908-2.259c-.806.54-1.837.86-3.048.86-2.344 0-4.328-1.584-5.036-3.711H.957v2.332A8.997 8.997 0 0 0 9 18Z" />
							<path fill="#FBBC05" d="M3.964 10.71A5.41 5.41 0 0 1 3.682 9c0-.593.102-1.17.282-1.71V4.958H.957A8.996 8.996 0 0 0 0 9c0 1.452.348 2.827.957 4.042l3.007-2.332Z" />
							<path fill="#EA4335" d="M9 3.58c1.321 0 2.508.454 3.44 1.345l2.582-2.58C13.463.891 11.426 0 9 0A8.997 8.997 0 0 0 .957 4.958L3.964 7.29C4.672 5.163 6.656 3.58 9 3.58Z" />
						</svg>
					</span>
					<span>{buttonLabel}</span>
				</a>
			{/if}

			{#if effectivePasswordAuth}
				<div class="signin-divider" role="separator" aria-label="or">
					<span>or</span>
				</div>

				{#if mode === 'login' || mode === 'register'}
					<div class="pw-tabs" role="tablist" aria-label="Email authentication mode">
						<button
							type="button"
							role="tab"
							class="mwap-btn pw-tab"
							class:mwap-btn-primary={mode === 'login'}
							aria-selected={mode === 'login'}
							onclick={() => switchMode('login')}
						>
							Sign In
						</button>
						<button
							type="button"
							role="tab"
							class="mwap-btn pw-tab"
							class:mwap-btn-primary={mode === 'register'}
							aria-selected={mode === 'register'}
							onclick={() => switchMode('register')}
						>
							Create Account
						</button>
					</div>
				{/if}

				{#if mode === 'login'}
					<form class="signin-form" onsubmit={handlePasswordLogin}>
						<div class="pw-field">
							<label for="mwap-pw-email">Email</label>
							<input
								id="mwap-pw-email"
								type="email"
								class="mwap-input"
								required
								autocomplete="email"
								bind:value={email}
							/>
						</div>
						<div class="pw-field">
							<label for="mwap-pw-password">Password</label>
							<input
								id="mwap-pw-password"
								type="password"
								class="mwap-input"
								required
								autocomplete="current-password"
								bind:value={password}
							/>
						</div>
						<button type="submit" class="mwap-btn mwap-btn-primary pw-submit" disabled={passwordSubmitBlocked}>
							{busy ? 'Signing in…' : 'Sign In'}
						</button>
						<button type="button" class="pw-link-btn" onclick={() => switchMode('forgot')}>
							Forgot password?
						</button>
					</form>
				{:else if mode === 'register'}
					<form class="signin-form" onsubmit={handlePasswordRegister}>
						<div class="pw-field">
							<label for="mwap-reg-name">Display Name (optional)</label>
							<input
								id="mwap-reg-name"
								type="text"
								class="mwap-input"
								maxlength="120"
								autocomplete="name"
								bind:value={displayName}
							/>
						</div>
						<div class="pw-field">
							<label for="mwap-reg-email">Email</label>
							<input
								id="mwap-reg-email"
								type="email"
								class="mwap-input"
								required
								autocomplete="email"
								bind:value={email}
							/>
						</div>
						<button type="submit" class="mwap-btn mwap-btn-primary pw-submit" disabled={passwordSubmitBlocked}>
							{busy ? 'Sending…' : 'Send Verification Email'}
						</button>
					</form>
				{:else if mode === 'verify'}
					<form class="signin-form" onsubmit={handlePasswordVerify}>
						{#if verifToken}
							<p class="pw-hint">
								Completing email verification{email ? ` for ${email}` : ''}. Choose a password below.
							</p>
						{:else}
							<div class="pw-field">
								<label for="mwap-ver-email">Email</label>
								<input
									id="mwap-ver-email"
									type="email"
									class="mwap-input"
									required
									autocomplete="email"
									bind:value={email}
								/>
							</div>
							<div class="pw-field">
								<label for="mwap-ver-code">6-Digit Verification Code</label>
								<input
									id="mwap-ver-code"
									type="text"
									class="mwap-input pw-code-input"
									inputmode="numeric"
									autocomplete="one-time-code"
									maxlength="12"
									placeholder="123456"
									required
									bind:value={verifCode}
								/>
							</div>
						{/if}
						<div class="pw-field">
							<label for="mwap-ver-pass">Create Password (10+ characters)</label>
							<input
								id="mwap-ver-pass"
								type="password"
								class="mwap-input"
								minlength="10"
								maxlength="128"
								autocomplete="new-password"
								required
								bind:value={password}
							/>
						</div>
						<div class="pw-field">
							<label for="mwap-ver-confirm">Confirm Password</label>
							<input
								id="mwap-ver-confirm"
								type="password"
								class="mwap-input"
								minlength="10"
								maxlength="128"
								autocomplete="new-password"
								required
								bind:value={confirmPassword}
							/>
						</div>
						<button type="submit" class="mwap-btn mwap-btn-primary pw-submit" disabled={busy}>
							{busy ? 'Creating account…' : 'Verify & Create Account'}
						</button>
						<button type="button" class="pw-link-btn" onclick={() => switchMode('login')}>
							Back to Sign In
						</button>
					</form>
				{:else if mode === 'forgot'}
					<form class="signin-form" onsubmit={handlePasswordForgot}>
						<p class="pw-hint">Enter your email address and we will send a password reset link and 6-digit code.</p>
						<div class="pw-field">
							<label for="mwap-forgot-email">Email</label>
							<input
								id="mwap-forgot-email"
								type="email"
								class="mwap-input"
								required
								autocomplete="email"
								bind:value={email}
							/>
						</div>
						<button type="submit" class="mwap-btn mwap-btn-primary pw-submit" disabled={passwordSubmitBlocked}>
							{busy ? 'Sending…' : 'Send Reset Email'}
						</button>
						<button type="button" class="pw-link-btn" onclick={() => switchMode('login')}>
							Back to Sign In
						</button>
					</form>
				{:else if mode === 'reset'}
					<form class="signin-form" onsubmit={handlePasswordReset}>
						{#if verifToken}
							<p class="pw-hint">
								Resetting password{email ? ` for ${email}` : ''}. Choose a new password below.
							</p>
						{:else}
							<div class="pw-field">
								<label for="mwap-reset-email">Email</label>
								<input
									id="mwap-reset-email"
									type="email"
									class="mwap-input"
									required
									autocomplete="email"
									bind:value={email}
								/>
							</div>
							<div class="pw-field">
								<label for="mwap-reset-code">6-Digit Reset Code</label>
								<input
									id="mwap-reset-code"
									type="text"
									class="mwap-input pw-code-input"
									inputmode="numeric"
									autocomplete="one-time-code"
									maxlength="12"
									placeholder="123456"
									required
									bind:value={verifCode}
								/>
							</div>
						{/if}
						<div class="pw-field">
							<label for="mwap-reset-pass">New Password (10+ characters)</label>
							<input
								id="mwap-reset-pass"
								type="password"
								class="mwap-input"
								minlength="10"
								maxlength="128"
								autocomplete="new-password"
								required
								bind:value={password}
							/>
						</div>
						<div class="pw-field">
							<label for="mwap-reset-confirm">Confirm Password</label>
							<input
								id="mwap-reset-confirm"
								type="password"
								class="mwap-input"
								minlength="10"
								maxlength="128"
								autocomplete="new-password"
								required
								bind:value={confirmPassword}
							/>
						</div>
						<button type="submit" class="mwap-btn mwap-btn-primary pw-submit" disabled={busy}>
							{busy ? 'Resetting password…' : 'Reset Password & Sign In'}
						</button>
						<button type="button" class="pw-link-btn" onclick={() => switchMode('login')}>
							Back to Sign In
						</button>
					</form>
				{/if}
			{/if}

			{#if publicSignupEnabled}
				<p class="signin-signup-note">New here? Signing in with Google automatically creates your account.</p>
			{/if}

			{#if devLogin}
				<button
					type="button"
					class="mwap-btn signin-dev"
					disabled={busy}
					onclick={handleDevLogin}
				>
					{busy ? 'Signing in…' : 'Local Dev Sign-In (localhost only)'}
				</button>
			{/if}
		</div>
	</section>
</div>

<style>
	.signin-wrap {
		min-height: 100dvh;
		display: grid;
		place-items: center;
		padding: var(--sp-4);
	}
	.signin-card {
		width: min(420px, 100%);
		padding: var(--sp-6);
		display: grid;
		gap: var(--sp-5);
		box-shadow: var(--shadow-md);
	}
	.signin-brand {
		display: grid;
		justify-items: center;
		text-align: center;
		gap: var(--sp-2);
	}
	.signin-logo {
		width: 48px;
		height: 48px;
		border-radius: var(--r-md);
		object-fit: contain;
	}
	.signin-title {
		margin: 0;
		font-size: var(--text-xl);
		line-height: var(--leading-tight);
	}
	.signin-tagline {
		margin: 0;
		color: var(--text-muted);
		font-size: var(--text-sm);
	}
	.signin-alert {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--danger-bg);
		color: var(--danger);
		border: 1px solid var(--danger);
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.signin-status {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--ok-bg);
		color: var(--ok);
		border: 1px solid var(--ok);
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.signin-actions,
	.signin-form {
		display: grid;
		gap: var(--sp-3);
	}
	.turnstile-box {
		display: grid;
		justify-items: center;
		gap: var(--sp-2);
	}
	.turnstile-widget {
		min-height: 65px;
		display: flex;
		align-items: center;
		justify-content: center;
	}
	.turnstile-status {
		margin: 0;
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.turnstile-retry {
		font-size: var(--text-xs);
	}
	.signin-google {
		box-sizing: border-box;
		width: 100%;
		text-decoration: none;
	}
	.google-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		border-radius: var(--r-sm);
		background: #ffffff;
		flex-shrink: 0;
	}
	.signin-divider {
		display: flex;
		align-items: center;
		gap: var(--sp-3);
		color: var(--text-muted);
		font-size: var(--text-xs);
		text-transform: uppercase;
		letter-spacing: 0.06em;
	}
	.signin-divider::before,
	.signin-divider::after {
		content: '';
		flex: 1;
		height: 1px;
		background: var(--border-subtle);
	}
	.pw-tabs {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--sp-2);
	}
	.pw-tab {
		font-size: var(--text-sm);
		padding-inline: var(--sp-2);
	}
	.pw-field {
		display: grid;
		gap: var(--sp-1);
	}
	.pw-field label {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.pw-code-input {
		letter-spacing: 0.25em;
		font-family: var(--font-mono);
		text-align: center;
	}
	.pw-hint {
		margin: 0;
		font-size: var(--text-sm);
		color: var(--text-muted);
	}
	.pw-submit {
		width: 100%;
	}
	.pw-link-btn {
		min-height: var(--touch);
		border: 0;
		background: transparent;
		color: var(--accent);
		font-size: var(--text-sm);
		font-weight: 600;
		text-decoration: underline;
		text-underline-offset: 2px;
		cursor: pointer;
	}
	.signin-dev {
		box-sizing: border-box;
		width: 100%;
	}
	.signin-signup-note {
		margin: 0;
		text-align: center;
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
</style>
