<script lang="ts">
	import { tick } from 'svelte';
	import { page } from '$app/stores';
	import { apiFetch, ApiError } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface ActionLog {
		tool: string;
		summary: string;
		ok: boolean;
	}

	interface DockMessage {
		id: number;
		role: 'user' | 'assistant';
		content: string;
		actions?: ActionLog[];
	}

	interface PageMeta {
		label: string;
		prompts: string[];
	}

	const PAGE_META: Record<string, PageMeta> = {
		'/': {
			label: 'Overview',
			prompts: [
				'Where did every penny go this month?',
				'How much is left to pay on WF-J and WF-CC?',
				'Top 3 ways we can save money right now'
			]
		},
		'/bills': {
			label: 'Monthly Bills',
			prompts: [
				'Which bills are still unpaid this month?',
				'Total remaining on WF-J vs WF-CC?',
				'Which recurring bills look higher than normal?'
			]
		},
		'/transactions': {
			label: 'Ledger',
			prompts: [
				'Summarize our uncategorized transactions',
				'What were our biggest charges this month?',
				'Help me create a categorization rule'
			]
		},
		'/accounts': {
			label: 'Accounts',
			prompts: [
				'Break down our net worth & debt ratio',
				'Which accounts should we clean up or rename?',
				'Summarize our Fidelity & 401(k) balances'
			]
		},
		'/scenarios': {
			label: 'Scenarios',
			prompts: [
				'Compare our saved 2026 & 2027 scenarios',
				'How much extra monthly savings can we hit?',
				'Create a new What-If scenario from baseline'
			]
		},
		'/receipts': {
			label: 'Receipts',
			prompts: [
				'Analyze our recent grocery receipt items',
				'Which items cost us the most per unit?'
			]
		},
		'/settings': {
			label: 'Settings',
			prompts: ['How is our household cash flow looking?', 'Give me a quick budget health check']
		}
	};

	let currentPath = $derived($page.url.pathname);
	let pageMeta = $derived.by((): PageMeta => {
		if (PAGE_META[currentPath]) return PAGE_META[currentPath];
		const match = Object.keys(PAGE_META).find((k) => k !== '/' && currentPath.startsWith(k));
		return match ? PAGE_META[match] : PAGE_META['/'];
	});

	let messages = $state<DockMessage[]>([
		{
			id: 1,
			role: 'assistant',
			content:
				'Hi! I can answer questions about the page you are viewing and update accounts, bills, categories, rules, or scenarios directly for you.'
		}
	]);
	let nextId = 2;
	let inputVal = $state('');
	let sending = $state(false);
	let feedEl = $state<HTMLDivElement | null>(null);

	async function scrollBottom() {
		await tick();
		if (feedEl) {
			feedEl.scrollTop = feedEl.scrollHeight;
		}
	}

	async function sendMessage(text?: string) {
		const content = (text ?? inputVal).trim();
		if (!content || sending) return;
		inputVal = '';

		const history = messages
			.slice(-10)
			.map((m) => ({ role: m.role, content: m.content }));

		messages = [...messages, { id: nextId++, role: 'user', content }];
		sending = true;
		await scrollBottom();

		try {
			const res = await apiFetch<{
				reply?: string;
				actions_taken?: ActionLog[];
				mutated?: boolean;
			}>('/api/ai/chat', {
				method: 'POST',
				body: JSON.stringify({
					message: content,
					month: appState.month,
					current_page: currentPath,
					allow_actions: true,
					history
				})
			});
			const reply = res.reply ?? 'Done.';
			const actions = Array.isArray(res.actions_taken) ? res.actions_taken : [];
			messages = [...messages, { id: nextId++, role: 'assistant', content: reply, actions }];

			if (res.mutated) {
				appState.bumpDataVersion();
				const okCount = actions.filter((a) => a.ok).length;
				appState.notify(
					okCount === 1
						? `Gemini updated: ${actions.find((a) => a.ok)?.summary ?? 'data refreshed'}`
						: `Gemini applied ${okCount} updates — page refreshed`
				);
			}
		} catch (err) {
			const msg =
				err instanceof ApiError
					? err.detail
					: 'Gemini request failed. Check your Gemini API key in Settings.';
			messages = [...messages, { id: nextId++, role: 'assistant', content: `Error: ${msg}` }];
		} finally {
			sending = false;
			await scrollBottom();
		}
	}

	function handleKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter' && !e.shiftKey) {
			e.preventDefault();
			void sendMessage();
		}
	}

	function clearChat() {
		messages = messages.slice(0, 1);
	}
