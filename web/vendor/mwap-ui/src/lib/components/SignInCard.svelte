<script lang="ts">
	import { apiFetch, buildGoogleStartHref, resolveSignInNextPath, type AuthConfigResponse } from '../api.js';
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

	interface Props {
		appName: string;
		tagline?: string;
		logoSrc?: string;
		nextPath?: string;
		error?: string;
		devLogin?: boolean;
		turnstileSiteKey?: string;
		autoFetchAuthConfig?: boolean;
		onDevSignedIn?: () => void;
	}

	let {
		appName,
		tagline = 'Sign in with your allowlisted Google account to continue.',
		logoSrc = '/logo.svg',
		nextPath = '/',
		error = '',
		devLogin = false,
		turnstileSiteKey,
		autoFetchAuthConfig = true,
		onDevSignedIn
	}: Props = $props();

	const AUTH_ERROR_MESSAGES: Record<string, string> = {
		state_expired: 'Your sign-in session expired or was already completed. Please sign in again.',
		nonce_failed: 'Sign-in verification could not be confirmed. Please try signing in again.',
		cancelled: 'Google sign-in was cancelled. You can try again below.',
		denied: 'Access denied: this Google account is not allowlisted for this app.',
		verify_failed: 'Google authentication could not be verified. Please try signing in again.'
	};

	function mapAllowlistedAuthError(code: string): string {
		const norm = code.trim().toLowerCase();
		return Object.prototype.hasOwnProperty.call(AUTH_ERROR_MESSAGES, norm)
			? AUTH_ERROR_MESSAGES[norm]
			: '';
	}

	let busy = $state(false);
	let errorMsg = $state('');
	let rawUrlAuthError = $state('');
	let urlAuthError = $state('');
	let fetchedSiteKey = $state('');
	let turnstileToken = $state('');
	let turnstileError = $state('');
	let turnstileLoading = $state(false);
	let turnstileEl: HTMLDivElement | undefined = $state();
	let widgetId = $state<string | null>(null);

	$effect(() => {
		if (typeof window === 'undefined') return;
		const rawCode = (new URLSearchParams(window.location.search).get('auth_error') || '').trim();
		rawUrlAuthError = rawCode;
		urlAuthError = mapAllowlistedAuthError(rawCode);
	});

	const effectiveSiteKey = $derived(
		turnstileSiteKey !== undefined ? turnstileSiteKey.trim() : fetchedSiteKey.trim()
	);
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

	$effect(() => {
		if (turnstileSiteKey !== undefined || !autoFetchAuthConfig || typeof window === 'undefined') {
			return;
		}
		let cancelled = false;
		apiFetch<AuthConfigResponse>('/auth/config')
			.then((cfg) => {
				if (!cancelled && cfg.turnstile_enabled && cfg.turnstile_site_key) {
					fetchedSiteKey = cfg.turnstile_site_key;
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
</script>

<div class="signin-wrap">
	<section class="mwap-card signin-card" aria-labelledby="mwap-signin-title">
		<header class="signin-brand">
			{#if logoSrc}
				<img src={logoSrc} alt="" width="48" height="48" class="signin-logo" />
			{/if}
			<h1 id="mwap-signin-title" class="signin-title">{appName}</h1>
			{#if tagline}
				<p class="signin-tagline">{tagline}</p>
			{/if}
		</header>

		{#if activeError}
			<div class="signin-alert" role="alert">
				{activeError}
			</div>
		{/if}

		<div class="signin-actions">
			{#if turnstileRequired}
				<form method="POST" action="/auth/google/start" class="signin-form">
					<input type="hidden" name="next" value={resolvedNextPath} />
					<input type="hidden" name="cf-turnstile-response" value={turnstileToken} />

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
						<span>Sign in with Google</span>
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
					<span>Sign in with Google</span>
				</a>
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
	.signin-dev {
		box-sizing: border-box;
		width: 100%;
	}
</style>
