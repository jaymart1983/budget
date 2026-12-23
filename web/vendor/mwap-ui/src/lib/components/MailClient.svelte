<script lang="ts">
	import { onMount } from 'svelte';
	import { apiFetch } from '../api.js';
	import { createStreamHub } from '../stream.js';

	export interface MailAddress {
		email: string;
		name?: string;
	}

	export interface MailMailbox {
		id: string;
		address: string;
		display_name: string;
		is_shared: boolean;
		is_default: boolean;
		is_catch_all: boolean;
		unread_count?: number;
	}

	export interface MailLabel {
		id: string;
		name: string;
		color: string;
	}

	export interface MailThread {
		id: string;
		mailbox_id: string;
		mailbox_address?: string;
		subject: string;
		snippet: string;
		participants: MailAddress[];
		message_count: number;
		unread_count: number;
		is_starred: boolean;
		has_attachments: boolean;
		folder: string;
		snoozed_until?: string | null;
		label_ids: string[];
		last_message_at: string;
	}

	export interface MailMessage {
		id: string;
		thread_id: string;
		direction: 'inbound' | 'outbound';
		from_address: string;
		from_name?: string;
		to: MailAddress[];
		subject: string;
		text_body: string;
		sanitized_html?: string;
		has_remote_images?: boolean;
		delivery_status: string;
		created_at: string;
	}

	interface BootstrapData {
		email_domain: string;
		transport: string;
		mailboxes: MailMailbox[];
		labels: MailLabel[];
		counts?: {
			inbox_unread?: number;
			starred?: number;
			snoozed?: number;
			drafts?: number;
		};
	}

	let { undoDelaySeconds = 6 }: { undoDelaySeconds?: number } = $props();

	let emailDomain = $state('');
	let mailboxes = $state<MailMailbox[]>([]);
	let labels = $state<MailLabel[]>([]);
	let threads = $state<MailThread[]>([]);
	let activeFolder = $state('inbox');
	let activeMailboxId = $state('');
	let query = $state('');
	let loading = $state(false);

	let openThread = $state<MailThread | null>(null);
	let openMessages = $state<MailMessage[]>([]);
	let aiSummary = $state('');
	let summarizing = $state(false);
	let replyText = $state('');
	let sendingReply = $state(false);

	let composeOpen = $state(false);
	let composeTo = $state('');
	let composeSubject = $state('');
	let composeBody = $state('');
	let composeMailboxId = $state('');
	let sending = $state(false);

	let toast = $state<{ text: string; undoId?: string } | null>(null);

	function notify(text: string, undoId?: string) {
		toast = { text, undoId };
		setTimeout(() => {
			if (toast?.text === text) toast = null;
		}, (undoDelaySeconds + 1) * 1000);
	}

	function buildSrcdoc(fragment: string): string {
		return `<!doctype html><html lang="en"><head><meta charset="utf-8"><style>body{margin:0;padding:14px;font-family:system-ui,sans-serif;font-size:14px;line-height:1.55;color:#111827;background:#fff}img{max-width:100%;height:auto}a{color:#1d4ed8}</style></head><body>${fragment}</body></html>`;
	}

	async function loadBootstrap() {
		const data = await apiFetch<BootstrapData>('/api/mail/bootstrap');
		emailDomain = data.email_domain || '';
		mailboxes = data.mailboxes || [];
		labels = data.labels || [];
		if (!composeMailboxId && mailboxes.length > 0) {
			composeMailboxId = (mailboxes.find((m) => m.is_default) || mailboxes[0]).id;
		}
		await loadThreads();
	}

	async function loadThreads() {
		loading = true;
		try {
			const params = new URLSearchParams({ folder: activeFolder });
			if (activeMailboxId) params.set('mailbox_id', activeMailboxId);
			if (query.trim()) params.set('q', query.trim());
			const res = await apiFetch<{ threads: MailThread[] }>(`/api/mail/threads?${params.toString()}`);
			threads = res.threads || [];
		} finally {
			loading = false;
		}
	}

	async function selectThread(t: MailThread, loadRemote = false) {
		const qs = loadRemote ? '?remote_images=1' : '';
		const detail = await apiFetch<{ thread: MailThread; messages: MailMessage[] }>(
			`/api/mail/threads/${t.id}${qs}`
		);
		openThread = detail.thread;
		openMessages = detail.messages || [];
		aiSummary = '';
		if (detail.thread.unread_count > 0) {
			await apiFetch(`/api/mail/threads/${t.id}`, {
				method: 'PATCH',
				body: JSON.stringify({ is_read: true })
			});
			threads = threads.map((x) => (x.id === t.id ? { ...x, unread_count: 0 } : x));
		}
	}

	async function patchOpen(patch: Record<string, unknown>, msg: string) {
		if (!openThread) return;
		await apiFetch(`/api/mail/threads/${openThread.id}`, {
			method: 'PATCH',
			body: JSON.stringify(patch)
		});
		if (patch.folder === 'archive' || patch.folder === 'trash') openThread = null;
		notify(msg);
		await loadThreads();
	}

	async function summarizeOpen() {
		if (!openThread) return;
		summarizing = true;
		try {
			const res = await apiFetch<{ summary: string }>(`/api/mail/threads/${openThread.id}/ai/summarize`, {
				method: 'POST'
			});
			aiSummary = res.summary;
		} finally {
			summarizing = false;
		}
	}

	async function sendReply(e: SubmitEvent) {
		e.preventDefault();
		if (!openThread || !replyText.trim()) return;
		sendingReply = true;
		try {
			const last = openMessages[openMessages.length - 1];
			const to = last ? [{ email: last.from_address, name: last.from_name }] : [];
			const res = await apiFetch<{ message: MailMessage }>('/api/mail/messages', {
				method: 'POST',
				body: JSON.stringify({
					mailbox_id: openThread.mailbox_id,
					thread_id: openThread.id,
					to,
					subject: openThread.subject.toLowerCase().startsWith('re:')
						? openThread.subject
						: `Re: ${openThread.subject}`,
					text_body: replyText,
					undo_delay_seconds: undoDelaySeconds
				})
			});
			replyText = '';
			notify('Reply sending…', res.message.delivery_status === 'pending_undo' ? res.message.id : undefined);
			await selectThread(openThread);
		} finally {
			sendingReply = false;
		}
	}

	async function sendCompose(e: SubmitEvent) {
		e.preventDefault();
		const to = composeTo
			.split(/[,;]+/)
			.map((s) => s.trim())
			.filter(Boolean)
			.map((email) => ({ email }));
		if (to.length === 0) return;
		sending = true;
		try {
			const res = await apiFetch<{ message: MailMessage }>('/api/mail/messages', {
				method: 'POST',
				body: JSON.stringify({
					mailbox_id: composeMailboxId,
					to,
					subject: composeSubject.trim(),
					text_body: composeBody,
					undo_delay_seconds: undoDelaySeconds
				})
			});
			composeOpen = false;
			composeTo = '';
			composeSubject = '';
			composeBody = '';
			notify('Message sending…', res.message.delivery_status === 'pending_undo' ? res.message.id : undefined);
			await loadThreads();
		} finally {
			sending = false;
		}
	}

	async function undoMessage(id: string) {
		await apiFetch(`/api/mail/messages/${id}/undo`, { method: 'POST' });
		toast = null;
		notify('Send undone — saved to Drafts');
		await loadThreads();
	}

	onMount(() => {
		loadBootstrap().catch(() => {});
		const hub = createStreamHub();
		const off = hub.subscribe((ev) => {
			if (ev.type === 'mail.received' || ev.type === 'mail.updated' || ev.type === 'mail.status') {
				loadThreads().catch(() => {});
			}
		});
		return () => {
			off();
			hub.close();
		};
	});
