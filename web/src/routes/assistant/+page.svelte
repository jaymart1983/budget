<script lang="ts">
	import { onMount } from 'svelte';
	import { apiFetch, ApiError, fmtDateTime, fmtMoney, type AiInsight } from '$lib/api';
	import { appState } from '$lib/state.svelte';

	interface ActionLog {
		tool: string;
		summary: string;
		ok: boolean;
	}

	interface ChatMessage {
		id: number;
		role: 'user' | 'assistant';
		content: string;
		timestamp: string;
		actions?: ActionLog[];
	}

	const quickPrompts = [
		'Where did every penny go this month?',
		'Which bills crept up?',
		'Analyze our Costco/grocery receipt items',
		'How can we save $500/month?',
		'Compare our 2027 scenarios'
	];

	let messages = $state<ChatMessage[]>([
		{
			id: 1,
			role: 'assistant',
			content:
				'Hi! I have live context on your balances, monthly bills, categorized transactions, receipt line items, and scenarios — and I can also rename accounts, update bills, recategorize transactions, create rules, or spin up scenarios on command.',
			timestamp: new Date().toISOString()
		}
	]);
	let nextMsgId = 2;
	let promptInput = $state('');
	let sending = $state(false);

	let insights = $state<AiInsight[]>([]);
	let loadingInsights = $state(true);
	let generating = $state(false);

	async function loadInsights() {
		loadingInsights = true;
		try {
			const res = await apiFetch<{ items?: AiInsight[] } | AiInsight[]>('/api/ai/insights');
			insights = Array.isArray(res) ? res : (res.items ?? []);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to load AI insights', 'err');
		} finally {
			loadingInsights = false;
		}
	}

	async function sendChat(text?: string) {
		const content = (text ?? promptInput).trim();
		if (!content || sending) return;
		promptInput = '';

		const history = messages
			.slice(-10)
			.map((m) => ({ role: m.role, content: m.content }));

		messages = [
			...messages,
			{ id: nextMsgId++, role: 'user', content, timestamp: new Date().toISOString() }
		];
		sending = true;
		try {
			const res = await apiFetch<{
				reply?: string;
				message?: string;
				response?: string;
				actions_taken?: ActionLog[];
				mutated?: boolean;
			}>('/api/ai/chat', {
				method: 'POST',
				body: JSON.stringify({
					message: content,
					month: appState.month,
					current_page: '/assistant',
					allow_actions: true,
					history
				})
			});
			const reply = res.reply ?? res.message ?? res.response ?? 'No response returned.';
			const actions = Array.isArray(res.actions_taken) ? res.actions_taken : [];
			messages = [
				...messages,
				{
					id: nextMsgId++,
					role: 'assistant',
					content: reply,
					timestamp: new Date().toISOString(),
					actions
				}
			];
			if (res.mutated) {
				appState.bumpDataVersion();
				appState.notify('Gemini applied your requested updates');
			}
		} catch (err) {
			const msg =
				err instanceof ApiError
					? err.detail
					: 'Gemini request failed. Check your GEMINI_API_KEY in Settings.';
			messages = [
				...messages,
				{
					id: nextMsgId++,
					role: 'assistant',
					content: `Error: ${msg}`,
					timestamp: new Date().toISOString()
				}
			];
		} finally {
			sending = false;
		}
	}

	async function generateInsights() {
		generating = true;
		try {
			await apiFetch('/api/ai/insights/generate', {
				method: 'POST',
				body: JSON.stringify({ month: appState.month })
			});
			appState.notify('Generated fresh Gemini financial review');
			await loadInsights();
		} catch (err) {
			appState.notify(
				err instanceof ApiError
					? err.detail
					: 'Failed to generate insights. Configure GEMINI_API_KEY in Settings.',
				'err'
			);
		} finally {
			generating = false;
		}
	}

	async function updateInsight(id: number, patch: { is_read?: boolean; is_dismissed?: boolean }) {
		try {
			await apiFetch(`/api/ai/insights/${id}`, {
				method: 'PATCH',
				body: JSON.stringify(patch)
			});
			if (patch.is_dismissed) {
				insights = insights.filter((i) => i.id !== id);
			} else {
				insights = insights.map((i) => (i.id === id ? { ...i, ...patch } : i));
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update insight', 'err');
		}
	}

	let activeInsights = $derived(insights.filter((i) => !i.is_dismissed));
	let totalMonthlySavings = $derived(
		activeInsights.reduce((s, i) => s + Number(i.estimated_monthly_savings || 0), 0)
	);

	onMount(() => {
		void loadInsights();
	});
</script>

<div class="row-between">
	<div>
		<h2 style="margin: 0; font-size: 20px;">Gemini Financial Coach &amp; Insights</h2>
		<p class="card-subtitle">Live multi-turn coaching backed by your real ledger, bills, receipts &amp; scenarios</p>
	</div>
	<button
		type="button"
		class="btn btn-primary btn-sm"
		disabled={generating}
		onclick={generateInsights}
	>
		{generating ? 'Running Gemini Review…' : '✨ Generate Fresh Gemini Review'}
	</button>
</div>

<div class="coach-layout">
	<!-- Multi-turn Chat Panel -->
	<section class="card chat-panel">
		<div class="card-header">
			<div>
				<h3 class="card-title">Ask Gemini Coach</h3>
				<p class="card-subtitle">Context month: {appState.month}</p>
			</div>
			<button
				type="button"
				class="btn btn-ghost btn-xs"
				onclick={() => (messages = messages.slice(0, 1))}
			>
				Clear Chat
			</button>
		</div>

		<div class="row" style="gap: 6px; margin-bottom: 10px;">
			{#each quickPrompts as qp (qp)}
				<button
					type="button"
					class="chip"
					disabled={sending}
					onclick={() => sendChat(qp)}
				>
					{qp}
				</button>
			{/each}
		</div>

		<div class="chat-feed" aria-live="polite">
			{#each messages as msg (msg.id)}
				<div class="msg" class:user={msg.role === 'user'} class:assistant={msg.role === 'assistant'}>
					<div class="msg-meta">
						<strong>{msg.role === 'user' ? 'You' : 'Gemini Coach'}</strong>
						<span class="dim">{fmtDateTime(msg.timestamp)}</span>
					</div>
					<div class="msg-body">
						{#each msg.content.split('\n') as line, idx (idx)}
							<p>{line || '\u00A0'}</p>
						{/each}
					</div>
					{#if msg.actions && msg.actions.length > 0}
						<div class="row" style="gap: 6px; margin-top: 8px; padding-top: 7px; border-top: 1px solid var(--border);">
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
				<div class="msg assistant">
					<div class="msg-meta"><strong>Gemini Coach</strong></div>
					<p class="muted" style="margin: 0;">Analyzing your finances…</p>
				</div>
			{/if}
		</div>

		<form
			class="chat-input-row"
			onsubmit={(e) => {
				e.preventDefault();
				void sendChat();
			}}
		>
			<input
				type="text"
				placeholder="Ask about spending, bill creep, grocery prices, or savings…"
				bind:value={promptInput}
				disabled={sending}
			/>
			<button type="submit" class="btn btn-primary" disabled={sending || !promptInput.trim()}>
				{sending ? '…' : 'Send'}
			</button>
		</form>
	</section>

	<!-- AI Insights Inbox -->
	<section class="card stack">
		<div class="card-header" style="margin-bottom: 4px;">
			<div>
				<h3 class="card-title">AI Insights Inbox ({activeInsights.length})</h3>
				{#if totalMonthlySavings > 0}
					<p class="card-subtitle pos num">
						Est. potential savings: <strong>{fmtMoney(totalMonthlySavings, true)}/mo</strong>
					</p>
				{:else}
					<p class="card-subtitle">Automated savings, bill-creep &amp; unit-price findings</p>
				{/if}
			</div>
		</div>

		{#if loadingInsights && activeInsights.length === 0}
			<p class="muted">Loading insights…</p>
		{:else if activeInsights.length === 0}
			<div class="empty-state">
				No active insights yet. Click <strong>Generate Fresh Gemini Review</strong> above to scan bills, receipts, and spending!
			</div>
		{:else}
			<div class="stack" style="gap: 10px;">
				{#each activeInsights as ins (ins.id)}
					<article class="insight-item" class:unread={!ins.is_read}>
						<div class="row-between">
							<span
								class="badge"
								class:badge-red={ins.severity === 'alert'}
								class:badge-amber={ins.severity === 'warning'}
								class:badge-green={ins.severity === 'tip'}
								class:badge-sky={ins.severity === 'info'}
							>
								{ins.kind.replaceAll('_', ' ')}
							</span>
							{#if ins.estimated_monthly_savings && ins.estimated_monthly_savings > 0}
								<span class="badge badge-green num">
									Save {fmtMoney(ins.estimated_monthly_savings, true)}/mo
								</span>
							{/if}
						</div>
						<h4 style="margin: 6px 0 4px; font-size: 14px;">{ins.title}</h4>
						<p class="muted" style="margin: 0; font-size: 13px;">{ins.body}</p>
						<div class="row-between" style="margin-top: 10px;">
							<span class="dim" style="font-size: 11.5px;">{fmtDateTime(ins.created_at)}</span>
							<div class="row" style="gap: 6px;">
								{#if !ins.is_read}
									<button
										type="button"
										class="btn btn-ghost btn-xs"
										onclick={() => updateInsight(ins.id, { is_read: true })}
									>
										Mark Read
									</button>
								{/if}
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									onclick={() => updateInsight(ins.id, { is_dismissed: true, is_read: true })}
								>
									Dismiss
								</button>
							</div>
						</div>
					</article>
				{/each}
			</div>
		{/if}
	</section>
</div>

<style>
	.coach-layout {
		display: grid;
		grid-template-columns: 1.35fr 1fr;
		gap: 16px;
		align-items: start;
	}

	@media (max-width: 980px) {
		.coach-layout {
			grid-template-columns: 1fr;
		}
	}

	.chat-panel {
		display: flex;
		flex-direction: column;
		min-height: 540px;
	}

	.chat-feed {
		flex: 1;
		display: flex;
		flex-direction: column;
		gap: 10px;
		overflow-y: auto;
		max-height: 460px;
		padding: 8px 4px;
		margin-bottom: 12px;
	}

	.msg {
		padding: 11px 13px;
		border-radius: 12px;
		border: 1px solid var(--border);
		max-width: 92%;
	}

	.msg.user {
		align-self: flex-end;
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}

	.msg.assistant {
		align-self: flex-start;
		background: var(--surface-2);
	}

	.msg-meta {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		font-size: 11.5px;
		margin-bottom: 5px;
	}

	.msg-body p {
		margin: 0 0 4px;
		font-size: 13.5px;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.msg-body p:last-child {
		margin-bottom: 0;
	}

	.chat-input-row {
		display: flex;
		gap: 8px;
	}

	.chat-input-row input {
		flex: 1;
	}

	.insight-item {
		background: var(--surface-2);
		border: 1px solid var(--border);
		border-radius: 12px;
		padding: 13px 14px;
	}

	.insight-item.unread {
		border-left: 3px solid var(--emerald);
	}
</style>
