<script lang="ts">
	import { apiFetch } from '../api.js';
	import { createStreamHub } from '../stream.js';
	import SafeMarkdown from './SafeMarkdown.svelte';

	export interface ChatRoom {
		id: string;
		title: string;
		entity_type?: string;
		entity_id?: string;
		participant_ids: string[];
		updated_at: string;
	}

	export interface ChatMessage {
		id: string;
		room_id: string;
		sender_user_id: string;
		sender_name: string;
		sender_role?: string;
		channel: string;
		body: string;
		media_asset_ids?: string[];
		status: 'sent' | 'draft' | 'discarded';
		ai_generated?: boolean;
		created_at: string;
	}

	interface Props {
		currentUserId: string;
		senderRole?: string;
		includeDrafts?: boolean;
		initialRoomId?: string;
		onUploadMedia?: (file: File) => Promise<string>;
		onStartCall?: (room: ChatRoom) => void;
	}

	let {
		currentUserId,
		senderRole = '',
		includeDrafts = false,
		initialRoomId = '',
		onUploadMedia,
		onStartCall
	}: Props = $props();

	let rooms = $state<ChatRoom[]>([]);
	let activeRoomId = $state('');
	let messages = $state<ChatMessage[]>([]);
	let draftText = $state('');
	let pendingMediaIds = $state<string[]>([]);
	let draftEdits = $state<Record<string, string>>({});
	let sending = $state(false);
	let uploading = $state(false);
	let errorMsg = $state('');

	let activeRoom = $derived(rooms.find((r) => r.id === activeRoomId) ?? null);
	let sentMessages = $derived(messages.filter((m) => m.status === 'sent'));
	let aiDrafts = $derived(messages.filter((m) => m.status === 'draft'));

	async function loadRooms() {
		const res = await apiFetch<{ rooms: ChatRoom[] }>('/api/chat/rooms');
		rooms = res.rooms ?? [];
		if (!activeRoomId) {
			const target = initialRoomId || rooms[0]?.id || '';
			if (target) await selectRoom(target);
		}
	}

	async function selectRoom(id: string) {
		activeRoomId = id;
		const qs = includeDrafts ? '?include_drafts=1' : '';
		const res = await apiFetch<{ room: ChatRoom; messages: ChatMessage[] }>(
			`/api/chat/rooms/${encodeURIComponent(id)}/messages${qs}`
		);
		messages = res.messages ?? [];
		const edits: Record<string, string> = {};
		for (const m of messages) {
			if (m.status === 'draft') edits[m.id] = m.body;
		}
		draftEdits = edits;
	}

	async function sendMessage(e: SubmitEvent) {
		e.preventDefault();
		if (!activeRoomId || sending) return;
		if (!draftText.trim() && pendingMediaIds.length === 0) return;
		sending = true;
		errorMsg = '';
		try {
			await apiFetch(`/api/chat/rooms/${encodeURIComponent(activeRoomId)}/messages`, {
				method: 'POST',
				body: JSON.stringify({
					body: draftText.trim(),
					sender_role: senderRole,
					channel: 'app',
					media_asset_ids: pendingMediaIds
				})
			});
			draftText = '';
			pendingMediaIds = [];
			await selectRoom(activeRoomId);
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Failed to send message';
		} finally {
			sending = false;
		}
	}

	async function handleFileSelect(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		if (!file) return;
		uploading = true;
		errorMsg = '';
		try {
			let assetId = '';
			if (onUploadMedia) {
				assetId = await onUploadMedia(file);
			} else {
				const resp = await fetch('/api/media/upload', {
					method: 'POST',
					credentials: 'include',
					body: file
				});
				if (!resp.ok) throw new Error(`Upload failed (${resp.status})`);
				const data = (await resp.json()) as { id: string };
				assetId = data.id;
			}
			pendingMediaIds = [...pendingMediaIds, assetId];
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Upload failed';
		} finally {
			uploading = false;
			input.value = '';
		}
	}

	async function approveDraft(msgId: string) {
		if (!activeRoomId) return;
		await apiFetch(
			`/api/chat/rooms/${encodeURIComponent(activeRoomId)}/drafts/${encodeURIComponent(msgId)}/approve`,
			{
				method: 'POST',
				body: JSON.stringify({ body: draftEdits[msgId] ?? '' })
			}
		);
		await selectRoom(activeRoomId);
	}

	async function discardDraft(msgId: string) {
		if (!activeRoomId) return;
		await apiFetch(
			`/api/chat/rooms/${encodeURIComponent(activeRoomId)}/drafts/${encodeURIComponent(msgId)}/discard`,
			{ method: 'POST' }
		);
		await selectRoom(activeRoomId);
	}

	$effect(() => {
		void loadRooms();
		const hub = createStreamHub();
		const unsub = hub.subscribe((ev) => {
			if (ev.type === 'chat.message' || ev.type === 'chat.draft') {
				const data = ev.data as { room_id?: string };
				if (data?.room_id === activeRoomId) {
					void selectRoom(activeRoomId);
				} else {
					void loadRooms();
				}
			}
		});
		return () => {
			unsub();
			hub.close();
		};
	});
