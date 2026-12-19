import { currentMonthIso, type AuthUser } from './api';

export interface ToastItem {
	id: number;
	message: string;
	kind: 'ok' | 'err' | 'info';
}

class AppState {
	user = $state<AuthUser | null>(null);
	authChecked = $state(false);
	devLoginEnabled = $state(false);
	googleConfigured = $state(true);
	publicOrigin = $state('');
	month = $state(currentMonthIso());
	toasts = $state<ToastItem[]>([]);
	dataVersion = $state(0);
	geminiDockOpen = $state(true);
	geminiMobileOpen = $state(false);

	private nextToastId = 1;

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
