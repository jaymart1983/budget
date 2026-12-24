export {
	apiFetch,
	ApiError,
	buildGoogleStartHref,
	buildSsoLaunchHref,
	resolveSignInNextPath,
	type AuthConfigResponse,
	type MeResponse,
	type SessionUser,
	type SSOApp
} from './api.js';
export { themeStore, createThemeStore, ACCENT_PRESETS, type AccentPreset, type SchemePref } from './theme.svelte.js';
export { createStreamHub, type StreamHub, type StreamMessage } from './stream.js';
export { parseMarkdownBlocks, type MarkdownBlock } from './markdown.js';

export { default as AppShell, type NavItem } from './components/AppShell.svelte';
export { default as AppSwitcher } from './components/AppSwitcher.svelte';
export { default as Dialog } from './components/Dialog.svelte';
export { default as ThemePicker } from './components/ThemePicker.svelte';
export { default as SignInCard } from './components/SignInCard.svelte';
export { default as ConnectedAiPanel } from './components/ConnectedAiPanel.svelte';
export { default as AiThreadPanel } from './components/AiThreadPanel.svelte';
export { default as SafeMarkdown } from './components/SafeMarkdown.svelte';
export { default as ChatPanel, type ChatRoom, type ChatMessage } from './components/ChatPanel.svelte';
export { default as VideoCallOverlay, type RtcCall } from './components/VideoCallOverlay.svelte';
export { default as ConnectGmailCard } from './components/ConnectGmailCard.svelte';
export {
	default as VideoTimelineEditor,
	type TimelineClip,
	type TextOverlay,
	type ExportResult
} from './components/VideoTimelineEditor.svelte';
export {
	default as MailClient,
	type MailAddress,
	type MailMailbox,
	type MailLabel,
	type MailThread,
	type MailMessage
} from './components/MailClient.svelte';
