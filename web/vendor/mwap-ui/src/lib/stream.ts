// Single-connection cross-tab BroadcastChannel SSE hub with leader election & failover.

export interface StreamMessage {
	type: string;
	data: unknown;
}

type Listener = (msg: StreamMessage) => void;

export interface StreamHub {
	subscribe(fn: Listener): () => void;
	close(): void;
}

export function createStreamHub(url = '/api/events/stream', channelName = 'mwap-sse-hub'): StreamHub {
	const listeners = new Set<Listener>();
	const tabId = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;

	let bc: BroadcastChannel | null = null;
	let es: EventSource | null = null;
	let isLeader = false;
	let leaderLastSeen = 0;
	let hbTimer: ReturnType<typeof setInterval> | null = null;

	function emit(msg: StreamMessage) {
		for (const fn of listeners) {
			try {
				fn(msg);
			} catch {
				// Isolate subscriber errors.
			}
		}
	}

	function openEventSource() {
		if (es || typeof EventSource === 'undefined') return;
		es = new EventSource(url, { withCredentials: true });
		es.addEventListener('message', (ev) => {
			try {
				const parsed = JSON.parse((ev as MessageEvent).data) as StreamMessage;
				emit(parsed);
				bc?.postMessage({ kind: 'event', from: tabId, payload: parsed });
			} catch {
				// Ignore malformed frames.
			}
		});
	}

	function closeEventSource() {
		if (es) {
			es.close();
			es = null;
		}
	}

	function becomeLeader() {
		if (isLeader) return;
		isLeader = true;
		leaderLastSeen = Date.now();
		openEventSource();
		bc?.postMessage({ kind: 'heartbeat', from: tabId });
	}

	function start() {
		if (typeof window === 'undefined') return;
		if (typeof BroadcastChannel !== 'undefined' && !bc) {
			bc = new BroadcastChannel(channelName);
			bc.onmessage = (ev) => {
				const d = ev.data;
				if (!d || d.from === tabId) return;
				if (d.kind === 'heartbeat') {
					leaderLastSeen = Date.now();
					if (isLeader && d.from < tabId) {
						isLeader = false;
						closeEventSource();
					}
				} else if (d.kind === 'event' && d.payload) {
					emit(d.payload as StreamMessage);
				}
			};
		}

		leaderLastSeen = Date.now();
		// Brief grace period to detect an existing leader tab before opening EventSource.
		setTimeout(() => {
			if (listeners.size > 0 && Date.now() - leaderLastSeen >= 250) {
				becomeLeader();
			}
		}, 300);

		if (!hbTimer) {
			hbTimer = setInterval(() => {
				if (listeners.size === 0) return;
				if (isLeader) {
					bc?.postMessage({ kind: 'heartbeat', from: tabId });
				} else if (Date.now() - leaderLastSeen > 5000) {
					becomeLeader();
				}
			}, 2000);
		}
	}

	function stop() {
		isLeader = false;
		closeEventSource();
		if (hbTimer) {
			clearInterval(hbTimer);
			hbTimer = null;
		}
		if (bc) {
			bc.close();
			bc = null;
		}
	}

	return {
		subscribe(fn: Listener) {
			const wasEmpty = listeners.size === 0;
			listeners.add(fn);
			if (wasEmpty) start();
			return () => {
				listeners.delete(fn);
				if (listeners.size === 0) stop();
			};
		},
		close: stop
	};
}
