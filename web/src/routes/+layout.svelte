<script lang="ts">
	import '../app.css';
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { goto } from '$app/navigation';
	import { apiFetch, shiftMonth, type AuthMeResponse } from '$lib/api';
	import { appState } from '$lib/state.svelte';
	import GeminiDock from '$lib/components/GeminiDock.svelte';

	let { children } = $props();
	let moreOpen = $state(false);
	let signingOut = $state(false);

	interface NavItem {
		href: string;
		label: string;
		shortLabel: string;
		icon: string;
	}

	const navItems: NavItem[] = [
		{ href: '/', label: 'Overview', shortLabel: 'Overview', icon: 'home' },
		{ href: '/bills', label: 'Monthly Bills', shortLabel: 'Bills', icon: 'calendar' },
		{ href: '/transactions', label: 'Ledger', shortLabel: 'Ledger', icon: 'list' },
		{ href: '/receipts', label: 'Receipts', shortLabel: 'Receipts', icon: 'receipt' },
		{ href: '/accounts', label: 'Accounts', shortLabel: 'Accounts', icon: 'bank' },
		{ href: '/scenarios', label: 'Scenarios', shortLabel: 'Scenarios', icon: 'sliders' },
		{ href: '/assistant', label: 'Gemini Coach', shortLabel: 'Gemini', icon: 'spark' },
		{ href: '/settings', label: 'Settings', shortLabel: 'Settings', icon: 'cog' }
	];

	const primaryMobileHrefs = ['/', '/bills', '/transactions', '/receipts', '/assistant'];
	const secondaryMobileItems = navItems.filter((item) => !primaryMobileHrefs.includes(item.href));

	let isLoginPage = $derived($page.url.pathname.startsWith('/login'));
	let isAssistantPage = $derived($page.url.pathname.startsWith('/assistant'));
	let showGeminiDock = $derived(!isLoginPage && !isAssistantPage);
	let currentTitle = $derived.by(() => {
		const path = $page.url.pathname;
		const hit = navItems.find((n) => (n.href === '/' ? path === '/' : path.startsWith(n.href)));
		return hit?.label ?? 'Household Budget';
	});

	function toggleGemini() {
		if (typeof window !== 'undefined' && window.innerWidth <= 1180) {
			appState.geminiMobileOpen = !appState.geminiMobileOpen;
		} else {
			appState.geminiDockOpen = !appState.geminiDockOpen;
		}
	}

	function isActive(href: string): boolean {
		const path = $page.url.pathname;
		return href === '/' ? path === '/' : path.startsWith(href);
	}

	async function loadAuth() {
		try {
			const data = await apiFetch<AuthMeResponse>('/api/auth/me', { skipAuthRedirect: true });
			appState.user = data.authenticated ? data.user : null;
			appState.devLoginEnabled = Boolean(data.dev_login_enabled);
			appState.googleConfigured = data.google_configured ?? true;
			appState.publicOrigin = data.public_origin ?? '';
		} catch {
			appState.user = null;
		} finally {
			appState.authChecked = true;
		}

		if (!appState.user && !window.location.pathname.startsWith('/login')) {
			const next = encodeURIComponent(window.location.pathname + window.location.search);
			await goto(`/login?next=${next}`, { replaceState: true });
		}
	}

	async function handleLogout() {
		signingOut = true;
		moreOpen = false;
		try {
			await apiFetch('/api/auth/logout', { method: 'POST', skipAuthRedirect: true });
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
		<img src="/icons/icon.svg" alt="" width="48" height="48" />
		<p class="muted">Loading Household Budget…</p>
	</div>
{:else if appState.user}
	<div class="app-shell">
		<aside class="sidebar" aria-label="Primary Navigation">
			<div class="brand">
				<img class="brand-mark" src="/icons/icon.svg" alt="Household Budget" />
				<div>
					<div class="brand-title">Household Budget</div>
					<div class="brand-sub">Private Finance PWA</div>
				</div>
			</div>

			<nav class="nav-list">
				{#each navItems as item (item.href)}
					<a class="nav-link" class:active={isActive(item.href)} href={item.href}>
						{#if item.icon === 'home'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z" /></svg>
						{:else if item.icon === 'calendar'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2" /><path d="M16 2v4M8 2v4M3 10h18M9 16l2 2 4-4" /></svg>
						{:else if item.icon === 'list'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" /></svg>
						{:else if item.icon === 'receipt'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 3h14v18l-3-2-2 2-2-2-2 2-2-2-3 2V3z" /><path d="M9 8h6M9 12h6M9 16h4" /></svg>
						{:else if item.icon === 'bank'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10h18M5 10v8M9 10v8M15 10v8M19 10v8M2 18h20M12 3 2 8h20z" /></svg>
						{:else if item.icon === 'sliders'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6" /></svg>
						{:else if item.icon === 'spark'}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l2.2 5.8L20 11l-5.8 2.2L12 19l-2.2-5.8L4 11l5.8-2.2z" /></svg>
						{:else}
							<svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3" /><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33h.08a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51h.08a1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82v.08a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" /></svg>
						{/if}
						<span>{item.label}</span>
					</a>
				{/each}
			</nav>

			<div class="sidebar-footer">
				<div class="user-chip">
					<div class="user-avatar">{userInitials()}</div>
					<div class="user-meta">
						<div class="user-name">{appState.user.display_name || appState.user.email}</div>
						<div class="user-email">{appState.user.email}</div>
					</div>
				</div>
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

		<div class="main-wrap" class:with-gemini-dock={showGeminiDock && appState.geminiDockOpen}>
			<header class="topbar">
				<div class="topbar-left">
					<h1 class="topbar-title">{currentTitle}</h1>
				</div>
				<div class="topbar-actions">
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
					<a class="btn btn-primary btn-sm" href="/receipts?capture=1">+ Receipt</a>
					{#if showGeminiDock}
						<button
							type="button"
							class="btn btn-sm"
							class:btn-gemini-active={appState.geminiDockOpen}
							title="Toggle Gemini Coach side panel"
							onclick={toggleGemini}
						>
							✦ Gemini
						</button>
					{/if}
				</div>
			</header>

			<main class="content">
				{@render children()}
			</main>
		</div>

		{#if showGeminiDock}
			<GeminiDock />
		{/if}

		<nav class="bottom-nav" aria-label="Mobile Navigation">
			{#each navItems.filter((i) => primaryMobileHrefs.includes(i.href)) as item (item.href)}
				<a class="bottom-nav-item" class:active={isActive(item.href)} href={item.href}>
					{#if item.icon === 'home'}
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 10.5 12 3l9 7.5V20a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z" /></svg>
					{:else if item.icon === 'calendar'}
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="18" rx="2" /><path d="M16 2v4M8 2v4M3 10h18M9 16l2 2 4-4" /></svg>
					{:else if item.icon === 'list'}
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" /></svg>
					{:else if item.icon === 'receipt'}
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 3h14v18l-3-2-2 2-2-2-2 2-2-2-3 2V3z" /><path d="M9 8h6M9 12h6" /></svg>
					{:else}
						<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l2.2 5.8L20 11l-5.8 2.2L12 19l-2.2-5.8L4 11l5.8-2.2z" /></svg>
					{/if}
					<span>{item.shortLabel}</span>
				</a>
			{/each}
			<button
				type="button"
				class="bottom-nav-item"
				class:active={moreOpen || secondaryMobileItems.some((s) => isActive(s.href))}
				onclick={() => (moreOpen = !moreOpen)}
			>
				<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="5" cy="12" r="1.5" /><circle cx="12" cy="12" r="1.5" /><circle cx="19" cy="12" r="1.5" /></svg>
				<span>More</span>
			</button>
		</nav>

		{#if moreOpen}
			<div
				class="mobile-more-sheet"
				role="dialog"
				aria-modal="true"
				tabindex="-1"
				onclick={(e) => {
					if (e.target === e.currentTarget) moreOpen = false;
				}}
				onkeydown={(e) => {
					if (e.key === 'Escape') moreOpen = false;
				}}
			>
				<div class="mobile-more-panel">
					<div class="row-between" style="margin-bottom: 6px;">
						<strong>More Sections</strong>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => (moreOpen = false)}>Close</button>
					</div>
					{#each secondaryMobileItems as item (item.href)}
						<a
							class="nav-link"
							class:active={isActive(item.href)}
							href={item.href}
							onclick={() => (moreOpen = false)}
						>
							<span>{item.label}</span>
						</a>
					{/each}
					<div class="row-between" style="padding-top: 10px; border-top: 1px solid var(--border);">
						<div class="muted" style="font-size: 12.5px;">{appState.user.email}</div>
						<button type="button" class="btn btn-danger btn-sm" onclick={handleLogout}>Sign Out</button>
					</div>
				</div>
			</div>
		{/if}
	</div>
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