</script>

<div class="mwap-mail">
	<aside class="mwap-mail-rail" aria-label="Mail folders">
		<button type="button" class="mwap-btn mwap-btn-primary" onclick={() => (composeOpen = true)}>
			Compose
		</button>
		{#each ['inbox', 'starred', 'snoozed', 'sent', 'drafts', 'all', 'trash'] as folder (folder)}
			<button
				type="button"
				class="mwap-mail-nav"
				class:active={activeFolder === folder}
				onclick={() => {
					activeFolder = folder;
					openThread = null;
					loadThreads();
				}}
			>
				{folder}
			</button>
		{/each}
		{#if mailboxes.length > 0}
			<div class="mwap-mail-section">Mailboxes (@{emailDomain})</div>
			<button
				type="button"
				class="mwap-mail-nav"
				class:active={activeMailboxId === ''}
				onclick={() => {
					activeMailboxId = '';
					loadThreads();
				}}
			>
				All Mailboxes
			</button>
			{#each mailboxes as mb (mb.id)}
				<button
					type="button"
					class="mwap-mail-nav"
					class:active={activeMailboxId === mb.id}
					onclick={() => {
						activeMailboxId = mb.id;
						loadThreads();
					}}
				>
					{mb.address}
				</button>
			{/each}
		{/if}
	</aside>

	<section class="mwap-mail-main">
		<form
			class="mwap-mail-search"
			onsubmit={(e) => {
				e.preventDefault();
				loadThreads();
			}}
		>
			<input
				type="search"
				class="mwap-input"
				aria-label="Search mail"
				bind:value={query}
				placeholder="Search mail (is:unread, from:, has:attachment)…"
			/>
			<button type="submit" class="mwap-btn">Search</button>
		</form>

		<div class="mwap-mail-split" class:reading={Boolean(openThread)}>
			<ul class="mwap-mail-list">
				{#if loading && threads.length === 0}
					<li class="mwap-mail-empty">Loading conversations…</li>
				{:else if threads.length === 0}
					<li class="mwap-mail-empty">No conversations in {activeFolder}.</li>
				{:else}
					{#each threads as t (t.id)}
						<li class="mwap-mail-item" class:unread={t.unread_count > 0}>
							<button type="button" class="mwap-mail-row-btn" onclick={() => selectThread(t)}>
								<span class="mwap-mail-subj">{t.subject}</span>
								<span class="mwap-mail-snip">{t.snippet}</span>
							</button>
						</li>
					{/each}
				{/if}
			</ul>

			{#if openThread}
				<article class="mwap-mail-reader">
					<header class="mwap-mail-reader-head">
						<h2>{openThread.subject}</h2>
						<div class="mwap-mail-actions">
							<button type="button" class="mwap-btn" onclick={() => patchOpen({ folder: 'archive' }, 'Archived')}>Archive</button>
							<button type="button" class="mwap-btn" onclick={() => patchOpen({ folder: 'trash' }, 'Moved to Trash')}>Trash</button>
							<button type="button" class="mwap-btn" disabled={summarizing} onclick={summarizeOpen}>
								{summarizing ? 'Summarizing…' : 'AI Summary'}
							</button>
							<button type="button" class="mwap-btn" onclick={() => (openThread = null)}>Close</button>
						</div>
					</header>

					{#if aiSummary}
						<p class="mwap-mail-summary">{aiSummary}</p>
					{/if}

					{#each openMessages as m (m.id)}
						<div class="mwap-card mwap-mail-msg">
							<div class="mwap-mail-msg-meta">
								<strong>{m.from_name || m.from_address}</strong>
								<span>&lt;{m.from_address}&gt;</span>
							</div>
							{#if m.has_remote_images}
								<button type="button" class="mwap-btn" onclick={() => openThread && selectThread(openThread, true)}>
									Load remote images
								</button>
							{/if}
							{#if m.sanitized_html}
								<iframe
									title={`Email from ${m.from_address}`}
									class="mwap-mail-iframe"
									sandbox="allow-popups allow-popups-to-escape-sandbox"
									srcdoc={buildSrcdoc(m.sanitized_html)}
								></iframe>
							{:else}
								<pre class="mwap-mail-text">{m.text_body}</pre>
							{/if}
						</div>
					{/each}

					<form class="mwap-mail-reply" onsubmit={sendReply}>
						<textarea class="mwap-input" rows="4" aria-label="Reply body" bind:value={replyText} placeholder="Write a reply…"></textarea>
						<button type="submit" class="mwap-btn mwap-btn-primary" disabled={sendingReply || !replyText.trim()}>
							{sendingReply ? 'Sending…' : 'Send reply'}
						</button>
					</form>
				</article>
			{/if}
		</div>
	</section>
</div>

{#if composeOpen}
	<form class="mwap-card mwap-mail-compose" onsubmit={sendCompose}>
		<div class="mwap-mail-reader-head">
			<strong>New Message</strong>
			<button type="button" class="mwap-btn" onclick={() => (composeOpen = false)}>Close</button>
		</div>
		<select class="mwap-input" aria-label="From mailbox" bind:value={composeMailboxId}>
			{#each mailboxes as mb (mb.id)}
				<option value={mb.id}>{mb.address}</option>
			{/each}
		</select>
		<input class="mwap-input" type="text" aria-label="To" bind:value={composeTo} placeholder="To: recipient@example.com" required />
		<input class="mwap-input" type="text" aria-label="Subject" bind:value={composeSubject} placeholder="Subject" />
		<textarea class="mwap-input" rows="6" aria-label="Message body" bind:value={composeBody} placeholder="Write your message…"></textarea>
		<button type="submit" class="mwap-btn mwap-btn-primary" disabled={sending}>
			{sending ? 'Sending…' : 'Send'}
		</button>
	</form>
{/if}

{#if toast}
	<div class="mwap-mail-toast" role="status" aria-live="polite">
		<span>{toast.text}</span>
		{#if toast.undoId}
			<button type="button" class="mwap-btn" onclick={() => toast?.undoId && undoMessage(toast.undoId)}>Undo</button>
		{/if}
	</div>
{/if}

<style>
	.mwap-mail {
		display: grid;
		grid-template-columns: 220px 1fr;
		gap: var(--sp-4, 16px);
		min-height: 70dvh;
	}
	.mwap-mail-rail {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}
	.mwap-mail-section {
		font-size: 0.78rem;
		font-weight: 700;
		color: var(--text-muted);
		margin-top: 10px;
		text-transform: uppercase;
	}
	.mwap-mail-nav {
		border: none;
		background: transparent;
		text-align: left;
		padding: 8px 12px;
		border-radius: 999px;
		cursor: pointer;
		text-transform: capitalize;
	}
	.mwap-mail-nav.active {
		background: var(--accent-soft);
		color: var(--accent);
		font-weight: 700;
	}
	.mwap-mail-main {
		display: flex;
		flex-direction: column;
		gap: 12px;
		min-width: 0;
	}
	.mwap-mail-search {
		display: flex;
		gap: 8px;
	}
	.mwap-mail-split {
		display: grid;
		grid-template-columns: 1fr;
		gap: 14px;
	}
	.mwap-mail-split.reading {
		grid-template-columns: minmax(260px, 38%) 1fr;
	}
	.mwap-mail-list {
		list-style: none;
		margin: 0;
		padding: 0;
		border: 1px solid var(--border-subtle);
		border-radius: var(--r-md, 10px);
		overflow: hidden;
		background: var(--surface);
	}
	.mwap-mail-item {
		border-bottom: 1px solid var(--border-subtle);
	}
	.mwap-mail-item.unread .mwap-mail-subj {
		font-weight: 700;
	}
	.mwap-mail-row-btn {
		display: flex;
		flex-direction: column;
		gap: 2px;
		width: 100%;
		padding: 10px 12px;
		border: none;
		background: transparent;
		text-align: left;
		cursor: pointer;
	}
	.mwap-mail-snip {
		font-size: 0.85rem;
		color: var(--text-muted);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.mwap-mail-empty {
		padding: 24px;
		color: var(--text-muted);
		text-align: center;
	}
	.mwap-mail-reader {
		display: flex;
		flex-direction: column;
		gap: 12px;
	}
	.mwap-mail-reader-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex-wrap: wrap;
	}
	.mwap-mail-actions {
		display: flex;
		gap: 6px;
		flex-wrap: wrap;
	}
	.mwap-mail-summary {
		padding: 10px 12px;
		border-radius: var(--r-md, 10px);
		background: var(--accent-soft);
		margin: 0;
	}
	.mwap-mail-msg {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.mwap-mail-msg-meta {
		display: flex;
		gap: 6px;
		flex-wrap: wrap;
	}
	.mwap-mail-iframe {
		width: 100%;
		min-height: 260px;
		border: 1px solid var(--border-subtle);
		border-radius: 6px;
		background: #fff;
	}
	.mwap-mail-text {
		margin: 0;
		white-space: pre-wrap;
		font-family: inherit;
	}
	.mwap-mail-reply {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}
	.mwap-mail-compose {
		position: fixed;
		right: 20px;
		bottom: 20px;
		width: min(480px, 92vw);
		display: flex;
		flex-direction: column;
		gap: 8px;
		z-index: 220;
	}
	.mwap-mail-toast {
		position: fixed;
		left: 20px;
		bottom: 20px;
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 10px 14px;
		border-radius: 10px;
		background: var(--surface-raised);
		border: 1px solid var(--border);
		box-shadow: var(--shadow-md);
		z-index: 260;
	}
	@media (max-width: 820px) {
		.mwap-mail,
		.mwap-mail-split.reading {
			grid-template-columns: 1fr;
		}
	}
</style>