</script>

<!-- Desktop Persistent Right Rail + Mobile Slide-Over Drawer -->
<aside
	class="gemini-dock"
	class:desktop-open={appState.geminiDockOpen}
	class:mobile-open={appState.geminiMobileOpen}
	aria-label="Gemini Financial Assistant"
>
	<div class="dock-header">
		<div class="row" style="gap: 8px; min-width: 0;">
			<span class="dock-spark" aria-hidden="true">✦</span>
			<div style="min-width: 0;">
				<div class="dock-title">Gemini Coach</div>
				<div class="dock-sub">
					Viewing: <strong>{pageMeta.label}</strong> · {appState.month}
				</div>
			</div>
		</div>
		<div class="row" style="gap: 4px; flex-wrap: nowrap;">
			<button type="button" class="btn btn-ghost btn-xs" title="Clear chat" onclick={clearChat}>
				Clear
			</button>
			<button
				type="button"
				class="btn btn-ghost btn-xs dock-close-desktop"
				title="Collapse Gemini panel"
				onclick={() => (appState.geminiDockOpen = false)}
			>
				✕
			</button>
			<button
				type="button"
				class="btn btn-ghost btn-xs dock-close-mobile"
				title="Close Gemini drawer"
				onclick={() => (appState.geminiMobileOpen = false)}
			>
				✕
			</button>
		</div>
	</div>

	<div class="dock-prompts">
		{#each pageMeta.prompts as qp (qp)}
			<button
				type="button"
				class="dock-chip"
				disabled={sending}
				onclick={() => sendMessage(qp)}
			>
				{qp}
			</button>
		{/each}
	</div>

	<div class="dock-feed" bind:this={feedEl} aria-live="polite">
		{#each messages as msg (msg.id)}
			<div class="dock-msg" class:user={msg.role === 'user'} class:assistant={msg.role === 'assistant'}>
				<div class="dock-msg-body">
					{#each msg.content.split('\n') as line, idx (idx)}
						{#if line.trim() === ''}
							<div style="height: 6px;"></div>
						{:else}
							<p>{line}</p>
						{/if}
					{/each}
				</div>
				{#if msg.actions && msg.actions.length > 0}
					<div class="dock-actions">
						{#each msg.actions as act, idx (idx)}
							<span class="badge" class:badge-green={act.ok} class:badge-red={!act.ok}>
								{act.ok ? '✓' : '✕'} {act.summary}
							</span>
						{/each}
					</div>
				{/if}
			</div>
		{/each}
		{#if sending}
			<div class="dock-msg assistant">
				<div class="dock-msg-body muted">Gemini is checking your live ledger…</div>
			</div>
		{/if}
	</div>

	<form
		class="dock-input-bar"
		onsubmit={(e) => {
			e.preventDefault();
			void sendMessage();
		}}
	>
		<textarea
			rows="2"
			placeholder="Ask about {pageMeta.label} or say 'rename account...', 'mark bill paid'..."
			bind:value={inputVal}
			onkeydown={handleKeydown}
			disabled={sending}
		></textarea>
		<button type="submit" class="btn btn-primary btn-sm" disabled={sending || !inputVal.trim()}>
			{sending ? '…' : 'Send'}
		</button>
	</form>
</aside>

{#if appState.geminiMobileOpen}
	<div
		class="dock-backdrop"
		role="presentation"
		onclick={() => (appState.geminiMobileOpen = false)}
	></div>
{/if}

<button
	type="button"
	class="dock-fab"
	title="Ask Gemini Coach"
	onclick={() => (appState.geminiMobileOpen = true)}
>
	<span aria-hidden="true">✦</span>
	<span>Gemini</span>
</button>

<style>
	.gemini-dock {
		position: fixed;
		top: 0;
		right: 0;
		bottom: 0;
		width: var(--gemini-dock-w, 360px);
		background: rgba(11, 18, 32, 0.96);
		backdrop-filter: blur(18px);
		-webkit-backdrop-filter: blur(18px);
		border-left: 1px solid var(--border);
		display: flex;
		flex-direction: column;
		z-index: 45;
		transform: translateX(100%);
		transition: transform 0.18s ease;
	}

	.gemini-dock.desktop-open {
		transform: translateX(0);
	}

	.dock-header {
		padding: 13px 14px;
		border-bottom: 1px solid var(--border);
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.dock-spark {
		width: 28px;
		height: 28px;
		border-radius: 9px;
		background: var(--emerald-bg);
		border: 1px solid var(--emerald-border);
		color: var(--emerald-bright);
		display: grid;
		place-items: center;
		font-size: 14px;
		flex-shrink: 0;
	}

	.dock-title {
		font-weight: 700;
		font-size: 14px;
		line-height: 1.2;
	}

	.dock-sub {
		font-size: 11.5px;
		color: var(--text-muted);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.dock-prompts {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		padding: 10px 12px;
		border-bottom: 1px solid var(--border);
		background: rgba(15, 23, 42, 0.45);
	}

	.dock-chip {
		background: var(--surface-2);
		border: 1px solid var(--border);
		color: var(--text-muted);
		font-size: 11.5px;
		padding: 5px 9px;
		border-radius: 999px;
		cursor: pointer;
		text-align: left;
		transition: background 0.14s ease, color 0.14s ease, border-color 0.14s ease;
	}

	.dock-chip:hover:not(:disabled) {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
		color: var(--emerald-bright);
	}

	.dock-feed {
		flex: 1;
		overflow-y: auto;
		padding: 12px;
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.dock-msg {
		max-width: 94%;
		padding: 9px 11px;
		border-radius: 12px;
		font-size: 13px;
		line-height: 1.45;
		border: 1px solid var(--border);
	}

	.dock-msg.user {
		align-self: flex-end;
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}

	.dock-msg.assistant {
		align-self: flex-start;
		background: var(--surface-2);
	}

	.dock-msg-body p {
		margin: 0;
		word-break: break-word;
	}

	.dock-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
		margin-top: 8px;
		padding-top: 7px;
		border-top: 1px solid var(--border);
	}

	.dock-input-bar {
		padding: 10px 12px calc(12px + env(safe-area-inset-bottom, 0px));
		border-top: 1px solid var(--border);
		display: flex;
		gap: 8px;
		align-items: flex-end;
		background: rgba(7, 13, 24, 0.72);
	}

	.dock-input-bar textarea {
		flex: 1;
		resize: none;
		min-height: 44px;
		max-height: 110px;
		font-size: 13px;
		padding: 8px 10px;
	}

	.dock-close-mobile,
	.dock-fab,
	.dock-backdrop {
		display: none;
	}

	@media (max-width: 1180px) {
		.gemini-dock {
			width: min(390px, 94vw);
			z-index: 80;
			transform: translateX(100%);
		}

		.gemini-dock.desktop-open {
			transform: translateX(100%);
		}

		.gemini-dock.mobile-open {
			transform: translateX(0);
		}

		.dock-close-desktop {
			display: none;
		}

		.dock-close-mobile {
			display: inline-flex;
		}

		.dock-backdrop {
			display: block;
			position: fixed;
			inset: 0;
			z-index: 75;
			background: rgba(2, 6, 23, 0.65);
			backdrop-filter: blur(4px);
		}

		.dock-fab {
			position: fixed;
			right: 16px;
			bottom: calc(var(--bottomnav-h) + env(safe-area-inset-bottom, 0px) + 14px);
			z-index: 60;
			display: inline-flex;
			align-items: center;
			gap: 6px;
			padding: 10px 15px;
			border-radius: 999px;
			background: var(--emerald);
			color: #032217;
			font-weight: 700;
			font-size: 13.5px;
			border: none;
			box-shadow: 0 8px 24px rgba(16, 185, 129, 0.38);
			cursor: pointer;
		}
	}

	@media (min-width: 861px) and (max-width: 1180px) {
		.dock-fab {
			bottom: 20px;
		}
	}
</style>
