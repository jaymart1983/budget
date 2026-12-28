<script lang="ts">
	interface BeforeInstallPromptEvent extends Event {
		readonly platforms: string[];
		readonly userChoice: Promise<{ outcome: 'accepted' | 'dismissed'; platform: string }>;
		prompt: () => Promise<void>;
	}

	interface Props {
		appName: string;
		logoSrc?: string;
		dismissDays?: number;
		storageKey?: string;
	}

	let {
		appName,
		logoSrc = '/icon-192.png',
		dismissDays = 14,
		storageKey = 'mwap-pwa-install-dismissed-at'
	}: Props = $props();

	let deferredPrompt = $state<BeforeInstallPromptEvent | null>(null);
	let isMobileViewport = $state(false);
	let iosSafariEligible = $state(false);
	let iosStepsOpen = $state(false);
	let dismissed = $state(false);
	let installed = $state(false);
	let installing = $state(false);

	function isStandalonePwa(): boolean {
		if (typeof window === 'undefined') return true;
		const nav = window.navigator as Navigator & { standalone?: boolean };
		return (
			window.matchMedia?.('(display-mode: standalone)')?.matches === true ||
			nav.standalone === true
		);
	}

	function isIosSafari(): boolean {
		if (typeof window === 'undefined') return false;
		const ua = window.navigator.userAgent || '';
		const isIosDevice =
			/iphone|ipad|ipod/i.test(ua) ||
			(window.navigator.platform === 'MacIntel' && window.navigator.maxTouchPoints > 1);
		if (!isIosDevice) return false;
		const isSafari = /safari/i.test(ua) && !/crios|fxios|edgios|opios/i.test(ua);
		return isSafari;
	}

	function isDismissedWithinCooldown(): boolean {
		if (typeof window === 'undefined') return true;
		try {
			const raw = window.localStorage.getItem(storageKey);
			if (!raw) return false;
			const ts = Number(raw);
			if (!Number.isFinite(ts) || ts <= 0) return false;
			const cooldownMs = Math.max(1, dismissDays) * 24 * 60 * 60 * 1000;
			return Date.now() - ts < cooldownMs;
		} catch {
			return false;
		}
	}

	function dismissBanner() {
		dismissed = true;
		iosStepsOpen = false;
		try {
			window.localStorage.setItem(storageKey, String(Date.now()));
		} catch {
			// Ignore blocked storage.
		}
	}

	async function triggerAndroidInstall() {
		if (!deferredPrompt || installing) return;
		installing = true;
		try {
			await deferredPrompt.prompt();
			const choice = await deferredPrompt.userChoice;
			if (choice?.outcome === 'accepted') {
				installed = true;
			} else {
				dismissBanner();
			}
		} catch {
			// Ignore cancelled prompt errors.
		} finally {
			deferredPrompt = null;
			installing = false;
		}
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		if (isStandalonePwa()) {
			installed = true;
			return;
		}
		if (isDismissedWithinCooldown()) {
			dismissed = true;
			return;
		}

		const mq = window.matchMedia?.('(max-width: 768px)');
		isMobileViewport = mq?.matches === true;
		const onMediaChange = (event: MediaQueryListEvent) => {
			isMobileViewport = event.matches;
		};
		mq?.addEventListener?.('change', onMediaChange);

		iosSafariEligible = isIosSafari();

		const onBeforeInstall = (event: Event) => {
			if (!mq?.matches) return;
			event.preventDefault();
			deferredPrompt = event as BeforeInstallPromptEvent;
		};
		const onInstalled = () => {
			installed = true;
			deferredPrompt = null;
		};

		window.addEventListener('beforeinstallprompt', onBeforeInstall);
		window.addEventListener('appinstalled', onInstalled);
		return () => {
			mq?.removeEventListener?.('change', onMediaChange);
			window.removeEventListener('beforeinstallprompt', onBeforeInstall);
			window.removeEventListener('appinstalled', onInstalled);
		};
	});

	const showAndroidBanner = $derived(isMobileViewport && !installed && !dismissed && Boolean(deferredPrompt));
	const showIosBanner = $derived(isMobileViewport && !installed && !dismissed && !deferredPrompt && iosSafariEligible);
</script>

