<script lang="ts">
	import { apiFetch } from '../api.js';
	import { createStreamHub } from '../stream.js';

	export interface RtcCall {
		id: string;
		caller_id: string;
		caller_name: string;
		callee_id: string;
		callee_name?: string;
		context?: string;
		status: 'ringing' | 'active' | 'ended' | 'declined' | 'missed';
	}

	interface Props {
		currentUserId: string;
		activeCall?: RtcCall | null;
		onCallClosed?: () => void;
	}

	let { currentUserId, activeCall = $bindable<RtcCall | null>(null), onCallClosed }: Props = $props();

	let incomingCall = $state<RtcCall | null>(null);
	let localVideoEl = $state<HTMLVideoElement | null>(null);
	let remoteVideoEl = $state<HTMLVideoElement | null>(null);
	let statusText = $state('Idle');
	let muted = $state(false);
	let cameraOff = $state(false);
	let facingMode = $state<'user' | 'environment'>('user');

	let pc: RTCPeerConnection | null = null;
	let ws: WebSocket | null = null;
	let localStream: MediaStream | null = null;

	async function startMedia(mode: 'user' | 'environment') {
		if (localStream) {
			for (const t of localStream.getTracks()) t.stop();
		}
		localStream = await navigator.mediaDevices.getUserMedia({
			video: { facingMode: mode },
			audio: true
		});
		if (localVideoEl) {
			localVideoEl.srcObject = localStream;
		}
		return localStream;
	}

	async function connectWebRTC(call: RtcCall, isInitiator: boolean) {
		statusText = 'Connecting…';
		const iceRes = await apiFetch<{ iceServers: RTCIceServer[] }>('/api/rtc/ice-config');
		const stream = await startMedia(facingMode);

		pc = new RTCPeerConnection({ iceServers: iceRes.iceServers ?? [] });
		for (const track of stream.getTracks()) {
			pc.addTrack(track, stream);
		}
		pc.ontrack = (ev) => {
			if (remoteVideoEl && ev.streams[0]) {
				remoteVideoEl.srcObject = ev.streams[0];
				statusText = 'Live';
			}
		};
		pc.onicecandidate = (ev) => {
			if (ev.candidate && ws && ws.readyState === WebSocket.OPEN) {
				ws.send(JSON.stringify({ type: 'ice-candidate', payload: ev.candidate }));
			}
		};

		const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
		ws = new WebSocket(`${proto}//${window.location.host}/ws/rtc/${encodeURIComponent(call.id)}`);

		ws.onmessage = async (ev) => {
			const msg = JSON.parse(ev.data) as { type: string; payload?: unknown };
			if (!pc) return;
			if (msg.type === 'peer-joined' && isInitiator) {
				const offer = await pc.createOffer();
				await pc.setLocalDescription(offer);
				ws?.send(JSON.stringify({ type: 'offer', payload: offer }));
			} else if (msg.type === 'offer' && msg.payload) {
				await pc.setRemoteDescription(new RTCSessionDescription(msg.payload as RTCSessionDescriptionInit));
				const answer = await pc.createAnswer();
				await pc.setLocalDescription(answer);
				ws?.send(JSON.stringify({ type: 'answer', payload: answer }));
				statusText = 'Live';
			} else if (msg.type === 'answer' && msg.payload) {
				await pc.setRemoteDescription(new RTCSessionDescription(msg.payload as RTCSessionDescriptionInit));
				statusText = 'Live';
			} else if (msg.type === 'ice-candidate' && msg.payload) {
				try {
					await pc.addIceCandidate(new RTCIceCandidate(msg.payload as RTCIceCandidateInit));
				} catch {
					// Ignore stale ICE candidates.
				}
			} else if (msg.type === 'hangup') {
				cleanup();
			}
		};
	}

	async function answerIncoming() {
		if (!incomingCall) return;
		const call = incomingCall;
		incomingCall = null;
		activeCall = await apiFetch<RtcCall>(`/api/rtc/calls/${encodeURIComponent(call.id)}/accept`, {
			method: 'POST'
		});
		await connectWebRTC(activeCall, false);
	}

	async function declineIncoming() {
		if (!incomingCall) return;
		const id = incomingCall.id;
		incomingCall = null;
		await apiFetch(`/api/rtc/calls/${encodeURIComponent(id)}/decline`, { method: 'POST' });
	}

	async function endCall() {
		if (activeCall) {
			const id = activeCall.id;
			ws?.send(JSON.stringify({ type: 'hangup' }));
			await apiFetch(`/api/rtc/calls/${encodeURIComponent(id)}/end`, { method: 'POST' }).catch(() => {});
		}
		cleanup();
	}

	function toggleMute() {
		muted = !muted;
		if (localStream) {
			for (const t of localStream.getAudioTracks()) t.enabled = !muted;
		}
	}

	function toggleCamera() {
		cameraOff = !cameraOff;
		if (localStream) {
			for (const t of localStream.getVideoTracks()) t.enabled = !cameraOff;
		}
	}

	async function flipCamera() {
		facingMode = facingMode === 'user' ? 'environment' : 'user';
		const stream = await startMedia(facingMode);
		if (pc) {
			const newVideo = stream.getVideoTracks()[0];
			const sender = pc.getSenders().find((s) => s.track?.kind === 'video');
			if (sender && newVideo) await sender.replaceTrack(newVideo);
		}
	}

	function cleanup() {
		if (ws) {
			ws.close();
			ws = null;
		}
		if (pc) {
			pc.close();
			pc = null;
		}
		if (localStream) {
			for (const t of localStream.getTracks()) t.stop();
			localStream = null;
		}
		activeCall = null;
		statusText = 'Idle';
		onCallClosed?.();
	}

	$effect(() => {
		if (activeCall && activeCall.caller_id === currentUserId && !pc) {
			void connectWebRTC(activeCall, true);
		}
	});

	$effect(() => {
		const hub = createStreamHub();
		const unsub = hub.subscribe((ev) => {
			if (ev.type === 'rtc.call.ringing') {
				const c = ev.data as RtcCall;
				if (c.callee_id === currentUserId && !activeCall) {
					incomingCall = c;
				}
			} else if (ev.type === 'rtc.call.ended' || ev.type === 'rtc.call.declined') {
				const c = ev.data as RtcCall;
				if (incomingCall?.id === c.id) incomingCall = null;
				if (activeCall?.id === c.id) cleanup();
			}
		});
		return () => {
			unsub();
			hub.close();
		};
	});
