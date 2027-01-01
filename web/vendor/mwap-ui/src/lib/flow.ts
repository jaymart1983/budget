// Pure geometry, snapping, alignment, magnetic port matching, validation,
// and horizontal DAG auto-layout helpers for @mwap/ui <FlowBuilder />.

export const DEFAULT_NODE_WIDTH = 244;
export const DEFAULT_NODE_HEIGHT = 88;
export const DEFAULT_GRID_SIZE = 20;
export const DEFAULT_ALIGN_THRESHOLD = 8;
export const DEFAULT_PORT_SNAP_RADIUS = 36;
export const MIN_ZOOM = 0.4;
export const MAX_ZOOM = 1.6;

export interface FlowPort {
	id: string;
	label?: string;
	/** Optional type compatibility tag (omitted or "*" matches any port). */
	type?: string;
}

export interface FlowNode {
	id: string;
	kind: string;
	title: string;
	subtitle?: string;
	x: number;
	y: number;
	width?: number;
	height?: number;
	enabled?: boolean;
	inputs?: FlowPort[];
	outputs?: FlowPort[];
	config?: Record<string, unknown>;
	badge?: string;
	meta?: Record<string, unknown>;
}

export interface FlowEdge {
	id: string;
	from: string;
	fromPort?: string;
	to: string;
	toPort?: string;
	label?: string;
	branch?: string;
	active?: boolean;
	color?: string;
}

export interface FlowNodeTypeDef {
	kind: string;
	label: string;
	icon?: string;
	accent?: string;
	description?: string;
	inputs?: FlowPort[];
	outputs?: FlowPort[];
	defaultTitle?: string;
	defaultSubtitle?: string;
	defaultConfig?: Record<string, unknown>;
	creatable?: boolean;
}

export interface FlowGraph {
	version?: number;
	nodes: FlowNode[];
	edges: FlowEdge[];
}

export interface FlowTab {
	id: string;
	name: string;
	description?: string;
	enabled: boolean;
	graph: FlowGraph;
	locked?: boolean;
	kind?: string;
}

export interface DeleteFlowTabResult {
	tabs: FlowTab[];
	activeTabId: string;
	deleted: boolean;
}

export interface CanvasPoint {
	x: number;
	y: number;
}

export interface AlignmentGuide {
	axis: 'x' | 'y';
	pos: number;
	start: number;
	end: number;
}

export interface AlignmentSnapResult {
	x: number;
	y: number;
	guides: AlignmentGuide[];
}

export interface WireSnapMatch {
	nodeId: string;
	portId: string;
	port: FlowPort;
	x: number;
	y: number;
	distance: number;
}

export interface EdgeValidationResult {
	ok: boolean;
	reason?: 'self_loop' | 'duplicate' | 'missing_node' | 'incompatible_port';
}

export interface LayoutOptions {
	gridSize?: number;
	colGap?: number;
	rowGap?: number;
	startX?: number;
	startY?: number;
	nodeWidth?: number;
	nodeHeight?: number;
}

export function clampZoom(z: number): number {
	if (!Number.isFinite(z)) return 1;
	return Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, Math.round(z * 100) / 100));
}

export function nodeWidth(node: Pick<FlowNode, 'width'>): number {
	return node.width && node.width > 0 ? node.width : DEFAULT_NODE_WIDTH;
}

export function nodeHeight(node: Pick<FlowNode, 'height'>): number {
	return node.height && node.height > 0 ? node.height : DEFAULT_NODE_HEIGHT;
}

/**
 * Convert pointer client coordinates to logical canvas coordinates,
 * accounting for viewport bounding rect, pan offset, and zoom scale.
 */
export function clientToCanvasPoint(
	clientX: number,
	clientY: number,
	rect: { left: number; top: number },
	panX: number,
	panY: number,
	zoom: number
): CanvasPoint {
	const safeZoom = zoom > 0 ? zoom : 1;
	return {
		x: (clientX - rect.left - panX) / safeZoom,
		y: (clientY - rect.top - panY) / safeZoom
	};
}