{#if showAndroidBanner}
	<aside class="pwa-banner" data-pwa-install-banner aria-label={`Install ${appName}`}>
		<div class="pwa-row">
			{#if logoSrc}
				<img src={logoSrc} alt="" width="40" height="40" class="pwa-icon" />
			{/if}
			<div class="pwa-copy">
				<strong>Install {appName}</strong>
				<span>Add to your home screen for full-screen access.</span>
			</div>
			<div class="pwa-actions">
				<button
					type="button"
					class="mwap-btn mwap-btn-primary pwa-btn"
					disabled={installing}
					onclick={triggerAndroidInstall}
				>
					{installing ? 'Installing…' : 'Install'}
				</button>
				<button
					type="button"
					class="mwap-btn pwa-btn"
					aria-label="Dismiss install prompt"
					onclick={dismissBanner}
				>
					Not now
				</button>
			</div>
		</div>
	</aside>
{:else if showIosBanner}
	<aside class="pwa-banner" data-pwa-install-banner aria-label={`Install ${appName} on iOS`}>
		<div class="pwa-row">
			{#if logoSrc}
				<img src={logoSrc} alt="" width="40" height="40" class="pwa-icon" />
			{/if}
			<div class="pwa-copy">
				<strong>Install {appName}</strong>
				<span>Add to Home Screen in Safari for a native app experience.</span>
			</div>
			<div class="pwa-actions">
				<button
					type="button"
					class="mwap-btn mwap-btn-primary pwa-btn"
					aria-expanded={iosStepsOpen}
					onclick={() => (iosStepsOpen = !iosStepsOpen)}
				>
					{iosStepsOpen ? 'Hide steps' : 'Add to Home Screen'}
				</button>
				<button
					type="button"
					class="mwap-btn pwa-btn"
					aria-label="Dismiss install prompt"
					onclick={dismissBanner}
				>
					Not now
				</button>
			</div>
		</div>

		{#if iosStepsOpen}
			<ol class="ios-steps">
				<li>
					<span>Tap the <strong>Share</strong> icon</span>
					<span class="ios-share-icon" aria-hidden="true">
						<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
							<path d="M12 3v12" />
							<polyline points="8,7 12,3 16,7" />
							<path d="M5 12v7a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2v-7" />
						</svg>
					</span>
					<span>in Safari&apos;s toolbar.</span>
				</li>
				<li>Scroll down and tap <strong>&ldquo;Add to Home Screen&rdquo;</strong>.</li>
				<li>Tap <strong>Add</strong> in the top-right corner.</li>
			</ol>
		{/if}
	</aside>
{/if}

<style>
	.pwa-banner {
		margin: var(--sp-3) var(--sp-4) 0;
		padding: var(--sp-3) var(--sp-4);
		border-radius: var(--r-lg);
		border: 1px solid var(--border);
		background: var(--surface-raised);
		color: var(--text);
		box-shadow: var(--shadow-sm);
		display: grid;
		gap: var(--sp-3);
	}
	.pwa-row {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-3);
	}
	.pwa-icon {
		width: 40px;
		height: 40px;
		border-radius: var(--r-md);
		object-fit: contain;
		flex-shrink: 0;
	}
	.pwa-copy {
		flex: 1 1 180px;
		min-width: 0;
		display: grid;
		gap: 2px;
	}
	.pwa-copy strong {
		font-size: var(--text-sm);
		color: var(--text);
	}
	.pwa-copy span {
		font-size: var(--text-xs);
		color: var(--text-muted);
	}
	.pwa-actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--sp-2);
	}
	.pwa-btn {
		font-size: var(--text-sm);
		padding-inline: var(--sp-3);
	}
	.ios-steps {
		margin: 0;
		padding-inline-start: 1.25rem;
		padding-top: var(--sp-2);
		border-top: 1px solid var(--border-subtle);
		display: grid;
		gap: var(--sp-2);
		font-size: var(--text-sm);
		color: var(--text);
	}
	.ios-share-icon {
		display: inline-flex;
		vertical-align: middle;
		padding: 2px 4px;
		border-radius: var(--r-sm);
		background: var(--accent-soft);
		color: var(--accent);
	}
	@media (min-width: 769px) {
		.pwa-banner,
		[data-pwa-install-banner] {
			display: none !important;
		}
	}
</style>
