<script lang="ts">
	import { onMount } from 'svelte';
	import { apiFetch, ApiError, copyText, fmtDateTime, fmtMoney, type Account } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface Props {
		existingAccounts?: Account[];
		compact?: boolean;
		onChanged?: () => void;
	}

	let { existingAccounts = [], compact = false, onChanged }: Props = $props();

	interface PlaidItemRecord {
		id: number;
		item_id: string;
		institution_name: string;
		env: 'sandbox' | 'production' | string;
		status: 'active' | 'needs_reauth' | 'error' | string;
		error_message?: string;
		last_synced_at?: string | null;
		owner_user_id?: string | null;
	}

	interface PlaidDiscoveredAccount {
		plaid_account_id: string;
		name: string;
		official_name?: string;
		mask?: string;
		type?: string;
		subtype?: string;
		mapped_type?: string;
		current_balance?: number;
		balance_current?: number;
		available_balance?: number | null;
		balance_available?: number | null;
		suggested_existing_account_id?: number | null;
	}

	interface MappingDraft {
		plaid_account_id: string;
		name: string;
		mask: string;
		subtype: string;
		type: string;
		current_balance: number;
		available_balance?: number | null;
		mode: 'create' | 'attach' | 'skip';
		existing_account_id: string;
		auto_matched: boolean;
		visibility: 'full' | 'obfuscated' | 'balance_only';
	}

	interface PlaidConfigResponse {
		configured: boolean;
		plaid_env: 'sandbox' | 'production';
		is_sandbox: boolean;
		plaid_client_id: string;
		has_sandbox_secret: boolean;
		has_production_secret: boolean;
		client_id_from_env?: boolean;
		sandbox_secret_from_env?: boolean;
		production_secret_from_env?: boolean;
		backed_by_env?: boolean;
		plaid_sync_interval_hours: number;
		redirect_uri?: string;
		items: PlaidItemRecord[];
	}

	// Config & items state
	let loading = $state(true);
	let configured = $state(false);
	let plaidEnv = $state<'sandbox' | 'production'>('sandbox');
	let isSandbox = $state(true);
	let clientId = $state('');
	let hasSandboxSecret = $state(false);
	let hasProductionSecret = $state(false);
	let clientIdFromEnv = $state(false);
	let sandboxSecretFromEnv = $state(false);
	let productionSecretFromEnv = $state(false);
	let sandboxSecretInput = $state('');
	let productionSecretInput = $state('');
	let syncIntervalHours = $state(6);
	let redirectUri = $state('');
	let items = $state<PlaidItemRecord[]>([]);

	// UI toggles & busy state
	let showSettings = $state(false);
	let savingConfig = $state(false);
	let linking = $state(false);
	let syncingItemId = $state<number | 'all' | null>(null);
	let testingWebhook = $state(false);
	let disconnectingId = $state<number | null>(null);
	let exportingBackup = $state(false);
	let restoringBackup = $state(false);
	let restoreInputEl = $state<HTMLInputElement | null>(null);

	let isAdmin = $derived(appState.user?.role === 'admin');
	let activeHasSecret = $derived(plaidEnv === 'production' ? hasProductionSecret : hasSandboxSecret);
	let activeSecretFromEnv = $derived(
		plaidEnv === 'production' ? productionSecretFromEnv : sandboxSecretFromEnv
	);
	let activeSecretLabel = $derived(
		plaidEnv === 'production' ? 'Production Secret' : 'Sandbox Secret'
	);
	let activeSecretValue = $derived(
		plaidEnv === 'production' ? productionSecretInput : sandboxSecretInput
	);

	function handleActiveSecretInput(e: Event) {
		const val = (e.currentTarget as HTMLInputElement).value;
		if (plaidEnv === 'production') {
			productionSecretInput = val;
		} else {
			sandboxSecretInput = val;
		}
	}

	// Account Mapping & Visibility Modal after Plaid Link success
	let mappingModalOpen = $state(false);
	let mappingItemId = $state<number | null>(null);
	let mappingInstitution = $state('');
	let mappingRows = $state<MappingDraft[]>([]);
	let savingMapping = $state(false);

	interface PlaidSDK {
		create: (opts: {
			token: string;
			receivedRedirectUri?: string;
			onSuccess: (publicToken: string, metadata: Record<string, unknown>) => void;
			onExit?: (err: Record<string, unknown> | null, metadata: Record<string, unknown>) => void;
		}) => { open: () => void; destroy?: () => void };
	}

	const OAUTH_TOKEN_STORAGE_KEY = 'plaid_oauth_link_token';
	const OAUTH_UPDATE_ITEM_KEY = 'plaid_oauth_update_item_id';

	function getPlaidSDK(): PlaidSDK | undefined {
		if (typeof window === 'undefined') return undefined;
		return (window as Window & { Plaid?: PlaidSDK }).Plaid;
	}

	async function loadPlaidConfig() {
		loading = true;
		try {
			const res = await apiFetch<PlaidConfigResponse>('/api/plaid/config');
			configured = Boolean(res.configured);
			plaidEnv = res.plaid_env === 'production' ? 'production' : 'sandbox';
			isSandbox = res.is_sandbox !== false;
			clientId = res.plaid_client_id || '';
			hasSandboxSecret = Boolean(res.has_sandbox_secret);
			hasProductionSecret = Boolean(res.has_production_secret);
			clientIdFromEnv = Boolean(res.client_id_from_env);
			sandboxSecretFromEnv = Boolean(res.sandbox_secret_from_env);
			productionSecretFromEnv = Boolean(res.production_secret_from_env);
			syncIntervalHours = res.plaid_sync_interval_hours || 6;
			redirectUri =
				res.redirect_uri ||
				(typeof window !== 'undefined' && window.location.protocol === 'https:'
					? `${window.location.origin}/accounts`
					: '');
			items = Array.isArray(res.items) ? res.items : [];
			if (!configured && compact) {
				showSettings = true;
			}
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to load Plaid status',
				'err'
			);
		} finally {
			loading = false;
		}
	}

	async function savePlaidConfig(e: SubmitEvent) {
		e.preventDefault();
		savingConfig = true;
		try {
			const payload: Record<string, unknown> = {
				plaid_env: plaidEnv,
				plaid_client_id: clientId.trim(),
				plaid_sync_interval_hours: Number(syncIntervalHours) || 6
			};
			if (plaidEnv === 'sandbox' && sandboxSecretInput.trim()) {
				payload.plaid_sandbox_secret = sandboxSecretInput.trim();
			} else if (plaidEnv === 'production' && productionSecretInput.trim()) {
				payload.plaid_production_secret = productionSecretInput.trim();
			}
			await apiFetch('/api/plaid/config', {
				method: 'PUT',
				body: JSON.stringify(payload)
			});
			sandboxSecretInput = '';
			productionSecretInput = '';
			appState.notify(
				`Plaid settings saved (${plaidEnv === 'sandbox' ? 'Sandbox Mode' : 'Production Mode'})`
			);
			await loadPlaidConfig();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to save Plaid settings',
				'err'
			);
		} finally {
			savingConfig = false;
		}
	}

	async function downloadRecoveryBackup() {
		exportingBackup = true;
		try {
			const resp = await fetch('/api/plaid/items/export', {
				method: 'GET',
				credentials: 'include'
			});
			if (!resp.ok) {
				const txt = await resp.text();
				throw new Error(txt || `Export failed (${resp.status})`);
			}
			const blob = await resp.blob();
			const url = URL.createObjectURL(blob);
			const today = new Date().toISOString().slice(0, 10);
			const a = document.createElement('a');
			a.href = url;
			a.download = `plaid-items-recovery-${today}.json`;
			document.body.appendChild(a);
			a.click();
			a.remove();
			URL.revokeObjectURL(url);
			appState.notify('Downloaded Plaid recovery backup JSON — store it in a secure password vault');
		} catch (err) {
			appState.notify(
				err instanceof Error ? err.message : 'Failed to download Plaid recovery backup',
				'err'
			);
		} finally {
			exportingBackup = false;
		}
	}

	async function handleRestoreFile(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		if (!file) return;
		restoringBackup = true;
		try {
			const text = await file.text();
			const res = await apiFetch<{
				items_restored: number;
				accounts_restored: number;
			}>('/api/plaid/items/restore', {
				method: 'POST',
				body: text
			});
			appState.notify(
				`Restored ${res.items_restored} Plaid item${res.items_restored === 1 ? '' : 's'} & ${res.accounts_restored} account${res.accounts_restored === 1 ? '' : 's'} (0 lifetime slots burned)`
			);
			appState.bumpDataVersion();
			await loadPlaidConfig();
			onChanged?.();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to restore Plaid backup JSON',
				'err'
			);
		} finally {
			restoringBackup = false;
			input.value = '';
		}
	}

	function loadPlaidLinkScript(): Promise<void> {
		if (typeof window === 'undefined') return Promise.reject(new Error('Browser required'));
		if (getPlaidSDK()) return Promise.resolve();
		return new Promise((resolve, reject) => {
			const existing = document.querySelector<HTMLScriptElement>(
				'script[src="https://cdn.plaid.com/link/v2/stable/link-initialize.js"]'
			);
			if (existing) {
				existing.addEventListener('load', () => resolve(), { once: true });
				existing.addEventListener('error', () => reject(new Error('Failed to load Plaid Link')), {
					once: true
				});
				return;
			}
			const s = document.createElement('script');
			s.src = 'https://cdn.plaid.com/link/v2/stable/link-initialize.js';
			s.async = true;
			s.onload = () => resolve();
			s.onerror = () => reject(new Error('Failed to load Plaid Link script (check network/CSP)'));
			document.head.appendChild(s);
		});
	}

	function cleanupOAuthState() {
		if (typeof window === 'undefined') return;
		try {
			window.sessionStorage.removeItem(OAUTH_TOKEN_STORAGE_KEY);
			window.sessionStorage.removeItem(OAUTH_UPDATE_ITEM_KEY);
		} catch {
			// Ignore storage restrictions
		}
		const url = new URL(window.location.href);
		if (url.searchParams.has('oauth_state_id')) {
			url.searchParams.delete('oauth_state_id');
			const cleanUrl = url.pathname + (url.searchParams.toString() ? `?${url.searchParams.toString()}` : '') + url.hash;
			window.history.replaceState({}, '', cleanUrl);
		}
	}

	async function openPlaidHandler(
		linkToken: string,
		updateItemId?: number,
		receivedRedirectUri?: string
	) {
		await loadPlaidLinkScript();
		const plaidSdk = getPlaidSDK();
		if (!plaidSdk) {
			throw new Error('Plaid Link SDK unavailable');
		}
		const createOpts: {
			token: string;
			receivedRedirectUri?: string;
			onSuccess: (publicToken: string, metadata: Record<string, unknown>) => void;
			onExit?: (err: Record<string, unknown> | null, metadata: Record<string, unknown>) => void;
		} = {
			token: linkToken,
			onSuccess: async (publicToken: string, metadata: Record<string, unknown>) => {
				cleanupOAuthState();
				if (updateItemId) {
					appState.notify('Bank connection refreshed via Plaid Update Mode');
					await syncPlaid(updateItemId);
					linking = false;
					return;
				}
				try {
					const instObj = (metadata?.institution ?? {}) as Record<string, unknown>;
					const instName = String(instObj.name || 'Plaid Institution');
					const instId = String(instObj.institution_id || '');
					const exRes = await apiFetch<{
						plaid_item_id: number;
						institution_name: string;
						accounts: PlaidDiscoveredAccount[];
					}>('/api/plaid/exchange', {
						method: 'POST',
						body: JSON.stringify({
							public_token: publicToken,
							institution_name: instName,
							institution_id: instId
						})
					});

					mappingItemId = exRes.plaid_item_id;
					mappingInstitution = exRes.institution_name || instName;
					const normInst = (instName || '').toLowerCase().trim();
					mappingRows = (exRes.accounts ?? []).map((pa) => {
						// 1. Honor server-computed institution/mask/name match suggestion
						let match: Account | undefined;
						if (pa.suggested_existing_account_id) {
							match = existingAccounts.find((ea) => ea.id === pa.suggested_existing_account_id);
						}
						// 2. Fallback client-side match by mask or institution + name overlap
						if (!match && pa.mask) {
							match = existingAccounts.find(
								(ea) => ea.last_four && ea.last_four === pa.mask && !ea.plaid_item_id
							);
						}
						if (!match && normInst) {
							const pName = (pa.name || pa.official_name || '').toLowerCase();
							match = existingAccounts.find((ea) => {
								if (ea.plaid_item_id) return false;
								const eaInst = (ea.institution_name || '').toLowerCase();
								const instHit = eaInst && (eaInst.includes(normInst) || normInst.includes(eaInst));
								const typeHit = !pa.mapped_type || ea.account_type === pa.mapped_type;
								const nameHit = pName && ea.name.toLowerCase().includes(pName.split(' ')[0]);
								return instHit && (typeHit || nameHit);
							});
						}
						return {
							plaid_account_id: pa.plaid_account_id,
							name: pa.name || pa.official_name || 'Account',
							mask: pa.mask || '',
							subtype: pa.subtype || '',
							type: pa.type || '',
							current_balance: Number(pa.balance_current ?? pa.current_balance ?? 0),
							available_balance: pa.balance_available ?? pa.available_balance ?? null,
							mode: match ? 'attach' : 'create',
							existing_account_id: match ? String(match.id) : '',
							auto_matched: Boolean(match),
							visibility: 'full'
						};
					});
					mappingModalOpen = true;
					await loadPlaidConfig();
				} catch (err) {
					appState.notify(
						err instanceof ApiError ? err.detail : 'Failed to exchange Plaid token',
						'err'
					);
				} finally {
					linking = false;
				}
			},
			onExit: (err: Record<string, unknown> | null) => {
				cleanupOAuthState();
				linking = false;
				if (err && err.display_message) {
					appState.notify(String(err.display_message), 'err');
				}
			}
		};
		if (receivedRedirectUri) {
			createOpts.receivedRedirectUri = receivedRedirectUri;
		}
		const handler = plaidSdk.create(createOpts);
		handler.open();
	}

	async function startPlaidLink(updateItemId?: number) {
		if (!configured) {
			showSettings = true;
			appState.notify('Enter your Plaid Client ID and Secret below first', 'info');
			return;
		}
		linking = true;
		try {
			const tokRes = await apiFetch<{ link_token: string; env: string }>('/api/plaid/link-token', {
				method: 'POST',
				body: JSON.stringify(updateItemId ? { plaid_item_id: updateItemId } : {})
			});

			// Stash link_token so OAuth bank redirects back to /accounts?oauth_state_id=... resume seamlessly
			if (typeof window !== 'undefined') {
				try {
					window.sessionStorage.setItem(OAUTH_TOKEN_STORAGE_KEY, tokRes.link_token);
					if (updateItemId) {
						window.sessionStorage.setItem(OAUTH_UPDATE_ITEM_KEY, String(updateItemId));
					} else {
						window.sessionStorage.removeItem(OAUTH_UPDATE_ITEM_KEY);
					}
				} catch {
					// Ignore storage restrictions
				}
			}

			await openPlaidHandler(tokRes.link_token, updateItemId);
		} catch (err) {
			cleanupOAuthState();
			linking = false;
			appState.notify(
				err instanceof ApiError
					? err.detail
					: err instanceof Error
						? err.message
						: 'Could not launch Plaid Link',
				'err'
			);
		}
	}

	async function resumePlaidOAuthIfNeeded() {
		if (typeof window === 'undefined') return;
		const params = new URLSearchParams(window.location.search);
		if (!params.has('oauth_state_id')) return;

		let savedToken = '';
		let savedUpdateItemId: number | undefined;
		try {
			savedToken = window.sessionStorage.getItem(OAUTH_TOKEN_STORAGE_KEY) || '';
			const rawUpd = window.sessionStorage.getItem(OAUTH_UPDATE_ITEM_KEY);
			if (rawUpd && Number(rawUpd) > 0) {
				savedUpdateItemId = Number(rawUpd);
			}
		} catch {
			// Ignore storage restrictions
		}
		if (!savedToken) {
			cleanupOAuthState();
			return;
		}
		linking = true;
		try {
			await openPlaidHandler(savedToken, savedUpdateItemId, window.location.href);
		} catch (err) {
			cleanupOAuthState();
			linking = false;
			appState.notify(
				err instanceof Error ? err.message : 'Could not resume Plaid OAuth flow',
				'err'
			);
		}
	}

	async function copyRedirectUri() {
		if (!redirectUri) return;
		const ok = await copyText(redirectUri);
		appState.notify(ok ? 'Copied Plaid Allowed Redirect URI' : 'Clipboard copy blocked', ok ? 'ok' : 'err');
	}

	async function submitAccountMapping(e: SubmitEvent) {
		e.preventDefault();
		if (!mappingItemId) return;
		savingMapping = true;
		try {
			const mappings = mappingRows
				.filter((r) => r.mode !== 'skip')
				.map((r) => ({
					plaid_account_id: r.plaid_account_id,
					action: r.mode,
					existing_account_id:
						r.mode === 'attach' && r.existing_account_id ? Number(r.existing_account_id) : null,
					name: r.name,
					mask: r.mask,
					type: r.type,
					subtype: r.subtype,
					current_balance: r.current_balance,
					available_balance: r.available_balance,
					visibility: r.visibility
				}));

			const res = await apiFetch<{
				mapped: number;
				sync?: { added?: number; modified?: number };
			}>(`/api/plaid/items/${mappingItemId}/map`, {
				method: 'POST',
				body: JSON.stringify({ mappings })
			});

			mappingModalOpen = false;
			mappingItemId = null;
			mappingRows = [];
			const added = res.sync?.added ?? 0;
			appState.notify(
				`Mapped ${res.mapped} Plaid account${res.mapped === 1 ? '' : 's'} & synced ${added} transactions`
			);
			appState.bumpDataVersion();
			await loadPlaidConfig();
			onChanged?.();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to save Plaid account mapping',
				'err'
			);
		} finally {
			savingMapping = false;
		}
	}

	async function syncPlaid(itemId?: number) {
		syncingItemId = itemId ?? 'all';
		try {
			const res = await apiFetch<{
				results?: Array<{ institution_name?: string; added?: number; modified?: number; error?: string }>;
			}>('/api/plaid/sync', {
				method: 'POST',
				body: JSON.stringify(itemId ? { plaid_item_id: itemId } : {})
			});
			const results = res.results ?? [];
			const added = results.reduce((s, r) => s + Number(r.added || 0), 0);
			const mod = results.reduce((s, r) => s + Number(r.modified || 0), 0);
			const errs = results.filter((r) => r.error);
			if (errs.length > 0) {
				appState.notify(`Plaid sync completed with error: ${errs[0].error}`, 'err');
			} else {
				appState.notify(`Plaid synced (${added} added, ${mod} updated)`);
			}
			appState.bumpDataVersion();
			await loadPlaidConfig();
			onChanged?.();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Plaid sync failed', 'err');
		} finally {
			syncingItemId = null;
		}
	}

	async function fireSandboxWebhook(itemId?: number) {
		testingWebhook = true;
		try {
			const res = await apiFetch<{
				ok: boolean;
				webhook_fired?: boolean;
				webhook_error?: string;
				sync?: { added?: number; modified?: number };
			}>('/api/plaid/sandbox/fire-webhook', {
				method: 'POST',
				body: JSON.stringify(itemId ? { plaid_item_id: itemId } : {})
			});
			if (res.webhook_error) {
				appState.notify(`Sandbox webhook returned: ${res.webhook_error}`, 'err');
			} else {
				appState.notify(
					`Sandbox SYNC_UPDATES_AVAILABLE webhook fired (${res.sync?.added ?? 0} added, ${res.sync?.modified ?? 0} updated)`
				);
			}
			appState.bumpDataVersion();
			await loadPlaidConfig();
			onChanged?.();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to fire Sandbox webhook',
				'err'
			);
		} finally {
			testingWebhook = false;
		}
	}

	async function disconnectItem(item: PlaidItemRecord) {
		disconnectingId = item.id;
		try {
			await apiFetch(`/api/plaid/items/${item.id}`, { method: 'DELETE' });
			appState.notify(`Disconnected ${item.institution_name} from Plaid`);
			await loadPlaidConfig();
			onChanged?.();
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to disconnect Plaid item',
				'err'
			);
		} finally {
			disconnectingId = null;
		}
	}

	onMount(() => {
		void loadPlaidConfig();
		void resumePlaidOAuthIfNeeded();
	});