/** Snap a coordinate onto the nearest grid increment when enabled. */
export function snapToGrid(value: number, gridSize = DEFAULT_GRID_SIZE, enabled = true): number {
	if (!enabled || !Number.isFinite(gridSize) || gridSize <= 0) {
		const rounded = Math.round(value);
		return rounded === 0 ? 0 : rounded;
	}
	const snapped = Math.round(value / gridSize) * gridSize;
	return snapped === 0 ? 0 : snapped;
}

/**
 * Resolve effective input & output ports for a node, checking node-level overrides first,
 * then matching FlowNodeTypeDef, and defaulting to a single input/output port if unspecified.
 */
export function resolveNodePorts(
	node: FlowNode,
	nodeTypes?: readonly FlowNodeTypeDef[]
): { inputs: FlowPort[]; outputs: FlowPort[] } {
	const def = nodeTypes?.find((t) => t.kind === node.kind);
	const inputs =
		node.inputs !== undefined
			? node.inputs
			: def?.inputs !== undefined
				? def.inputs
				: [{ id: 'in' }];
	const outputs =
		node.outputs !== undefined
			? node.outputs
			: def?.outputs !== undefined
				? def.outputs
				: [{ id: 'out' }];
	return { inputs, outputs };
}

/** Compute the logical canvas center point of a node's input or output port. */
export function getPortCenter(
	node: FlowNode,
	side: 'in' | 'out',
	portIndex: number,
	portCount: number
): CanvasPoint {
	const w = nodeWidth(node);
	const h = nodeHeight(node);
	const count = Math.max(1, portCount);
	const clampedIdx = Math.max(0, Math.min(count - 1, portIndex));
	return {
		x: side === 'in' ? node.x : node.x + w,
		y: node.y + ((clampedIdx + 1) / (count + 1)) * h
	};
}

/** Check whether an output port can legally wire into an input port. */
export function arePortsCompatible(fromPort?: FlowPort, toPort?: FlowPort): boolean {
	const a = (fromPort?.type ?? '').trim();
	const b = (toPort?.type ?? '').trim();
	if (!a || !b || a === '*' || b === '*') return true;
	return a === b;
}

/** Validate a proposed edge against self-loops, duplicates, missing nodes, and port compatibility. */
export function canAddEdge(
	graph: FlowGraph,
	candidate: { from: string; fromPort?: string; to: string; toPort?: string },
	nodeTypes?: readonly FlowNodeTypeDef[]
): EdgeValidationResult {
	if (!candidate.from || !candidate.to) {
		return { ok: false, reason: 'missing_node' };
	}
	if (candidate.from === candidate.to) {
		return { ok: false, reason: 'self_loop' };
	}
	const srcNode = graph.nodes.find((n) => n.id === candidate.from);
	const dstNode = graph.nodes.find((n) => n.id === candidate.to);
	if (!srcNode || !dstNode) {
		return { ok: false, reason: 'missing_node' };
	}

	const srcPorts = resolveNodePorts(srcNode, nodeTypes).outputs;
	const dstPorts = resolveNodePorts(dstNode, nodeTypes).inputs;
	const normFromPort = candidate.fromPort || srcPorts[0]?.id || 'out';
	const normToPort = candidate.toPort || dstPorts[0]?.id || 'in';

	const fromPortObj = srcPorts.find((p) => p.id === normFromPort) ?? srcPorts[0];
	const toPortObj = dstPorts.find((p) => p.id === normToPort) ?? dstPorts[0];
	if (!arePortsCompatible(fromPortObj, toPortObj)) {
		return { ok: false, reason: 'incompatible_port' };
	}

	const duplicate = graph.edges.some((e) => {
		if (e.from !== candidate.from || e.to !== candidate.to) return false;
		const eFromPort = e.fromPort || srcPorts[0]?.id || 'out';
		const eToPort = e.toPort || dstPorts[0]?.id || 'in';
		return eFromPort === normFromPort && eToPort === normToPort;
	});
	if (duplicate) {
		return { ok: false, reason: 'duplicate' };
	}
	return { ok: true };
}

/**
 * Compute snapped (x, y) position and alignment guide lines while dragging a node.
 * Checks X/Y edges and centers against all other nodes within `threshold` (default 8px);
 * axes that do not align to a peer fall back to grid snapping when `snapGrid` is enabled.
 */
