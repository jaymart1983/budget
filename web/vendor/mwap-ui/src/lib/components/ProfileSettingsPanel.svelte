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
	import AvatarCropModal from './AvatarCropModal.svelte';

	interface Props {
		user?: SessionUser | null;
		me?: MeResponse | null;
		enabledFields?: Partial<ProfileFields>;
		autoLoadProfile?: boolean;
		onUpdated?: (user: SessionUser) => void;
		onLogout?: () => void | Promise<void>;
		onLogoutAll?: () => void | Promise<void>;
	}

	const COMMON_TIMEZONES = [
		'America/New_York',
		'America/Chicago',
		'America/Denver',
		'America/Los_Angeles',
		'America/Phoenix',
		'America/Anchorage',
		'Pacific/Honolulu',
		'UTC',
		'Europe/London',
		'Europe/Berlin',
		'Asia/Tokyo',
		'Australia/Sydney'
	];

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

	function detectBrowserTimezone() {
		try {
			const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
			if (tz) timezone = tz;
		} catch {
			// Ignore if Intl API is unavailable.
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

<div class="profile-settings-stack">
	<section id="profile" class="mwap-card" aria-labelledby="mwap-profile-heading">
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
					class="mwap-btn"
					onclick={() => fileInputEl?.click()}
				>
					Change Photo
				</button>
				<button
					type="button"
					class="mwap-btn"
					onclick={openIconPicker}
				>
					Pick an Icon
				</button>
				{#if hasCustomAvatar}
					<button
						type="button"
						class="mwap-btn"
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
					<div class="tz-row">
						<input
							id="mwap-profile-tz"
							type="text"
							class="mwap-input"
							maxlength="64"
							list="mwap-timezone-list"
							placeholder="America/New_York"
							bind:value={timezone}
						/>
						<button type="button" class="mwap-btn" onclick={detectBrowserTimezone}>
							Use browser
						</button>
					</div>
					<datalist id="mwap-timezone-list">
						{#each COMMON_TIMEZONES as tz (tz)}
							<option value={tz}></option>
						{/each}
					</datalist>
				</div>
			{/if}

			<div class="form-actions">
				<button type="submit" class="mwap-btn mwap-btn-primary" disabled={saving}>
					{saving ? 'Saving…' : 'Save'}
				</button>
			</div>
		</form>
	</section>

	<section id="account" class="mwap-card" aria-labelledby="mwap-account-heading">
		<h2 id="mwap-account-heading" class="section-title">Account &amp; Sessions</h2>
		<p class="account-summary">
			Signed in as <strong>{activeUser?.email || 'current user'}</strong>
			{#if activeUser?.role}
				<span class="mwap-pill">{activeUser.role}</span>
			{/if}
		</p>
		<div class="account-actions">
			<button type="button" class="mwap-btn" disabled={loggingOut} onclick={handleLogout}>
				{loggingOut ? 'Logging out…' : 'Logout'}
			</button>
			<button
				type="button"
				class="mwap-btn mwap-btn-danger"
				disabled={loggingOutAll}
				onclick={handleLogoutAll}
			>
				{loggingOutAll ? 'Signing out…' : 'Sign out all devices'}
			</button>
		</div>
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
	.profile-settings-stack {
		display: grid;
		gap: var(--sp-4);
	}
	.section-title {
		margin-block-start: 0;
		margin-block-end: var(--sp-4);
		font-size: var(--text-lg);
	}
	.feedback {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		font-size: var(--text-sm);
		font-weight: 600;
		margin-bottom: var(--sp-4);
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
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-4);
		margin-bottom: var(--sp-4);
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
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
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
		display: grid;
		gap: var(--sp-3);
	}
	.field {
		display: grid;
		gap: var(--sp-1);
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
	.tz-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.tz-row .mwap-input {
		flex: 1 1 200px;
	}
	.form-actions {
		display: flex;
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
	}
	.account-summary strong {
		color: var(--text);
	}
	.account-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
</style>
