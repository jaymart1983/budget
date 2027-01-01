<script lang="ts">
	import '../app.css';
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { ProfileMenu, PwaInstallBanner } from '@mwap/ui';
	import {
		apiFetch,
		ApiError,
		shiftMonth,
		type AuthMeResponse,
		type HouseholdResponse,
		type PendingHouseholdInvite
	} from '$lib/api';
	import { appState, THEMES, type ThemeId } from '$lib/state.svelte';
	import ThemePicker from '$lib/components/ThemePicker.svelte';
	import DocumentIntakeModal from '$lib/components/DocumentIntakeModal.svelte';

	let { children } = $props();
	let mobileDrawerOpen = $state(false);
	let signingOut = $state(false);
	let pendingInvites = $state<PendingHouseholdInvite[]>([]);
	let busyInviteId = $state<number | null>(null);

	interface NavItem {
		href: string;
		label: string;
		shortLabel: string;
		icon: string;
		matchPrefixes?: string[];
	}

	const navItems: NavItem[] = [
		{ href: '/', label: 'Dashboards', shortLabel: 'Dashboard', icon: 'home' },
		{
			href: '/budget',
			label: 'Budget',
			shortLabel: 'Budget',
			icon: 'calendar',
			matchPrefixes: ['/budget', '/bills']
		},
		{
			href: '/ledger',
			label: 'Ledger',
			shortLabel: 'Ledger',
			icon: 'list',
			matchPrefixes: ['/ledger', '/transactions', '/receipts']
		},
		{
			href: '/accounts',
			label: 'Accounts',
			shortLabel: 'Accounts',
			icon: 'accounts',
			matchPrefixes: ['/accounts']
		},
		{
			href: '/taxes',
			label: 'Taxes',
			shortLabel: 'Taxes',
			icon: 'tax',
			matchPrefixes: ['/taxes']
		},
		{
			href: '/income-taxes',
			label: 'Income & W-4',
			shortLabel: 'Income',
			icon: 'tax',
			matchPrefixes: ['/income-taxes']
		},
		{
			href: '/net-worth',
			label: 'Assets & Debts',
			shortLabel: 'Net Worth',
			icon: 'bank',
			matchPrefixes: ['/net-worth', '/scenarios']
		},
		{
			href: '/retirement',
			label: 'Retirement & Goals',
			shortLabel: 'Retirement',
			icon: 'trend',
			matchPrefixes: ['/retirement']
		},
		{
			href: '/import',
			label: 'Import',
			shortLabel: 'Import',
			icon: 'upload',
			matchPrefixes: ['/import']
		},
		{ href: '/settings', label: 'Settings', shortLabel: 'Settings', icon: 'cog' }
	];

	let isLoginPage = $derived($page.url.pathname.startsWith('/login'));
	let currentTitle = $derived.by(() => {
		const path = $page.url.pathname;
		const hit = navItems.find((n) => isActiveItem(n, path));
		return hit?.label ?? 'Household Budget';
	});
	let showMonthPicker = $derived.by(() => {
		const path = $page.url.pathname;
		return path === '/' || path.startsWith('/budget') || path.startsWith('/ledger') || path.startsWith('/transactions');
	});

	function isActiveItem(item: NavItem, path = $page.url.pathname): boolean {
		if (item.href === '/') return path === '/';
		if (item.matchPrefixes) {
			return item.matchPrefixes.some((p) => path.startsWith(p));
		}
		return path.startsWith(item.href);
	}

	async function loadAuth() {
		try {
			const data = await apiFetch<AuthMeResponse>('/api/me', { skipAuthRedirect: true });
			appState.user = data.authenticated ? (data.user ?? null) : null;
			appState.devLoginEnabled = Boolean(data.dev_login);
			appState.turnstileEnabled = Boolean(data.turnstile_enabled);
			appState.turnstileSiteKey = data.turnstile_site_key ?? '';
			appState.ssoEnabled = Boolean(data.sso_enabled);
			appState.version = (data.version || data.platform_version || '').trim();
			if (data.profile_fields) {
				appState.profileFields = data.profile_fields;
			}
			appState.googleConfigured = true;
		} catch {
			appState.user = null;
		} finally {
			appState.authChecked = true;
		}

		if (!appState.user && !window.location.pathname.startsWith('/login')) {
			const curParams = new URLSearchParams(window.location.search);
			const authError = (curParams.get('auth_error') ?? '').trim();
			const loginParams = new URLSearchParams();
			if (authError) {
				loginParams.set('auth_error', authError);
				curParams.delete('auth_error');
			}
			const remainingSearch = curParams.toString();
			const nextTarget =
				window.location.pathname + (remainingSearch ? `?${remainingSearch}` : '');
			if (nextTarget && nextTarget !== '/') {
				loginParams.set('next', nextTarget);
			}
			const qs = loginParams.toString();
			await goto(qs ? `/login?${qs}` : '/login', { replaceState: true });
			return;
		}

		if (appState.user) {
			// Load saved theme preference from server if local storage wasn't explicitly set
			try {
				const pref = await apiFetch<{ preferences?: { default_theme?: string } }>(
					'/api/settings/preferences',
					{ skipAuthRedirect: true }
				);
				const serverTheme = pref?.preferences?.default_theme as ThemeId | undefined;
				if (
					serverTheme &&
					!window.localStorage.getItem('budget_theme') &&
					THEMES.some((t) => t.id === serverTheme)
				) {
					appState.applyTheme(serverTheme);
				}
			} catch {
				// Ignore optional preference fetch error
			}

			// Load pending household invites for immediate Accept / Decline banner
			try {
				const hh = await apiFetch<HouseholdResponse>('/api/household', {
					skipAuthRedirect: true
				});
				pendingInvites = Array.isArray(hh?.pending_invites) ? hh.pending_invites : [];
			} catch {
				// Ignore optional household fetch error
			}

			// Mobile PWA default: land straight on Budget -> This Month on first visit to /
			const isMobile = window.innerWidth <= 860;
			const alreadyRouted = window.sessionStorage.getItem('budget_mobile_landed') === '1';
			if (isMobile && !alreadyRouted && window.location.pathname === '/') {
				window.sessionStorage.setItem('budget_mobile_landed', '1');
				await goto('/budget', { replaceState: true });
			}
		}
	}

	async function handleInviteAction(inv: PendingHouseholdInvite, action: 'accept' | 'decline') {
		busyInviteId = inv.id;
		try {
			await apiFetch(`/api/household/invites/${inv.id}/${action}`, { method: 'POST' });
			pendingInvites = pendingInvites.filter((p) => p.id !== inv.id);
			appState.notify(
				action === 'accept'
					? `Joined "${inv.household_name}" household!`
					: `Declined invite to "${inv.household_name}"`
			);
			appState.bumpDataVersion();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : `Failed to ${action} household invite`,
				'err'
			);
		} finally {
			busyInviteId = null;
		}
	}

	async function handleLogout() {
		signingOut = true;
		mobileDrawerOpen = false;
		try {
			await apiFetch('/auth/logout', { method: 'POST', skipAuthRedirect: true });
		} catch {
			// Ignore logout error and redirect to login
		} finally {
			appState.user = null;
			signingOut = false;
			await goto('/login', { replaceState: true });
		}
	}

	function userInitials(): string {
		const src = appState.user?.display_name || appState.user?.email || 'U';
		const parts = src.trim().split(/\s+/);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

	onMount(() => {
		appState.initTheme();
		void loadAuth();
		if ('serviceWorker' in navigator) {
			navigator.serviceWorker.register('/sw.js').catch(() => undefined);
		}
	});
</script>

{#if isLoginPage}
	{@render children()}
{:else if !appState.authChecked}
	<div class="auth-splash">
		<img src="/logo.svg" alt="" width="48" height="48" />
		<p class="muted">Loading Household Budget…</p>
	</div>
{:else if appState.user}
	<div class="app-shell">
		<aside class="sidebar" aria-label="Primary Navigation">
			<div class="brand">
				<img class="brand-mark" src="/logo.svg" alt="Household Budget" />
				<div>
					<div class="brand-title">Household Budget</div>
					<div class="brand-sub">V2 Zero-Based Finance</div>
				</div>
			</div>

			<nav class="nav-list">
				{#each navItems as item (item.href)}
					<a class="nav-link" class:active={isActiveItem(item)} href={item.href}>
						{#if item.icon === 'home'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z" /></svg>
						{:else if item.icon === 'calendar'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2" /><path d="M16 2v4M8 2v4M3 10h18M9 16l2 2 4-4" /></svg>
						{:else if item.icon === 'list'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" /></svg>
						{:else if item.icon === 'accounts'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="5" width="20" height="14" rx="2" /><path d="M2 10h20M6 15h4" /></svg>
						{:else if item.icon === 'tax'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" /><path d="M14 2v6h6M9 15h6M9 11h3" /></svg>
						{:else if item.icon === 'bank'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10h18M5 10v8M9 10v8M15 10v8M19 10v8M2 18h20M12 3 2 8h20z" /></svg>
						{:else if item.icon === 'trend'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 17l6-6 4 4 8-8" /><path d="M14 7h7v7" /></svg>
						{:else if item.icon === 'upload'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" /><polyline points="17 8 12 3 7 8" /><line x1="12" y1="3" x2="12" y2="15" /></svg>
						{:else}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.08a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" /></svg>
						{/if}
						<span>{item.label}</span>
					</a>
				{/each}
			</nav>

			<div class="sidebar-footer">
				<a class="user-chip" href="/settings#profile" style="text-decoration: none; color: inherit;">
					<div class="user-avatar">
						{#if appState.user.avatar_url}
							<img
								src={appState.user.avatar_url}
								alt=""
								width="32"
								height="32"
								referrerpolicy="no-referrer"
								style="width: 100%; height: 100%; border-radius: 999px; object-fit: cover;"
							/>
						{:else}
							{userInitials()}
						{/if}
					</div>
					<div class="user-meta">
						<div class="user-name">{appState.user.display_name || appState.user.email}</div>
						<div class="user-email">{appState.user.email}</div>
					</div>
				</a>
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					title="Sign out"
					disabled={signingOut}
					onclick={handleLogout}
				>
					Out
				</button>
			</div>
		</aside>

		<div class="main-wrap">
			<header class="topbar">
				<div class="topbar-left">
					<button
						type="button"
						class="mobile-menu-btn"
						aria-label="Open navigation menu"
						aria-expanded={mobileDrawerOpen}
						onclick={() => (mobileDrawerOpen = !mobileDrawerOpen)}
					>
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<line x1="3" y1="6" x2="21" y2="6" />
							<line x1="3" y1="12" x2="21" y2="12" />
							<line x1="3" y1="18" x2="21" y2="18" />
						</svg>
					</button>
					<h1 class="topbar-title">{currentTitle}</h1>
				</div>
				<div class="topbar-actions">
					<span class="topbar-theme-wrap">
						<ThemePicker compact={true} />
					</span>
					<a class="btn btn-primary btn-sm topbar-scan-btn" href="/import">
						+ Import
					</a>
					<div class="topbar-profile-pin">
						<ProfileMenu
							user={appState.user}
							profileHref="/settings#profile"
							accountHref="/settings#account"
							notificationsHref="/settings#notifications"
							version={appState.version || undefined}
							onLogout={handleLogout}
						/>
					</div>
				</div>
			</header>

			<PwaInstallBanner appName="Finance" logoSrc="/icon-192.png" />

			{#if pendingInvites.length > 0}
				<div class="hh-invite-strip">
					{#each pendingInvites as inv (inv.id)}
						<div class="hh-invite-banner">
							<span>
								<strong>Pending Household Invite:</strong>
								{inv.invited_by_name} invited you to join <strong>{inv.household_name}</strong>
							</span>
							<div class="row" style="gap: 8px;">
								<button
									type="button"
									class="btn btn-primary btn-xs"
									disabled={busyInviteId === inv.id}
									onclick={() => handleInviteAction(inv, 'accept')}
								>
									Accept
								</button>
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									disabled={busyInviteId === inv.id}
									onclick={() => handleInviteAction(inv, 'decline')}
								>
									Decline
								</button>
							</div>
						</div>
					{/each}
				</div>
			{/if}

			<main class="content">
				{#if showMonthPicker}
					<div class="page-month-bar">
						<div class="month-picker" aria-label="Budget Month Selector">
							<button
								type="button"
								title="Previous month"
								onclick={() => (appState.month = shiftMonth(appState.month, -1))}
							>
								‹
							</button>
							<input
								type="month"
								aria-label="Select month"
								bind:value={appState.month}
							/>
							<button
								type="button"
								title="Next month"
								onclick={() => (appState.month = shiftMonth(appState.month, 1))}
							>
								›
							</button>
						</div>
					</div>
				{/if}
				{@render children()}
			</main>
		</div>

		{#if mobileDrawerOpen}
			<div
				class="mobile-drawer-backdrop"
				role="dialog"
				aria-modal="true"
				aria-label="Navigation Menu"
				tabindex="-1"
				onclick={(e) => {
					if (e.target === e.currentTarget) mobileDrawerOpen = false;
				}}
				onkeydown={(e) => {
					if (e.key === 'Escape') mobileDrawerOpen = false;
				}}
			>
				<aside class="mobile-drawer">
					<div class="mobile-drawer-header">
						<div class="brand" style="padding: 0;">
							<img class="brand-mark" src="/logo.svg" alt="Household Budget" />
							<div>
								<div class="brand-title">Household Budget</div>
								<div class="brand-sub">V2 Zero-Based Finance</div>
							</div>
						</div>
						<button
							type="button"
							class="btn btn-ghost btn-xs mobile-drawer-close"
							aria-label="Close navigation menu"
							onclick={() => (mobileDrawerOpen = false)}
						>
							✕
						</button>
					</div>

					<nav class="nav-list mobile-drawer-nav" aria-label="Mobile Navigation">
						{#each navItems as item (item.href)}
							<a
								class="nav-link"
								class:active={isActiveItem(item)}
								href={item.href}
								onclick={() => (mobileDrawerOpen = false)}
							>
								{#if item.icon === 'home'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z" /></svg>
								{:else if item.icon === 'calendar'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2" /><path d="M16 2v4M8 2v4M3 10h18M9 16l2 2 4-4" /></svg>
								{:else if item.icon === 'list'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" /></svg>
								{:else if item.icon === 'accounts'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="5" width="20" height="14" rx="2" /><path d="M2 10h20M6 15h4" /></svg>
								{:else if item.icon === 'tax'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" /><path d="M14 2v6h6M9 15h6M9 11h3" /></svg>
								{:else if item.icon === 'bank'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10h18M5 10v8M9 10v8M15 10v8M19 10v8M2 18h20M12 3 2 8h20z" /></svg>
								{:else if item.icon === 'trend'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 17l6-6 4 4 8-8" /><path d="M14 7h7v7" /></svg>
								{:else if item.icon === 'upload'}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4" /><polyline points="17 8 12 3 7 8" /><line x1="12" y1="3" x2="12" y2="15" /></svg>
								{:else}
									<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l-.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.08a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" /></svg>
								{/if}
								<span>{item.label}</span>
							</a>
						{/each}
					</nav>

					<div class="mobile-drawer-footer">
						<div class="row-between" style="padding: 8px 0; border-top: 1px solid var(--border);">
							<span class="muted" style="font-size: 13px;">Theme</span>
							<div class="row" style="gap: 6px;">
								{#each THEMES as t (t.id)}
									<button
										type="button"
										class="btn btn-xs"
										class:btn-primary={appState.theme === t.id}
										onclick={() => appState.applyTheme(t.id)}
									>
										{t.name.split(' ')[0]}
									</button>
								{/each}
							</div>
						</div>
						<div class="row-between" style="padding-top: 10px; border-top: 1px solid var(--border);">
							<div class="muted" style="font-size: 12px; overflow: hidden; text-overflow: ellipsis;">
								{appState.user.email}
							</div>
							<button type="button" class="btn btn-danger btn-sm" onclick={handleLogout}>Sign Out</button>
						</div>
					</div>
				</aside>
			</div>
		{/if}
	</div>

	<DocumentIntakeModal />
{/if}

{#if appState.toasts.length > 0}
	<div class="toast-stack" aria-live="polite">
		{#each appState.toasts as toast (toast.id)}
			<div class="toast" class:ok={toast.kind === 'ok'} class:err={toast.kind === 'err'}>
				<span>{toast.message}</span>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => appState.dismissToast(toast.id)}>×</button>
			</div>
		{/each}
	</div>
{/if}

<style>
	.auth-splash {
		min-height: 100dvh;
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 12px;
	}
</style>