export function computeAlignmentSnap(
	dragging: { id: string; x: number; y: number; width?: number; height?: number },
	otherNodes: readonly FlowNode[],
	options: { threshold?: number; gridSize?: number; snapGrid?: boolean } = {}
): AlignmentSnapResult {
	const threshold = options.threshold ?? DEFAULT_ALIGN_THRESHOLD;
	const gridSize = options.gridSize ?? DEFAULT_GRID_SIZE;
	const snapGrid = options.snapGrid ?? true;

	const dw = nodeWidth(dragging);
	const dh = nodeHeight(dragging);

	let bestDx = threshold + 1;
	let snappedX = snapToGrid(dragging.x, gridSize, snapGrid);
	let xGuide: AlignmentGuide | null = null;

	let bestDy = threshold + 1;
	let snappedY = snapToGrid(dragging.y, gridSize, snapGrid);
	let yGuide: AlignmentGuide | null = null;

	const dragXAnchors = [0, dw / 2, dw];
	const dragYAnchors = [0, dh / 2, dh];

	for (const peer of otherNodes) {
		if (peer.id === dragging.id) continue;
		const pw = nodeWidth(peer);
		const ph = nodeHeight(peer);

		const peerXPositions = [peer.x, peer.x + pw / 2, peer.x + pw];
		for (const anchorOffset of dragXAnchors) {
			const dragPos = dragging.x + anchorOffset;
			for (const peerPos of peerXPositions) {
				const dist = Math.abs(dragPos - peerPos);
				if (dist <= threshold && dist < bestDx) {
					bestDx = dist;
					snappedX = Math.round(peerPos - anchorOffset);
					const minY = Math.min(dragging.y, peer.y) - 16;
					const maxY = Math.max(dragging.y + dh, peer.y + ph) + 16;
					xGuide = { axis: 'x', pos: Math.round(peerPos), start: minY, end: maxY };
				}
			}
		}

		const peerYPositions = [peer.y, peer.y + ph / 2, peer.y + ph];
		for (const anchorOffset of dragYAnchors) {
			const dragPos = dragging.y + anchorOffset;
			for (const peerPos of peerYPositions) {
				const dist = Math.abs(dragPos - peerPos);
				if (dist <= threshold && dist < bestDy) {
					bestDy = dist;
					snappedY = Math.round(peerPos - anchorOffset);
					const minX = Math.min(dragging.x, peer.x) - 16;
					const maxX = Math.max(dragging.x + dw, peer.x + pw) + 16;
					yGuide = { axis: 'y', pos: Math.round(peerPos), start: minX, end: maxX };
				}
			}
		}
	}

	const guides: AlignmentGuide[] = [];
	if (xGuide) {
		// Recompute vertical span using final snappedY so guide endpoints hug both nodes cleanly.
		xGuide = {
			...xGuide,
			start: Math.min(xGuide.start, snappedY - 16),
			end: Math.max(xGuide.end, snappedY + dh + 16)
		};
		guides.push(xGuide);
	}
	if (yGuide) {
		yGuide = {
			...yGuide,
			start: Math.min(yGuide.start, snappedX - 16),
			end: Math.max(yGuide.end, snappedX + dw + 16)
		};
		guides.push(yGuide);
	}

	return {
		x: snappedX === 0 ? 0 : snappedX,
		y: snappedY === 0 ? 0 : snappedY,
		guides
	};
}

/**
 * Find the nearest compatible input port within `snapRadius` (default 36px) of `pointer`
 * while dragging a wire from `source`. Automatically rejects self-loops, duplicates,
 * and incompatible port types.
 */
export function findNearestInputPort(
	pointer: CanvasPoint,
	source: { nodeId: string; portId?: string; port?: FlowPort },
	graph: FlowGraph,
	nodeTypes?: readonly FlowNodeTypeDef[],
	snapRadius = DEFAULT_PORT_SNAP_RADIUS
): WireSnapMatch | null {
	let best: WireSnapMatch | null = null;
	for (const node of graph.nodes) {
		if (node.id === source.nodeId) continue;
		const { inputs } = resolveNodePorts(node, nodeTypes);
		for (let i = 0; i < inputs.length; i += 1) {
			const port = inputs[i];
			const check = canAddEdge(
				graph,
				{ from: source.nodeId, fromPort: source.portId, to: node.id, toPort: port.id },
				nodeTypes
			);
			if (!check.ok) continue;

			const center = getPortCenter(node, 'in', i, inputs.length);
			const distance = Math.hypot(pointer.x - center.x, pointer.y - center.y);
			if (distance <= snapRadius && (!best || distance < best.distance)) {
				best = {
					nodeId: node.id,
					portId: port.id,
					port,
					x: center.x,
					y: center.y,
					distance
				};
			}
		}
	}
	return best;
}

