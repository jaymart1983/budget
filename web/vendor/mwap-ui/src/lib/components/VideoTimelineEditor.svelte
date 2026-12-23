<script lang="ts">
	export interface TimelineClip {
		id: string;
		name: string;
		url: string;
		duration: number;
		trimStart: number;
		trimEnd: number;
	}

	export interface TextOverlay {
		id: string;
		text: string;
		startSec: number;
		endSec: number;
		position: 'top' | 'center' | 'bottom';
	}

	export interface ExportResult {
		videoBlob: Blob;
		thumbnailBlob: Blob | null;
		projectJson: {
			clips: Array<{ name: string; trimStart: number; trimEnd: number; duration: number }>;
			overlays: TextOverlay[];
			hasVoiceover: boolean;
		};
	}

	interface Props {
		onExport?: (result: ExportResult) => Promise<void> | void;
	}

	let { onExport }: Props = $props();

	let clips = $state<TimelineClip[]>([]);
	let overlays = $state<TextOverlay[]>([]);
	let voiceoverUrl = $state<string | null>(null);
	let muteClipAudio = $state(false);

	// Camera recording state
	let recordingCamera = $state(false);
	let recordingVoice = $state(false);
	let facingMode = $state<'environment' | 'user'>('environment');
	let liveVideoEl = $state<HTMLVideoElement | null>(null);
	let canvasEl = $state<HTMLCanvasElement | null>(null);

	// Overlay form state
	let newOverlayText = $state('');
	let newOverlayStart = $state(0);
	let newOverlayEnd = $state(4);
	let newOverlayPos = $state<'top' | 'center' | 'bottom'>('bottom');

	let exporting = $state(false);
	let statusMsg = $state('');

	let camStream: MediaStream | null = null;
	let camRecorder: MediaRecorder | null = null;
	let voiceRecorder: MediaRecorder | null = null;

	let totalDuration = $derived(
		clips.reduce((sum, c) => sum + Math.max(0.2, c.trimEnd - c.trimStart), 0)
	);

	async function probeDuration(url: string): Promise<number> {
		return new Promise((resolve) => {
			const v = document.createElement('video');
			v.preload = 'metadata';
			v.onloadedmetadata = () => {
				resolve(Number.isFinite(v.duration) && v.duration > 0 ? v.duration : 5);
			};
			v.onerror = () => resolve(5);
			v.src = url;
		});
	}

	async function startCameraRecord() {
		statusMsg = '';
		camStream = await navigator.mediaDevices.getUserMedia({
			video: { facingMode },
			audio: true
		});
		if (liveVideoEl) liveVideoEl.srcObject = camStream;
		const chunks: Blob[] = [];
		camRecorder = new MediaRecorder(camStream);
		camRecorder.ondataavailable = (ev) => {
			if (ev.data.size > 0) chunks.push(ev.data);
		};
		camRecorder.onstop = async () => {
			const blob = new Blob(chunks, { type: camRecorder?.mimeType || 'video/webm' });
			const url = URL.createObjectURL(blob);
			const dur = await probeDuration(url);
			clips = [
				...clips,
				{
					id: crypto.randomUUID(),
					name: `Recorded Clip ${clips.length + 1}`,
					url,
					duration: dur,
					trimStart: 0,
					trimEnd: dur
				}
			];
			if (camStream) {
				for (const t of camStream.getTracks()) t.stop();
				camStream = null;
			}
			if (liveVideoEl) liveVideoEl.srcObject = null;
		};
		camRecorder.start();
		recordingCamera = true;
	}

	function stopCameraRecord() {
		if (camRecorder && recordingCamera) {
			camRecorder.stop();
			recordingCamera = false;
		}
	}

	async function importFiles(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const files = input.files;
		if (!files) return;
		for (const file of Array.from(files)) {
			const url = URL.createObjectURL(file);
			const dur = await probeDuration(url);
			clips = [
				...clips,
				{
					id: crypto.randomUUID(),
					name: file.name,
					url,
					duration: dur,
					trimStart: 0,
					trimEnd: dur
				}
			];
		}
		input.value = '';
	}

	function moveClip(index: number, delta: number) {
		const target = index + delta;
		if (target < 0 || target >= clips.length) return;
		const copy = [...clips];
		const [item] = copy.splice(index, 1);
		copy.splice(target, 0, item);
		clips = copy;
	}

	function removeClip(id: string) {
		clips = clips.filter((c) => c.id !== id);
	}

	function addOverlay() {
		if (!newOverlayText.trim()) return;
		overlays = [
			...overlays,
			{
				id: crypto.randomUUID(),
				text: newOverlayText.trim(),
				startSec: Number(newOverlayStart),
				endSec: Math.max(Number(newOverlayStart) + 0.5, Number(newOverlayEnd)),
				position: newOverlayPos
			}
		];
		newOverlayText = '';
	}

	function removeOverlay(id: string) {
		overlays = overlays.filter((o) => o.id !== id);
	}

	async function toggleVoiceoverRecord() {
		if (recordingVoice && voiceRecorder) {
			voiceRecorder.stop();
			recordingVoice = false;
			return;
		}
		const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
		const chunks: Blob[] = [];
		voiceRecorder = new MediaRecorder(stream);
		voiceRecorder.ondataavailable = (ev) => {
			if (ev.data.size > 0) chunks.push(ev.data);
		};
		voiceRecorder.onstop = () => {
			const blob = new Blob(chunks, { type: voiceRecorder?.mimeType || 'audio/webm' });
			voiceoverUrl = URL.createObjectURL(blob);
			for (const t of stream.getTracks()) t.stop();
		};
		voiceRecorder.start();
		recordingVoice = true;
	}

	function drawOverlays(ctx: CanvasRenderingContext2D, w: number, h: number, elapsedSec: number) {
		const active = overlays.filter((o) => elapsedSec >= o.startSec && elapsedSec <= o.endSec);
		if (active.length === 0) return;
		ctx.font = 'bold 28px system-ui, sans-serif';
		ctx.textAlign = 'center';
		for (const o of active) {
			const y = o.position === 'top' ? 56 : o.position === 'center' ? h / 2 : h - 44;
			const metrics = ctx.measureText(o.text);
			const padX = 18;
			ctx.fillStyle = 'rgba(0, 0, 0, 0.65)';
			ctx.fillRect(w / 2 - metrics.width / 2 - padX, y - 28, metrics.width + padX * 2, 40);
			ctx.fillStyle = '#ffffff';
			ctx.fillText(o.text, w / 2, y);
		}
	}

	async function renderAndExport() {
		if (clips.length === 0 || !canvasEl || exporting) return;
		exporting = true;
		statusMsg = 'Rendering multi-clip timeline…';
		try {
			const ctx = canvasEl.getContext('2d');
			if (!ctx) throw new Error('Canvas 2D unavailable');

			const audioCtx = new AudioContext();
			const dest = audioCtx.createMediaStreamDestination();
			const canvasStream = canvasEl.captureStream(30);
			const combined = new MediaStream([
				...canvasStream.getVideoTracks(),
				...dest.stream.getAudioTracks()
			]);

			const chunks: Blob[] = [];
			const recorder = new MediaRecorder(combined);
			recorder.ondataavailable = (ev) => {
				if (ev.data.size > 0) chunks.push(ev.data);
			};

			let voiceEl: HTMLAudioElement | null = null;
			if (voiceoverUrl) {
				voiceEl = new Audio(voiceoverUrl);
				const vSrc = audioCtx.createMediaElementSource(voiceEl);
				vSrc.connect(dest);
				await voiceEl.play().catch(() => {});
			}

			recorder.start();
			let elapsedOffset = 0;
			let thumbBlob: Blob | null = null;

			for (const clip of clips) {
				const vid = document.createElement('video');
				vid.src = clip.url;
				vid.muted = muteClipAudio;
				vid.playsInline = true;
				await new Promise<void>((resolve) => {
					vid.onloadeddata = () => resolve();
					vid.onerror = () => resolve();
				});
				if (!muteClipAudio) {
					try {
						const cSrc = audioCtx.createMediaElementSource(vid);
						cSrc.connect(dest);
					} catch {
						// Ignore if clip has no audio track.
					}
				}
				vid.currentTime = clip.trimStart;
				await vid.play().catch(() => {});

				await new Promise<void>((resolve) => {
					const tick = () => {
						if (vid.paused || vid.ended || vid.currentTime >= clip.trimEnd) {
							vid.pause();
							resolve();
							return;
						}
						ctx.drawImage(vid, 0, 0, canvasEl!.width, canvasEl!.height);
						const timelineSec = elapsedOffset + (vid.currentTime - clip.trimStart);
						drawOverlays(ctx, canvasEl!.width, canvasEl!.height, timelineSec);
						if (!thumbBlob) {
							canvasEl!.toBlob((b) => {
								if (b) thumbBlob = b;
							}, 'image/jpeg', 0.85);
						}
						requestAnimationFrame(tick);
					};
					requestAnimationFrame(tick);
				});
				elapsedOffset += Math.max(0.2, clip.trimEnd - clip.trimStart);
			}

			if (voiceEl) voiceEl.pause();
			const videoBlob = await new Promise<Blob>((resolve) => {
				recorder.onstop = () => resolve(new Blob(chunks, { type: recorder.mimeType || 'video/webm' }));
				recorder.stop();
			});
			await audioCtx.close();

			statusMsg = 'Export complete — uploading…';
			await onExport?.({
				videoBlob,
				thumbnailBlob: thumbBlob,
				projectJson: {
					clips: clips.map((c) => ({
						name: c.name,
						trimStart: c.trimStart,
						trimEnd: c.trimEnd,
						duration: c.duration
					})),
					overlays,
					hasVoiceover: Boolean(voiceoverUrl)
				}
			});
			statusMsg = 'Saved to library!';
		} catch (err) {
			statusMsg = err instanceof Error ? err.message : 'Export failed';
		} finally {
			exporting = false;
		}
	}
