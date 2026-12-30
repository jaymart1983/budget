import { currentMonthIso, type AuthUser, type ProfileFields } from './api';

export interface ToastItem {
	id: number;
	message: string;
	kind: 'ok' | 'err' | 'info';
}

export type ThemeId =
	| 'midnight-emerald'
	| 'obsidian-violet'
	| 'nordic-slate'
	| 'daylight-clean'
	| 'warm-parchment';

export interface ThemeOption {
	id: ThemeId;
	name: string;
	mode: 'dark' | 'light';
	swatchBg: string;
	swatchAccent: string;
	themeColor: string;
}

export const THEMES: ThemeOption[] = [
	{
		id: 'midnight-emerald',
		name: 'Midnight Emerald',
		mode: 'dark',
		swatchBg: '#070d18',
		swatchAccent: '#10b981',
		themeColor: '#0b1220'
	},
	{
		id: 'obsidian-violet',
		name: 'Obsidian Violet',
		mode: 'dark',
		swatchBg: '#09090f',
		swatchAccent: '#8b5cf6',
		themeColor: '#11111b'
	},
	{
		id: 'nordic-slate',
		name: 'Nordic Slate',
		mode: 'dark',
		swatchBg: '#111827',
		swatchAccent: '#38bdf8',
		themeColor: '#162032'
	},
	{
		id: 'daylight-clean',
		name: 'Daylight Clean',
		mode: 'light',
		swatchBg: '#f4f7fb',
		swatchAccent: '#059669',
		themeColor: '#ffffff'
	},
	{
		id: 'warm-parchment',
		name: 'Warm Parchment',
		mode: 'light',
		swatchBg: '#f7f3eb',
		swatchAccent: '#0f766e',
		themeColor: '#fbf8f2'
	}
];

export type IntakeHint = 'auto' | 'paystub' | 'receipt' | 'tax_form' | 'bill_statement';

class AppState {
	user = $state<AuthUser | null>(null);
	authChecked = $state(false);
	devLoginEnabled = $state(false);
	googleConfigured = $state(true);
	ssoEnabled = $state(false);
	version = $state('');
	turnstileEnabled = $state(false);
	turnstileSiteKey = $state('');
	profileFields = $state<ProfileFields>({
		phone: false,
		address: false,
		about_me: false,
		timezone: false
	});
	publicOrigin = $state('');
	month = $state(currentMonthIso());
	toasts = $state<ToastItem[]>([]);
	dataVersion = $state(0);

	// Theme state
	theme = $state<ThemeId>('warm-parchment');

	// Global Camera / PDF AI Intake modal state
	intakeOpen = $state(false);
	intakeHint = $state<IntakeHint>('auto');
	intakeAutoCamera = $state(false);

	private nextToastId = 1;

	private storageBound = false;

	initTheme() {
		if (typeof window === 'undefined') return;
		const saved = window.localStorage.getItem('budget_theme') as ThemeId | null;
		const valid = THEMES.find((t) => t.id === saved);
		this.applyTheme(valid ? valid.id : 'warm-parchment', Boolean(valid));
		if (!this.storageBound) {
			this.storageBound = true;
			window.addEventListener('storage', (ev) => {
				if (ev.key === 'budget_theme' && ev.newValue) {
					const hit = THEMES.find((t) => t.id === ev.newValue);
					if (hit && hit.id !== this.theme) {
						this.applyTheme(hit.id, false);
					}
				}
			});
		}
	}

	applyTheme(id: ThemeId, persist = true) {
		this.theme = id;
		if (typeof window === 'undefined') return;
		document.documentElement.setAttribute('data-theme', id);
		if (persist) {
			window.localStorage.setItem('budget_theme', id);
		}
		const meta = THEMES.find((t) => t.id === id);
		if (meta) {
			if (persist) {
				window.localStorage.setItem('color-scheme', meta.mode);
			}
			const schemeMeta = document.querySelector('meta[name="color-scheme"]');
			if (schemeMeta) {
				schemeMeta.setAttribute('content', meta.mode);
			}
			const themeMeta = document.querySelector('meta[name="theme-color"]');
			if (themeMeta) {
				themeMeta.setAttribute('content', meta.themeColor);
			}
		}
	}

	openIntake(hint: IntakeHint = 'auto', autoCamera = false) {
		this.intakeHint = hint;
		this.intakeAutoCamera = autoCamera;
		this.intakeOpen = true;
	}

	closeIntake() {
		this.intakeOpen = false;
		this.intakeAutoCamera = false;
	}

	bumpDataVersion() {
		this.dataVersion += 1;
	}

	notify(message: string, kind: 'ok' | 'err' | 'info' = 'ok', durationMs = 3800) {
		const id = this.nextToastId++;
		this.toasts = [...this.toasts, { id, message, kind }];
		if (typeof window !== 'undefined') {
			window.setTimeout(() => this.dismissToast(id), durationMs);
		}
	}

	dismissToast(id: number) {
		this.toasts = this.toasts.filter((t) => t.id !== id);
	}
}

export const appState = new AppState();
