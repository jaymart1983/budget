<script module lang="ts">
	export interface AiComposerModel {
		/** Stable identifier sent in `onSend({ model })` and bound to `selectedModel`. */
		id: string;
		/** Primary display name, e.g. "Gemini 2.5 Flash". */
		label: string;
		/** Optional muted tier/variant label shown next to `label`, e.g. "High" or "Pro". */
		tier?: string;
		/** Optional secondary description shown inside the model selector dropdown. */
		description?: string;
	}

	let composerInstanceSeq = 0;
</script>

<script lang="ts">
	import type { Snippet } from 'svelte';

	interface SpeechRecognitionAlternativeLike {
		transcript: string;
	}

	interface SpeechRecognitionResultLike {
		readonly isFinal: boolean;
		readonly length: number;
		[index: number]: SpeechRecognitionAlternativeLike;
	}

	interface SpeechRecognitionEventLike extends Event {
		readonly resultIndex: number;
		readonly results: {
			readonly length: number;
			[index: number]: SpeechRecognitionResultLike;
		};
	}

	interface SpeechRecognitionLike extends EventTarget {
		continuous: boolean;
		interimResults: boolean;
		lang: string;
		onresult: ((event: SpeechRecognitionEventLike) => void) | null;
		onerror: ((event: Event) => void) | null;
		onend: (() => void) | null;
		start: () => void;
		stop: () => void;
		abort: () => void;
	}

	type SpeechRecognitionConstructor = new () => SpeechRecognitionLike;

	interface WindowWithSpeech extends Window {
		SpeechRecognition?: SpeechRecognitionConstructor;
		webkitSpeechRecognition?: SpeechRecognitionConstructor;
	}

	interface Props {
		/** Bindable prompt text. */
		value?: string;
		/** Bindable list of attached files. */
		attachments?: File[];
		/** Prompt textarea placeholder text. */
		placeholder?: string;
		/** Disables input, attachments, and submission. */
		disabled?: boolean;
		/** Active streaming/generating state (shows circular stop button when `onStop` is provided, else spinner). */
		loading?: boolean;
		/** Configurable model list; 1 model renders a clean static badge, >1 renders a dropdown selector. */
		models?: AiComposerModel[];
		/** Bindable selected model id (defaults to `models[0]?.id` when unset). */
		selectedModel?: string;
		/** Enable `+` attachment button, drag-and-drop, and clipboard file paste (default `true`). */
		allowAttachments?: boolean;
		/** Accepted MIME types / extensions for the hidden file input. */
		accept?: string;
		/** Allow selecting multiple files at once (default `true`). */
		multiple?: boolean;
		/** Maximum number of attached files (default `10`). */
		maxAttachments?: number;
		/** Enable Web Speech API voice dictation button when supported (default `true`). */
		allowVoice?: boolean;
		/** Optional BCP-47 speech recognition language (defaults to browser language or `en-US`). */
		voiceLang?: string;
		/** Accessible label for the prompt textarea. */
		ariaLabel?: string;
		/** Called on Enter or Send click with trimmed text, attached files, and selected model id. */
		onSend?: (payload: { text: string; attachments: File[]; model: string }) => void | Promise<void>;
		/** Optional stop callback shown as a circular stop (■) button while `loading={true}`. */
		onStop?: () => void;
		/** Optional callback fired whenever files are attached via `+`, drag-and-drop, or paste. */
		onAttach?: (files: File[]) => void;
		/** Optional custom handler for clicking the `+` button (replaces the default file picker when provided). */
		onPlusClick?: () => void;
		/** Optional custom voice capture hook; keeps the microphone button visible even if Web Speech API is unavailable. */
		onVoiceAudio?: (active: boolean) => void;
		/** Optional extra controls rendered in the bottom-left toolbar after the model selector. */
		toolbarStart?: Snippet;
		/** Optional extra controls rendered in the bottom-right toolbar before the mic and send buttons. */
		toolbarEnd?: Snippet;
	}

	let {
		value = $bindable(''),
		attachments = $bindable<File[]>([]),
		placeholder = 'Ask anything...',
		disabled = false,
		loading = false,
		models = [],
		selectedModel = $bindable(''),
		allowAttachments = true,
		accept = '',
		multiple = true,
		maxAttachments = 10,
		allowVoice = true,
		voiceLang = '',
		ariaLabel = 'Prompt message',
		onSend,
		onStop,
		onAttach,
		onPlusClick,
		onVoiceAudio,
		toolbarStart,
		toolbarEnd
	}: Props = $props();

	const instanceId = ++composerInstanceSeq;
	const sparkleGradId = `mwap-ai-sparkle-${instanceId}`;
	const modelListId = `mwap-ai-models-${instanceId}`;

	let textareaEl = $state<HTMLTextAreaElement | null>(null);
	let fileInputEl = $state<HTMLInputElement | null>(null);
	let modelMenuEl = $state<HTMLDivElement | null>(null);

	let modelMenuOpen = $state(false);
	let dragging = $state(false);
	let dragDepth = 0;

	let speechSupported = $state(false);
	let isListening = $state(false);
	let interimTranscript = $state('');
	let recognition: SpeechRecognitionLike | null = null;

	const activeModel = $derived.by<AiComposerModel | null>(() => {
		if (!models || models.length === 0) return null;
		const match = models.find((m) => m.id === selectedModel);
		return match ?? models[0];
	});

	const canSend = $derived(
		!disabled && !loading && (value.trim().length > 0 || attachments.length > 0)
	);

	const showVoiceButton = $derived(allowVoice && (speechSupported || Boolean(onVoiceAudio)));

	// Keep selectedModel synced when models list is provided without an initial selection.
	$effect(() => {
		if (models.length > 0 && !models.some((m) => m.id === selectedModel)) {
			selectedModel = models[0].id;
		}
	});

	// Auto-grow borderless textarea smoothly up to 200px.
	$effect(() => {
		// Track reactive value changes.
		void value;
		if (!textareaEl) return;
		textareaEl.style.height = 'auto';
		const nextHeight = Math.min(textareaEl.scrollHeight, 200);
		textareaEl.style.height = `${Math.max(nextHeight, 24)}px`;
	});

	// Detect Web Speech API support on mount and tear down active recognition on unmount.
	$effect(() => {
		if (typeof window === 'undefined') return;
		const w = window as WindowWithSpeech;
		speechSupported = Boolean(w.SpeechRecognition || w.webkitSpeechRecognition);
		return () => {
			if (recognition) {
				try {
					recognition.abort();
				} catch {
					// ignore cleanup errors
				}
				recognition = null;
			}
		};
	});

	// Close model dropdown on outside click or Escape key.
	$effect(() => {
		if (!modelMenuOpen || typeof document === 'undefined') return;
		const onDocPointerDown = (ev: MouseEvent) => {
			if (modelMenuEl && ev.target instanceof Node && !modelMenuEl.contains(ev.target)) {
				modelMenuOpen = false;
			}
		};
		const onDocKeyDown = (ev: KeyboardEvent) => {
			if (ev.key === 'Escape') {
				modelMenuOpen = false;
			}
		};
		document.addEventListener('mousedown', onDocPointerDown);
		document.addEventListener('keydown', onDocKeyDown);
		return () => {
			document.removeEventListener('mousedown', onDocPointerDown);
			document.removeEventListener('keydown', onDocKeyDown);
		};
	});

	// Generate and revoke object URLs for image attachment previews.
	let previewUrls = $state<Map<File, string>>(new Map());
	$effect(() => {
		const next = new Map<File, string>();
		const created: string[] = [];
		if (typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
			for (const file of attachments) {
				if (file.type.startsWith('image/')) {
					const url = URL.createObjectURL(file);
					next.set(file, url);
					created.push(url);
				}
			}
		}
		previewUrls = next;
		return () => {
			for (const url of created) {
				URL.revokeObjectURL(url);
			}
		};
	});

	function formatBytes(bytes: number): string {
		if (!Number.isFinite(bytes) || bytes < 0) return '';
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
	}

	function addFiles(incoming: File[]) {
		if (!allowAttachments || disabled || incoming.length === 0) return;
		const remaining = Math.max(0, maxAttachments - attachments.length);
		const accepted = multiple ? incoming.slice(0, remaining) : incoming.slice(0, 1);
		if (accepted.length === 0) return;
		attachments = multiple ? [...attachments, ...accepted] : accepted;
		onAttach?.(accepted);
	}

	function removeAttachment(index: number) {
		attachments = attachments.filter((_, i) => i !== index);
	}

	function handlePlusClick() {
		if (disabled) return;
		if (onPlusClick) {
			onPlusClick();
			return;
		}
		fileInputEl?.click();
	}

	function handleFileChange(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const files = input.files ? Array.from(input.files) : [];
		if (files.length > 0) {
			addFiles(files);
		}
		input.value = '';
	}

	function handlePaste(event: ClipboardEvent) {
		if (!allowAttachments || disabled) return;
		const files = event.clipboardData?.files ? Array.from(event.clipboardData.files) : [];
		if (files.length > 0) {
			addFiles(files);
			const text = event.clipboardData?.getData('text/plain') ?? '';
			if (!text) {
				event.preventDefault();
			}
		}
	}

	function handleDragEnter(event: DragEvent) {
		if (!allowAttachments || disabled) return;
		if (!event.dataTransfer?.types?.includes('Files')) return;
		event.preventDefault();
		dragDepth += 1;
		dragging = true;
	}

	function handleDragOver(event: DragEvent) {
		if (!allowAttachments || disabled) return;
		if (!event.dataTransfer?.types?.includes('Files')) return;
		event.preventDefault();
	}

	function handleDragLeave(event: DragEvent) {
		if (!allowAttachments || disabled) return;
		event.preventDefault();
		dragDepth = Math.max(0, dragDepth - 1);
		if (dragDepth === 0) {
			dragging = false;
		}
	}

	function handleDrop(event: DragEvent) {
		if (!allowAttachments || disabled) return;
		event.preventDefault();
		dragDepth = 0;
		dragging = false;
		const files = event.dataTransfer?.files ? Array.from(event.dataTransfer.files) : [];
		if (files.length > 0) {
			addFiles(files);
		}
	}

	function stopSpeechRecognition() {
		if (recognition) {
			try {
				recognition.stop();
			} catch {
				// ignore stop errors
			}
		}
		isListening = false;
		interimTranscript = '';
	}

	function toggleVoice() {
		if (disabled) return;
		if (isListening) {
			stopSpeechRecognition();
			onVoiceAudio?.(false);
			return;
		}

		if (onVoiceAudio && !speechSupported) {
			isListening = true;
			onVoiceAudio(true);
			return;
		}

		if (typeof window === 'undefined') return;
		const w = window as WindowWithSpeech;
		const Ctor = w.SpeechRecognition || w.webkitSpeechRecognition;
		if (!Ctor) {
			if (onVoiceAudio) {
				isListening = true;
				onVoiceAudio(true);
			}
			return;
		}

		try {
			const rec = new Ctor();
			rec.continuous = true;
			rec.interimResults = true;
			rec.lang = voiceLang || (typeof navigator !== 'undefined' && navigator.language) || 'en-US';
			rec.onresult = (ev: SpeechRecognitionEventLike) => {
				let finalChunk = '';
				let interimChunk = '';
				for (let i = ev.resultIndex; i < ev.results.length; i += 1) {
					const res = ev.results[i];
					const transcript = res[0]?.transcript ?? '';
					if (res.isFinal) {
						finalChunk += transcript;
					} else {
						interimChunk += transcript;
					}
				}
				interimTranscript = interimChunk.trim();
				const cleaned = finalChunk.trim();
				if (cleaned) {
					const sep = value.length > 0 && !/\s$/.test(value) ? ' ' : '';
					value = `${value}${sep}${cleaned}`;
				}
			};
			rec.onerror = () => {
				isListening = false;
				interimTranscript = '';
				recognition = null;
				onVoiceAudio?.(false);
			};
			rec.onend = () => {
				const wasListening = isListening;
				isListening = false;
				interimTranscript = '';
				recognition = null;
				if (wasListening) {
					onVoiceAudio?.(false);
				}
			};
			recognition = rec;
			isListening = true;
			onVoiceAudio?.(true);
			rec.start();
		} catch {
			isListening = false;
			interimTranscript = '';
			recognition = null;
			onVoiceAudio?.(false);
		}
	}

	function selectModel(modelId: string) {
		selectedModel = modelId;
		modelMenuOpen = false;
		textareaEl?.focus();
	}

	async function submit() {
		if (!canSend) return;
		if (isListening) {
			stopSpeechRecognition();
			onVoiceAudio?.(false);
		}
		const text = value.trim();
		const files = [...attachments];
		const model = activeModel?.id ?? selectedModel;
		value = '';
		attachments = [];
		try {
			await onSend?.({ text, attachments: files, model });
		} catch (err) {
			if (!value) value = text;
			if (attachments.length === 0 && files.length > 0) attachments = files;
			throw err;
		}
	}

	function handleKeyDown(event: KeyboardEvent) {
		if (
			event.key === 'Enter' &&
			!event.shiftKey &&
			!event.ctrlKey &&
			!event.altKey &&
			!event.metaKey &&
			!event.isComposing
		) {
			event.preventDefault();
			void submit();
		}
	}
