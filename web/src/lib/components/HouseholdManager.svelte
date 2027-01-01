<script lang="ts">
	import { onMount } from 'svelte';
	import {
		apiFetch,
		ApiError,
		fmtDateTime,
		type HouseholdMember,
		type HouseholdRecord,
		type HouseholdResponse,
		type PendingHouseholdInvite
	} from '$lib/api';
	import { appState } from '$lib/state.svelte';

	let loading = $state(true);
	let household = $state<HouseholdRecord | null>(null);
	let members = $state<HouseholdMember[]>([]);
	let activeMemberCount = $state(0);
	let canTransferOwner = $state(false);
	let pendingInvites = $state<PendingHouseholdInvite[]>([]);

	let createName = $state('My Household');
	let creating = $state(false);
	let editName = $state('');
	let selectedOwnerId = $state('');
	let savingSettings = $state(false);
	let inviteEmail = $state('');
	let inviting = $state(false);
	let busyMemberId = $state<number | null>(null);
	let busyInviteId = $state<number | null>(null);

	let activeMembers = $derived(members.filter((m) => m.status === 'active' && m.user_id));

	async function loadHousehold() {
		loading = true;
		try {
			const res = await apiFetch<HouseholdResponse>('/api/household');
			household = res.household ?? null;
			members = Array.isArray(res.members) ? res.members : [];
			activeMemberCount = Number(res.active_member_count || 0);
			canTransferOwner = Boolean(res.can_transfer_owner);
			pendingInvites = Array.isArray(res.pending_invites) ? res.pending_invites : [];
			if (household) {
				editName = household.name || 'Household';
				selectedOwnerId = household.owner_user_id || '';
			}
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to load household settings',
				'err'
			);
		} finally {
			loading = false;
		}
	}

	async function createHousehold(e: SubmitEvent) {
		e.preventDefault();
		creating = true;
		try {
			await apiFetch('/api/household', {
				method: 'POST',
				body: JSON.stringify({ name: createName.trim() || 'Household' })
			});
			appState.notify('Household created! You can now invite household members by email.');
			appState.bumpDataVersion();
			await loadHousehold();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to create household',
				'err'
			);
		} finally {
			creating = false;
		}
	}

	async function saveHouseholdSettings(e: SubmitEvent) {
		e.preventDefault();
		if (!household) return;
		savingSettings = true;
		try {
			const payload: Record<string, string> = { name: editName.trim() || household.name };
			if (canTransferOwner && selectedOwnerId && selectedOwnerId !== household.owner_user_id) {
				payload.owner_user_id = selectedOwnerId;
			}
			await apiFetch('/api/household', {
				method: 'PATCH',
				body: JSON.stringify(payload)
			});
			appState.notify('Household settings saved');
			appState.bumpDataVersion();
			await loadHousehold();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to update household',
				'err'
			);
		} finally {
			savingSettings = false;
		}
	}

	async function inviteMember(e: SubmitEvent) {
		e.preventDefault();
		const email = inviteEmail.trim().toLowerCase();
		if (!email) return;
		inviting = true;
		try {
			await apiFetch('/api/household/invites', {
				method: 'POST',
				body: JSON.stringify({ email })
			});
			inviteEmail = '';
			appState.notify(
				`Invite created for ${email}. They will see an Accept / Decline banner upon sign-in.`
			);
			await loadHousehold();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to send household invite',
				'err'
			);
		} finally {
			inviting = false;
		}
	}

	async function removeMember(m: HouseholdMember) {
		busyMemberId = m.id;
		try {
			await apiFetch(`/api/household/members/${m.id}`, { method: 'DELETE' });
			appState.notify(
				m.is_self
					? 'Left household — your accounts are now independent.'
					: `Removed ${m.display_name || m.email}`
			);
			appState.bumpDataVersion();
			await loadHousehold();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to remove member',
				'err'
			);
		} finally {
			busyMemberId = null;
		}
	}

	async function respondInvite(inv: PendingHouseholdInvite, action: 'accept' | 'decline') {
		busyInviteId = inv.id;
		try {
			await apiFetch(`/api/household/invites/${inv.id}/${action}`, { method: 'POST' });
			appState.notify(
				action === 'accept'
					? `Joined "${inv.household_name}" household`
					: `Declined invite to "${inv.household_name}"`
			);
			appState.bumpDataVersion();
			await loadHousehold();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : `Failed to ${action} invite`,
				'err'
			);
		} finally {
			busyInviteId = null;
		}
	}

	onMount(() => {
		void loadHousehold();
	});
</script>

