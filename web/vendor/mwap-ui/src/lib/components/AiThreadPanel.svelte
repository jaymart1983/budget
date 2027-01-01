<script lang="ts">
	import { apiFetch } from '../api.js';
	import { createStreamHub } from '../stream.js';
	import AiChatComposer, { type AiComposerModel } from './AiChatComposer.svelte';
	import SafeMarkdown from './SafeMarkdown.svelte';

	interface Props {
		placeholder?: string;
		models?: AiComposerModel[];
		selectedModel?: string;
		allowAttachments?: boolean;
		onAttach?: (files: File[]) => void;
	}

	let {
		placeholder = 'Ask anything...',
		models = [],
		selectedModel = $bindable(''),
		allowAttachments,
		onAttach
	}: Props = $props();

	interface ThreadItem {
		id: string;
		title: string;
		status: 'active' | 'waiting_approval' | 'archived';
		unread_count: number;
		updated_at: string;
	}

	interface MessageItem {
		id: string;
		role: 'user' | 'assistant' | 'tool' | 'system';
		content: string;
		created_at: string;
	}

	interface ApprovalItem {
		id: string;
		action_type: string;
		summary: string;
		status: 'pending' | 'approved' | 'denied' | 'executed' | 'failed';
	}

	let threads = $state<ThreadItem[]>([]);
	let activeId = $state<string>('');
	let messages = $state<MessageItem[]>([]);
	let approvals = $state<ApprovalItem[]>([]);
	let draft = $state('');
	let streamingText = $state('');
	let sending = $state(false);

	async function loadThreads() {
		const res = await apiFetch<{ threads: ThreadItem[] }>('/api/threads');
		threads = res.threads;
		if (!activeId && threads.length > 0) {
			await selectThread(threads[0].id);
		}
	}

	async function selectThread(id: string) {
		activeId = id;
		streamingText = '';
		const res = await apiFetch<{ messages: MessageItem[]; approvals: ApprovalItem[] }>(
			`/api/threads/${encodeURIComponent(id)}`
		);
		messages = res.messages;
		approvals = res.approvals;
	}

	async function newThread() {
		const th = await apiFetch<ThreadItem>('/api/threads', {
			method: 'POST',
			body: JSON.stringify({ title: 'New thread' })
		});
		threads = [th, ...threads];
		await selectThread(th.id);
	}

	async function handleSend({ text }: { text: string; attachments: File[]; model: string }) {
		if (!text.trim() || sending) return;
		if (!activeId) await newThread();
		sending = true;
		streamingText = '';
		try {
			await apiFetch(`/api/threads/${encodeURIComponent(activeId)}/messages`, {
				method: 'POST',
				body: JSON.stringify({ content: text.trim() })
			});
			await selectThread(activeId);
			await loadThreads();
		} finally {
			sending = false;
			streamingText = '';
		}
	}

	async function decide(id: string, decision: 'approve' | 'deny') {
		await apiFetch(`/api/approvals/${encodeURIComponent(id)}/decide`, {
			method: 'POST',
			body: JSON.stringify({ decision })
		});
		if (activeId) await selectThread(activeId);
		await loadThreads();
	}

	$effect(() => {
		void loadThreads();
		const hub = createStreamHub();
		const unsub = hub.subscribe((msg) => {
			if (msg.type === 'thread.delta') {
				const d = msg.data as { thread_id?: string; delta?: string };
				if (d.thread_id === activeId && d.delta) {
					streamingText += d.delta;
				}
			} else if (msg.type === 'thread.approval' || msg.type === 'thread.message') {
				if (activeId) void selectThread(activeId);
			}
		});
		return () => {
			unsub();
			hub.close();
		};
	});
</script>

<div class="thread-split">
	<aside class="mwap-card thread-list" aria-label="AI Threads">
		<div class="head">
			<strong>Threads</strong>
			<button type="button" class="mwap-btn mwap-btn-primary" onclick={newThread}>New</button>
		</div>
		{#each threads as th}
			<button
				type="button"
				class="thread-item"
				class:active={th.id === activeId}
				onclick={() => selectThread(th.id)}
			>
				<span>{th.title}</span>
				{#if th.status === 'waiting_approval'}
					<span class="mwap-pill warn">Approval</span>
				{/if}
			</button>
		{/each}
	</aside>

	<section class="mwap-card thread-pane" aria-label="Conversation">
		<div class="messages">
			{#each messages as m}
				<article class="msg" class:user={m.role === 'user'}>
					<div class="role">{m.role}</div>
					<SafeMarkdown content={m.content} />
				</article>
			{/each}
			{#if streamingText}
				<article class="msg">
					<div class="role">assistant (streaming…)</div>
					<SafeMarkdown content={streamingText} />
				</article>
			{/if}

			{#each approvals as ap}
				<div class="approval-card">
					<div>
						<span class="mwap-pill" class:warn={ap.status === 'pending'} class:ok={ap.status === 'executed'} class:danger={ap.status === 'denied' || ap.status === 'failed'}>
							{ap.status}
						</span>
						<strong style="margin-left:8px;">{ap.summary}</strong>
					</div>
					{#if ap.status === 'pending'}
						<div class="approval-actions">
							<button type="button" class="mwap-btn mwap-btn-primary" onclick={() => decide(ap.id, 'approve')}>
								Confirm
							</button>
							<button type="button" class="mwap-btn" onclick={() => decide(ap.id, 'deny')}>
								Deny / Discuss
							</button>
						</div>
					{/if}
				</div>
			{/each}
		</div>

		<div class="composer">
			<AiChatComposer
				bind:value={draft}
				{placeholder}
				loading={sending}
				{models}
				bind:selectedModel
				allowAttachments={allowAttachments ?? Boolean(onAttach)}
				{onAttach}
				onSend={handleSend}
			/>
		</div>
	</section>
</div>

<style>
	.thread-split {
		display: grid;
		gap: var(--sp-4);
		grid-template-columns: 260px minmax(0, 1fr);
		min-height: 70dvh;
	}
	@media (max-width: 820px) {
		.thread-split {
			grid-template-columns: 1fr;
		}
	}
	.head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		margin-bottom: var(--sp-3);
	}
	.thread-list {
		display: flex;
		flex-direction: column;
		gap: var(--sp-2);
	}
	.thread-item {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: var(--sp-2);
		text-align: start;
		min-height: var(--touch);
		padding: var(--sp-2) var(--sp-3);
		border-radius: var(--r-md);
		border: 1px solid var(--border-subtle);
		background: var(--surface-raised);
		cursor: pointer;
	}
	.thread-item.active {
		border-color: var(--accent);
		background: var(--accent-soft);
	}
	.thread-pane {
		display: flex;
		flex-direction: column;
		gap: var(--sp-3);
	}
	.messages {
		flex: 1;
		display: flex;
		flex-direction: column;
		gap: var(--sp-3);
		overflow-y: auto;
	}
	.msg {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--surface-subtle);
	}
	.msg.user {
		background: var(--accent-soft);
	}
	.role {
		font-size: var(--text-xs);
		font-weight: 700;
		text-transform: uppercase;
		color: var(--text-muted);
	}
	.approval-card {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		border: 1px solid var(--warn);
		background: var(--warn-bg);
		display: grid;
		gap: var(--sp-2);
	}
	.approval-actions {
		display: flex;
		gap: var(--sp-2);
	}
	.composer {
		display: block;
		width: 100%;
		min-width: 0;
	}
</style>