</script>

<div
	class="ai-composer-outer"
	class:dragging
	class:is-disabled={disabled}
	data-mwap-ai-composer=""
	ondragenter={handleDragEnter}
	ondragover={handleDragOver}
	ondragleave={handleDragLeave}
	ondrop={handleDrop}
	role="region"
	aria-label="AI chat composer"
>
	<div class="ai-composer-inner">
		{#if attachments.length > 0}
			<div class="ai-attachments" aria-label="Attached files">
				{#each attachments as file, index (`${file.name}-${file.size}-${index}`)}
					{@const thumb = previewUrls.get(file)}
					<div class="ai-chip">
						{#if thumb}
							<img class="ai-chip-thumb" src={thumb} alt={file.name} />
						{:else}
							<svg class="ai-chip-icon" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
								<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
								<polyline points="14 2 14 8 20 8" />
							</svg>
						{/if}
						<span class="ai-chip-name" title={file.name}>{file.name}</span>
						{#if file.size > 0}
							<span class="ai-chip-size">{formatBytes(file.size)}</span>
						{/if}
						<button
							type="button"
							class="ai-chip-remove"
							onclick={() => removeAttachment(index)}
							aria-label={`Remove ${file.name}`}
							{disabled}
						>
							<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" aria-hidden="true">
								<line x1="18" y1="6" x2="6" y2="18" />
								<line x1="6" y1="6" x2="18" y2="18" />
							</svg>
						</button>
					</div>
				{/each}
			</div>
		{/if}

		<div class="ai-prompt-row">
			<textarea
				bind:this={textareaEl}
				bind:value
				class="ai-textarea"
				rows="1"
				{placeholder}
				{disabled}
				aria-label={ariaLabel}
				onkeydown={handleKeyDown}
				onpaste={handlePaste}
			></textarea>
			{#if isListening && interimTranscript}
				<div class="ai-interim" aria-live="polite">{interimTranscript}</div>
			{/if}
		</div>

		<div class="ai-toolbar">
			<div class="ai-toolbar-left">
				{#if allowAttachments}
					<input
						bind:this={fileInputEl}
						type="file"
						{accept}
						{multiple}
						onchange={handleFileChange}
						hidden
						aria-hidden="true"
						tabindex="-1"
					/>
					<button
						type="button"
						class="ai-icon-btn ai-plus-btn"
						onclick={handlePlusClick}
						{disabled}
						aria-label="Attach files"
						title="Attach files"
					>
						<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
							<line x1="12" y1="5" x2="12" y2="19" />
							<line x1="5" y1="12" x2="19" y2="12" />
						</svg>
					</button>
				{/if}

				{#if activeModel}
					<div class="ai-model-wrap" bind:this={modelMenuEl}>
						{#if models.length > 1}
							<button
								type="button"
								class="ai-model-pill ai-model-trigger"
								onclick={() => {
									if (!disabled) modelMenuOpen = !modelMenuOpen;
								}}
								{disabled}
								aria-haspopup="listbox"
								aria-expanded={modelMenuOpen}
								aria-controls={modelListId}
								aria-label={`Model: ${activeModel.label}${activeModel.tier ? ` ${activeModel.tier}` : ''}`}
							>
								<svg class="ai-sparkle" width="16" height="16" viewBox="0 0 24 24" aria-hidden="true">
									<defs>
										<linearGradient id={sparkleGradId} x1="0%" y1="0%" x2="100%" y2="100%">
											<stop offset="0%" stop-color="#EA4335" />
											<stop offset="35%" stop-color="#FBBC05" />
											<stop offset="68%" stop-color="#34A853" />
											<stop offset="100%" stop-color="#4285F4" />
										</linearGradient>
									</defs>
									<path
										fill={`url(#${sparkleGradId})`}
										d="M12 1.8C12.9 7.6 16.4 11.1 22.2 12C16.4 12.9 12.9 16.4 12 22.2C11.1 16.4 7.6 12.9 1.8 12C7.6 11.1 11.1 7.6 12 1.8Z"
									/>
								</svg>
								<span class="ai-model-label">{activeModel.label}</span>
								{#if activeModel.tier}
									<span class="ai-model-tier">{activeModel.tier}</span>
								{/if}
								<svg
									class="ai-chevron"
									class:open={modelMenuOpen}
									width="14"
									height="14"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									stroke-width="2"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-hidden="true"
								>
									<polyline points="6 9 12 15 18 9" />
								</svg>
							</button>

							{#if modelMenuOpen}
								<div id={modelListId} class="ai-model-menu" role="listbox" aria-label="Select AI model">
									{#each models as model (model.id)}
										{@const isSelected = model.id === activeModel.id}
										<button
											type="button"
											class="ai-model-option"
											class:selected={isSelected}
											role="option"
											aria-selected={isSelected}
											onclick={() => selectModel(model.id)}
										>
											<span class="ai-model-option-main">
												<span class="ai-model-option-title">
													<span class="ai-model-label">{model.label}</span>
													{#if model.tier}
														<span class="ai-model-tier">{model.tier}</span>
													{/if}
												</span>
												{#if model.description}
													<span class="ai-model-desc">{model.description}</span>
												{/if}
											</span>
											{#if isSelected}
												<svg class="ai-check" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
													<polyline points="20 6 9 17 4 12" />
												</svg>
											{/if}
										</button>
									{/each}
								</div>
							{/if}
						{:else}
							<div class="ai-model-pill ai-model-static">
								<svg class="ai-sparkle" width="16" height="16" viewBox="0 0 24 24" aria-hidden="true">
									<defs>
										<linearGradient id={sparkleGradId} x1="0%" y1="0%" x2="100%" y2="100%">
											<stop offset="0%" stop-color="#EA4335" />
											<stop offset="35%" stop-color="#FBBC05" />
											<stop offset="68%" stop-color="#34A853" />
											<stop offset="100%" stop-color="#4285F4" />
										</linearGradient>
									</defs>
									<path
										fill={`url(#${sparkleGradId})`}
										d="M12 1.8C12.9 7.6 16.4 11.1 22.2 12C16.4 12.9 12.9 16.4 12 22.2C11.1 16.4 7.6 12.9 1.8 12C7.6 11.1 11.1 7.6 12 1.8Z"
									/>
								</svg>
								<span class="ai-model-label">{activeModel.label}</span>
								{#if activeModel.tier}
									<span class="ai-model-tier">{activeModel.tier}</span>
								{/if}
							</div>
						{/if}
					</div>
				{/if}

				{@render toolbarStart?.()}
			</div>

			<div class="ai-toolbar-right">
				{@render toolbarEnd?.()}

				{#if showVoiceButton}
					<button
						type="button"
						class="ai-icon-btn ai-mic-btn"
						class:listening={isListening}
						onclick={toggleVoice}
						{disabled}
						aria-pressed={isListening}
						aria-label={isListening ? 'Stop voice dictation' : 'Voice dictation'}
						title={isListening ? 'Stop voice dictation' : 'Voice dictation'}
					>
						<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<rect x="9" y="2.5" width="6" height="11" rx="3" />
							<path d="M5 10.5a7 7 0 0 0 14 0" />
							<line x1="12" y1="17.5" x2="12" y2="21.5" />
							<line x1="9" y1="21.5" x2="15" y2="21.5" />
						</svg>
					</button>
				{/if}

				{#if loading && onStop}
					<button
						type="button"
						class="ai-send-btn ai-stop-btn"
						onclick={onStop}
						aria-label="Stop generating"
						title="Stop generating"
					>
						<svg width="13" height="13" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
							<rect x="2.5" y="2.5" width="11" height="11" rx="2" />
						</svg>
					</button>
				{:else if loading}
					<button
						type="button"
						class="ai-send-btn ai-loading-btn"
						disabled
						aria-label="Sending..."
						title="Sending..."
					>
						<span class="ai-spinner" aria-hidden="true"></span>
					</button>
				{:else}
					<button
						type="button"
						class="ai-send-btn"
						class:ready={canSend}
						disabled={!canSend}
						onclick={() => void submit()}
						aria-label="Send message"
						title="Send message"
					>
						<svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
							<line x1="5" y1="12" x2="19" y2="12" />
							<polyline points="13 6 19 12 13 18" />
						</svg>
					</button>
				{/if}
			</div>
		</div>
	</div>
</div>

<style>
	.ai-composer-outer {
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
		max-width: 100%;
		padding: 4px;
		border-radius: 28px;
		background: color-mix(in oklab, var(--surface-subtle) 65%, transparent);
		border: 1px solid color-mix(in oklab, var(--border-subtle) 85%, transparent);
		box-shadow: var(--shadow-sm);
		transition:
			border-color var(--dur-fast, 120ms) var(--ease-out, ease-out),
			box-shadow var(--dur-fast, 120ms) var(--ease-out, ease-out),
			background var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-composer-outer:focus-within {
		border-color: color-mix(in oklab, var(--accent) 42%, var(--border-subtle));
		box-shadow: var(--shadow-md);
	}

	.ai-composer-outer.dragging {
		border-color: var(--accent);
		background: var(--accent-soft);
	}

	.ai-composer-outer.is-disabled {
		opacity: 0.65;
	}

	.ai-composer-inner {
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
		display: flex;
		flex-direction: column;
		border-radius: 24px;
		background: var(--mwap-surface, var(--surface));
		border: 1px solid var(--border-subtle);
	}

	.ai-attachments {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		padding: 12px 14px 2px;
	}

	.ai-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		max-width: 240px;
		padding: 4px 8px 4px 6px;
		border-radius: 12px;
		background: var(--surface-subtle);
		border: 1px solid var(--border-subtle);
		font-size: var(--text-xs, 0.75rem);
		color: var(--text);
	}

	.ai-chip-thumb {
		width: 20px;
		height: 20px;
		border-radius: 5px;
		object-fit: cover;
		flex-shrink: 0;
	}

	.ai-chip-icon {
		color: var(--text-muted);
		flex-shrink: 0;
	}

	.ai-chip-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: 500;
	}

	.ai-chip-size {
		color: var(--text-muted);
		flex-shrink: 0;
	}

	.ai-chip-remove {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		padding: 0;
		border: none;
		border-radius: 50%;
		background: transparent;
		color: var(--text-muted);
		cursor: pointer;
		flex-shrink: 0;
		transition: background var(--dur-fast, 120ms) var(--ease-out, ease-out), color var(--dur-fast, 120ms);
	}

	.ai-chip-remove:hover:not(:disabled) {
		background: var(--hover);
		color: var(--text);
	}

	.ai-prompt-row {
		padding: 14px 18px 4px;
		min-width: 0;
	}

	.ai-textarea {
		box-sizing: border-box;
		display: block;
		width: 100%;
		min-width: 0;
		min-height: 28px;
		max-height: 200px;
		margin: 0;
		padding: 0;
		border: none;
		outline: none;
		background: transparent;
		color: var(--text);
		font-family: var(--font-sans, inherit);
		font-size: var(--text-base, 1rem);
		line-height: 1.5;
		resize: none;
		overflow-y: auto;
	}

	.ai-textarea::placeholder {
		color: var(--text-muted);
		opacity: 1;
	}

	.ai-textarea:focus,
	.ai-textarea:focus-visible {
		outline: none;
		box-shadow: none;
	}

	.ai-interim {
		margin-top: 4px;
		font-size: var(--text-sm, 0.875rem);
		color: var(--text-muted);
		font-style: italic;
	}

	.ai-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 10px 10px 12px;
		min-width: 0;
	}

	.ai-toolbar-left,
	.ai-toolbar-right {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ai-icon-btn {
		box-sizing: border-box;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		min-width: 36px;
		min-height: 36px;
		padding: 0;
		border: none;
		border-radius: 50%;
		background: transparent;
		color: var(--text);
		cursor: pointer;
		flex-shrink: 0;
		transition:
			background var(--dur-fast, 120ms) var(--ease-out, ease-out),
			color var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-icon-btn:hover:not(:disabled) {
		background: var(--hover);
	}

	.ai-icon-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.ai-mic-btn.listening {
		color: var(--danger);
		background: var(--danger-bg);
		animation: mwap-mic-pulse 1.4s ease-in-out infinite;
	}

	@keyframes mwap-mic-pulse {
		0%,
		100% {
			box-shadow: 0 0 0 0 color-mix(in oklab, var(--danger) 35%, transparent);
		}
		50% {
			box-shadow: 0 0 0 6px color-mix(in oklab, var(--danger) 0%, transparent);
		}
	}

	.ai-model-wrap {
		position: relative;
		min-width: 0;
	}

	.ai-model-pill {
		box-sizing: border-box;
		display: inline-flex;
		align-items: center;
		gap: 7px;
		max-width: 100%;
		min-height: 36px;
		padding: 6px 10px;
		border-radius: var(--r-pill, 999px);
		border: 1px solid transparent;
		background: transparent;
		color: var(--text);
		font-size: var(--text-sm, 0.875rem);
		line-height: 1.2;
		white-space: nowrap;
	}

	.ai-model-trigger {
		cursor: pointer;
		transition:
			background var(--dur-fast, 120ms) var(--ease-out, ease-out),
			border-color var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-model-trigger:hover:not(:disabled) {
		background: var(--hover);
	}

	.ai-model-trigger:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.ai-sparkle {
		flex-shrink: 0;
	}

	.ai-model-label {
		font-weight: 500;
		color: var(--text);
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.ai-model-tier {
		color: var(--text-muted);
		font-weight: 400;
	}

	.ai-chevron {
		color: var(--text-muted);
		flex-shrink: 0;
		transition: transform var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-chevron.open {
		transform: rotate(180deg);
	}

	.ai-model-menu {
		position: absolute;
		inset-block-end: calc(100% + 8px);
		inset-inline-start: 0;
		z-index: var(--z-modal, 200);
		min-width: 220px;
		max-width: min(320px, calc(100vw - 32px));
		max-height: 280px;
		overflow-y: auto;
		padding: 6px;
		border-radius: 16px;
		background: var(--surface-raised, var(--surface));
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-md);
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.ai-model-option {
		box-sizing: border-box;
		width: 100%;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 10px;
		border: none;
		border-radius: 10px;
		background: transparent;
		color: var(--text);
		text-align: start;
		cursor: pointer;
		transition: background var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-model-option:hover {
		background: var(--hover);
	}

	.ai-model-option.selected {
		background: var(--accent-soft);
	}

	.ai-model-option-main {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}

	.ai-model-option-title {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--text-sm, 0.875rem);
	}

	.ai-model-desc {
		font-size: var(--text-xs, 0.75rem);
		color: var(--text-muted);
		white-space: normal;
	}

	.ai-check {
		color: var(--accent);
		flex-shrink: 0;
	}

	.ai-send-btn {
		box-sizing: border-box;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 36px;
		height: 36px;
		min-width: 36px;
		min-height: 36px;
		padding: 0;
		border: none;
		border-radius: 50%;
		background: color-mix(in oklab, var(--surface-subtle) 88%, var(--border-subtle));
		color: var(--text-muted);
		cursor: not-allowed;
		flex-shrink: 0;
		transition:
			background var(--dur-fast, 120ms) var(--ease-out, ease-out),
			color var(--dur-fast, 120ms) var(--ease-out, ease-out),
			transform var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.ai-send-btn.ready {
		background: var(--accent);
		color: var(--accent-ink);
		cursor: pointer;
	}

	.ai-send-btn.ready:hover {
		background: color-mix(in oklab, var(--accent) 88%, var(--text));
	}

	.ai-send-btn.ready:active {
		transform: scale(0.95);
	}

	.ai-stop-btn {
		background: var(--text);
		color: var(--surface);
		cursor: pointer;
	}

	.ai-stop-btn:hover {
		opacity: 0.9;
	}

	.ai-loading-btn {
		background: var(--accent);
		color: var(--accent-ink);
		opacity: 0.85;
	}

	.ai-spinner {
		width: 15px;
		height: 15px;
		border-radius: 50%;
		border: 2px solid color-mix(in oklab, currentColor 30%, transparent);
		border-top-color: currentColor;
		animation: mwap-ai-spin 0.75s linear infinite;
	}

	@keyframes mwap-ai-spin {
		to {
			transform: rotate(360deg);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.ai-mic-btn.listening,
		.ai-spinner {
			animation: none;
		}
	}

	@media (max-width: 520px) {
		.ai-prompt-row {
			padding: 12px 14px 4px;
		}
		.ai-toolbar {
			padding: 6px 8px 8px 10px;
		}
	}
</style>
