<script lang="ts">
	import { ApiError, type AvatarResponse } from '../api.js';
	import {
		AVATAR_BG_SWATCHES,
		AVATAR_ICON_CATEGORIES,
		AVATAR_PRESET_ICONS,
		renderPresetAvatarToCanvas,
		type AvatarBgSwatch,
		type AvatarIconCategory,
		type AvatarPresetIcon
	} from '../avatar-presets.js';

	interface Props {
		open: boolean;
		file?: File | null;
		initialTab?: 'upload' | 'icon';
		uploadUrl?: string;
		onSaved?: (res: AvatarResponse) => void;
		onClose?: () => void;
	}

	const EXPORT_SIZE = 512;
	const STAGE_SIZE = 260;
	const MAX_UPLOAD_BYTES = 1024 * 1024;

	let {
		open = $bindable(false),
		file = null,
		initialTab = 'upload',
		uploadUrl = '/api/me/avatar',
		onSaved,
		onClose
	}: Props = $props();

	let dlgEl = $state<HTMLDialogElement | null>(null);
	let canvasEl = $state<HTMLCanvasElement | null>(null);
	let fileInputEl = $state<HTMLInputElement | null>(null);
	let lastTrigger: HTMLElement | null = null;
	const titleId = `mwap-avatar-crop-title-${Math.random().toString(36).slice(2, 8)}`;

	let activeTab = $state<'upload' | 'icon'>('upload');
	let localFile = $state<File | null>(null);
	let loadedImg = $state<HTMLImageElement | null>(null);
	let zoom = $state(1);
	let rotation = $state(0); // 0, 90, 180, 270
	let panX = $state(0); // stored in EXPORT_SIZE (512px) coordinates
	let panY = $state(0);
	let dragging = $state(false);
	let dragPointerId = -1;
	let dragStartX = 0;
	let dragStartY = 0;
	let dragOriginPanX = 0;
	let dragOriginPanY = 0;

	// Preset icon picker state
	let selectedCategory = $state<'all' | AvatarIconCategory>('all');
	let selectedIconId = $state<string>(AVATAR_PRESET_ICONS[0].id);
	let selectedSwatchId = $state<string>(AVATAR_BG_SWATCHES[0].id);

	let loadingImage = $state(false);
	let saving = $state(false);
	let errorMsg = $state('');

	const activeFile = $derived(localFile ?? file);
	const selectedIcon = $derived<AvatarPresetIcon>(
		AVATAR_PRESET_ICONS.find((i) => i.id === selectedIconId) ?? AVATAR_PRESET_ICONS[0]
	);
	const selectedSwatch = $derived<AvatarBgSwatch>(
		AVATAR_BG_SWATCHES.find((s) => s.id === selectedSwatchId) ?? AVATAR_BG_SWATCHES[0]
	);
	const filteredIcons = $derived(
		selectedCategory === 'all'
			? AVATAR_PRESET_ICONS
			: AVATAR_PRESET_ICONS.filter((i) => i.category === selectedCategory)
	);

	function effectiveDims(img: HTMLImageElement, rotDeg: number): { w: number; h: number } {
		const quarter = ((rotDeg % 360) + 360) % 360;
		if (quarter === 90 || quarter === 270) {
			return { w: img.naturalHeight, h: img.naturalWidth };
		}
		return { w: img.naturalWidth, h: img.naturalHeight };
	}

	function clampPan(rawX: number, rawY: number, img: HTMLImageElement, z: number, rotDeg: number): { x: number; y: number } {
		const { w, h } = effectiveDims(img, rotDeg);
		if (w <= 0 || h <= 0) return { x: 0, y: 0 };
		const baseScale = Math.max(EXPORT_SIZE / w, EXPORT_SIZE / h);
		const scale = baseScale * z;
		const maxX = Math.max(0, (w * scale - EXPORT_SIZE) / 2);
		const maxY = Math.max(0, (h * scale - EXPORT_SIZE) / 2);
		return {
			x: Math.min(maxX, Math.max(-maxX, rawX)),
			y: Math.min(maxY, Math.max(-maxY, rawY))
		};
	}

	function drawCropped(
		ctx: CanvasRenderingContext2D,
		size: number,
		img: HTMLImageElement,
		z: number,
		rotDeg: number,
		px: number,
		py: number
	) {
		const { w, h } = effectiveDims(img, rotDeg);
		if (w <= 0 || h <= 0) return;
		const baseScale = Math.max(size / w, size / h);
		const scale = baseScale * z;
		const ratio = size / EXPORT_SIZE;

		ctx.clearRect(0, 0, size, size);
		ctx.save();
		ctx.imageSmoothingEnabled = true;
		ctx.imageSmoothingQuality = 'high';
		ctx.translate(size / 2 + px * ratio, size / 2 + py * ratio);
		ctx.rotate((rotDeg * Math.PI) / 180);
		ctx.scale(scale, scale);
		ctx.drawImage(img, -img.naturalWidth / 2, -img.naturalHeight / 2);
		ctx.restore();
	}

	function resetTransform() {
		zoom = 1;
		rotation = 0;
		panX = 0;
		panY = 0;
	}

	function rotateRight() {
		rotation = (rotation + 90) % 360;
		if (loadedImg) {
			const clamped = clampPan(panX, panY, loadedImg, zoom, rotation);
			panX = clamped.x;
			panY = clamped.y;
		}
	}

	function handleZoomInput(event: Event) {
		const nextZoom = Number((event.currentTarget as HTMLInputElement).value);
		zoom = Number.isFinite(nextZoom) ? Math.min(3, Math.max(1, nextZoom)) : 1;
		if (loadedImg) {
			const clamped = clampPan(panX, panY, loadedImg, zoom, rotation);
			panX = clamped.x;
			panY = clamped.y;
		}
	}

	function handlePointerDown(event: PointerEvent) {
		if (!loadedImg || saving) return;
		const target = event.currentTarget as HTMLElement;
		dragging = true;
		dragPointerId = event.pointerId;
		dragStartX = event.clientX;
		dragStartY = event.clientY;
		dragOriginPanX = panX;
		dragOriginPanY = panY;
		target.setPointerCapture?.(event.pointerId);
	}

	function handlePointerMove(event: PointerEvent) {
		if (!dragging || event.pointerId !== dragPointerId || !loadedImg) return;
		const target = event.currentTarget as HTMLElement;
		const stageW = target.getBoundingClientRect().width || STAGE_SIZE;
		const factor = EXPORT_SIZE / stageW;
		const nextX = dragOriginPanX + (event.clientX - dragStartX) * factor;
		const nextY = dragOriginPanY + (event.clientY - dragStartY) * factor;
		const clamped = clampPan(nextX, nextY, loadedImg, zoom, rotation);
		panX = clamped.x;
		panY = clamped.y;
	}

	function handlePointerUp(event: PointerEvent) {
		if (event.pointerId !== dragPointerId) return;
		dragging = false;
		dragPointerId = -1;
	}

	function handleLocalFilePick(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const picked = input.files?.[0] ?? null;
		input.value = '';
		if (!picked) return;
		localFile = picked;
		activeTab = 'upload';
		errorMsg = '';
	}

	function canvasToBlob(canvas: HTMLCanvasElement, mimeType: string, quality?: number): Promise<Blob | null> {
		return new Promise((resolve) => {
			canvas.toBlob((blob) => resolve(blob), mimeType, quality);
		});
	}

	async function encodeCanvas(out: HTMLCanvasElement, allowPngFallback: boolean): Promise<{ blob: Blob; filename: string }> {
		const webp = await canvasToBlob(out, 'image/webp', 0.9);
		if (webp && webp.type === 'image/webp' && webp.size > 0 && webp.size <= MAX_UPLOAD_BYTES) {
			return { blob: webp, filename: 'avatar.webp' };
		}

		if (allowPngFallback) {
			const png = await canvasToBlob(out, 'image/png');
			if (png && png.type === 'image/png' && png.size > 0 && png.size <= MAX_UPLOAD_BYTES) {
				return { blob: png, filename: 'avatar.png' };
			}
		}

		for (const quality of [0.9, 0.8, 0.7]) {
			const jpeg = await canvasToBlob(out, 'image/jpeg', quality);
			if (jpeg && jpeg.size > 0 && jpeg.size <= MAX_UPLOAD_BYTES) {
				return { blob: jpeg, filename: 'avatar.jpg' };
			}
		}

		throw new Error('Could not encode avatar within the 1 MiB size limit.');
	}

	async function exportNormalizedAvatar(img: HTMLImageElement): Promise<{ blob: Blob; filename: string }> {
		const out = document.createElement('canvas');
		out.width = EXPORT_SIZE;
		out.height = EXPORT_SIZE;
		const ctx = out.getContext('2d');
		if (!ctx) {
			throw new Error('Browser canvas rendering is unavailable.');
		}
		drawCropped(ctx, EXPORT_SIZE, img, zoom, rotation, panX, panY);
		return encodeCanvas(out, false);
	}

	async function exportPresetIconAvatar(icon: AvatarPresetIcon, swatch: AvatarBgSwatch): Promise<{ blob: Blob; filename: string }> {
		const out = document.createElement('canvas');
		out.width = EXPORT_SIZE;
		out.height = EXPORT_SIZE;
		const ctx = out.getContext('2d');
		if (!ctx) {
			throw new Error('Browser canvas rendering is unavailable.');
		}
		renderPresetAvatarToCanvas(ctx, EXPORT_SIZE, icon, swatch);
		return encodeCanvas(out, true);
	}

	async function uploadAvatarBlob(blob: Blob, filename: string) {
		const form = new FormData();
		form.append('file', blob, filename);

		const resp = await fetch(uploadUrl, {
			method: 'POST',
			body: form,
			credentials: 'same-origin'
		});
		const text = await resp.text();
		let data: unknown = null;
		if (text) {
			try {
				data = JSON.parse(text);
			} catch {
				data = text;
			}
		}
		if (!resp.ok) {
			const msg =
				typeof data === 'object' && data !== null && 'error' in data
					? String((data as { error: unknown }).error)
					: `Upload failed (HTTP ${resp.status})`;
			throw new ApiError(resp.status, msg, data);
		}
		const result = data as AvatarResponse;
		onSaved?.(result);
		dlgEl?.close();
	}

	async function handleSave() {
		if (saving) return;
		saving = true;
		errorMsg = '';
		try {
			if (activeTab === 'icon') {
				const { blob, filename } = await exportPresetIconAvatar(selectedIcon, selectedSwatch);
				await uploadAvatarBlob(blob, filename);
			} else {
				if (!loadedImg) return;
				const { blob, filename } = await exportNormalizedAvatar(loadedImg);
				await uploadAvatarBlob(blob, filename);
			}
		} catch (err) {
			errorMsg = err instanceof Error ? err.message : 'Unable to upload avatar photo.';
		} finally {
			saving = false;
		}
	}

	function handleNativeClose() {
		open = false;
		localFile = null;
		onClose?.();
		lastTrigger?.focus?.();
		lastTrigger = null;
	}

	$effect(() => {
		const el = dlgEl;
		if (!el) return;
		if (open && !el.open) {
			activeTab = file ? 'upload' : initialTab;
			errorMsg = '';
			lastTrigger = document.activeElement instanceof HTMLElement ? document.activeElement : null;
			el.showModal();
		} else if (!open && el.open) {
			el.close();
		}
	});

	$effect(() => {
		const el = dlgEl;
		if (!el || typeof HTMLDialogElement === 'undefined') return;
		// Safari backdrop light-dismiss fallback when closedby="any" is not implemented natively.
		if ('closedBy' in HTMLDialogElement.prototype) return;

		const onClick = (event: MouseEvent) => {
			if (event.target !== el) return;
			const rect = el.getBoundingClientRect();
			const inside =
				rect.top <= event.clientY &&
				event.clientY <= rect.top + rect.height &&
				rect.left <= event.clientX &&
				event.clientX <= rect.left + rect.width;
			if (!inside) {
				el.close();
			}
		};
		el.addEventListener('click', onClick);
		return () => el.removeEventListener('click', onClick);
	});

	$effect(() => {
		const currentFile = activeFile;
		loadedImg = null;
		if (activeTab === 'upload') {
			errorMsg = '';
		}
		resetTransform();

		if (!currentFile || !open || typeof URL === 'undefined') {
			loadingImage = false;
			return;
		}
		if (currentFile.type && !currentFile.type.startsWith('image/')) {
			loadingImage = false;
			errorMsg = 'Unsupported file type. Please choose a PNG, JPEG, or WebP image.';
			return;
		}

		let cancelled = false;
		loadingImage = true;
		const objectUrl = URL.createObjectURL(currentFile);
		const img = new Image();
		img.onload = () => {
			if (cancelled) return;
			if (img.naturalWidth === 0 || img.naturalHeight === 0) {
				errorMsg = 'This image appears to be empty or corrupted. Please choose another file.';
				loadingImage = false;
				return;
			}
			loadedImg = img;
			loadingImage = false;
		};
		img.onerror = () => {
			if (cancelled) return;
			errorMsg = 'Unable to read this image file. Please choose a valid PNG, JPEG, or WebP image.';
			loadingImage = false;
		};
		img.src = objectUrl;

		return () => {
			cancelled = true;
			URL.revokeObjectURL(objectUrl);
		};
	});

	$effect(() => {
		const canvas = canvasEl;
		const img = loadedImg;
		const z = zoom;
		const rot = rotation;
		const px = panX;
		const py = panY;
		if (!canvas) return;
		const ctx = canvas.getContext('2d');
		if (!ctx) return;
		if (!img) {
			ctx.clearRect(0, 0, canvas.width, canvas.height);
			return;
		}
		drawCropped(ctx, canvas.width, img, z, rot, px, py);
	});

	const canSave = $derived(activeTab === 'icon' ? !saving : Boolean(loadedImg) && !saving);
