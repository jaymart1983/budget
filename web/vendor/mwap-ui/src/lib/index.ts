export {
	apiFetch,
	ApiError,
	buildGoogleStartHref,
	buildSsoLaunchHref,
	performLogout,
	PLATFORM_VERSION,
	resolveSignInNextPath,
	type AuthConfigResponse,
	type AvatarResponse,
	type MeResponse,
	type PasskeyCredential,
	type ProfileFields,
	type ProfileResponse,
	type SecurityOverviewResponse,
	type SessionUser,
	type SSOApp,
	type UserProfile
} from './api.js';
export {
	base64urlToBuffer,
	bufferToBase64url,
	isWebAuthnSupported,
	prepareCreationOptions,
	prepareRequestOptions,
	serializeAssertionCredential,
	serializeRegistrationCredential
} from './webauthn.js';
export { themeStore, createThemeStore, ACCENT_PRESETS, type AccentPreset, type SchemePref } from './theme.svelte.js';
export { createStreamHub, type StreamHub, type StreamMessage } from './stream.js';
export { parseMarkdownBlocks, type MarkdownBlock } from './markdown.js';
export {
	COMMON_US_TIMEZONES,
	FALLBACK_IANA_TIMEZONES,
	getSupportedTimezones,
	inferTimezoneFromAddress,
	type TimezoneOption
} from './timezone.js';
export {
	AVATAR_PRESET_ICONS,
	AVATAR_ICON_CATEGORIES,
	AVATAR_BG_SWATCHES,
	renderPresetAvatarToCanvas,
	type AvatarPresetIcon,
	type AvatarIconCategory,
	type AvatarBgSwatch,
	type SvgShape
} from './avatar-presets.js';

export {
	DEFAULT_NODE_WIDTH,
	DEFAULT_NODE_HEIGHT,
	DEFAULT_GRID_SIZE,
	DEFAULT_ALIGN_THRESHOLD,
	DEFAULT_PORT_SNAP_RADIUS,
	MIN_ZOOM,
	MAX_ZOOM,
	clampZoom,
	nodeWidth,
	nodeHeight,
	clientToCanvasPoint,
	snapToGrid,
	resolveNodePorts,
	getPortCenter,
	arePortsCompatible,
	canAddEdge,
	computeAlignmentSnap,
	findNearestInputPort,
	buildBezierWirePath,
	autoLayoutFlow,
	computeFitTransform,
	resolveActiveFlowTab,
	createFlowTab,
	renameFlowTab,
	toggleFlowTabEnabled,
	deleteFlowTab,
	updateFlowTabGraph,
	type FlowPort,
	type FlowNode,
	type FlowEdge,
	type FlowNodeTypeDef,
	type FlowGraph,
	type FlowTab,
	type DeleteFlowTabResult,
	type CanvasPoint,
	type AlignmentGuide,
	type AlignmentSnapResult,
	type WireSnapMatch,
	type EdgeValidationResult,
	type LayoutOptions
} from './flow.js';

export { default as AppShell, type NavItem } from './components/AppShell.svelte';
export { default as ProfileMenu, type ProfileMenuItem } from './components/ProfileMenu.svelte';
export { default as AvatarCropModal } from './components/AvatarCropModal.svelte';
export { default as AccountSecurityPanel } from './components/AccountSecurityPanel.svelte';
export {
	default as ProfileSettingsPanel,
	type ProfileSettingsTab,
	type ProfileSettingsTabIcon
} from './components/ProfileSettingsPanel.svelte';
export { default as PwaInstallBanner } from './components/PwaInstallBanner.svelte';
export { default as Dialog } from './components/Dialog.svelte';
export { default as ThemePicker } from './components/ThemePicker.svelte';
export { default as SignInCard } from './components/SignInCard.svelte';
export { default as ConnectedAiPanel } from './components/ConnectedAiPanel.svelte';
export { default as AiChatComposer, type AiComposerModel } from './components/AiChatComposer.svelte';
export { default as AiThreadPanel } from './components/AiThreadPanel.svelte';
export { default as FlowBuilder } from './components/FlowBuilder.svelte';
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