/** Build a smooth Node-RED horizontal cubic Bezier SVG path and its t=0.5 midpoint. */
export function buildBezierWirePath(
	x1: number,
	y1: number,
	x2: number,
	y2: number
): { d: string; mx: number; my: number } {
	const dx = Math.max(52, Math.abs(x2 - x1) * 0.45);
	const cx1 = x1 + dx;
	const cy1 = y1;
	const cx2 = x2 - dx;
	const cy2 = y2;
	const d = `M ${x1} ${y1} C ${cx1} ${cy1}, ${cx2} ${cy2}, ${x2} ${y2}`;
	// Exact cubic Bezier midpoint at t = 0.5: (P0 + 3*P1 + 3*P2 + P3) / 8
	const mx = (x1 + 3 * cx1 + 3 * cx2 + x2) / 8;
	const my = (y1 + 3 * cy1 + 3 * cy2 + y2) / 8;
	return { d, mx, my };
}

/**
 * Compute a clean left-to-right horizontal DAG layout for `graph`, snapping all resulting
 * node coordinates to `gridSize` (default 20px). Handles disconnected nodes and cycles cleanly
 * without mutating the input graph.
 */
export function autoLayoutFlow(graph: FlowGraph, options: LayoutOptions = {}): FlowGraph {
	const gridSize = options.gridSize ?? DEFAULT_GRID_SIZE;
	const colGap = options.colGap ?? 100;
	const rowGap = options.rowGap ?? 32;
	const startX = options.startX ?? 40;
	const startY = options.startY ?? 40;
	const baseW = options.nodeWidth ?? DEFAULT_NODE_WIDTH;
	const baseH = options.nodeHeight ?? DEFAULT_NODE_HEIGHT;

	if (graph.nodes.length === 0) {
		return { ...graph, nodes: [], edges: [...graph.edges] };
	}

	const nodeIndex = new Map<string, number>();
	const inDegree = new Map<string, number>();
	const outgoing = new Map<string, string[]>();
	const incoming = new Map<string, string[]>();

	for (let i = 0; i < graph.nodes.length; i += 1) {
		const n = graph.nodes[i];
		nodeIndex.set(n.id, i);
		inDegree.set(n.id, 0);
		outgoing.set(n.id, []);
		incoming.set(n.id, []);
	}

	for (const e of graph.edges) {
		if (e.from === e.to) continue;
		if (!nodeIndex.has(e.from) || !nodeIndex.has(e.to)) continue;
		const outs = outgoing.get(e.from)!;
		if (!outs.includes(e.to)) {
			outs.push(e.to);
			incoming.get(e.to)!.push(e.from);
			inDegree.set(e.to, (inDegree.get(e.to) ?? 0) + 1);
		}
	}

	// Longest-path topological layering (Kahn's algorithm)
	const layer = new Map<string, number>();
	const queue: string[] = [];
	for (const n of graph.nodes) {
		if ((inDegree.get(n.id) ?? 0) === 0) {
			layer.set(n.id, 0);
			queue.push(n.id);
		}
	}

	let cursor = 0;
	while (cursor < queue.length) {
		const u = queue[cursor++];
		const uLayer = layer.get(u) ?? 0;
		for (const v of outgoing.get(u) ?? []) {
			const nextLayer = Math.max(layer.get(v) ?? 0, uLayer + 1);
			layer.set(v, nextLayer);
			const rem = (inDegree.get(v) ?? 1) - 1;
			inDegree.set(v, rem);
			if (rem === 0) {
				queue.push(v);
			}
		}
	}

	// Cycle-safe placement for any nodes not reached by Kahn's pass.
	let maxLayer = 0;
	for (const lv of layer.values()) {
		if (lv > maxLayer) maxLayer = lv;
	}
	for (const n of graph.nodes) {
		if (!layer.has(n.id)) {
			let derived = 0;
			for (const p of incoming.get(n.id) ?? []) {
				if (layer.has(p)) {
					derived = Math.max(derived, (layer.get(p) ?? 0) + 1);
				}
			}
			if (derived === 0 && maxLayer > 0) {
				derived = maxLayer + 1;
			}
			layer.set(n.id, derived);
			if (derived > maxLayer) maxLayer = derived;
		}
	}

	// Group nodes by column layer and order each column by parent barycenter to reduce crossings.
	const columns = new Map<number, FlowNode[]>();
	for (const n of graph.nodes) {
		const col = layer.get(n.id) ?? 0;
		const bucket = columns.get(col) ?? [];
		bucket.push(n);
		columns.set(col, bucket);
	}

	const sortedColKeys = [...columns.keys()].sort((a, b) => a - b);
	const placedY = new Map<string, number>();
	const nextPositions = new Map<string, CanvasPoint>();

	let curX = startX;
	for (const colKey of sortedColKeys) {
		const colNodes = columns.get(colKey)!;
		colNodes.sort((a, b) => {
			const avgY = (id: string) => {
				const parents = (incoming.get(id) ?? []).filter((pid) => placedY.has(pid));
				if (parents.length === 0) return Number.POSITIVE_INFINITY;
				let sum = 0;
				for (const pid of parents) sum += placedY.get(pid)!;
				return sum / parents.length;
			};
			const ay = avgY(a.id);
			const by = avgY(b.id);
			if (ay !== by) return ay - by;
			return (nodeIndex.get(a.id) ?? 0) - (nodeIndex.get(b.id) ?? 0);
		});

		let colMaxW = baseW;
		let curY = startY;
		for (const n of colNodes) {
			const sx = snapToGrid(curX, gridSize, true);
			const sy = snapToGrid(curY, gridSize, true);
			nextPositions.set(n.id, { x: sx, y: sy });
			placedY.set(n.id, sy);
			const w = n.width && n.width > 0 ? n.width : baseW;
			const h = n.height && n.height > 0 ? n.height : baseH;
			if (w > colMaxW) colMaxW = w;
			curY = sy + h + rowGap;
		}
		curX = snapToGrid(curX + colMaxW + colGap, gridSize, true);
	}

	return {
		...graph,
		nodes: graph.nodes.map((n) => {
			const pos = nextPositions.get(n.id);
			return pos ? { ...n, x: pos.x, y: pos.y } : { ...n };
		}),
		edges: graph.edges.map((e) => ({ ...e }))
	};
}

