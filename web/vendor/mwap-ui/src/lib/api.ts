// Typed same-origin JSON API helper for mwap frontends.

export class ApiError extends Error {
	readonly status: number;
	readonly payload: unknown;

	constructor(status: number, message: string, payload?: unknown) {
		super(message);
		this.name = 'ApiError';
		this.status = status;
		this.payload = payload;
	}
}

export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
	const headers = new Headers(init.headers);
	if (init.body && !headers.has('Content-Type') && typeof init.body === 'string') {
		headers.set('Content-Type', 'application/json');
	}
	const resp = await fetch(path, {
		...init,
		headers,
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
				: `HTTP ${resp.status}`;
		throw new ApiError(resp.status, msg, data);
	}
	return data as T;
}

export interface UserProfile {
	phone?: string;
	address?: string;
	about_me?: string;
	timezone?: string;
}

export interface ProfileFields {
	phone: boolean;
	address: boolean;
	about_me: boolean;
	timezone: boolean;
}

export interface SessionUser {
	id: string;
	email: string;
	display_name: string;
	avatar_url: string;
	role: 'admin' | 'member';
	profile?: UserProfile;
}

export interface ProfileResponse {
	ok?: boolean;
	user: SessionUser;
	email: string;
	display_name: string;
	avatar_url: string;
	profile: UserProfile;
	profile_fields: ProfileFields;
}

export interface AvatarResponse {
	ok: boolean;
	avatar_url: string;
	user: SessionUser;
}

export interface SSOApp {
	slug: string;
	name: string;
	origin: string;
}

export const PLATFORM_VERSION = 'v0.14.2';

export interface PasskeyCredential {
	id: string;
	user_id?: string;
	attestation_type?: string;
	sign_count?: number;
	transports?: string[];
	backup_eligible?: boolean;
	backup_state?: boolean;
	label: string;
	created_at: string;
	last_used_at?: string | null;
}

export interface SecurityOverviewResponse {
	passkeys: PasskeyCredential[];
	totp_enabled: boolean;
	totp_verified_at?: string | null;
	recovery_codes_remaining: number;
	has_password: boolean;
	has_google: boolean;
	passkey_available: boolean;
	email_otp_available: boolean;
	sms_otp_available: boolean;
	totp_available: boolean;
	password_auth_enabled: boolean;
}

export interface AuthConfigResponse {
	app_slug: string;
	app_name: string;
	dev_login: boolean;
	turnstile_enabled: boolean;
	turnstile_site_key: string;
	sso_enabled: boolean;
	public_signup_enabled?: boolean;
	google_enabled?: boolean;
	password_auth_enabled?: boolean;
	passkey_enabled?: boolean;
	email_otp_enabled?: boolean;
	sms_otp_enabled?: boolean;
	totp_enabled?: boolean;
	version?: string;
	app_commit?: string;
	app_version?: string;
	platform_version?: string;
}

export interface MeResponse {
	authenticated: boolean;
	app_slug: string;
	app_name: string;
	dev_login: boolean;
	turnstile_enabled?: boolean;
	turnstile_site_key?: string;
	sso_enabled?: boolean;
	public_signup_enabled?: boolean;
	google_enabled?: boolean;
	password_auth_enabled?: boolean;
	passkey_enabled?: boolean;
	email_otp_enabled?: boolean;
	sms_otp_enabled?: boolean;
	totp_enabled?: boolean;
	version?: string;
	app_commit?: string;
	app_version?: string;
	platform_version?: string;
	sso_apps?: SSOApp[];
	sso_targets?: string[];
	profile_fields?: ProfileFields;
	user?: SessionUser;
}

export async function performLogout(redirectTo = '/'): Promise<void> {
	try {
		await apiFetch('/auth/logout', { method: 'POST' });
	} finally {
		if (typeof window !== 'undefined') {
			if (redirectTo && window.location.pathname !== redirectTo) {
				window.location.assign(redirectTo);
			} else {
				window.location.reload();
			}
		}
	}
}

export function resolveSignInNextPath(nextPath?: string): string {
	const extractInnerNext = (candidate: string): string | null => {
		try {
			const u = new URL(candidate, 'http://mwap.local');
			if (u.pathname === '/' || u.pathname === '/login') {
				const inner = u.searchParams.get('next')?.trim() || '';
				if (inner.startsWith('/') && !inner.startsWith('//')) {
					return inner;
				}
				if (u.searchParams.has('auth_error') || u.searchParams.has('auth_action')) {
					return '/';
				}
			}
		} catch {
			// ignore malformed path
		}
		return null;
	};

	const raw = (nextPath || '').trim();
	if (raw) {
		const unwrapped = extractInnerNext(raw);
		if (unwrapped) return unwrapped;
		if (raw.startsWith('/') && !raw.startsWith('//')) return raw;
	}
	if (typeof window !== 'undefined') {
		const fromWindow = extractInnerNext(window.location.pathname + window.location.search);
		if (fromWindow) return fromWindow;
	}
	return '/';
}

export function buildGoogleStartHref(nextPath = '/', turnstileToken = ''): string {
	const params = new URLSearchParams();
	params.set('next', resolveSignInNextPath(nextPath));
	if (turnstileToken) {
		params.set('cf_turnstile_response', turnstileToken);
	}
	return `/auth/google/start?${params.toString()}`;
}

export function buildSsoLaunchHref(appSlug: string, nextPath = '/'): string {
	const params = new URLSearchParams();
	params.set('app', appSlug);
	if (nextPath && nextPath !== '/') {
		params.set('next', nextPath);
	}
	return `/auth/sso/launch?${params.toString()}`;
}