</script>

<dialog
	bind:this={dlgEl}
	class="mwap-dlg avatar-crop-dlg"
	aria-labelledby={titleId}
	{...({ closedby: 'any' } as Record<string, unknown>)}
	onclose={handleNativeClose}
>
	<header class="mwap-dlg-head">
		<h2 id={titleId} style="margin:0;font-size:var(--text-lg);">Profile photo</h2>
		<button type="button" class="mwap-btn" onclick={() => dlgEl?.close()} aria-label="Close dialog">
			Close
		</button>
	</header>

	<div class="mwap-dlg-body crop-body">
		<div class="tab-bar" role="tablist" aria-label="Avatar source">
			<button
				type="button"
				role="tab"
				class="mwap-btn tab-btn"
				class:mwap-btn-primary={activeTab === 'upload'}
				aria-selected={activeTab === 'upload'}
				onclick={() => {
					activeTab = 'upload';
					errorMsg = '';
				}}
			>
				Upload &amp; Crop Photo
			</button>
			<button
				type="button"
				role="tab"
				class="mwap-btn tab-btn"
				class:mwap-btn-primary={activeTab === 'icon'}
				aria-selected={activeTab === 'icon'}
				onclick={() => {
					activeTab = 'icon';
					errorMsg = '';
				}}
			>
				Pick an Icon
			</button>
		</div>

		{#if errorMsg}
			<div class="crop-alert" role="alert">{errorMsg}</div>
		{/if}

		{#if activeTab === 'upload'}
			<div class="stage-wrap">
				<div
					class="crop-stage"
					class:dragging
					role="application"
					aria-label="Avatar crop area. Drag to reposition photo."
					onpointerdown={handlePointerDown}
					onpointermove={handlePointerMove}
					onpointerup={handlePointerUp}
					onpointercancel={handlePointerUp}
				>
					<canvas
						bind:this={canvasEl}
						width={STAGE_SIZE * 2}
						height={STAGE_SIZE * 2}
						class="crop-canvas"
					></canvas>
					<div class="crop-mask" aria-hidden="true"></div>
					{#if loadingImage}
						<div class="crop-overlay-msg">Loading photo…</div>
					{:else if !loadedImg && !errorMsg}
						<div class="crop-overlay-msg">Choose an image to crop</div>
					{/if}
				</div>
				<p class="crop-hint">Drag to reposition. Exported as a 512×512 square photo.</p>
			</div>

			<div class="crop-controls">
				<label class="zoom-label" for="mwap-avatar-zoom">
					<span>Zoom</span>
					<strong>{zoom.toFixed(1)}×</strong>
				</label>
				<input
					id="mwap-avatar-zoom"
					type="range"
					min="1"
					max="3"
					step="0.01"
					value={zoom}
					disabled={!loadedImg || saving}
					oninput={handleZoomInput}
					class="zoom-slider"
				/>

				<div class="tool-row">
					<input
						bind:this={fileInputEl}
						type="file"
						accept="image/webp,image/jpeg,image/png,image/gif,image/avif"
						class="sr-input"
						aria-label="Choose image file"
						onchange={handleLocalFilePick}
					/>
					<button
						type="button"
						class="mwap-btn"
						disabled={saving}
						onclick={() => fileInputEl?.click()}
					>
						{loadedImg ? 'Choose another' : 'Choose photo'}
					</button>
					<button
						type="button"
						class="mwap-btn"
						disabled={!loadedImg || saving}
						onclick={rotateRight}
					>
						Rotate 90°
					</button>
					<button
						type="button"
						class="mwap-btn"
						disabled={!loadedImg || saving}
						onclick={resetTransform}
					>
						Reset
					</button>
				</div>
			</div>
		{:else}
			<div class="icon-picker">
				<div class="icon-preview-row">
					<div
						class="icon-preview-circle"
						style={`background:linear-gradient(135deg, ${selectedSwatch.bg}, ${selectedSwatch.bgEnd});color:${selectedSwatch.ink};`}
						aria-hidden="true"
					>
						<svg width="52" height="52" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
							{#each selectedIcon.shapes as shape}
								{#if shape.tag === 'path'}
									<path d={shape.d} fill={shape.fill ? 'currentColor' : 'none'} />
								{:else if shape.tag === 'circle'}
									<circle cx={shape.cx} cy={shape.cy} r={shape.r} fill={shape.fill ? 'currentColor' : 'none'} />
								{:else if shape.tag === 'rect'}
									<rect x={shape.x} y={shape.y} width={shape.width} height={shape.height} rx={shape.rx ?? 0} fill={shape.fill ? 'currentColor' : 'none'} />
								{:else if shape.tag === 'line'}
									<line x1={shape.x1} y1={shape.y1} x2={shape.x2} y2={shape.y2} />
								{:else if shape.tag === 'polygon'}
									<polygon points={shape.points} fill={shape.fill ? 'currentColor' : 'none'} />
								{:else if shape.tag === 'polyline'}
									<polyline points={shape.points} />
								{/if}
							{/each}
						</svg>
					</div>
					<div class="icon-preview-meta">
						<strong>{selectedIcon.label}</strong>
						<span>{selectedSwatch.label} background · 512×512 avatar</span>
					</div>
				</div>

				<div class="swatch-row" role="group" aria-label="Background color">
					{#each AVATAR_BG_SWATCHES as swatch (swatch.id)}
						<button
							type="button"
							class="color-swatch"
							class:active={selectedSwatchId === swatch.id}
							style={`background:${swatch.bg};`}
							aria-label={`${swatch.label} background`}
							aria-pressed={selectedSwatchId === swatch.id}
							onclick={() => (selectedSwatchId = swatch.id)}
						></button>
					{/each}
				</div>

				<div class="cat-row" role="group" aria-label="Icon category">
					{#each AVATAR_ICON_CATEGORIES as cat (cat.id)}
						<button
							type="button"
							class="cat-pill"
							class:active={selectedCategory === cat.id}
							aria-pressed={selectedCategory === cat.id}
							onclick={() => (selectedCategory = cat.id)}
						>
							{cat.label}
						</button>
					{/each}
				</div>

				<div class="icon-grid" role="group" aria-label="Preset profile icons">
					{#each filteredIcons as icon (icon.id)}
						<button
							type="button"
							class="icon-tile"
							class:active={selectedIconId === icon.id}
							aria-label={icon.label}
							aria-pressed={selectedIconId === icon.id}
							onclick={() => (selectedIconId = icon.id)}
						>
							<svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
								{#each icon.shapes as shape}
									{#if shape.tag === 'path'}
										<path d={shape.d} fill={shape.fill ? 'currentColor' : 'none'} />
									{:else if shape.tag === 'circle'}
										<circle cx={shape.cx} cy={shape.cy} r={shape.r} fill={shape.fill ? 'currentColor' : 'none'} />
									{:else if shape.tag === 'rect'}
										<rect x={shape.x} y={shape.y} width={shape.width} height={shape.height} rx={shape.rx ?? 0} fill={shape.fill ? 'currentColor' : 'none'} />
									{:else if shape.tag === 'line'}
										<line x1={shape.x1} y1={shape.y1} x2={shape.x2} y2={shape.y2} />
									{:else if shape.tag === 'polygon'}
										<polygon points={shape.points} fill={shape.fill ? 'currentColor' : 'none'} />
									{:else if shape.tag === 'polyline'}
										<polyline points={shape.points} />
									{/if}
								{/each}
							</svg>
							<span class="tile-label">{icon.label}</span>
						</button>
					{/each}
				</div>
			</div>
		{/if}
	</div>

	<footer class="mwap-dlg-foot">
		<button type="button" class="mwap-btn" disabled={saving} onclick={() => dlgEl?.close()}>
			Cancel
		</button>
		<button
			type="button"
			class="mwap-btn mwap-btn-primary"
			disabled={!canSave}
			onclick={handleSave}
		>
			{#if saving}
				Saving…
			{:else if activeTab === 'icon'}
				Save Icon
			{:else}
				Save photo
			{/if}
		</button>
	</footer>
</dialog>

<style>
	.crop-body {
		display: grid;
		gap: var(--sp-4);
	}
	.tab-bar {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--sp-2);
	}
	.tab-btn {
		font-size: var(--text-sm);
		padding-inline: var(--sp-2);
	}
	.crop-alert {
		padding: var(--sp-3);
		border-radius: var(--r-md);
		background: var(--danger-bg);
		color: var(--danger);
		border: 1px solid var(--danger);
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.stage-wrap {
		display: grid;
		justify-items: center;
		gap: var(--sp-2);
	}
	.crop-stage {
		position: relative;
		width: 260px;
		height: 260px;
		border-radius: var(--r-md);
		overflow: hidden;
		background: var(--surface-subtle);
		border: 1px solid var(--border);
		touch-action: none;
		cursor: grab;
		user-select: none;
	}
	.crop-stage.dragging {
		cursor: grabbing;
	}
	.crop-canvas {
		width: 100%;
		height: 100%;
		display: block;
	}
	.crop-mask {
		position: absolute;
		inset: 0;
		pointer-events: none;
		border-radius: var(--r-pill);
		box-shadow: 0 0 0 999px rgba(2, 6, 23, 0.52);
		border: 2px solid #ffffff;
	}
	.crop-overlay-msg {
		position: absolute;
		inset: 0;
		display: grid;
		place-items: center;
		padding: var(--sp-3);
		text-align: center;
		font-size: var(--text-sm);
		color: var(--text-muted);
		background: var(--surface-subtle);
	}
	.crop-hint {
		margin: 0;
		font-size: var(--text-xs);
		color: var(--text-muted);
		text-align: center;
	}
	.crop-controls {
		display: grid;
		gap: var(--sp-2);
	}
	.zoom-label {
		display: flex;
		align-items: center;
		justify-content: space-between;
		font-size: var(--text-sm);
		font-weight: 600;
	}
	.zoom-slider {
		width: 100%;
		min-height: var(--touch);
		accent-color: var(--accent);
	}
	.tool-row {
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
	.icon-picker {
		display: grid;
		gap: var(--sp-3);
	}
	.icon-preview-row {
		display: flex;
		align-items: center;
		gap: var(--sp-3);
	}
	.icon-preview-circle {
		width: 84px;
		height: 84px;
		border-radius: var(--r-pill);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex-shrink: 0;
		border: 2px solid var(--border);
		forced-color-adjust: none;
	}
	.icon-preview-meta {
		display: grid;
		gap: 2px;
	}
	.icon-preview-meta strong {
		font-size: var(--text-base);
		color: var(--text);
	}
	.icon-preview-meta span {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.swatch-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.color-swatch {
		width: 36px;
		height: 36px;
		border-radius: var(--r-pill);
		border: 2px solid transparent;
		cursor: pointer;
		forced-color-adjust: none;
	}
	.color-swatch.active {
		border-color: var(--text);
		box-shadow: 0 0 0 2px var(--surface), 0 0 0 4px var(--accent);
	}
	.cat-row {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}
	.cat-pill {
		min-height: 36px;
		padding: 4px 12px;
		border-radius: var(--r-pill);
		border: 1px solid var(--border);
		background: var(--surface-raised);
		color: var(--text);
		font-size: var(--text-xs);
		font-weight: 600;
		cursor: pointer;
	}
	.cat-pill.active {
		background: var(--accent-soft);
		border-color: var(--accent);
		color: var(--accent);
	}
	.icon-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(84px, 1fr));
		gap: var(--sp-2);
	}
	.icon-tile {
		display: grid;
		justify-items: center;
		gap: 4px;
		min-height: 64px;
		padding: var(--sp-2) var(--sp-1);
		border-radius: var(--r-md);
		border: 1px solid var(--border-subtle);
		background: var(--surface-raised);
		color: var(--text);
		cursor: pointer;
		transition: border-color var(--dur-fast) var(--ease-out), background var(--dur-fast) var(--ease-out);
	}
	.icon-tile:hover {
		background: var(--hover);
	}
	.icon-tile.active {
		border-color: var(--accent);
		background: var(--accent-soft);
		color: var(--accent);
		font-weight: 700;
	}
	.tile-label {
		font-size: 0.7rem;
		line-height: 1.2;
		text-align: center;
	}
</style>
