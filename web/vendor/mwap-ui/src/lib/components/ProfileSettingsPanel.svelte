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
		onUpdated?: (user: SessionUser) => void;
		onLogout?: () => void | Promise<void>;
		onLogoutAll?: () => void | Promise<void>;
	}

	const COMMON_US_SET = new Set(COMMON_US_TIMEZONES.map((z) => z.value));

	let {
		user = null,
		me = null,
		enabledFields,
		autoLoadProfile = true,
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

	let saving = $state(false);
	let removingAvatar = $state(false);
	let loggingOut = $state(false);
	let loggingOutAll = $state(false);
	let statusMsg = $state('');
	let errorMsg = $state('');
	let avatarImgFailed = $state(false);

	let fileInputEl = $state<HTMLInputElement | null>(null);
	let cropOpen = $state(false);
	let cropInitialTab = $state<'upload' | 'icon'>('upload');
	let selectedFile = $state<File | null>(null);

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

	function syncFormFromUser(u: SessionUser | null) {
		if (!u) return;
		displayName = u.display_name || '';
		phone = u.profile?.phone || '';
		address = u.profile?.address || '';
		aboutMe = u.profile?.about_me || '';
		timezone = u.profile?.timezone || '';
		timezoneManuallySet = Boolean(u.profile?.timezone);
		timezoneHint = '';
		if (!timezone && address) {
			const inferred = inferTimezoneFromAddress(address);
			if (inferred) {
				timezone = inferred;
				timezoneHint = 'Auto-detected from address';
			}
		}
	}

	function userInitials(u: SessionUser): string {
		const src = (u.display_name || u.email || '?').trim();
		const parts = src.split(/\s+/).filter(Boolean);
		if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
		return src.slice(0, 2).toUpperCase();
	}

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

	function handleFileChange(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const f = input.files?.[0] ?? null;
		input.value = '';
		if (!f) return;
		selectedFile = f;
		cropInitialTab = 'upload';
		cropOpen = true;
		statusMsg = '';
		errorMsg = '';
	}

	function openIconPicker() {
		selectedFile = null;
		cropInitialTab = 'icon';
		cropOpen = true;
		statusMsg = '';
		errorMsg = '';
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
		statusMsg = 'Profile photo updated.';
		errorMsg = '';
	}

	async function handleRemoveAvatar() {
		if (removingAvatar) return;
		removingAvatar = true;
		statusMsg = '';
		errorMsg = '';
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
			statusMsg = 'Custom photo removed.';
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Failed to remove profile photo.';
		} finally {
			removingAvatar = false;
		}
	}

	async function handleSaveProfile(event: SubmitEvent) {
		event.preventDefault();
		if (saving) return;
		saving = true;
		statusMsg = '';
		errorMsg = '';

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
			}
			statusMsg = 'Profile saved.';
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Failed to save profile.';
		} finally {
			saving = false;
		}
	}

	async function handleLogout() {
		if (loggingOut) return;
		loggingOut = true;
		errorMsg = '';
		try {
			if (onLogout) {
				await onLogout();
			} else {
				await performLogout('/');
			}
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Logout failed.';
		} finally {
			loggingOut = false;
		}
	}

	async function handleLogoutAll() {
		if (loggingOutAll) return;
		loggingOutAll = true;
		errorMsg = '';
		try {
			await apiFetch('/auth/logout-all', { method: 'POST' });
			if (onLogoutAll) {
				await onLogoutAll();
			} else if (typeof window !== 'undefined') {
				window.location.assign('/');
			}
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Could not sign out all devices.';
		} finally {
			loggingOutAll = false;
		}
	}
</script>