</script>

<div class="chat-layout">
	<aside class="mwap-card room-list" aria-label="Conversations">
		<div class="pane-head">
			<strong>Conversations</strong>
		</div>
		{#if rooms.length === 0}
			<p class="muted">No conversations yet.</p>
		{:else}
			{#each rooms as room}
				<button
					type="button"
					class="room-btn"
					class:active={room.id === activeRoomId}
					onclick={() => selectRoom(room.id)}
				>
					<span>{room.title}</span>
				</button>
			{/each}
		{/if}
	</aside>

	<section class="mwap-card chat-main" aria-label="Chat Messages">
		<header class="pane-head">
			<div>
				<strong>{activeRoom?.title ?? 'Select a conversation'}</strong>
			</div>
			{#if activeRoom && onStartCall}
				<button type="button" class="mwap-btn mwap-btn-primary" onclick={() => onStartCall?.(activeRoom!)}>
					Start Video Call
				</button>
			{/if}
		</header>

		{#if errorMsg}
			<div class="error-banner" role="alert">{errorMsg}</div>
		{/if}

		<div class="messages-scroll">
			{#each sentMessages as msg (msg.id)}
				<article
					class="msg-bubble"
					class:mine={msg.sender_user_id === currentUserId}
				>
					<div class="msg-meta">
						<strong>{msg.sender_name}</strong>
						{#if msg.channel && msg.channel !== 'app'}
							<span class="chan-badge">{msg.channel.toUpperCase()}</span>
						{/if}
						{#if msg.ai_generated}
							<span class="chan-badge ai">AI</span>
						{/if}
					</div>
					{#if msg.body}
						<SafeMarkdown content={msg.body} />
					{/if}
					{#if msg.media_asset_ids && msg.media_asset_ids.length > 0}
						<div class="media-strip">
							{#each msg.media_asset_ids as assetId}
								<a href="/api/media/{encodeURIComponent(assetId)}" target="_blank" rel="noreferrer" class="media-link">
									<img src="/api/media/{encodeURIComponent(assetId)}" alt="Attachment" loading="lazy" />
								</a>
							{/each}
						</div>
					{/if}
				</article>
			{/each}
		</div>

		{#if includeDrafts && aiDrafts.length > 0}
			<div class="drafts-box">
				<div class="drafts-title">AI Assistant Draft Replies (Review & Approve)</div>
				{#each aiDrafts as d (d.id)}
					<div class="draft-card">
						<textarea
							class="mwap-input"
							rows="3"
							value={draftEdits[d.id] ?? d.body}
							oninput={(e) => {
								draftEdits = { ...draftEdits, [d.id]: (e.currentTarget as HTMLTextAreaElement).value };
							}}
						></textarea>
						<div class="draft-actions">
							<button type="button" class="mwap-btn mwap-btn-primary" onclick={() => approveDraft(d.id)}>
								Approve &amp; Send
							</button>
							<button type="button" class="mwap-btn" onclick={() => discardDraft(d.id)}>
								Discard
							</button>
						</div>
					</div>
				{/each}
			</div>
		{/if}

		<form class="composer" onsubmit={sendMessage}>
			<label class="mwap-btn upload-label">
				{uploading ? 'Uploading…' : 'Attach'}
				<input type="file" accept="image/*,video/*" onchange={handleFileSelect} hidden />
			</label>
			<input
				type="text"
				class="mwap-input"
				placeholder="Write a message or reply…"
				bind:value={draftText}
				disabled={!activeRoomId || sending}
			/>
			<button type="submit" class="mwap-btn mwap-btn-primary" disabled={!activeRoomId || sending}>
				Send
			</button>
		</form>
		{#if pendingMediaIds.length > 0}
			<p class="muted">{pendingMediaIds.length} attachment(s) ready to send</p>
		{/if}
	</section>
</div>

<style>
	.chat-layout {
		display: grid;
		grid-template-columns: minmax(200px, 260px) 1fr;
		gap: var(--space-4, 1rem);
		min-height: 520px;
	}
	@media (max-width: 760px) {
		.chat-layout {
			grid-template-columns: 1fr;
		}
	}
	.pane-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding-bottom: 0.75rem;
		border-bottom: 1px solid var(--border);
		margin-bottom: 0.75rem;
	}
	.room-list {
		display: flex;
		flex-direction: column;
		gap: 0.4rem;
	}
	.room-btn {
		text-align: left;
		padding: 0.6rem 0.75rem;
		border-radius: var(--radius-md, 0.5rem);
		border: 1px solid transparent;
		background: transparent;
		color: var(--text);
		cursor: pointer;
	}
	.room-btn.active {
		background: var(--surface-2);
		border-color: var(--accent);
		font-weight: 600;
	}
	.chat-main {
		display: flex;
		flex-direction: column;
		min-height: 520px;
	}
	.messages-scroll {
		flex: 1;
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
		overflow-y: auto;
		max-height: 460px;
		padding-right: 0.25rem;
	}
	.msg-bubble {
		max-width: 82%;
		padding: 0.65rem 0.85rem;
		border-radius: var(--radius-md, 0.65rem);
		background: var(--surface-2);
		border: 1px solid var(--border);
		align-self: flex-start;
	}
	.msg-bubble.mine {
		align-self: flex-end;
		border-color: var(--accent);
	}
	.msg-meta {
		display: flex;
		align-items: center;
		gap: 0.4rem;
		font-size: 0.8rem;
		color: var(--text-muted);
		margin-bottom: 0.25rem;
	}
	.chan-badge {
		font-size: 0.7rem;
		padding: 0.1rem 0.4rem;
		border-radius: 999px;
		background: var(--surface-3, var(--border));
		color: var(--text);
	}
	.chan-badge.ai {
		background: var(--accent);
		color: var(--accent-contrast, #fff);
	}
	.media-strip {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 0.5rem;
	}
	.media-link img {
		max-width: 180px;
		max-height: 140px;
		border-radius: 0.4rem;
		object-fit: cover;
	}
	.drafts-box {
		margin-top: 0.75rem;
		padding: 0.75rem;
		border-radius: var(--radius-md, 0.5rem);
		border: 1px dashed var(--accent);
		background: var(--surface-2);
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
	}
	.drafts-title {
		font-size: 0.85rem;
		font-weight: 600;
	}
	.draft-card {
		display: flex;
		flex-direction: column;
		gap: 0.4rem;
	}
	.draft-actions {
		display: flex;
		gap: 0.5rem;
	}
	.composer {
		display: flex;
		gap: 0.5rem;
		margin-top: 0.75rem;
		padding-top: 0.75rem;
		border-top: 1px solid var(--border);
	}
	.composer input[type='text'] {
		flex: 1;
	}
	.upload-label {
		display: inline-flex;
		align-items: center;
		cursor: pointer;
	}
	.error-banner {
		color: var(--danger, #c62828);
		font-size: 0.85rem;
		margin-bottom: 0.5rem;
	}
	.muted {
		color: var(--text-muted);
		font-size: 0.85rem;
	}
</style>