/** Compute centered pan/zoom transform fitting all nodes cleanly into a viewport. */
export function computeFitTransform(
	nodes: readonly FlowNode[],
	viewportW: number,
	viewportH: number,
	padding = 48
): { panX: number; panY: number; zoom: number } {
	if (nodes.length === 0 || viewportW <= 0 || viewportH <= 0) {
		return { panX: 20, panY: 20, zoom: 1 };
	}
	let minX = Number.POSITIVE_INFINITY;
	let minY = Number.POSITIVE_INFINITY;
	let maxX = Number.NEGATIVE_INFINITY;
	let maxY = Number.NEGATIVE_INFINITY;
	for (const n of nodes) {
		const w = nodeWidth(n);
		const h = nodeHeight(n);
		if (n.x < minX) minX = n.x;
		if (n.y < minY) minY = n.y;
		if (n.x + w > maxX) maxX = n.x + w;
		if (n.y + h > maxY) maxY = n.y + h;
	}
	const graphW = Math.max(1, maxX - minX);
	const graphH = Math.max(1, maxY - minY);
	const availW = Math.max(100, viewportW - padding * 2);
	const availH = Math.max(100, viewportH - padding * 2);
	const zoom = clampZoom(Math.min(availW / graphW, availH / graphH, 1.15));
	const panX = Math.round((viewportW - graphW * zoom) / 2 - minX * zoom);
	const panY = Math.round((viewportH - graphH * zoom) / 2 - minY * zoom);
	return { panX, panY, zoom };
}

// ---------------------------------------------------------------------------
// Multi-Tab Flow Helpers (Node-RED Flow Tabs Bar)
// ---------------------------------------------------------------------------

