// Reactive theme store synced with <meta name="color-scheme">, localStorage, and cross-tab storage events.

export type SchemePref = 'system' | 'light' | 'dark';
export type AccentPreset = 'teal' | 'blue' | 'violet' | 'emerald' | 'amber' | 'rose';

export const ACCENT_PRESETS: ReadonlyArray<{ id: AccentPreset; label: string; light: string; dark: string }> = [
	{ id: 'teal', label: 'Teal', light: '#0f766e', dark: '#2dd4bf' },
	{ id: 'blue', label: 'Blue', light: '#1d4ed8', dark: '#60a5fa' },
	{ id: 'violet', label: 'Violet', light: '#6d28d9', dark: '#c084fc' },
	{ id: 'emerald', label: 'Emerald', light: '#047857', dark: '#34d399' },
	{ id: 'amber', label: 'Amber', light: '#b45309', dark: '#fbbf24' },
	{ id: 'rose', label: 'Rose', light: '#be123c', dark: '#fb7185' }
];

const VALID_ACCENTS = new Set<string>(ACCENT_PRESETS.map((p) => p.id));

function readStoredScheme(): SchemePref {
	try {
		const raw = localStorage.getItem('color-scheme');
		if (raw === 'light' || raw === 'dark') return raw;
	} catch {
		// Ignore blocked storage.
	}
	return 'system';
}

function readStoredAccent(): AccentPreset {
	try {
		const raw = localStorage.getItem('mwap-accent');
		if (raw && VALID_ACCENTS.has(raw)) return raw as AccentPreset;
	} catch {
		// Ignore blocked storage.
	}
	return 'teal';
}

function readStoredCanvasMix(): number {
	try {
		const n = Number(localStorage.getItem('mwap-canvas-mix') ?? '0');
		if (Number.isFinite(n) && n >= 0 && n <= 18) return Math.round(n);
	} catch {
		// Ignore blocked storage.
	}
	return 0;
}

function applyToDocument(scheme: SchemePref, accent: AccentPreset, canvasMix: number) {
	if (typeof document === 'undefined') return;
	const meta = document.querySelector<HTMLMetaElement>('meta[name="color-scheme"]');
	if (meta) {
		meta.content = scheme === 'system' ? 'light dark' : scheme;
	}
	document.documentElement.dataset.accent = accent;
	document.documentElement.style.setProperty('--canvas-mix', `${canvasMix}%`);
}

export function createThemeStore() {
	let scheme = $state<SchemePref>('system');
	let accent = $state<AccentPreset>('teal');
	let canvasMix = $state<number>(0);
	let systemDark = $state<boolean>(false);

	function init(): () => void {
		if (typeof window === 'undefined') return () => {};
		scheme = readStoredScheme();
		accent = readStoredAccent();
		canvasMix = readStoredCanvasMix();
		applyToDocument(scheme, accent, canvasMix);

		const mq = window.matchMedia('(prefers-color-scheme: dark)');
		systemDark = mq.matches;
		const onMedia = (e: MediaQueryListEvent) => {
			systemDark = e.matches;
		};
		mq.addEventListener('change', onMedia);

		const onStorage = (e: StorageEvent) => {
			if (e.key === 'color-scheme' || e.key === 'mwap-accent' || e.key === 'mwap-canvas-mix' || e.key === null) {
				scheme = readStoredScheme();
				accent = readStoredAccent();
				canvasMix = readStoredCanvasMix();
				applyToDocument(scheme, accent, canvasMix);
			}
		};
		window.addEventListener('storage', onStorage);

		return () => {
			mq.removeEventListener('change', onMedia);
			window.removeEventListener('storage', onStorage);
		};
	}

	function setScheme(next: SchemePref) {
		scheme = next;
		try {
			if (next === 'system') {
				localStorage.removeItem('color-scheme');
			} else {
				localStorage.setItem('color-scheme', next);
			}
		} catch {
			// Apply even if storage is unavailable.
		}
		applyToDocument(scheme, accent, canvasMix);
	}

	function setAccent(next: AccentPreset) {
		accent = next;
		try {
			localStorage.setItem('mwap-accent', next);
		} catch {
			// Ignore blocked storage.
		}
		applyToDocument(scheme, accent, canvasMix);
	}

	function setCanvasMix(next: number) {
		const clamped = Math.max(0, Math.min(18, Math.round(next)));
		canvasMix = clamped;
		try {
			localStorage.setItem('mwap-canvas-mix', String(clamped));
		} catch {
			// Ignore blocked storage.
		}
		applyToDocument(scheme, accent, canvasMix);
	}

	return {
		get scheme() {
			return scheme;
		},
		get accent() {
			return accent;
		},
		get canvasMix() {
			return canvasMix;
		},
		get systemResolved(): 'light' | 'dark' {
			return systemDark ? 'dark' : 'light';
		},
		init,
		setScheme,
		setAccent,
		setCanvasMix
	};
}

export const themeStore = createThemeStore();
