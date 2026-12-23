<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { SessionUser, SSOApp } from '../api.js';
	import { themeStore, type SchemePref } from '../theme.svelte.js';
	import AppSwitcher from './AppSwitcher.svelte';

	export interface NavItem {
		href: string;
		label: string;
		badge?: number;
	}

	interface Props {
		appName: string;
		logoSrc?: string;
		currentPath: string;
		navItems: NavItem[];
		user?: SessionUser | null;
		ssoApps?: SSOApp[];
		apps?: SSOApp[];
		currentSlug?: string;
		settingsHref?: string;
		showThemeToggle?: boolean;
		headerActions?: Snippet;
		onLogout?: () => void;
		children: Snippet;
	}

	let {
		appName,
		logoSrc = '/logo.svg',
		currentPath,
		navItems,
		user = null,
		ssoApps,
		apps,
		currentSlug = '',
		settingsHref = '/settings',
		showThemeToggle = true,
		headerActions,
		onLogout,
		children
	}: Props = $props();

	const federatedApps = $derived(ssoApps ?? apps ?? []);

	function isActive(href: string): boolean {
		if (href === '/') return currentPath === '/';
		return currentPath === href || currentPath.startsWith(href + '/');
	}

	function cycleScheme() {
		const order: SchemePref[] = ['system', 'light', 'dark'];
		const next = order[(order.indexOf(themeStore.scheme) + 1) % order.length];
		themeStore.setScheme(next);
	}

	function userInitials(u: SessionUser): string {
		const src = (u.display_name || u.email || '?').trim();
		const parts = src.split(/\s+/).filter(Boolean);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

	const schemeLabel = $derived(
		themeStore.scheme === 'system'
			? `Theme: Auto (${themeStore.systemResolved})`
			: themeStore.scheme === 'dark'
				? 'Theme: Dark'
				: 'Theme: Light'
	);

	const hasSettingsInNav = $derived(navItems.some((i) => i.href === settingsHref));
</script>

<a class="mwap-skip" href="#main-content">Skip to content</a>

<div class="mwap-shell">
	<aside class="mwap-sidebar" aria-label="Primary navigation">
		<a href="/" class="brand">
			{#if logoSrc}
				<img src={logoSrc} alt="" width="28" height="28" class="brand-logo" />
			{/if}
			<strong class="brand-name">{appName}</strong>
		</a>

		<nav class="nav-list">
			{#each navItems as item (item.href)}
				<a
					href={item.href}
					class="nav-link"
					class:active={isActive(item.href)}
					aria-current={isActive(item.href) ? 'page' : undefined}
				>
					<span>{item.label}</span>
					{#if item.badge && item.badge > 0}
						<span class="mwap-pill warn">{item.badge}</span>
					{/if}
				</a>
			{/each}
		</nav>

		<div class="sidebar-foot">
			{#if showThemeToggle}
				<button type="button" class="mwap-btn foot-btn" onclick={cycleScheme} aria-label="Cycle color scheme">
					{schemeLabel}
				</button>
			{/if}

			{#if settingsHref && !hasSettingsInNav}
				<a
					href={settingsHref}
					class="nav-link"
					class:active={isActive(settingsHref)}
					aria-current={isActive(settingsHref) ? 'page' : undefined}
				>
					<span>Settings</span>
				</a>
			{/if}

			{#if user}
				<div class="user-box">
					<div class="user-row">
						{#if user.avatar_url}
							<img src={user.avatar_url} alt="" width="32" height="32" class="avatar" referrerpolicy="no-referrer" />
						{:else}
							<span class="avatar avatar-fallback" aria-hidden="true">{userInitials(user)}</span>
						{/if}
						<div class="user-meta">
							<strong>{user.display_name || user.email}</strong>
							<small>{user.email}</small>
						</div>
					</div>
					{#if onLogout}
						<button type="button" class="mwap-btn foot-btn" onclick={onLogout}>Sign out</button>
					{/if}
				</div>
			{/if}
		</div>
	</aside>

	<div class="shell-body">
		<header class="shell-topbar" class:has-desktop-actions={Boolean(headerActions) || federatedApps.length > 0}>
			<a href="/" class="brand mob-brand">
				{#if logoSrc}
					<img src={logoSrc} alt="" width="24" height="24" class="brand-logo" />
				{/if}
				<strong class="brand-name">{appName}</strong>
			</a>

			<div class="topbar-actions">
				{#if federatedApps.length > 0}
					<AppSwitcher apps={federatedApps} {currentSlug} align="right" />
				{/if}
				{#if headerActions}
					{@render headerActions()}
				{/if}
				{#if onLogout}
					<button type="button" class="mwap-btn mob-signout" onclick={onLogout}>Sign out</button>
				{/if}
			</div>
		</header>

		<main id="main-content" class="mwap-main">
			{@render children()}
		</main>
	</div>

	<nav class="mwap-bottom-nav" aria-label="Mobile navigation">
		{#each navItems.slice(0, 5) as item (item.href)}
			<a
				href={item.href}
				class="mob-link"
				class:active={isActive(item.href)}
				aria-current={isActive(item.href) ? 'page' : undefined}
			>
				<span>{item.label}</span>
				{#if item.badge && item.badge > 0}
					<span class="mob-dot" aria-label={`${item.badge} notifications`}></span>
				{/if}
			</a>
		{/each}
	</nav>
</div>

<style>
	.brand {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		color: var(--text);
		text-decoration: none;
		padding-block: var(--sp-1);
		min-width: 0;
	}
	.brand-logo {
		width: 28px;
		height: 28px;
		border-radius: var(--r-sm);
		object-fit: contain;
		flex-shrink: 0;
	}
	.brand-name {
		font-size: var(--text-lg);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.nav-list {
		display: flex;
		flex-direction: column;
		gap: var(--sp-1);
		flex: 1;
	}
	.nav-link {
		display: flex;
		align-items: center;
		justify-content: space-between;
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		border-radius: var(--r-md);
		color: var(--text);
		text-decoration: none;
		font-weight: 500;
	}
	.nav-link:hover {
		background: var(--hover);
	}
	.nav-link.active {
		background: var(--accent-soft);
		color: var(--accent);
		font-weight: 700;
	}
	.sidebar-foot {
		display: grid;
		gap: var(--sp-2);
		padding-top: var(--sp-3);
		border-top: 1px solid var(--border-subtle);
	}
	.foot-btn {
		width: 100%;
		font-size: var(--text-sm);
	}
	.user-box {
		display: grid;
		gap: var(--sp-2);
		padding-top: var(--sp-2);
	}
	.user-row {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
	}
	.avatar {
		width: 32px;
		height: 32px;
		border-radius: var(--r-pill);
		object-fit: cover;
		flex-shrink: 0;
	}
	.avatar-fallback {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		background: var(--accent-soft);
		color: var(--accent);
		font-size: var(--text-xs);
		font-weight: 700;
	}
	.user-meta {
		display: grid;
		min-width: 0;
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.user-meta strong,
	.user-meta small {
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.user-meta strong {
		color: var(--text);
		font-size: var(--text-sm);
	}
	.shell-body {
		min-width: 0;
		display: flex;
		flex-direction: column;
	}
	.shell-topbar {
		display: none;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-3);
		padding: var(--sp-3) var(--sp-5);
		background: var(--surface);
		border-bottom: 1px solid var(--border-subtle);
	}
	.shell-topbar.has-desktop-actions {
		display: flex;
		justify-content: flex-end;
	}
	.mob-brand,
	.mob-signout {
		display: none;
	}
	.topbar-actions {
		display: flex;
		align-items: center;
		gap: var(--sp-2);
		flex-wrap: wrap;
	}
	.mob-link {
		position: relative;
		min-height: var(--touch);
		display: inline-flex;
		align-items: center;
		gap: 4px;
		padding-inline: var(--sp-2);
		color: var(--text-muted);
		text-decoration: none;
		font-size: var(--text-xs);
		font-weight: 600;
	}
	.mob-link.active {
		color: var(--accent);
	}
	.mob-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--warn);
	}
	@media (max-width: 820px) {
		.shell-topbar {
			display: flex;
			justify-content: space-between;
			padding: var(--sp-2) var(--sp-4);
			padding-block-start: calc(var(--sp-2) + var(--safe-top));
		}
		.mob-brand {
			display: flex;
		}
		.mob-signout {
			display: inline-flex;
			padding-inline: var(--sp-3);
			font-size: var(--text-xs);
		}
	}
</style>