<div class="profile-settings-stack profile-panel">
	<section id="profile" class="mwap-card profile-card" aria-labelledby="mwap-profile-heading">
		<h2 id="mwap-profile-heading" class="section-title">Profile</h2>

		{#if statusMsg}
			<div class="feedback ok" role="status">{statusMsg}</div>
		{/if}
		{#if errorMsg}
			<div class="feedback danger" role="alert">{errorMsg}</div>
		{/if}

		<div class="avatar-row">
			{#if activeUser?.avatar_url && !avatarImgFailed}
				<img
					src={activeUser.avatar_url}
					alt=""
					width="72"
					height="72"
					class="avatar-preview"
					referrerpolicy="no-referrer"
					onerror={() => (avatarImgFailed = true)}
				/>
			{:else}
				<span class="avatar-preview avatar-fallback" aria-hidden="true">
					{activeUser ? userInitials(activeUser) : '?'}
				</span>
			{/if}

			<div class="avatar-actions">
				<input
					bind:this={fileInputEl}
					type="file"
					accept="image/webp,image/jpeg,image/png,image/gif,image/avif"
					class="sr-input"
					aria-label="Choose profile photo"
					onchange={handleFileChange}
				/>
				<button
					type="button"
					class="mwap-btn action-btn"
					onclick={() => fileInputEl?.click()}
				>
					Change Photo
				</button>
				<button
					type="button"
					class="mwap-btn action-btn"
					onclick={openIconPicker}
				>
					Pick an Icon
				</button>
				{#if hasCustomAvatar}
					<button
						type="button"
						class="mwap-btn action-btn"
						disabled={removingAvatar}
						onclick={handleRemoveAvatar}
					>
						{removingAvatar ? 'Removing…' : 'Remove Photo'}
					</button>
				{/if}
			</div>
		</div>

		<form class="profile-form" onsubmit={handleSaveProfile}>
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
				<label for="mwap-profile-email">Email</label>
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

			{#if activeFields.address}
				<div class="field">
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
				<div class="field">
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
						<div class="tz-actions">
							{#if activeFields.address}
								<button
									type="button"
									class="mwap-btn action-btn"
									disabled={!address.trim()}
									onclick={detectTimezoneFromAddress}
								>
									Detect from address
								</button>
							{/if}
							<button
								type="button"
								class="mwap-btn action-btn"
								onclick={detectBrowserTimezone}
							>
								Use device timezone
							</button>
						</div>
					</div>
					{#if timezoneHint}
						<p class="tz-hint" role="status">{timezoneHint}</p>
					{/if}
				</div>
			{/if}

			<div class="form-actions">
				<button type="submit" class="mwap-btn mwap-btn-primary" disabled={saving}>
					{saving ? 'Saving…' : 'Save'}
				</button>
			</div>
		</form>
	</section>

	<section id="account" class="mwap-card profile-card" aria-labelledby="mwap-account-heading">
		<h2 id="mwap-account-heading" class="section-title">Account &amp; Sessions</h2>
		<p class="account-summary">
			<span>Signed in as</span>
			<strong class="account-email">{activeUser?.email || 'current user'}</strong>
			{#if activeUser?.role}
				<span class="mwap-pill">{activeUser.role}</span>
			{/if}
		</p>
		<div class="account-actions">
			<button type="button" class="mwap-btn action-btn" disabled={loggingOut} onclick={handleLogout}>
				{loggingOut ? 'Logging out…' : 'Logout'}
			</button>
			<button
				type="button"
				class="mwap-btn mwap-btn-danger action-btn"
				disabled={loggingOutAll}
				onclick={handleLogoutAll}
			>
				{loggingOutAll ? 'Signing out…' : 'Sign out all devices'}
			</button>
		</div>

		<AccountSecurityPanel autoLoad={autoLoadProfile} />
	</section>
</div>

<AvatarCropModal
	bind:open={cropOpen}
	file={selectedFile}
	initialTab={cropInitialTab}
	onSaved={handleAvatarSaved}
	onClose={() => {
		selectedFile = null;
	}}
/>

<style>
	.profile-settings-stack,
	.profile-panel {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-4);
		min-width: 0;
		max-width: 100%;
		width: 100%;
	}
	.profile-card {
		box-sizing: border-box;
		min-width: 0;
		max-width: 100%;
		width: 100%;
		overflow-x: clip;
	}
	.section-title {
		margin-block-start: 0;
		margin-block-end: var(--sp-4);
		font-size: var(--text-lg);
	}
	.feedback {
		box-sizing: border-box;
		max-width: 100%;
		padding: var(--sp-3);
		border-radius: var(--r-md);
		font-size: var(--text-sm);
		font-weight: 600;
		margin-bottom: var(--sp-4);
		overflow-wrap: anywhere;
	}
	.feedback.ok {
		background: var(--ok-bg);
		color: var(--ok);
		border: 1px solid var(--ok);
	}
	.feedback.danger {
		background: var(--danger-bg);
		color: var(--danger);
		border: 1px solid var(--danger);
	}
	.avatar-row {
		box-sizing: border-box;
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-3);
		margin-bottom: var(--sp-4);
		min-width: 0;
		max-width: 100%;
	}
	.avatar-preview {
		width: 72px;
		height: 72px;
		border-radius: var(--r-pill);
		object-fit: cover;
		border: 1px solid var(--border);
		flex-shrink: 0;
	}
	.avatar-fallback {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		background: var(--accent-soft);
		color: var(--accent);
		font-size: var(--text-lg);
		font-weight: 700;
	}
	.avatar-actions {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		flex: 1 1 180px;
		min-width: 0;
		max-width: 100%;
	}
	.action-btn {
		box-sizing: border-box;
		max-width: 100%;
		padding-inline: var(--sp-3);
		font-size: var(--text-sm);
	}
	.sr-input {
		position: absolute;
		width: 1px;
		height: 1px;
		padding: 0;
		margin: -1px;
		overflow: hidden;
		clip: rect(0, 0, 0, 0);
		white-space: nowrap;
		border: 0;
	}
	.profile-form {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-3);
		min-width: 0;
		max-width: 100%;
	}
	.field {
		box-sizing: border-box;
		display: grid;
		gap: var(--sp-1);
		min-width: 0;
		max-width: 100%;
	}
	.field label {
		font-size: var(--text-sm);
		font-weight: 600;
		color: var(--text);
	}
	.readonly-input {
		background: var(--surface-subtle);
		color: var(--text-muted);
	}
	.timezone-row {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
	.tz-select {
		box-sizing: border-box;
		flex: 1 1 220px;
		min-width: 0;
		max-width: 100%;
		text-overflow: ellipsis;
	}
	.tz-actions {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
	.tz-hint {
		margin: 0;
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.form-actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-start;
		padding-top: var(--sp-2);
	}
	.account-summary {
		margin-block: 0 var(--sp-3);
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--sp-2);
		font-size: var(--text-sm);
		color: var(--text-muted);
		min-width: 0;
		max-width: 100%;
	}
	.account-email {
		color: var(--text);
		overflow-wrap: anywhere;
		min-width: 0;
	}
	.account-actions {
		box-sizing: border-box;
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
		min-width: 0;
		max-width: 100%;
	}
</style>
