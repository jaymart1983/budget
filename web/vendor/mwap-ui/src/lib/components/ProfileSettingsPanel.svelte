<script module lang="ts">
	import type { Snippet } from 'svelte';

	export type ProfileSettingsTabIcon = 'bell' | 'palette' | 'plug' | 'sliders' | 'shield' | 'user';

	export interface ProfileSettingsTab {
		id: string;
		label: string;
		icon?: ProfileSettingsTabIcon;
		content: Snippet;
	}
</script>

<script lang="ts">
	import {
		apiFetch,
		performLogout,
		type AvatarResponse,
		type MeResponse,
		type ProfileFields,
		type ProfileResponse,
		type SessionUser
	} from '../api.js';
	import {
		COMMON_US_TIMEZONES,
		getSupportedTimezones,
		inferTimezoneFromAddress
	} from '../timezone.js';
	import AvatarCropModal from './AvatarCropModal.svelte';
	import AccountSecurityPanel from './AccountSecurityPanel.svelte';

	interface Props {
		user?: SessionUser | null;
		me?: MeResponse | null;
		enabledFields?: Partial<ProfileFields>;
		autoLoadProfile?: boolean;
		extraTabs?: ProfileSettingsTab[];
		initialTab?: string;
		onUpdated?: (user: SessionUser) => void;
		onLogout?: () => void | Promise<void>;
		onLogoutAll?: () => void | Promise<void>;
	}

	interface ProfileSnapshot {
		displayName: string;
		phone: string;
		address: string;
		aboutMe: string;
		timezone: string;
	}

	const COMMON_US_SET = new Set(COMMON_US_TIMEZONES.map((z) => z.value));

	let {
		user = null,
		me = null,
		enabledFields,
		autoLoadProfile = true,
		extraTabs = [],
		initialTab,
		onUpdated,
		onLogout,
		onLogoutAll
	}: Props = $props();

	let currentUser = $state<SessionUser | null>(null);
	let loadedFields = $state<ProfileFields>({
		phone: false,
		address: false,
		about_me: false,
		timezone: false
	});

	let displayName = $state('');
	let phone = $state('');
	let address = $state('');
	let aboutMe = $state('');
	let timezone = $state('');
	let timezoneManuallySet = $state(false);
	let timezoneHint = $state('');
	let savedSnapshot = $state<ProfileSnapshot>({
		displayName: '',
		phone: '',
		address: '',
		aboutMe: '',
		timezone: ''
	});

	let saving = $state(false);
	let removingAvatar = $state(false);
	let loggingOut = $state(false);
	let loggingOutAll = $state(false);
	let avatarImgFailed = $state(false);

	// Quiet auto-dismissing toast state
	let toast = $state<{ message: string; tone: 'ok' | 'danger' } | null>(null);
	let toastTimer: ReturnType<typeof setTimeout> | null = null;

	// AvatarCropModal state
	let cropOpen = $state(false);
	let cropInitialTab = $state<'upload' | 'icon'>('upload');

	// Navigation tab state (synced with URL hash)
	let activeTab = $state<string>('profile');

	interface NavTabEntry {
		id: string;
		label: string;
		icon: ProfileSettingsTabIcon;
		extra?: ProfileSettingsTab;
	}

	const allTabs = $derived<NavTabEntry[]>([
		{ id: 'profile', label: 'Profile', icon: 'user' },
		{ id: 'security', label: 'Security & Sessions', icon: 'shield' },
		...(extraTabs || []).map((t) => ({
			id: t.id,
			label: t.label,
			icon: t.icon ?? 'sliders',
			extra: t
		}))
	]);

	const activeExtraTab = $derived(
		allTabs.find((t) => t.id === activeTab && t.extra)?.extra ?? null
	);

	function resolveTabId(raw?: string | null): string {
		const norm = (raw || '').replace(/^#/, '').trim().toLowerCase();
		if (!norm || norm === 'profile') return 'profile';
		if (norm === 'account' || norm === 'security') return 'security';
		const match = (extraTabs || []).find((t) => t.id.toLowerCase() === norm);
		return match ? match.id : 'profile';
	}

	function selectTab(tabId: string) {
		activeTab = tabId;
		if (typeof window !== 'undefined') {
			const nextHash = `#${tabId}`;
			if (window.location.hash !== nextHash) {
				window.history.replaceState(null, '', nextHash);
			}
		}
	}

	function showToast(message: string, tone: 'ok' | 'danger' = 'ok') {
		toast = { message, tone };
		if (toastTimer) clearTimeout(toastTimer);
		toastTimer = setTimeout(() => {
			toast = null;
		}, 4000);
	}

	function dismissToast() {
		toast = null;
		if (toastTimer) {
			clearTimeout(toastTimer);
			toastTimer = null;
		}
	}

	const allOtherTimezones = $derived.by(() =>
		getSupportedTimezones().filter((z) => !COMMON_US_SET.has(z))
	);
	const hasUnlistedTimezone = $derived(
		Boolean(timezone) && !COMMON_US_SET.has(timezone) && !allOtherTimezones.includes(timezone)
	);

	const activeUser = $derived(currentUser ?? user ?? me?.user ?? null);

	const activeFields = $derived<ProfileFields>({
		phone: enabledFields?.phone ?? me?.profile_fields?.phone ?? loadedFields.phone,
		address: enabledFields?.address ?? me?.profile_fields?.address ?? loadedFields.address,
		about_me: enabledFields?.about_me ?? me?.profile_fields?.about_me ?? loadedFields.about_me,
		timezone: enabledFields?.timezone ?? me?.profile_fields?.timezone ?? loadedFields.timezone
	});

	const hasCustomAvatar = $derived(
		Boolean(activeUser?.avatar_url && activeUser.avatar_url.startsWith('/api/users/'))
	);

	const heroDisplayName = $derived.by(() => {
		const name = (activeUser?.display_name || '').trim();
		if (name) return name;
		const email = (activeUser?.email || '').trim();
		if (email.includes('@')) return email.split('@')[0];
		return email || 'Account';
	});

	const isDirty = $derived(
		displayName !== savedSnapshot.displayName ||
			(activeFields.phone && phone !== savedSnapshot.phone) ||
			(activeFields.address && address !== savedSnapshot.address) ||
			(activeFields.about_me && aboutMe !== savedSnapshot.aboutMe) ||
			(activeFields.timezone && timezone !== savedSnapshot.timezone)
	);

	function syncFormFromUser(u: SessionUser | null) {
		if (!u) return;
		const nextDisplayName = u.display_name || '';
		const nextPhone = u.profile?.phone || '';
		const nextAddress = u.profile?.address || '';
		const nextAboutMe = u.profile?.about_me || '';
		let nextTimezone = u.profile?.timezone || '';

		savedSnapshot = {
			displayName: nextDisplayName,
			phone: nextPhone,
			address: nextAddress,
			aboutMe: nextAboutMe,
			timezone: nextTimezone
		};

		displayName = nextDisplayName;
		phone = nextPhone;
		address = nextAddress;
		aboutMe = nextAboutMe;
		timezone = nextTimezone;
		timezoneManuallySet = Boolean(nextTimezone);
		timezoneHint = '';

		if (!timezone && nextAddress) {
			const inferred = inferTimezoneFromAddress(nextAddress);
			if (inferred) {
				timezone = inferred;
				timezoneHint = 'Auto-detected from address';
			}
		}
	}

	function discardChanges() {
		displayName = savedSnapshot.displayName;
		phone = savedSnapshot.phone;
		address = savedSnapshot.address;
		aboutMe = savedSnapshot.aboutMe;
		timezone = savedSnapshot.timezone;
		timezoneManuallySet = Boolean(savedSnapshot.timezone);
		timezoneHint = '';
	}

	function userInitials(u: SessionUser): string {
		const src = (u.display_name || u.email || '?').trim();
		const parts = src.split(/\s+/).filter(Boolean);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

	// Sync initial tab & hash changes (so ProfileMenu #profile / #account / #notifications jump straight to the right tab)
	$effect(() => {
		if (typeof window === 'undefined') {
			if (initialTab) activeTab = resolveTabId(initialTab);
			return;
		}
		const syncFromHash = () => {
			if (window.location.hash) {
				activeTab = resolveTabId(window.location.hash);
			} else if (initialTab) {
				activeTab = resolveTabId(initialTab);
			}
		};
		syncFromHash();
		window.addEventListener('hashchange', syncFromHash);
		return () => {
			window.removeEventListener('hashchange', syncFromHash);
		};
	});

	$effect(() => {
		const incoming = user ?? me?.user ?? null;
		if (incoming && !currentUser) {
			currentUser = incoming;
			syncFormFromUser(incoming);
		}
	});

	$effect(() => {
		void activeUser?.avatar_url;
		avatarImgFailed = false;
	});

	$effect(() => {
		return () => {
			if (toastTimer) clearTimeout(toastTimer);
		};
	});

	$effect(() => {
		if (!autoLoadProfile || typeof window === 'undefined') return;
		let cancelled = false;
		apiFetch<ProfileResponse>('/api/me/profile')
			.then((res) => {
				if (cancelled) return;
				if (res.profile_fields) {
					loadedFields = res.profile_fields;
				}
				if (res.user) {
					currentUser = res.user;
					syncFormFromUser(res.user);
				}
			})
			.catch(() => {
				// Gracefully fall back to passed props if offline or unauthenticated.
			});
		return () => {
			cancelled = true;
		};
	});

	function handleAddressInput() {
		if (!activeFields.timezone) return;
		if (timezoneManuallySet && timezone) return;
		const inferred = inferTimezoneFromAddress(address);
		if (inferred && inferred !== timezone) {
			timezone = inferred;
			timezoneHint = 'Auto-detected from address';
		}
	}

	function handleManualTimezoneChange() {
		timezoneManuallySet = Boolean(timezone);
		timezoneHint = '';
	}

	function detectTimezoneFromAddress() {
		const inferred = inferTimezoneFromAddress(address);
		if (inferred) {
			timezone = inferred;
			timezoneManuallySet = false;
			timezoneHint = 'Auto-detected from address';
		} else {
			timezoneHint = 'Could not match a US ZIP or state in your address.';
		}
	}

	function detectBrowserTimezone() {
		try {
			const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
			if (tz) {
				timezone = tz;
				timezoneManuallySet = true;
				timezoneHint = 'Using device timezone';
			}
		} catch {
			// Ignore if Intl API is unavailable.
		}
	}

	function openAvatarModal() {
		cropInitialTab = 'upload';
		cropOpen = true;
	}

	function handleAvatarSaved(res: AvatarResponse) {
		if (res.user) {
			currentUser = res.user;
			onUpdated?.(res.user);
		} else if (activeUser) {
			const updated = { ...activeUser, avatar_url: res.avatar_url };
			currentUser = updated;
			onUpdated?.(updated);
		}
		avatarImgFailed = false;
		showToast('Profile photo updated.', 'ok');
	}

	async function handleRemoveAvatar() {
		if (removingAvatar) return;
		removingAvatar = true;
		try {
			const res = await apiFetch<AvatarResponse>('/api/me/avatar', { method: 'DELETE' });
			if (res.user) {
				currentUser = res.user;
				onUpdated?.(res.user);
			} else if (activeUser) {
				const updated = { ...activeUser, avatar_url: res.avatar_url };
				currentUser = updated;
				onUpdated?.(updated);
			}
			avatarImgFailed = false;
			showToast('Custom photo removed.', 'ok');
		} catch (err) {
			showToast(err instanceof Error ? err.message : 'Failed to remove profile photo.', 'danger');
		} finally {
			removingAvatar = false;
		}
	}

	async function handleSaveProfile(event: SubmitEvent) {
		event.preventDefault();
		if (saving || !isDirty) return;
		saving = true;

		const payload: Record<string, string> = {
			display_name: displayName
		};
		if (activeFields.phone) payload.phone = phone;
		if (activeFields.address) payload.address = address;
		if (activeFields.about_me) payload.about_me = aboutMe;
		if (activeFields.timezone) payload.timezone = timezone;

		try {
			const res = await apiFetch<ProfileResponse>('/api/me/profile', {
				method: 'PATCH',
				body: JSON.stringify(payload)
			});
			if (res.profile_fields) {
				loadedFields = res.profile_fields;
			}
			if (res.user) {
				currentUser = res.user;
				syncFormFromUser(res.user);
				onUpdated?.(res.user);
			} else {
				savedSnapshot = { displayName, phone, address, aboutMe, timezone };
			}
			showToast('Profile saved.', 'ok');
		} catch (err) {
			showToast(err instanceof Error ? err.message : 'Failed to save profile.', 'danger');
		} finally {
			saving = false;
		}
	}

	async function handleLogout() {
		if (loggingOut) return;
		loggingOut = true;
		try {
			if (onLogout) {
				await onLogout();
			} else {
				await performLogout('/');
			}
		} catch (err) {
			showToast(err instanceof Error ? err.message : 'Logout failed.', 'danger');
		} finally {
			loggingOut = false;
		}
	}

	async function handleLogoutAll() {
		if (loggingOutAll) return;
		loggingOutAll = true;
		try {
			await apiFetch('/auth/logout-all', { method: 'POST' });
			if (onLogoutAll) {
				await onLogoutAll();
			} else if (typeof window !== 'undefined') {
				window.location.assign('/');
			}
		} catch (err) {
			showToast(err instanceof Error ? err.message : 'Could not sign out all devices.', 'danger');
		} finally {
			loggingOutAll = false;
		}
	}
</script>

<div class="profile-panel settings-shell">
	<!-- Identity Hero Header -->
	<header class="identity-hero">
		<button
			type="button"
			class="avatar-trigger"
			aria-label="Change profile photo or icon"
			onclick={openAvatarModal}
		>
			{#if activeUser?.avatar_url && !avatarImgFailed}
				<img
					src={activeUser.avatar_url}
					alt=""
					width="80"
					height="80"
					class="hero-avatar"
					referrerpolicy="no-referrer"
					onerror={() => (avatarImgFailed = true)}
				/>
			{:else}
				<span class="hero-avatar hero-avatar-fallback" aria-hidden="true">
					{activeUser ? userInitials(activeUser) : '?'}
				</span>
			{/if}
			<span class="avatar-edit-badge" aria-hidden="true">
				<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
					<path d="M14.5 4h-5L7 7H4a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2V9a2 2 0 0 0-2-2h-3l-2.5-3z" />
					<circle cx="12" cy="13" r="3" />
				</svg>
			</span>
		</button>

		<div class="hero-identity">
			<div class="hero-name-row">
				<h1 class="hero-name">{heroDisplayName}</h1>
				{#if activeUser?.role}
					<span class="role-pill">{activeUser.role}</span>
				{/if}
			</div>
			{#if activeUser?.email}
				<p class="hero-email">
					<span>{activeUser.email}</span>
					<span class="verified-badge" title="Verified email" aria-label="Verified email">
						<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<circle cx="12" cy="12" r="10" />
							<path d="m9 12 2 2 4-4" />
						</svg>
					</span>
				</p>
			{/if}
			{#if hasCustomAvatar}
				<button
					type="button"
					class="remove-photo-link"
					disabled={removingAvatar}
					onclick={handleRemoveAvatar}
				>
					{removingAvatar ? 'Removing photo…' : 'Remove photo'}
				</button>
			{/if}
		</div>
	</header>

	<!-- Two-Column Master-Detail (Desktop) / Scrollable Pill Tabs (Mobile) -->
	<div class="settings-body">
		<nav class="settings-nav" aria-label="Settings sections">
			<div class="settings-nav-list" role="tablist" aria-label="Settings sections">
				{#each allTabs as tab (tab.id)}
					<button
						type="button"
						role="tab"
						class="nav-item"
						class:is-active={activeTab === tab.id}
						aria-selected={activeTab === tab.id}
						onclick={() => selectTab(tab.id)}
					>
						<span class="nav-icon" aria-hidden="true">
							{#if tab.icon === 'user'}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<circle cx="12" cy="8" r="4" />
									<path d="M20 21a8 8 0 0 0-16 0" />
								</svg>
							{:else if tab.icon === 'shield'}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
								</svg>
							{:else if tab.icon === 'bell'}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9" />
									<path d="M10.3 21a1.94 1.94 0 0 0 3.4 0" />
								</svg>
							{:else if tab.icon === 'palette'}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<circle cx="13.5" cy="6.5" r=".5" fill="currentColor" />
									<circle cx="17.5" cy="10.5" r=".5" fill="currentColor" />
									<circle cx="8.5" cy="7.5" r=".5" fill="currentColor" />
									<circle cx="6.5" cy="12.5" r=".5" fill="currentColor" />
									<path d="M12 2C6.5 2 2 6.5 2 12s4.5 10 10 10c.926 0 1.648-.746 1.648-1.688 0-.437-.18-.835-.437-1.125-.29-.289-.438-.652-.438-1.125a1.64 1.64 0 0 1 1.668-1.668h1.996c3.051 0 5.555-2.503 5.555-5.554C21.965 6.012 17.461 2 12 2z" />
								</svg>
							{:else if tab.icon === 'plug'}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<path d="M12 22v-5" />
									<path d="M9 8V2" />
									<path d="M15 8V2" />
									<path d="M18 8v5a4 4 0 0 1-4 4h-4a4 4 0 0 1-4-4V8Z" />
								</svg>
							{:else}
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
									<line x1="4" y1="21" x2="4" y2="14" />
									<line x1="4" y1="10" x2="4" y2="3" />
									<line x1="12" y1="21" x2="12" y2="12" />
									<line x1="12" y1="8" x2="12" y2="3" />
									<line x1="20" y1="21" x2="20" y2="16" />
									<line x1="20" y1="12" x2="20" y2="3" />
									<line x1="1" y1="14" x2="7" y2="14" />
									<line x1="9" y1="8" x2="15" y2="8" />
									<line x1="17" y1="16" x2="23" y2="16" />
								</svg>
							{/if}
						</span>
						<span class="nav-label">{tab.label}</span>
					</button>
				{/each}
			</div>
		</nav>

		<div class="settings-content">
			{#if activeTab === 'profile'}
				<section id="profile" class="pane-section" aria-labelledby="mwap-profile-heading">
					<header class="pane-header">
						<h2 id="mwap-profile-heading" class="pane-title">Profile</h2>
						<p class="pane-subtitle">Manage your personal details and contact preferences.</p>
					</header>

					<form class="profile-form" onsubmit={handleSaveProfile}>
						<div class="fields-grid">
							<div class="field">
								<label for="mwap-profile-name">Display Name</label>
								<input
									id="mwap-profile-name"
									type="text"
									class="mwap-input"
									maxlength="120"
									bind:value={displayName}
									autocomplete="name"
								/>
							</div>

							<div class="field">
								<div class="label-row">
									<label for="mwap-profile-email">Email</label>
									<span class="field-verified">Verified</span>
								</div>
								<input
									id="mwap-profile-email"
									type="email"
									class="mwap-input readonly-input"
									value={activeUser?.email ?? ''}
									readonly
									aria-readonly="true"
								/>
							</div>

							{#if activeFields.phone}
								<div class="field">
									<label for="mwap-profile-phone">Phone</label>
									<input
										id="mwap-profile-phone"
										type="tel"
										class="mwap-input"
										maxlength="40"
										bind:value={phone}
										autocomplete="tel"
									/>
								</div>
							{/if}

							{#if activeFields.timezone}
								<div class="field">
									<label for="mwap-profile-tz">Timezone</label>
									<div class="timezone-row">
										<select
											id="mwap-profile-tz"
											class="mwap-input tz-select"
											bind:value={timezone}
											onchange={handleManualTimezoneChange}
										>
											<option value="">Select timezone…</option>
											{#if hasUnlistedTimezone}
												<option value={timezone}>{timezone}</option>
											{/if}
											<optgroup label="US &amp; North America">
												{#each COMMON_US_TIMEZONES as tz (tz.value)}
													<option value={tz.value}>{tz.label}</option>
												{/each}
											</optgroup>
											<optgroup label="All Timezones (IANA)">
												{#each allOtherTimezones as tz (tz)}
													<option value={tz}>{tz}</option>
												{/each}
											</optgroup>
										</select>
										<div class="tz-pills">
											{#if activeFields.address}
												<button
													type="button"
													class="tz-pill-btn"
													disabled={!address.trim()}
													title="Detect from address"
													onclick={detectTimezoneFromAddress}
												>
													<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
														<path d="M20 10c0 6-8 12-8 12s-8-6-8-12a8 8 0 0 1 16 0Z" />
														<circle cx="12" cy="10" r="3" />
													</svg>
													<span>Detect from address</span>
												</button>
											{/if}
											<button
												type="button"
												class="tz-pill-btn"
												title="Use device timezone"
												onclick={detectBrowserTimezone}
											>
												<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
													<circle cx="12" cy="12" r="10" />
													<polyline points="12 6 12 12 16 14" />
												</svg>
												<span>Use device timezone</span>
											</button>
										</div>
									</div>
									{#if timezoneHint}
										<p class="tz-hint" role="status">{timezoneHint}</p>
									{/if}
								</div>
							{/if}

							{#if activeFields.address}
								<div class="field field-full">
									<label for="mwap-profile-address">Address</label>
									<textarea
										id="mwap-profile-address"
										class="mwap-input"
										rows="2"
										maxlength="300"
										bind:value={address}
										oninput={handleAddressInput}
										autocomplete="street-address"
									></textarea>
								</div>
							{/if}

							{#if activeFields.about_me}
								<div class="field field-full">
									<label for="mwap-profile-about">About Me</label>
									<textarea
										id="mwap-profile-about"
										class="mwap-input"
										rows="4"
										maxlength="1000"
										bind:value={aboutMe}
									></textarea>
								</div>
							{/if}
						</div>

						{#if isDirty}
							<div class="dirty-save-bar" role="region" aria-label="Unsaved profile changes">
								<span class="dirty-label">Unsaved changes</span>
								<div class="dirty-actions">
									<button
										type="button"
										class="mwap-btn dirty-btn"
										disabled={saving}
										onclick={discardChanges}
									>
										Discard
									</button>
									<button
										type="submit"
										class="mwap-btn mwap-btn-primary dirty-btn"
										disabled={saving}
									>
										{saving ? 'Saving…' : 'Save changes'}
									</button>
								</div>
							</div>
						{/if}
					</form>
				</section>
			{:else if activeTab === 'security'}
				<section id="account" class="pane-section" aria-labelledby="mwap-account-heading">
					<header class="pane-header">
						<h2 id="mwap-account-heading" class="pane-title">Security &amp; Sessions</h2>
						<p class="pane-subtitle">Manage passkeys, authenticator app, and active sign-in sessions.</p>
					</header>

					<AccountSecurityPanel autoLoad={autoLoadProfile} onToast={showToast} />

					<div class="sessions-section" aria-labelledby="mwap-sessions-heading">
						<h3 id="mwap-sessions-heading" class="sessions-heading">Sessions</h3>

						<div class="session-row">
							<div class="session-copy">
								<strong class="session-title">This device</strong>
								<p class="session-desc">
									Signed in as <span class="account-email">{activeUser?.email || 'current user'}</span>
								</p>
							</div>
							<button
								type="button"
								class="mwap-btn session-btn"
								disabled={loggingOut}
								onclick={handleLogout}
							>
								{loggingOut ? 'Signing out…' : 'Sign out of this device'}
							</button>
						</div>

						<div class="session-row">
							<div class="session-copy">
								<strong class="session-title">All devices</strong>
								<p class="session-desc">
									Revoke every active browser session across phones, tablets, and desktops.
								</p>
							</div>
							<button
								type="button"
								class="danger-outline-btn session-btn"
								disabled={loggingOutAll}
								onclick={handleLogoutAll}
							>
								{loggingOutAll ? 'Signing out…' : 'Sign out all devices'}
							</button>
						</div>
					</div>
				</section>
			{:else if activeExtraTab}
				<section id={activeExtraTab.id} class="pane-section">
					{@render activeExtraTab.content()}
				</section>
			{/if}
		</div>
	</div>
</div>

{#if toast}
	<div
		class="quiet-toast"
		class:is-ok={toast.tone === 'ok'}
		class:is-danger={toast.tone === 'danger'}
		role={toast.tone === 'danger' ? 'alert' : 'status'}
	>
		<span class="toast-icon" aria-hidden="true">
			{#if toast.tone === 'ok'}
				<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
					<circle cx="12" cy="12" r="10" />
					<path d="m9 12 2 2 4-4" />
				</svg>
			{:else}
				<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
					<circle cx="12" cy="12" r="10" />
					<line x1="12" y1="8" x2="12" y2="12" />
					<line x1="12" y1="16" x2="12.01" y2="16" />
				</svg>
			{/if}
		</span>
		<span class="toast-text">{toast.message}</span>
		<button
			type="button"
			class="toast-dismiss"
			aria-label="Dismiss notification"
			onclick={dismissToast}
		>
			×
		</button>
	</div>
{/if}

<AvatarCropModal
	bind:open={cropOpen}
	file={null}
	initialTab={cropInitialTab}
	onSaved={handleAvatarSaved}
/>

<style>
	.profile-panel,
	.settings-shell {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-5);
		min-width: 0;
		max-width: 100%;
		width: 100%;
	}

	/* Identity Hero Header */
	.identity-hero {
		box-sizing: border-box;
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-4);
		padding-bottom: var(--sp-5);
		border-bottom: 1px solid var(--border-subtle);
		min-width: 0;
		max-width: 100%;
	}
	.avatar-trigger {
		position: relative;
		padding: 0;
		border: 0;
		border-radius: var(--r-pill);
		background: transparent;
		cursor: pointer;
		flex-shrink: 0;
		width: 80px;
		height: 80px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
	.hero-avatar {
		width: 80px;
		height: 80px;
		border-radius: var(--r-pill);
		object-fit: cover;
		border: 1px solid var(--border-subtle);
		display: block;
		transition: filter var(--dur-fast) var(--ease-out);
	}
	.hero-avatar-fallback {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		background: var(--accent-soft);
		color: var(--accent);
		font-size: var(--text-xl);
		font-weight: 700;
	}
	.avatar-trigger:hover .hero-avatar,
	.avatar-trigger:focus-visible .hero-avatar {
		filter: brightness(0.9);
	}
	.avatar-edit-badge {
		position: absolute;
		inset-inline-end: -2px;
		inset-block-end: -2px;
		width: 28px;
		height: 28px;
		border-radius: var(--r-pill);
		background: var(--surface);
		color: var(--text);
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-sm);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
	}
	.avatar-trigger:hover .avatar-edit-badge,
	.avatar-trigger:focus-visible .avatar-edit-badge {
		background: var(--accent);
		color: var(--accent-ink);
		border-color: var(--accent);
	}
	.hero-identity {
		display: grid;
		gap: 4px;
		min-width: 0;
		flex: 1 1 200px;
	}
	.hero-name-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
	}
	.hero-name {
		margin: 0;
		font-size: var(--text-xl);
		font-weight: 700;
		line-height: var(--leading-tight);
		color: var(--text);
		overflow-wrap: anywhere;
	}
	.role-pill {
		display: inline-flex;
		align-items: center;
		padding: 2px 9px;
		border-radius: var(--r-pill);
		font-size: var(--text-xs);
		font-weight: 600;
		text-transform: capitalize;
		background: var(--surface-subtle);
		color: var(--text-muted);
		border: 1px solid var(--border-subtle);
	}
	.hero-email {
		margin: 0;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		font-size: var(--text-sm);
		color: var(--text-muted);
		overflow-wrap: anywhere;
	}
	.verified-badge {
		display: inline-flex;
		align-items: center;
		color: var(--ok);
	}
	.remove-photo-link {
		justify-self: start;
		border: 0;
		background: transparent;
		padding: 2px 0;
		margin-top: 2px;
		color: var(--text-muted);
		font-size: var(--text-xs);
		font-weight: 600;
		text-decoration: underline;
		text-underline-offset: 2px;
		cursor: pointer;
	}
	.remove-photo-link:hover:not(:disabled) {
		color: var(--danger);
	}

	/* Master-Detail Body */
	.settings-body {
		box-sizing: border-box;
		display: grid;
		grid-template-columns: 210px minmax(0, 1fr);
		gap: var(--sp-6);
		align-items: start;
		min-width: 0;
		max-width: 100%;
	}
	.settings-nav {
		position: sticky;
		top: var(--sp-4);
		min-width: 0;
		max-width: 100%;
	}
	.settings-nav-list {
		display: grid;
		gap: 4px;
	}
	.nav-item {
		box-sizing: border-box;
		width: 100%;
		min-height: var(--touch);
		padding: 0 var(--sp-3);
		border: 0;
		border-radius: var(--r-md);
		background: transparent;
		color: var(--text-muted);
		font-size: var(--text-sm);
		font-weight: 500;
		display: inline-flex;
		align-items: center;
		gap: var(--sp-2);
		text-align: start;
		cursor: pointer;
		white-space: nowrap;
		transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
	}
	.nav-item:hover {
		background: var(--hover);
		color: var(--text);
	}
	.nav-item.is-active {
		background: var(--accent-soft);
		color: var(--accent);
		font-weight: 600;
	}
	.nav-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex-shrink: 0;
	}
	.settings-content {
		box-sizing: border-box;
		min-width: 0;
		max-width: 720px;
		width: 100%;
	}
	.pane-section {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-4);
		min-width: 0;
		max-width: 100%;
	}
	.pane-header {
		padding-bottom: var(--sp-3);
		border-bottom: 1px solid var(--border-subtle);
		display: grid;
		gap: 4px;
	}
	.pane-title {
		margin: 0;
		font-size: var(--text-lg);
		font-weight: 700;
		color: var(--text);
	}
	.pane-subtitle {
		margin: 0;
		font-size: var(--text-sm);
		color: var(--text-muted);
	}

	/* Profile Form */
	.profile-form {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-4);
		min-width: 0;
		max-width: 100%;
	}
	.fields-grid {
		box-sizing: border-box;
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--sp-4);
		min-width: 0;
		max-width: 100%;
	}
	.field {
		box-sizing: border-box;
		display: grid;
		align-content: start;
		gap: 6px;
		min-width: 0;
		max-width: 100%;
	}
	.field-full {
		grid-column: 1 / -1;
	}
	.label-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2);
	}
	.field label {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.field-verified {
		font-size: var(--text-xs);
		font-weight: 600;
		color: var(--ok);
	}
	.readonly-input {
		background: var(--surface-subtle);
		color: var(--text-muted);
	}
	.timezone-row {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
	.tz-select {
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
		max-width: 100%;
		text-overflow: ellipsis;
	}
	.tz-pills {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
	.tz-pill-btn {
		box-sizing: border-box;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-height: 34px;
		padding: 0 10px;
		border-radius: var(--r-pill);
		border: 1px solid var(--border-subtle);
		background: var(--surface);
		color: var(--text-muted);
		font-size: var(--text-xs);
		font-weight: 600;
		cursor: pointer;
		transition: background var(--dur-fast) var(--ease-out), color var(--dur-fast) var(--ease-out);
	}
	.tz-pill-btn:hover:not(:disabled) {
		background: var(--hover);
		color: var(--text);
	}
	.tz-pill-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}
	.tz-hint {
		margin: 0;
		font-size: var(--text-xs);
		color: var(--text-muted);
	}

	/* Smart Dirty-State Save Bar */
	.dirty-save-bar {
		position: sticky;
		bottom: calc(var(--sp-3) + var(--safe-bottom));
		z-index: var(--z-sticky);
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-3);
		padding: var(--sp-3) var(--sp-4);
		border-radius: var(--r-lg);
		background: var(--surface-raised);
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-md);
		min-width: 0;
		max-width: 100%;
	}
	.dirty-label {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.dirty-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.dirty-btn {
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		font-size: var(--text-sm);
	}

	/* Sessions Section */
	.sessions-section {
		display: grid;
		gap: var(--sp-2);
		padding-top: var(--sp-2);
		min-width: 0;
	}
	.sessions-heading {
		margin: 0 0 var(--sp-1);
		font-size: var(--text-base);
		font-weight: 700;
		color: var(--text);
	}
	.session-row {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-3);
		padding-block: var(--sp-3);
		border-bottom: 1px solid var(--border-subtle);
		min-width: 0;
	}
	.session-copy {
		display: grid;
		gap: 2px;
		flex: 1 1 220px;
		min-width: 0;
	}
	.session-title {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.session-desc {
		margin: 0;
		font-size: var(--text-sm);
		color: var(--text-muted);
	}
	.account-email {
		color: var(--text);
		font-weight: 600;
		overflow-wrap: anywhere;
	}
	.session-btn {
		box-sizing: border-box;
		min-height: var(--touch);
		padding-inline: var(--sp-3);
		font-size: var(--text-sm);
	}
	.danger-outline-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		border-radius: var(--r-md);
		border: 1px solid var(--danger);
		background: transparent;
		color: var(--danger);
		font-weight: 600;
		cursor: pointer;
		transition: background var(--dur-fast) var(--ease-out);
	}
	.danger-outline-btn:hover:not(:disabled) {
		background: var(--danger-bg);
	}
	.danger-outline-btn:disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}

	/* Quiet Floating Toast */
	.quiet-toast {
		position: fixed;
		inset-inline-end: var(--sp-4);
		inset-block-end: calc(var(--sp-4) + var(--safe-bottom));
		z-index: var(--z-toast);
		display: inline-flex;
		align-items: center;
		gap: var(--sp-2);
		max-width: min(380px, calc(100vw - 2 * var(--sp-4)));
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-md);
		background: var(--surface-raised);
		color: var(--text);
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-md);
		font-size: var(--text-sm);
		font-weight: 500;
	}
	.quiet-toast.is-ok {
		border-color: color-mix(in oklab, var(--ok) 55%, var(--border-subtle));
	}
	.quiet-toast.is-ok .toast-icon {
		color: var(--ok);
	}
	.quiet-toast.is-danger {
		border-color: color-mix(in oklab, var(--danger) 55%, var(--border-subtle));
	}
	.quiet-toast.is-danger .toast-icon {
		color: var(--danger);
	}
	.toast-icon {
		display: inline-flex;
		flex-shrink: 0;
	}
	.toast-text {
		overflow-wrap: anywhere;
	}
	.toast-dismiss {
		border: 0;
		background: transparent;
		color: var(--text-muted);
		font-size: var(--text-lg);
		line-height: 1;
		padding: 4px 6px;
		cursor: pointer;
	}

	@media (max-width: 768px) {
		.settings-body {
			grid-template-columns: minmax(0, 1fr);
			gap: var(--sp-4);
		}
		.settings-nav {
			position: static;
			overflow-x: auto;
			scrollbar-width: none;
			-webkit-overflow-scrolling: touch;
			padding-bottom: 2px;
		}
		.settings-nav::-webkit-scrollbar {
			display: none;
		}
		.settings-nav-list {
			display: flex;
			flex-wrap: nowrap;
			gap: var(--sp-2);
			width: max-content;
		}
		.nav-item {
			width: auto;
			flex-shrink: 0;
			border-radius: var(--r-pill);
			border: 1px solid var(--border-subtle);
			padding: 0 var(--sp-3);
		}
		.nav-item.is-active {
			border-color: color-mix(in oklab, var(--accent) 45%, var(--border-subtle));
		}
		.quiet-toast {
			inset-inline-start: var(--sp-4);
			inset-inline-end: var(--sp-4);
			justify-content: space-between;
		}
	}

	@media (max-width: 640px) {
		.fields-grid {
			grid-template-columns: minmax(0, 1fr);
		}
	}
</style>