</script>

<div class="editor-shell mwap-card">
	<div class="editor-toolbar">
		{#if !recordingCamera}
			<button type="button" class="mwap-btn mwap-btn-primary" onclick={startCameraRecord}>
				Record Clip
			</button>
		{:else}
			<button type="button" class="mwap-btn danger" onclick={stopCameraRecord}>
				Stop Recording
			</button>
		{/if}
		<button
			type="button"
			class="mwap-btn"
			onclick={() => (facingMode = facingMode === 'environment' ? 'user' : 'environment')}
		>
			Camera: {facingMode === 'environment' ? 'Rear' : 'Front'}
		</button>
		<label class="mwap-btn file-btn">
			Import Clips
			<input type="file" accept="video/*" multiple onchange={importFiles} hidden />
		</label>
		<button type="button" class="mwap-btn" onclick={toggleVoiceoverRecord}>
			{recordingVoice ? 'Stop Voiceover' : voiceoverUrl ? 'Re-record Voiceover' : 'Record Voiceover'}
		</button>
		<label class="check-label">
			<input type="checkbox" bind:checked={muteClipAudio} />
			Mute original audio
		</label>
	</div>

	<div class="stage-grid">
		<div class="preview-box">
			{#if recordingCamera}
				<video bind:this={liveVideoEl} autoplay playsinline muted class="preview-media"></video>
			{:else}
				<canvas bind:this={canvasEl} width="720" height="405" class="preview-media"></canvas>
			{/if}
			<p class="muted">Total timeline: {totalDuration.toFixed(1)}s · {clips.length} clip(s) · {overlays.length} overlay(s)</p>
		</div>

		<div class="controls-col">
			<h3>Clips Timeline</h3>
			{#if clips.length === 0}
				<p class="muted">Record or import one or more video clips to stitch them together.</p>
			{:else}
				{#each clips as clip, idx (clip.id)}
					<div class="clip-row">
						<div class="clip-head">
							<strong>{idx + 1}. {clip.name}</strong>
							<div class="mini-actions">
								<button type="button" class="mwap-btn" onclick={() => moveClip(idx, -1)} disabled={idx === 0}>↑</button>
								<button type="button" class="mwap-btn" onclick={() => moveClip(idx, 1)} disabled={idx === clips.length - 1}>↓</button>
								<button type="button" class="mwap-btn" onclick={() => removeClip(clip.id)}>×</button>
							</div>
						</div>
						<div class="trim-row">
							<label>
								Start ({clip.trimStart.toFixed(1)}s)
								<input type="range" min="0" max={clip.duration} step="0.1" bind:value={clip.trimStart} />
							</label>
							<label>
								End ({clip.trimEnd.toFixed(1)}s)
								<input type="range" min="0.2" max={clip.duration} step="0.1" bind:value={clip.trimEnd} />
							</label>
						</div>
					</div>
				{/each}
			{/if}

			<h3>Text Overlays &amp; Coaching Cues</h3>
			<div class="overlay-form">
				<input type="text" class="mwap-input" placeholder="e.g. Keep chest tall, knees out" bind:value={newOverlayText} />
				<input type="number" class="mwap-input num" min="0" step="0.5" bind:value={newOverlayStart} aria-label="Start second" />
				<input type="number" class="mwap-input num" min="0.5" step="0.5" bind:value={newOverlayEnd} aria-label="End second" />
				<select class="mwap-input" bind:value={newOverlayPos}>
					<option value="top">Top</option>
					<option value="center">Center</option>
					<option value="bottom">Bottom</option>
				</select>
				<button type="button" class="mwap-btn" onclick={addOverlay}>Add</button>
			</div>
			{#each overlays as ov (ov.id)}
				<div class="overlay-item">
					<span>"{ov.text}" ({ov.startSec}s–{ov.endSec}s, {ov.position})</span>
					<button type="button" class="mwap-btn" onclick={() => removeOverlay(ov.id)}>×</button>
				</div>
			{/each}

			{#if voiceoverUrl}
				<div class="voice-box">
					<span>Voiceover recorded:</span>
					<audio src={voiceoverUrl} controls></audio>
				</div>
			{/if}

			<div class="export-bar">
				<button
					type="button"
					class="mwap-btn mwap-btn-primary"
					onclick={renderAndExport}
					disabled={clips.length === 0 || exporting}
				>
					{exporting ? 'Rendering…' : 'Stitch & Export Video'}
				</button>
				{#if statusMsg}
					<span class="muted">{statusMsg}</span>
				{/if}
			</div>
		</div>
	</div>
</div>

<style>
	.editor-shell {
		display: flex;
		flex-direction: column;
		gap: 1rem;
	}
	.editor-toolbar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}
	.file-btn {
		cursor: pointer;
	}
	.check-label {
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
		font-size: 0.85rem;
	}
	.stage-grid {
		display: grid;
		grid-template-columns: minmax(280px, 1fr) minmax(280px, 1.15fr);
		gap: 1rem;
	}
	@media (max-width: 840px) {
		.stage-grid {
			grid-template-columns: 1fr;
		}
	}
	.preview-media {
		width: 100%;
		aspect-ratio: 16 / 9;
		background: #0d1117;
		border-radius: 0.6rem;
		object-fit: cover;
	}
	.controls-col {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}
	.controls-col h3 {
		margin: 0.25rem 0 0;
		font-size: 0.95rem;
	}
	.clip-row {
		padding: 0.6rem;
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		background: var(--surface-2);
		display: flex;
		flex-direction: column;
		gap: 0.4rem;
	}
	.clip-head {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 0.5rem;
	}
	.mini-actions {
		display: flex;
		gap: 0.25rem;
	}
	.trim-row {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 0.5rem;
		font-size: 0.8rem;
	}
	.overlay-form {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}
	.overlay-form .num {
		width: 72px;
	}
	.overlay-item {
		display: flex;
		justify-content: space-between;
		align-items: center;
		font-size: 0.85rem;
		padding: 0.35rem 0.6rem;
		background: var(--surface-2);
		border-radius: 0.4rem;
	}
	.voice-box {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		flex-wrap: wrap;
	}
	.export-bar {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		margin-top: 0.25rem;
	}
	.danger {
		background: #c62828;
		color: #fff;
		border-color: #c62828;
	}
	.muted {
		color: var(--text-muted);
		font-size: 0.85rem;
	}
</style>