<section class="card stack" style="gap: 14px;">
	<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
		<div>
			<h3 class="card-title">Household &amp; Members</h3>
			<p class="card-subtitle">
				Every user starts independent. Create a household or accept an email invite to share
				accounts with <strong>Full</strong>, <strong>Obfuscated</strong>, or <strong>Balance</strong> visibility.
			</p>
		</div>
		{#if household}
			<span class="badge badge-green">
				{activeMemberCount} Active {activeMemberCount === 1 ? 'Member' : 'Members'}
			</span>
		{:else if !loading}
			<span class="badge badge-sky">Independent Account</span>
		{/if}
	</div>

	{#if pendingInvites.length > 0}
		<div class="stack" style="gap: 8px;">
			{#each pendingInvites as inv (inv.id)}
				<div class="banner banner-sky row-between" style="flex-wrap: wrap; gap: 10px;">
					<div class="stack" style="gap: 2px;">
						<strong>Pending Household Invite: {inv.household_name}</strong>
						<span class="muted" style="font-size: 12.5px;">
							Invited by {inv.invited_by_name}
							{#if inv.created_at} · {fmtDateTime(inv.created_at)}{/if}
						</span>
					</div>
					<div class="row" style="gap: 8px;">
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={busyInviteId === inv.id}
							onclick={() => respondInvite(inv, 'accept')}
						>
							Accept Invite
						</button>
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							disabled={busyInviteId === inv.id}
							onclick={() => respondInvite(inv, 'decline')}
						>
							Decline
						</button>
					</div>
				</div>
			{/each}
		</div>
	{/if}

	{#if loading}
		<p class="muted" style="margin: 0;">Loading household membership…</p>
	{:else if !household}
		<form class="stack" style="gap: 10px; max-width: 440px;" onsubmit={createHousehold}>
			<label class="stack" style="gap: 4px; font-size: 13px;">
				<span class="muted">Household Name</span>
				<input
					class="input"
					type="text"
					maxlength="120"
					placeholder="e.g. Family Household"
					bind:value={createName}
					required
				/>
			</label>
			<div>
				<button type="submit" class="btn btn-primary btn-sm" disabled={creating}>
					{creating ? 'Creating…' : 'Create Household'}
				</button>
			</div>
		</form>
	{:else}
		<!-- Household Name & Configurable Owner -->
		{#if household.is_owner}
			<form class="hh-settings-grid" onsubmit={saveHouseholdSettings}>
				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="muted">Household Name</span>
					<input class="input" type="text" maxlength="120" bind:value={editName} required />
				</label>

				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="muted">
						Household Owner {canTransferOwner ? '(Transferable)' : '(Requires 2+ active members)'}
					</span>
					<select
						class="input"
						bind:value={selectedOwnerId}
						disabled={!canTransferOwner}
					>
						{#each activeMembers as m (m.id)}
							<option value={m.user_id || ''}>
								{m.display_name || m.email} {m.role === 'owner' ? '(Current Owner)' : ''}
							</option>
						{/each}
					</select>
				</label>

				<div style="align-self: end;">
					<button type="submit" class="btn btn-primary btn-sm" disabled={savingSettings}>
						{savingSettings ? 'Saving…' : 'Save Household'}
					</button>
				</div>
			</form>
		{:else}
			<div class="banner">
				<div class="stack" style="gap: 2px; font-size: 13px;">
					<strong>{household.name}</strong>
					<span class="muted">
						Household Owner: {household.owner_name || household.owner_email || 'Owner'}
					</span>
				</div>
			</div>
		{/if}

		<!-- Invite Member Form -->
		<form class="invite-row" onsubmit={inviteMember}>
			<input
				class="input"
				type="email"
				placeholder="Invite household member by email address…"
				bind:value={inviteEmail}
				required
			/>
			<button type="submit" class="btn btn-sm" disabled={inviting || !inviteEmail.trim()}>
				{inviting ? 'Inviting…' : '+ Invite Member'}
			</button>
		</form>

		<!-- Members & Pending Invites List -->
		<div class="stack" style="gap: 8px;">
			{#each members as m (m.id)}
				<div class="member-row">
					<div class="stack" style="gap: 2px;">
						<div class="row" style="gap: 6px; flex-wrap: wrap;">
							<strong>{m.display_name || m.email}</strong>
							<span class={m.role === 'owner' ? 'badge badge-sky' : 'badge'}>
								{m.role === 'owner' ? 'Owner' : 'Member'}
							</span>
							<span class={m.status === 'active' ? 'badge badge-green' : 'badge badge-amber'}>
								{m.status === 'active' ? 'Active' : 'Pending Invite'}
							</span>
							{#if m.is_self}
								<span class="dim" style="font-size: 11.5px;">(You)</span>
							{/if}
						</div>
						<span class="dim" style="font-size: 12px;">
							{m.email}
							{#if m.joined_at} · Joined {fmtDateTime(m.joined_at)}{/if}
						</span>
					</div>

					{#if m.role !== 'owner' && (household.is_owner || m.is_self)}
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							disabled={busyMemberId === m.id}
							onclick={() => removeMember(m)}
						>
							{m.is_self ? 'Leave Household' : m.status === 'invited' ? 'Revoke Invite' : 'Remove'}
						</button>
					{/if}
				</div>
			{/each}
		</div>
	{/if}
</section>

<style>
	.hh-settings-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
		gap: 10px;
	}
	.invite-row {
		display: flex;
		gap: 8px;
		flex-wrap: wrap;
	}
	.invite-row .input {
		flex: 1 1 240px;
	}
	.member-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 8px;
		padding: 9px 12px;
		border: 1px solid var(--border);
		border-radius: 8px;
	}
</style>
