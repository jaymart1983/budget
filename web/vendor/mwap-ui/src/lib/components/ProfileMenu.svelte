<script lang="ts">
	import type { Snippet } from 'svelte';
	import {
		apiFetch,
		performLogout,
		PLATFORM_VERSION,
		type AuthConfigResponse,
		type SessionUser
	} from '../api.js';

	export interface ProfileMenuItem {
		label: string;
		href?: string;
		badge?: number;
		onSelect?: () => void;
	}

	interface Props {
		user: SessionUser;
		profileHref?: string;
		accountHref?: string;
		notificationsHref?: string;
		unreadNotifications?: number;
		extraUserItems?: ProfileMenuItem[] | Snippet;
		version?: string;
		onLogout?: () => void | Promise<void>;
	}

	let {
		user,
		profileHref = '/settings#profile',
		accountHref = '/settings#account',
		notificationsHref = '/settings#notifications',
		unreadNotifications = 0,
		extraUserItems,
		version,
		onLogout
	}: Props = $props();

	let open = $state(false);
	let loggingOut = $state(false);
	let imgFailed = $state(false);
	let fetchedVersion = $state('');
	let rootEl = $state<HTMLDivElement | null>(null);
	let triggerEl = $state<HTMLButtonElement | null>(null);
	const menuId = `mwap-profile-menu-${Math.random().toString(36).slice(2, 8)}`;

	$effect(() => {
		if (version !== undefined || typeof window === 'undefined') return;
		let cancelled = false;
		apiFetch<AuthConfigResponse>('/auth/config')
			.then((cfg) => {
				if (cancelled) return;
				const label = (cfg.version || cfg.platform_version || '').trim();
				if (label) {
					fetchedVersion = label;
				}
			})
			.catch(() => {
				// Fall back to PLATFORM_VERSION cleanly if /auth/config is unavailable.
			});
		return () => {
			cancelled = true;
		};
	});

	$effect(() => {
		// Reset image error state whenever the user's avatar URL changes (e.g. after upload).
		void user.avatar_url;
		imgFailed = false;
	});

	$effect(() => {
		if (!open || typeof document === 'undefined') return;

		const onPointerDown = (event: PointerEvent) => {
			if (!rootEl) return;
			const target = event.target as Node | null;
			if (target && !rootEl.contains(target)) {
				open = false;
			}
		};

		const onKeyDown = (event: KeyboardEvent) => {
			if (event.key === 'Escape') {
				event.preventDefault();
				open = false;
				triggerEl?.focus();
			}
		};

		document.addEventListener('pointerdown', onPointerDown);
		document.addEventListener('keydown', onKeyDown);
		return () => {
			document.removeEventListener('pointerdown', onPointerDown);
			document.removeEventListener('keydown', onKeyDown);
		};
	});

	function userInitials(u: SessionUser): string {
		const src = (u.display_name || u.email || '?').trim();
		const parts = src.split(/\s+/).filter(Boolean);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

	function toggleMenu() {
		open = !open;
	}

	function closeMenu() {
		open = false;
	}

	async function handleLogout() {
		if (loggingOut) return;
		loggingOut = true;
		open = false;
		try {
			if (onLogout) {
				await onLogout();
			} else {
				await performLogout('/');
			}
		} finally {
			loggingOut = false;
		}
	}

	const displayName = $derived((user.display_name || user.email || 'Account').trim());
	const hasUnread = $derived(unreadNotifications > 0);
	const unreadLabel = $derived(unreadNotifications > 99 ? '99+' : String(unreadNotifications));
	const extraList = $derived(Array.isArray(extraUserItems) ? extraUserItems : null);
	const extraSnippet = $derived(typeof extraUserItems === 'function' ? extraUserItems : null);
	const displayVersion = $derived((version ?? '').trim() || fetchedVersion || PLATFORM_VERSION);
</script>

<div class="profile-menu" bind:this={rootEl}>
	<button
		bind:this={triggerEl}
		type="button"
		class="avatar-trigger"
		aria-label={hasUnread ? `Account menu for ${displayName} (${unreadNotifications} unread notifications)` : `Account menu for ${displayName}`}
		aria-haspopup="menu"
		aria-expanded={open}
		aria-controls={open ? menuId : undefined}
		onclick={toggleMenu}
	>
		{#if user.avatar_url && !imgFailed}
			<img
				src={user.avatar_url}
				alt=""
				width="36"
				height="36"
				class="avatar-img"
				referrerpolicy="no-referrer"
				onerror={() => (imgFailed = true)}
			/>
		{:else}
			<span class="avatar-fallback" aria-hidden="true">{userInitials(user)}</span>
		{/if}
		{#if hasUnread}
			<span class="trigger-badge" aria-hidden="true">{unreadLabel}</span>
		{/if}
	</button>

	{#if open}
		<div id={menuId} class="menu-panel" role="menu" aria-label="User menu">
			<div class="menu-identity">
				<strong class="identity-name">{displayName}</strong>
				<span class="identity-email">{user.email}</span>
			</div>

			<div class="menu-group">
				<a href={profileHref} class="menu-item" role="menuitem" onclick={closeMenu}>
					<span>Profile</span>
				</a>
				<a href={accountHref} class="menu-item" role="menuitem" onclick={closeMenu}>
					<span>Account</span>
				</a>
				<a href={notificationsHref} class="menu-item" role="menuitem" onclick={closeMenu}>
					<span>Notifications</span>
					{#if hasUnread}
						<span class="mwap-pill info menu-badge">{unreadLabel}</span>
					{/if}
				</a>

				{#if extraList}
					{#each extraList as item (item.label)}
						{#if item.href}
							<a
								href={item.href}
								class="menu-item"
								role="menuitem"
								onclick={() => {
									closeMenu();
									item.onSelect?.();
								}}
							>
								<span>{item.label}</span>
								{#if item.badge && item.badge > 0}
									<span class="mwap-pill menu-badge">{item.badge > 99 ? '99+' : item.badge}</span>
								{/if}
							</a>
						{:else}
							<button
								type="button"
								class="menu-item"
								role="menuitem"
								onclick={() => {
									closeMenu();
									item.onSelect?.();
								}}
							>
								<span>{item.label}</span>
								{#if item.badge && item.badge > 0}
									<span class="mwap-pill menu-badge">{item.badge > 99 ? '99+' : item.badge}</span>
								{/if}
							</button>
						{/if}
					{/each}
				{:else if extraSnippet}
					{@render extraSnippet()}
				{/if}
			</div>

			<div class="menu-divider" role="separator"></div>

			<button
				type="button"
				class="menu-item menu-logout"
				role="menuitem"
				disabled={loggingOut}
				onclick={handleLogout}
			>
				<span>{loggingOut ? 'Logging out…' : 'Logout'}</span>
			</button>

			<div class="menu-divider" role="separator"></div>

			<div class="menu-version" data-version-footer aria-label={`Version ${displayVersion}`}>
				{displayVersion}
			</div>
		</div>
	{/if}
</div>

<style>
	.profile-menu {
		position: relative;
		display: inline-flex;
		align-items: center;
	}
	.avatar-trigger {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--touch);
		height: var(--touch);
		padding: 3px;
		border-radius: var(--r-pill);
		border: 1px solid var(--border);
		background: var(--surface-raised);
		color: var(--text);
		cursor: pointer;
		transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
	}
	.avatar-trigger:hover {
		background: var(--hover);
		border-color: var(--accent);
	}
	.avatar-img,
	.avatar-fallback {
		width: 36px;
		height: 36px;
		border-radius: var(--r-pill);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		object-fit: cover;
	}
	.avatar-fallback {
		background: var(--accent-soft);
		color: var(--accent);
		font-size: var(--text-xs);
		font-weight: 700;
	}
	.trigger-badge {
		position: absolute;
		inset-block-start: -2px;
		inset-inline-end: -2px;
		min-width: 18px;
		height: 18px;
		padding-inline: 4px;
		border-radius: var(--r-pill);
		background: var(--accent);
		color: var(--accent-ink);
		font-size: 0.6875rem;
		font-weight: 700;
		line-height: 18px;
		text-align: center;
		border: 2px solid var(--surface);
	}
	.menu-panel {
		position: absolute;
		inset-block-start: calc(100% + var(--sp-2));
		inset-inline-end: 0;
		z-index: var(--z-modal);
		width: min(260px, calc(100vw - 24px));
		padding: var(--sp-2);
		border-radius: var(--r-lg);
		border: 1px solid var(--border);
		background: var(--surface);
		color: var(--text);
		box-shadow: var(--shadow-md);
		display: grid;
		gap: var(--sp-1);
	}
	.menu-identity {
		display: grid;
		gap: 2px;
		padding: var(--sp-2) var(--sp-3);
		border-bottom: 1px solid var(--border-subtle);
		margin-bottom: var(--sp-1);
		min-width: 0;
	}
	.identity-name {
		font-size: var(--text-sm);
		color: var(--text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.identity-email {
		font-size: var(--text-xs);
		color: var(--text-muted);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.menu-group {
		display: grid;
		gap: 2px;
	}
	.menu-item {
		box-sizing: border-box;
		width: 100%;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2);
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		padding-block: var(--sp-2);
		border: 0;
		border-radius: var(--r-md);
		background: transparent;
		color: var(--text);
		font-size: var(--text-sm);
		font-weight: 500;
		text-decoration: none;
		text-align: start;
		cursor: pointer;
	}
	.menu-item:hover:not(:disabled) {
		background: var(--hover);
	}
	.menu-item:disabled {
		opacity: 0.6;
		cursor: not-allowed;
	}
	.menu-badge {
		padding: 1px 8px;
	}
	.menu-divider {
		height: 1px;
		margin-block: var(--sp-1);
		background: var(--border-subtle);
	}
	.menu-logout {
		color: var(--danger);
		font-weight: 600;
	}
	.menu-logout:hover:not(:disabled) {
		background: var(--danger-bg);
	}
	.menu-version {
		padding: 4px var(--sp-3) 2px;
		font-family: var(--font-mono);
		font-size: var(--text-xs);
		color: var(--text-muted);
		text-align: center;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		user-select: text;
	}
</style>