</script>

<section class="card stack plaid-panel" style="gap: 12px;">
	<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
		<div class="row" style="gap: 8px; flex-wrap: wrap; align-items: center;">
			<strong style="font-size: 15px;">Plaid Bank Sync (24-Month History &amp; Webhooks)</strong>
			{#if isSandbox}
				<span class="badge badge-amber" title="Plaid Sandbox uses zero lifetime Production Item slots">
					SANDBOX MODE — 0 Lifetime Slots Used
				</span>
			{:else}
				<span class="badge badge-green">PRODUCTION MODE</span>
			{/if}
			<span class={configured ? 'badge badge-sky' : 'badge'}>
				{configured ? `${items.length} Connected` : 'Credentials Needed'}
			</span>
		</div>

		<div class="row" style="gap: 8px; flex-wrap: wrap;">
			<button
				type="button"
				class="btn btn-primary btn-xs"
				disabled={linking || loading}
				onclick={() => startPlaidLink()}
			>
				{linking ? 'Opening Plaid Link…' : '+ Connect Bank with Plaid'}
			</button>
			{#if items.length > 0}
				<button
					type="button"
					class="btn btn-xs"
					disabled={syncingItemId !== null}
					onclick={() => syncPlaid()}
				>
					{syncingItemId === 'all' ? 'Syncing…' : 'Sync All Plaid'}
				</button>
			{/if}
			{#if isSandbox && items.length > 0}
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					disabled={testingWebhook}
					title="Fires /sandbox/item/fire_webhook (SYNC_UPDATES_AVAILABLE) and runs incremental sync"
					onclick={() => fireSandboxWebhook()}
				>
					{testingWebhook ? 'Testing…' : 'Fire Sandbox Test Webhook'}
				</button>
			{/if}
			<button
				type="button"
				class="btn btn-ghost btn-xs"
				onclick={() => (showSettings = !showSettings)}
			>
				{showSettings ? 'Hide Plaid Settings' : 'Plaid API Settings'}
			</button>
		</div>
	</div>

	{#if items.length > 0}
		<div class="stack" style="gap: 8px;">
			{#each items as item (item.id)}
				<div class="plaid-item-row">
					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<strong>{item.institution_name}</strong>
						<span class={item.env === 'sandbox' ? 'badge badge-amber' : 'badge badge-green'}>
							{item.env}
						</span>
						<span
							class={item.status === 'active'
								? 'badge badge-green'
								: item.status === 'needs_reauth'
									? 'badge badge-amber'
									: 'badge badge-red'}
						>
							{item.status === 'needs_reauth' ? 'Needs Re-auth' : item.status}
						</span>
						{#if item.last_synced_at}
							<span class="dim" style="font-size: 12px;">
								Synced {fmtDateTime(item.last_synced_at)}
							</span>
						{/if}
						{#if item.error_message}
							<span class="neg" style="font-size: 12px;">{item.error_message}</span>
						{/if}
					</div>
					<div class="row" style="gap: 6px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-xs"
							disabled={syncingItemId !== null}
							onclick={() => syncPlaid(item.id)}
						>
							{syncingItemId === item.id ? 'Syncing…' : 'Sync'}
						</button>
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							disabled={linking}
							onclick={() => startPlaidLink(item.id)}
						>
							Re-auth
						</button>
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							disabled={disconnectingId === item.id}
							onclick={() => disconnectItem(item)}
						>
							{disconnectingId === item.id ? 'Removing…' : 'Disconnect'}
						</button>
					</div>
				</div>
			{/each}
		</div>
	{:else if !loading}
		<p class="muted" style="margin: 0; font-size: 12.5px;">
			Connect checking, savings, credit card, or loan accounts directly via Plaid for 24-month
			transaction history, exact pending vs posted balances, and real-time webhooks. Start in
			<strong>Sandbox</strong> mode (0 lifetime slots used) and switch to Production when ready.
		</p>
	{/if}

	{#if showSettings}
		<form class="plaid-config-form stack" style="gap: 10px;" onsubmit={savePlaidConfig}>
			<div class="plaid-grid">
				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="muted">Environment</span>
					<select class="input" bind:value={plaidEnv}>
						<option value="sandbox">Sandbox (Free — 0 Lifetime Slots)</option>
						<option value="production">Production (Live Banks)</option>
					</select>
				</label>

				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="row" style="gap: 6px;">
						<span class="muted">Plaid Client ID</span>
						{#if clientIdFromEnv}
							<span class="badge badge-sky" style="font-size: 10px;">Backed by env</span>
						{/if}
					</span>
					<input
						class="input"
						type="text"
						placeholder={clientIdFromEnv ? 'Backed by PLAID_CLIENT_ID env' : 'Enter Plaid client_id'}
						bind:value={clientId}
					/>
				</label>

				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="row" style="gap: 6px; flex-wrap: wrap;">
						<span class="muted">
							{activeSecretLabel}
							{activeHasSecret ? '(Saved — leave blank to keep)' : ''}
						</span>
						{#if activeSecretFromEnv}
							<span class="badge badge-sky" style="font-size: 10px;">Backed by env</span>
						{/if}
					</span>
					<input
						class="input"
						type="password"
						autocomplete="new-password"
						placeholder={activeHasSecret
							? activeSecretFromEnv
								? '•••••••• (backed by env)'
								: '•••••••• (encrypted)'
							: `Enter ${activeSecretLabel}`}
						value={activeSecretValue}
						oninput={handleActiveSecretInput}
					/>
				</label>

				<label class="stack" style="gap: 4px; font-size: 12.5px;">
					<span class="muted">Auto-Sync Interval (Hours)</span>
					<input
						class="input"
						type="number"
						min="1"
						max="24"
						bind:value={syncIntervalHours}
					/>
				</label>
			</div>

			{#if redirectUri}
				<div class="plaid-redirect-hint row-between" style="flex-wrap: wrap; gap: 8px;">
					<div class="stack" style="gap: 2px; min-width: 0;">
						<span class="muted" style="font-size: 11.5px; font-weight: 600;">
							Allowed OAuth Redirect URI (Plaid Dashboard → Team Settings → API → Allowed redirect URIs)
						</span>
						<code class="mono" style="font-size: 12px; word-break: break-all;">{redirectUri}</code>
					</div>
					<button type="button" class="btn btn-ghost btn-xs" onclick={copyRedirectUri}>
						Copy URI
					</button>
				</div>
			{/if}

			<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
				<span class="dim" style="font-size: 12px;">
					Both Sandbox &amp; Production secrets are stored independently (AES-256-GCM encrypted in PostgreSQL, env-var backed, never exposed to MCP readonly SQL).
				</span>
				<button type="submit" class="btn btn-primary btn-sm" disabled={savingConfig}>
					{savingConfig ? 'Saving…' : 'Save Plaid Settings'}
				</button>
			</div>
		</form>

		{#if isAdmin}
			<div class="plaid-recovery-box stack" style="gap: 8px;">
				{#if redirectUri}
				<div class="plaid-redirect-hint row-between" style="flex-wrap: wrap; gap: 8px;">
					<div class="stack" style="gap: 2px; min-width: 0;">
						<span class="muted" style="font-size: 11.5px; font-weight: 600;">
							Allowed OAuth Redirect URI (Plaid Dashboard → Team Settings → API → Allowed redirect URIs)
						</span>
						<code class="mono" style="font-size: 12px; word-break: break-all;">{redirectUri}</code>
					</div>
					<button type="button" class="btn btn-ghost btn-xs" onclick={copyRedirectUri}>
						Copy URI
					</button>
				</div>
			{/if}

			<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
					<div class="stack" style="gap: 2px;">
						<strong style="font-size: 13px;">
							Backup &amp; Restore Linked Plaid Items (Admin Only)
						</strong>
						<span class="dim" style="font-size: 12px;">
							Export linked Plaid item tokens to an offline password vault and restore them after
							any database or container rebuild without burning your 10 lifetime Production slots.
						</span>
					</div>
					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-xs"
							disabled={exportingBackup || items.length === 0}
							onclick={downloadRecoveryBackup}
						>
							{exportingBackup ? 'Exporting…' : 'Download Recovery Backup (.json)'}
						</button>
						<button
							type="button"
							class="btn btn-ghost btn-xs"
							disabled={restoringBackup}
							onclick={() => restoreInputEl?.click()}
						>
							{restoringBackup ? 'Restoring…' : 'Restore from Backup JSON'}
						</button>
						<input
							bind:this={restoreInputEl}
							type="file"
							accept=".json,application/json"
							style="display: none;"
							onchange={handleRestoreFile}
						/>
					</div>
				</div>
			</div>
		{/if}
	{/if}
</section>

<!-- Account Mapping & Visibility Step Modal -->
{#if mappingModalOpen}
	<div class="modal-backdrop" role="dialog" aria-modal="true" aria-label="Map Plaid Accounts">
		<div class="modal-card stack" style="gap: 14px; max-width: 760px; width: 95vw;">
			<div class="row-between">
				<div>
					<h3 style="margin: 0;">Map {mappingInstitution} Accounts &amp; Privacy</h3>
					<p class="muted" style="margin: 2px 0 0; font-size: 12.5px;">
						Attach to an existing SimpleFIN/manual account to preserve history without duplicates,
						or create a new account and choose household visibility.
					</p>
				</div>
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					onclick={() => (mappingModalOpen = false)}
				>
					Close
				</button>
			</div>

			<form class="stack" style="gap: 10px;" onsubmit={submitAccountMapping}>
				{#each mappingRows as row (row.plaid_account_id)}
					<div class="map-row">
						<div class="stack" style="gap: 2px;">
							<div class="row" style="gap: 6px; flex-wrap: wrap;">
								<strong>{row.name}</strong>
								{#if row.mask}
									<span class="dim mono" style="font-size: 12px;">••••{row.mask}</span>
								{/if}
								<span class="badge">{row.subtype || row.type || 'account'}</span>
								{#if row.auto_matched && row.mode === 'attach'}
									<span class="badge badge-green" title="Auto-matched to existing SimpleFIN/manual account">
										Auto-matched (1 Unified Record)
									</span>
								{/if}
							</div>
							<span class="num muted" style="font-size: 12.5px;">
								Current Balance: {fmtMoney(row.current_balance)}
								{#if row.available_balance != null}
									· Available: {fmtMoney(row.available_balance)}
								{/if}
							</span>
						</div>

						<div class="map-controls">
							<select class="input" aria-label="Action for {row.name}" bind:value={row.mode}>
								<option value="create">Create New Account</option>
								<option value="attach">Attach to Existing Account</option>
								<option value="skip">Skip</option>
							</select>

							{#if row.mode === 'attach'}
								<select
									class="input"
									aria-label="Existing account for {row.name}"
									bind:value={row.existing_account_id}
									required
								>
									<option value="">Select existing account…</option>
									{#each existingAccounts as ea (ea.id)}
										<option value={String(ea.id)}>
											{ea.code} — {ea.name} {ea.last_four ? `(••${ea.last_four})` : ''}
										</option>
									{/each}
								</select>
							{/if}

							{#if row.mode !== 'skip'}
								<select
									class="input"
									aria-label="Visibility for {row.name}"
									bind:value={row.visibility}
								>
									<option value="full">Full (Household)</option>
									<option value="obfuscated">Obfuscated (Blur Merchants)</option>
									<option value="balance_only">Balance Only (Hide Txs)</option>
								</select>
							{/if}
						</div>
					</div>
				{/each}

				<div class="row-between" style="margin-top: 6px;">
					<span class="dim" style="font-size: 12px;">
						Up to 24 months of history will sync immediately after saving.
					</span>
					<div class="row" style="gap: 8px;">
						<button
							type="button"
							class="btn btn-ghost btn-sm"
							onclick={() => (mappingModalOpen = false)}
						>
							Cancel
						</button>
						<button type="submit" class="btn btn-primary btn-sm" disabled={savingMapping}>
							{savingMapping ? 'Mapping & Syncing…' : 'Save Mapping & Sync History'}
						</button>
					</div>
				</div>
			</form>
		</div>
	</div>
{/if}

<style>
	.plaid-item-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: wrap;
		gap: 8px;
		padding: 8px 10px;
		border: 1px solid var(--border);
		border-radius: 8px;
		background: var(--bg-subtle, rgba(128, 128, 128, 0.04));
	}
	.plaid-config-form {
		padding-top: 10px;
		border-top: 1px solid var(--border);
	}
	.plaid-recovery-box {
		padding: 10px 12px;
		border-radius: 8px;
		border: 1px dashed var(--border);
		background: var(--bg-subtle, rgba(128, 128, 128, 0.04));
	}
	.plaid-redirect-hint {
		padding: 8px 10px;
		border-radius: 8px;
		border: 1px solid var(--border);
		background: var(--bg-subtle, rgba(128, 128, 128, 0.04));
	}
	.plaid-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(210px, 1fr));
		gap: 10px;
	}
	.modal-backdrop {
		position: fixed;
		inset: 0;
		z-index: 900;
		background: rgba(15, 23, 42, 0.55);
		display: flex;
		align-items: center;
		justify-content: center;
		padding: 16px;
	}
	.modal-card {
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 18px;
		max-height: 88vh;
		overflow-y: auto;
	}
	.map-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 10px;
		border: 1px solid var(--border);
		border-radius: 8px;
	}
	.map-controls {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		align-items: center;
	}
	.map-controls .input {
		min-width: 155px;
		font-size: 12.5px;
		padding: 5px 8px;
	}
</style>