</script>

{#if incomingCall}
	<div class="incoming-banner mwap-card" role="alertdialog" aria-label="Incoming video call">
		<div>
			<strong>Incoming Video Call from {incomingCall.caller_name}</strong>
			{#if incomingCall.context}
				<p class="muted">{incomingCall.context}</p>
			{/if}
		</div>
		<div class="call-actions">
			<button type="button" class="mwap-btn mwap-btn-primary" onclick={answerIncoming}>Answer</button>
			<button type="button" class="mwap-btn" onclick={declineIncoming}>Decline</button>
		</div>
	</div>
{/if}

{#if activeCall}
	<div class="call-overlay" role="dialog" aria-modal="true" aria-label="Live video session">
		<div class="call-stage">
			<video bind:this={remoteVideoEl} autoplay playsinline class="remote-video">
				<track kind="captions" />
			</video>
			<video bind:this={localVideoEl} autoplay playsinline muted class="local-video"></video>
			<div class="call-header">
				<strong>{activeCall.context || 'Live Video Session'}</strong>
				<span class="status-pill">{statusText}</span>
			</div>
			<div class="call-controls">
				<button type="button" class="mwap-btn" onclick={toggleMute}>
					{muted ? 'Unmute' : 'Mute'}
				</button>
				<button type="button" class="mwap-btn" onclick={toggleCamera}>
					{cameraOff ? 'Camera On' : 'Camera Off'}
				</button>
				<button type="button" class="mwap-btn" onclick={flipCamera}>
					Flip Camera
				</button>
				<button type="button" class="mwap-btn danger" onclick={endCall}>
					End Call
				</button>
			</div>
		</div>
	</div>
{/if}

<style>
	.incoming-banner {
		position: fixed;
		right: 1rem;
		bottom: 1rem;
		z-index: 900;
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 1rem;
		max-width: 440px;
		border: 2px solid var(--accent);
	}
	.call-actions {
		display: flex;
		gap: 0.5rem;
	}
	.call-overlay {
		position: fixed;
		inset: 0;
		z-index: 1000;
		background: #0b0d12;
		display: flex;
		align-items: center;
		justify-content: center;
	}
	.call-stage {
		position: relative;
		width: 100%;
		height: 100%;
		display: flex;
		align-items: center;
		justify-content: center;
	}
	.remote-video {
		width: 100%;
		height: 100%;
		object-fit: cover;
	}
	.local-video {
		position: absolute;
		right: 1rem;
		bottom: 5.5rem;
		width: min(30vw, 220px);
		aspect-ratio: 4 / 3;
		border-radius: 0.75rem;
		object-fit: cover;
		border: 2px solid rgba(255, 255, 255, 0.7);
		background: #1a1f2b;
	}
	.call-header {
		position: absolute;
		top: 1rem;
		left: 1rem;
		right: 1rem;
		display: flex;
		justify-content: space-between;
		align-items: center;
		color: #fff;
		background: rgba(0, 0, 0, 0.45);
		padding: 0.5rem 0.9rem;
		border-radius: 0.6rem;
	}
	.status-pill {
		font-size: 0.8rem;
		padding: 0.2rem 0.55rem;
		border-radius: 999px;
		background: var(--accent);
		color: #fff;
	}
	.call-controls {
		position: absolute;
		bottom: 1.25rem;
		display: flex;
		flex-wrap: wrap;
		gap: 0.6rem;
		background: rgba(0, 0, 0, 0.55);
		padding: 0.6rem 0.9rem;
		border-radius: 999px;
	}
	.danger {
		background: #c62828;
		color: #fff;
		border-color: #c62828;
	}
	.muted {
		color: var(--text-muted);
		font-size: 0.85rem;
		margin: 0.2rem 0 0;
	}
</style>