/** Resolve the currently active FlowTab from `tabs`, falling back to the first tab. */
export function resolveActiveFlowTab(
	tabs: readonly FlowTab[] | undefined,
	activeTabId?: string
): FlowTab | null {
	if (!tabs || tabs.length === 0) return null;
	if (activeTabId) {
		const match = tabs.find((t) => t.id === activeTabId);
		if (match) return match;
	}
	return tabs[0];
}

/** Create a new FlowTab with a unique ID, readable default name, and empty FlowGraph. */
export function createFlowTab(
	existingTabs: readonly FlowTab[],
	overrides: Partial<FlowTab> = {}
): FlowTab {
	const existingIds = new Set(existingTabs.map((t) => t.id));
	let id = (overrides.id ?? '').trim();
	if (!id || existingIds.has(id)) {
		let suffix = existingTabs.length + 1;
		id = `flow_${suffix}`;
		while (existingIds.has(id)) {
			suffix += 1;
			id = `flow_${suffix}`;
		}
	}

	const existingNames = new Set(existingTabs.map((t) => t.name.toLowerCase()));
	let name = (overrides.name ?? '').trim();
	if (!name) {
		let num = existingTabs.length + 1;
		name = `Flow ${num}`;
		while (existingNames.has(name.toLowerCase())) {
			num += 1;
			name = `Flow ${num}`;
		}
	}

	const graph: FlowGraph = overrides.graph
		? {
				...overrides.graph,
				nodes: overrides.graph.nodes.map((n) => ({ ...n })),
				edges: overrides.graph.edges.map((e) => ({ ...e }))
			}
		: { version: 1, nodes: [], edges: [] };

	return {
		id,
		name,
		description: overrides.description,
		enabled: overrides.enabled ?? true,
		graph,
		locked: overrides.locked,
		kind: overrides.kind
	};
}

/** Immutably rename a FlowTab (ignores empty/whitespace-only names). */
export function renameFlowTab(
	tabs: readonly FlowTab[],
	tabId: string,
	nextName: string
): FlowTab[] {
	const trimmed = nextName.trim();
	if (!trimmed) return [...tabs];
	return tabs.map((t) => (t.id === tabId ? { ...t, name: trimmed } : t));
}

/**
 * Immutably toggle or set `enabled` on a FlowTab.
 * Locked tabs (`locked: true`) are protected and cannot be disabled/toggled.
 */
export function toggleFlowTabEnabled(
	tabs: readonly FlowTab[],
	tabId: string,
	enabled?: boolean
): FlowTab[] {
	return tabs.map((t) => {
		if (t.id !== tabId || t.locked) return t;
		const nextEnabled = typeof enabled === 'boolean' ? enabled : !t.enabled;
		return { ...t, enabled: nextEnabled };
	});
}

/**
 * Safely delete a non-locked FlowTab and compute a valid fallback `activeTabId`.
 * Locked tabs (`locked: true`) are never deleted.
 */
export function deleteFlowTab(
	tabs: readonly FlowTab[],
	tabId: string,
	activeTabId = ''
): DeleteFlowTabResult {
	const idx = tabs.findIndex((t) => t.id === tabId);
	if (idx === -1) {
		return {
			tabs: [...tabs],
			activeTabId: resolveActiveFlowTab(tabs, activeTabId)?.id ?? '',
			deleted: false
		};
	}
	if (tabs[idx].locked) {
		return {
			tabs: [...tabs],
			activeTabId: resolveActiveFlowTab(tabs, activeTabId)?.id ?? '',
			deleted: false
		};
	}
	const nextTabs = tabs.filter((t) => t.id !== tabId);
	let nextActive = activeTabId;
	if (!nextActive || nextActive === tabId || !nextTabs.some((t) => t.id === nextActive)) {
		const fallbackIdx = Math.min(idx, nextTabs.length - 1);
		nextActive = fallbackIdx >= 0 ? nextTabs[fallbackIdx].id : '';
	}
	return {
		tabs: nextTabs,
		activeTabId: nextActive,
		deleted: true
	};
}

/** Immutably replace the FlowGraph belonging to a specific FlowTab. */
export function updateFlowTabGraph(
	tabs: readonly FlowTab[],
	tabId: string,
	nextGraph: FlowGraph
): FlowTab[] {
	return tabs.map((t) => (t.id === tabId ? { ...t, graph: nextGraph } : t));
}
