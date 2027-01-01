<script lang="ts">
	import type { Snippet } from 'svelte';
	import {
		DEFAULT_ALIGN_THRESHOLD,
		DEFAULT_GRID_SIZE,
		DEFAULT_PORT_SNAP_RADIUS,
		MAX_ZOOM,
		MIN_ZOOM,
		autoLayoutFlow,
		buildBezierWirePath,
		canAddEdge,
		clampZoom,
		clientToCanvasPoint,
		computeAlignmentSnap,
		computeFitTransform,
		createFlowTab,
		deleteFlowTab,
		findNearestInputPort,
		getPortCenter,
		nodeHeight,
		nodeWidth,
		renameFlowTab,
		resolveActiveFlowTab,
		resolveNodePorts,
		snapToGrid as snapValueToGrid,
		toggleFlowTabEnabled,
		updateFlowTabGraph,
		type AlignmentGuide,
		type CanvasPoint,
		type FlowEdge,
		type FlowGraph,
		type FlowNode,
		type FlowNodeTypeDef,
		type FlowPort,
		type FlowTab,
		type WireSnapMatch
	} from '../flow.js';

	interface Props {
		/** Bindable flow graph `{ nodes, edges }` (used in single-flow mode, or synced to the active tab in multi-tab mode). */
		graph?: FlowGraph;
		/** Optional bindable array of Node-RED-style FlowTabs; when provided, renders the multi-tab Flow Tabs Bar. */
		tabs?: FlowTab[];
		/** Bindable active FlowTab ID (used when `tabs` is provided). */
		activeTabId?: string;
		/** Placement of the multi-tab Flow Tabs Bar (`'top'` default or `'bottom'`). */
		tabBarPosition?: 'top' | 'bottom';
		/** Show the `+` button on the Flow Tabs Bar to create a new tab (default `true` when `tabs` is provided). */
		allowAddTab?: boolean;
		/** Palette and rendering definitions for each node `kind`. */
		nodeTypes?: FlowNodeTypeDef[];
		/** Bindable currently selected node ID. */
		selectedNodeId?: string | null;
		/** Bindable currently selected edge ID. */
		selectedEdgeId?: string | null;
		/** Disables node/edge/tab mutations and hides palette/delete affordances. */
		readonly?: boolean;
		/** Grid snap increment in logical pixels (default 20). */
		gridSize?: number;
		/** Bindable Snap-to-Grid toggle (ON by default). */
		snapToGrid?: boolean;
		/** Peer edge/center alignment snap distance in logical pixels (default 8). */
		alignThreshold?: number;
		/** Magnetic input-port snap radius in logical pixels while dragging a wire (default 36). */
		portSnapRadius?: number;
		/** CSS height of the interactive canvas viewport (default "620px"). */
		height?: string;
		/** Optional heading shown in the top-left of the toolbar. */
		title?: string;
		/** Show node palette chips in the toolbar (default true). */
		showPalette?: boolean;
		/** Show right-hand inspector sidebar when a node is selected (default true). */
		showInspector?: boolean;
		/** Optional Save button callback. */
		onSave?: (graph: FlowGraph) => void | Promise<void>;
		/** Optional Reset button callback. */
		onReset?: () => void | Promise<void>;
		/** Optional hook called after Auto-Layout runs. */
		onAutoLayout?: (graph: FlowGraph) => void;
		/** Optional hook called whenever nodes or edges change. */
		onChange?: (graph: FlowGraph) => void;
		/** Optional callback invoked when `+` is clicked on the Flow Tabs Bar; may return a custom FlowTab. */
		onCreateTab?: () => FlowTab | void;
		/** Optional callback invoked when a FlowTab is renamed. */
		onRenameTab?: (id: string, name: string) => void;
		/** Optional callback invoked when a FlowTab's enabled status is toggled. */
		onToggleTabEnabled?: (id: string, enabled: boolean) => void;
		/** Optional callback invoked when a FlowTab is deleted. */
		onDeleteTab?: (id: string) => void;
		/** Optional callback for running/testing the active flow tab. */
		onTestRun?: (tab?: FlowTab) => void | Promise<void>;
		/** Optional custom node body snippet. */
		renderNodeBody?: Snippet<[FlowNode, FlowNodeTypeDef | undefined]>;
		/** Optional custom right-hand inspector snippet. */
		renderInspector?: Snippet<[FlowNode, (patch: Partial<FlowNode>) => void, () => void]>;
		/** Optional extra controls rendered in the top toolbar. */
		toolbarExtra?: Snippet;
	}

	let {
		graph = $bindable<FlowGraph>({ nodes: [], edges: [] }),
		tabs = $bindable<FlowTab[] | undefined>(undefined),
		activeTabId = $bindable<string>(''),
		tabBarPosition = 'top',
		allowAddTab = true,
		nodeTypes = [],
		selectedNodeId = $bindable<string | null>(null),
		selectedEdgeId = $bindable<string | null>(null),
		readonly = false,
		gridSize = DEFAULT_GRID_SIZE,
		snapToGrid = $bindable(true),
		alignThreshold = DEFAULT_ALIGN_THRESHOLD,
		portSnapRadius = DEFAULT_PORT_SNAP_RADIUS,
		height = '620px',
		title = '',
		showPalette = true,
		showInspector = true,
		onSave,
		onReset,
		onAutoLayout,
		onChange,
		onCreateTab,
		onRenameTab,
		onToggleTabEnabled,
		onDeleteTab,
		onTestRun,
		renderNodeBody,
		renderInspector,
		toolbarExtra
	}: Props = $props();

	let viewportEl = $state<HTMLDivElement | null>(null);
	let zoom = $state(1);
	let panX = $state(24);
	let panY = $state(24);
	let saving = $state(false);
	let resetting = $state(false);
	let testing = $state(false);

	// Inline tab rename state
	let renamingTabId = $state<string | null>(null);
	let renameDraft = $state('');

	// Active node drag state
	let draggingNodeId = $state<string | null>(null);
	let dragGrabOffsetX = 0;
	let dragGrabOffsetY = 0;
	let activeGuides = $state<AlignmentGuide[]>([]);

	// Active canvas pan state
	let panning = $state(false);
	let panStartX = 0;
	let panStartY = 0;
	let panOriginX = 0;
	let panOriginY = 0;

	// Active magnetic wire draft state
	interface WireDraft {
		fromNodeId: string;
		fromPortId: string;
		fromPort: FlowPort;
		startX: number;
		startY: number;
		cursorX: number;
		cursorY: number;
		snapped: WireSnapMatch | null;
	}
	let wireDraft = $state<WireDraft | null>(null);

	const isMultiTab = $derived(Array.isArray(tabs));
	const activeTab = $derived.by(() => (isMultiTab ? resolveActiveFlowTab(tabs, activeTabId) : null));
	const currentGraph = $derived<FlowGraph>(activeTab ? activeTab.graph : graph);

	$effect(() => {
		if (!isMultiTab || !tabs) return;
		const resolved = resolveActiveFlowTab(tabs, activeTabId);
		const nextId = resolved?.id ?? '';
		if (nextId !== activeTabId) {
			activeTabId = nextId;
		}
		if (resolved && graph !== resolved.graph) {
			graph = resolved.graph;
		}
	});

	const nodeTypeMap = $derived.by(() => {
		const map = new Map<string, FlowNodeTypeDef>();
		for (const def of nodeTypes) {
			map.set(def.kind, def);
		}
		return map;
	});

	const creatableTypes = $derived(nodeTypes.filter((t) => t.creatable !== false));

	const nodeById = $derived.by(() => {
		const map = new Map<string, FlowNode>();
		for (const n of currentGraph.nodes) {
			map.set(n.id, n);
		}
		return map;
	});

	const selectedNode = $derived.by(() =>
		selectedNodeId ? (nodeById.get(selectedNodeId) ?? null) : null
	);

	const selectedNodeEdges = $derived.by(() =>
		selectedNode
			? currentGraph.edges.filter((e) => e.from === selectedNode.id || e.to === selectedNode.id)
			: []
	);

	function emitChange(next: FlowGraph) {
		if (isMultiTab && tabs && activeTab) {
			tabs = updateFlowTabGraph(tabs, activeTab.id, next);
		}
		graph = next;
		onChange?.(next);
	}

	// ---------------------------------------------------------------------------
	// Multi-Tab Actions
	// ---------------------------------------------------------------------------

	function selectTab(tabId: string) {
		if (activeTabId === tabId) return;
		activeTabId = tabId;
		selectedNodeId = null;
		selectedEdgeId = null;
		wireDraft = null;
		activeGuides = [];
		renamingTabId = null;
	}

	function handleAddTab() {
		if (readonly || !tabs) return;
		const custom = onCreateTab?.();
		if (custom) {
			if (!tabs.some((t) => t.id === custom.id)) {
				tabs = [...tabs, custom];
			}
			selectTab(custom.id);
			return;
		}
		if (!onCreateTab) {
			const created = createFlowTab(tabs);
			tabs = [...tabs, created];
			selectTab(created.id);
		}
	}

	function startRenameTab(tab: FlowTab) {
		if (readonly) return;
		renamingTabId = tab.id;
		renameDraft = tab.name;
	}

	function commitRenameTab(tabId: string) {
		const nextName = renameDraft.trim();
		renamingTabId = null;
		if (!nextName || !tabs) return;
		const current = tabs.find((t) => t.id === tabId);
		if (!current || current.name === nextName) return;
		tabs = renameFlowTab(tabs, tabId, nextName);
		onRenameTab?.(tabId, nextName);
	}

	function handleToggleTab(tab: FlowTab) {
		if (readonly || tab.locked || !tabs) return;
		const nextEnabled = !tab.enabled;
		tabs = toggleFlowTabEnabled(tabs, tab.id, nextEnabled);
		onToggleTabEnabled?.(tab.id, nextEnabled);
	}

	function handleDeleteTab(tab: FlowTab) {
		if (readonly || tab.locked || !tabs) return;
		const res = deleteFlowTab(tabs, tab.id, activeTabId);
		if (!res.deleted) return;
		tabs = res.tabs;
		if (res.activeTabId !== activeTabId) {
			activeTabId = res.activeTabId;
			selectedNodeId = null;
			selectedEdgeId = null;
			wireDraft = null;
			activeGuides = [];
		}
		onDeleteTab?.(tab.id);
	}

	async function handleTestRun() {
		if (!onTestRun || testing) return;
		testing = true;
		try {
			await onTestRun(activeTab ?? undefined);
		} finally {
			testing = false;
		}
	}

	function resolveAccent(node: FlowNode): string {
		const def = nodeTypeMap.get(node.kind);
		if (def?.accent) return def.accent;
		switch (node.kind) {
			case 'input':
				return 'var(--ok)';
			case 'condition':
				return 'var(--warn)';
			case 'rule':
				return 'var(--accent-violet, var(--accent))';
			case 'output':
				return 'var(--accent)';
			default:
				return 'var(--info, var(--accent))';
		}
	}

	function getEdgeGeometry(edge: FlowEdge): { d: string; mx: number; my: number } | null {
		const src = nodeById.get(edge.from);
		const dst = nodeById.get(edge.to);
		if (!src || !dst) return null;

		const srcPorts = resolveNodePorts(src, nodeTypes).outputs;
		const dstPorts = resolveNodePorts(dst, nodeTypes).inputs;
		const srcIdx = Math.max(
			0,
			edge.fromPort ? srcPorts.findIndex((p) => p.id === edge.fromPort) : 0
		);
		const dstIdx = Math.max(
			0,
			edge.toPort ? dstPorts.findIndex((p) => p.id === edge.toPort) : 0
		);

		const p1 = getPortCenter(src, 'out', srcIdx, srcPorts.length);
		const p2 = getPortCenter(dst, 'in', dstIdx, dstPorts.length);
		return buildBezierWirePath(p1.x, p1.y, p2.x, p2.y);
	}

	const liveWireGeom = $derived.by(() => {
		if (!wireDraft) return null;
		const endX = wireDraft.snapped ? wireDraft.snapped.x : wireDraft.cursorX;
		const endY = wireDraft.snapped ? wireDraft.snapped.y : wireDraft.cursorY;
		return buildBezierWirePath(wireDraft.startX, wireDraft.startY, endX, endY);
	});

	// ---------------------------------------------------------------------------
	// Graph Mutations
	// ---------------------------------------------------------------------------

	function addNodeOfType(def: FlowNodeTypeDef) {
		if (readonly) return;
		const rect = viewportEl?.getBoundingClientRect();
		const centerCanvas: CanvasPoint = rect
			? clientToCanvasPoint(
					rect.left + rect.width * 0.42,
					rect.top + rect.height * 0.38,
					rect,
					panX,
					panY,
					zoom
				)
			: { x: 160, y: 120 };
		const offset = (currentGraph.nodes.length % 5) * gridSize;
		const nx = snapValueToGrid(centerCanvas.x + offset, gridSize, snapToGrid);
		const ny = snapValueToGrid(centerCanvas.y + offset, gridSize, snapToGrid);

		const id = `${def.kind}_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
		const newNode: FlowNode = {
			id,
			kind: def.kind,
			title: def.defaultTitle ?? def.label,
			subtitle: def.defaultSubtitle ?? def.description ?? '',
			x: nx,
			y: ny,
			enabled: true,
			inputs: def.inputs ? def.inputs.map((p) => ({ ...p })) : undefined,
			outputs: def.outputs ? def.outputs.map((p) => ({ ...p })) : undefined,
			config: def.defaultConfig ? { ...def.defaultConfig } : {}
		};
		emitChange({
			...currentGraph,
			nodes: [...currentGraph.nodes, newNode]
		});
		selectedNodeId = id;
		selectedEdgeId = null;
	}

	function updateNode(nodeId: string, patch: Partial<FlowNode>) {
		if (readonly) return;
		emitChange({
			...currentGraph,
			nodes: currentGraph.nodes.map((n) => (n.id === nodeId ? { ...n, ...patch } : n))
		});
	}

	function deleteNode(nodeId: string) {
		if (readonly) return;
		const nextEdges = currentGraph.edges.filter((e) => e.from !== nodeId && e.to !== nodeId);
		emitChange({
			...currentGraph,
			nodes: currentGraph.nodes.filter((n) => n.id !== nodeId),
			edges: nextEdges
		});
		if (selectedNodeId === nodeId) {
			selectedNodeId = null;
		}
		if (selectedEdgeId && !nextEdges.some((e) => e.id === selectedEdgeId)) {
			selectedEdgeId = null;
		}
	}

	function deleteEdge(edgeId: string) {
		if (readonly) return;
		emitChange({
			...currentGraph,
			edges: currentGraph.edges.filter((e) => e.id !== edgeId)
		});
		if (selectedEdgeId === edgeId) {
			selectedEdgeId = null;
		}
	}

	// ---------------------------------------------------------------------------
	// Pointer Interactions (Pan, Node Drag + Alignment Guides, Magnetic Wire Drag)
	// ---------------------------------------------------------------------------

	function pointerToCanvas(e: PointerEvent): CanvasPoint | null {
		if (!viewportEl) return null;
		const rect = viewportEl.getBoundingClientRect();
		return clientToCanvasPoint(e.clientX, e.clientY, rect, panX, panY, zoom);
	}

	function startCanvasPan(e: PointerEvent) {
		if (e.button !== 0 && e.pointerType === 'mouse') return;
		const target = e.target as HTMLElement | null;
		if (target?.closest('.flow-node') || target?.closest('.flow-wire-hit') || target?.closest('.flow-wire-del')) {
			return;
		}
		selectedEdgeId = null;
		panning = true;
		panStartX = e.clientX;
		panStartY = e.clientY;
		panOriginX = panX;
		panOriginY = panY;
		viewportEl?.setPointerCapture(e.pointerId);
	}

	function startNodeDrag(e: PointerEvent, node: FlowNode) {
		if (e.button !== 0 && e.pointerType === 'mouse') return;
		const target = e.target as HTMLElement | null;
		if (target?.closest('.flow-port-hit')) return;
		e.stopPropagation();
		selectedNodeId = node.id;
		selectedEdgeId = null;
		if (readonly) return;

		const pt = pointerToCanvas(e);
		if (!pt) return;
		draggingNodeId = node.id;
		dragGrabOffsetX = pt.x - node.x;
		dragGrabOffsetY = pt.y - node.y;
		activeGuides = [];
		viewportEl?.setPointerCapture(e.pointerId);
	}

	function startWireDrag(e: PointerEvent, node: FlowNode, port: FlowPort, portIdx: number, portCount: number) {
		if (readonly) return;
		if (e.button !== 0 && e.pointerType === 'mouse') return;
		e.stopPropagation();
		e.preventDefault();

		const start = getPortCenter(node, 'out', portIdx, portCount);
		const pt = pointerToCanvas(e) ?? start;
		selectedNodeId = node.id;
		selectedEdgeId = null;
		wireDraft = {
			fromNodeId: node.id,
			fromPortId: port.id,
			fromPort: port,
			startX: start.x,
			startY: start.y,
			cursorX: pt.x,
			cursorY: pt.y,
			snapped: null
		};
		viewportEl?.setPointerCapture(e.pointerId);
	}

	function handleViewportPointerMove(e: PointerEvent) {
		if (wireDraft) {
			const pt = pointerToCanvas(e);
			if (!pt) return;
			const snapped = findNearestInputPort(
				pt,
				{
					nodeId: wireDraft.fromNodeId,
					portId: wireDraft.fromPortId,
					port: wireDraft.fromPort
				},
				currentGraph,
				nodeTypes,
				portSnapRadius
			);
			wireDraft = {
				...wireDraft,
				cursorX: pt.x,
				cursorY: pt.y,
				snapped
			};
			return;
		}

		if (draggingNodeId) {
			const node = nodeById.get(draggingNodeId);
			const pt = pointerToCanvas(e);
			if (!node || !pt) return;
			const rawX = pt.x - dragGrabOffsetX;
			const rawY = pt.y - dragGrabOffsetY;
			const snapped = computeAlignmentSnap(
				{ id: node.id, x: rawX, y: rawY, width: nodeWidth(node), height: nodeHeight(node) },
				currentGraph.nodes,
				{ threshold: alignThreshold, gridSize, snapGrid: snapToGrid }
			);
			activeGuides = snapped.guides;
			emitChange({
				...currentGraph,
				nodes: currentGraph.nodes.map((n) =>
					n.id === draggingNodeId ? { ...n, x: snapped.x, y: snapped.y } : n
				)
			});
			return;
		}

		if (panning) {
			panX = panOriginX + (e.clientX - panStartX);
			panY = panOriginY + (e.clientY - panStartY);
		}
	}

	function handleViewportPointerUp(e: PointerEvent) {
		if (wireDraft) {
			const draft = wireDraft;
			wireDraft = null;
			if (draft.snapped) {
				const check = canAddEdge(
					currentGraph,
					{
						from: draft.fromNodeId,
						fromPort: draft.fromPortId,
						to: draft.snapped.nodeId,
						toPort: draft.snapped.portId
					},
					nodeTypes
				);
				if (check.ok) {
					const edgeId = `e_${draft.fromNodeId}_${draft.snapped.nodeId}_${Date.now().toString(36)}`;
					const newEdge: FlowEdge = {
						id: edgeId,
						from: draft.fromNodeId,
						fromPort: draft.fromPortId,
						to: draft.snapped.nodeId,
						toPort: draft.snapped.portId,
						label: draft.fromPort.label || ''
					};
					emitChange({
						...currentGraph,
						edges: [...currentGraph.edges, newEdge]
					});
					selectedEdgeId = edgeId;
					selectedNodeId = null;
				}
			}
		}
		if (draggingNodeId) {
			draggingNodeId = null;
			activeGuides = [];
		}
		if (panning) {
			panning = false;
		}
		try {
			if (viewportEl?.hasPointerCapture(e.pointerId)) {
				viewportEl.releasePointerCapture(e.pointerId);
			}
		} catch {
			// ignore pointer capture release errors
		}
	}

	function handleWheel(e: WheelEvent) {
		if (!viewportEl) return;
		e.preventDefault();
		const rect = viewportEl.getBoundingClientRect();
		const factor = e.deltaY < 0 ? 1.08 : 0.92;
		const nextZoom = clampZoom(zoom * factor);
		if (nextZoom === zoom) return;

		// Zoom anchored cleanly around the cursor position
		const cursorCanvasX = (e.clientX - rect.left - panX) / zoom;
		const cursorCanvasY = (e.clientY - rect.top - panY) / zoom;
		panX = Math.round(e.clientX - rect.left - cursorCanvasX * nextZoom);
		panY = Math.round(e.clientY - rect.top - cursorCanvasY * nextZoom);
		zoom = nextZoom;
	}

	function stepZoom(delta: number) {
		zoom = clampZoom(zoom + delta);
	}

	function fitToView() {
		const rect = viewportEl?.getBoundingClientRect();
		const vw = rect?.width || 960;
		const vh = rect?.height || 580;
		const fit = computeFitTransform(currentGraph.nodes, vw, vh, 48);
		panX = fit.panX;
		panY = fit.panY;
		zoom = fit.zoom;
	}

	function runAutoLayout() {
		if (readonly) return;
		const laid = autoLayoutFlow(currentGraph, { gridSize });
		emitChange(laid);
		onAutoLayout?.(laid);
		fitToView();
	}

	async function handleSave() {
		if (!onSave || saving) return;
		saving = true;
		try {
			await onSave(currentGraph);
		} finally {
			saving = false;
		}
	}

	async function handleReset() {
		if (!onReset || resetting) return;
		resetting = true;
		try {
			await onReset();
		} finally {
			resetting = false;
		}
	}

	function handleKeyDown(e: KeyboardEvent) {
		const tag = (e.target as HTMLElement | null)?.tagName?.toLowerCase();
		if (tag === 'input' || tag === 'textarea' || tag === 'select') return;

		if (e.key === 'Escape') {
			wireDraft = null;
			activeGuides = [];
			selectedEdgeId = null;
			return;
		}
		if (!readonly && (e.key === 'Backspace' || e.key === 'Delete')) {
			if (selectedEdgeId) {
				e.preventDefault();
				deleteEdge(selectedEdgeId);
			} else if (selectedNodeId) {
				e.preventDefault();
				deleteNode(selectedNodeId);
			}
		}
	}
</script>

{#snippet flowTabsBar()}
	{#if isMultiTab && tabs}
		<div
			class="flow-tabs-bar"
			class:pos-bottom={tabBarPosition === 'bottom'}
			role="tablist"
			aria-label="Flow tabs"
			data-flow-tabs-bar=""
		>
			{#each tabs as tab (tab.id)}
				{@const isActive = tab.id === activeTab?.id}
				<div
					class="flow-tab"
					class:active={isActive}
					class:disabled={!tab.enabled}
					role="presentation"
				>
					{#if renamingTabId === tab.id}
						<input
							class="flow-tab-rename-input"
							type="text"
							bind:value={renameDraft}
							aria-label={`Rename ${tab.name}`}
							onkeydown={(ev) => {
								if (ev.key === 'Enter') {
									ev.preventDefault();
									commitRenameTab(tab.id);
								} else if (ev.key === 'Escape') {
									ev.preventDefault();
									renamingTabId = null;
								}
							}}
							onblur={() => commitRenameTab(tab.id)}
						/>
					{:else}
						<button
							type="button"
							class="flow-tab-btn"
							role="tab"
							aria-selected={isActive}
							title={tab.description || tab.name}
							onclick={() => selectTab(tab.id)}
							ondblclick={() => startRenameTab(tab)}
						>
							<span
								class="flow-tab-dot"
								class:is-enabled={tab.enabled}
								aria-hidden="true"
							></span>
							<span class="flow-tab-name">{tab.name}</span>
							{#if tab.locked}
								<svg
									class="flow-tab-lock"
									width="11"
									height="11"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									stroke-width="2.2"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-label="Locked flow"
								>
									<rect x="4" y="11" width="16" height="10" rx="2" />
									<path d="M8 11V7a4 4 0 0 1 8 0v4" />
								</svg>
							{/if}
						</button>

						{#if !readonly}
							<div class="flow-tab-actions">
								<button
									type="button"
									class="flow-tab-action"
									aria-label={`Rename ${tab.name}`}
									title="Rename flow"
									onclick={(ev) => {
										ev.stopPropagation();
										startRenameTab(tab);
									}}
								>
									<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
										<path d="M12 20h9" />
										<path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z" />
									</svg>
								</button>

								{#if !tab.locked}
									<button
										type="button"
										class="flow-tab-action"
										aria-label={tab.enabled ? `Disable ${tab.name}` : `Enable ${tab.name}`}
										aria-pressed={tab.enabled}
										title={tab.enabled ? 'Disable flow' : 'Enable flow'}
										onclick={(ev) => {
											ev.stopPropagation();
											handleToggleTab(tab);
										}}
									>
										<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
											<path d="M18.36 6.64a9 9 0 1 1-12.73 0" />
											<line x1="12" y1="2" x2="12" y2="12" />
										</svg>
									</button>

									<button
										type="button"
										class="flow-tab-action flow-tab-action-danger"
										aria-label={`Delete ${tab.name}`}
										title="Delete flow"
										onclick={(ev) => {
											ev.stopPropagation();
											handleDeleteTab(tab);
										}}
									>
										×
									</button>
								{/if}
							</div>
						{/if}
					{/if}
				</div>
			{/each}

			{#if !readonly && allowAddTab}
				<button
					type="button"
					class="flow-tab-add"
					aria-label="Add new flow tab"
					title="Add new flow tab"
					onclick={handleAddTab}
				>
					+
				</button>
			{/if}
		</div>
	{/if}
{/snippet}

<div class="flow-builder" data-mwap-flow-builder="">
	{#if isMultiTab && tabBarPosition !== 'bottom'}
		{@render flowTabsBar()}
	{/if}

	<div class="flow-toolbar" role="toolbar" aria-label="Flow builder toolbar">
		<div class="toolbar-group">
			{#if title}
				<strong class="flow-title">{title}</strong>
			{/if}

			{#if !readonly && showPalette && creatableTypes.length > 0}
				<div class="palette-group" aria-label="Add node palette">
					{#each creatableTypes as def (def.kind)}
						<button
							type="button"
							class="palette-chip"
							style="--chip-accent: {def.accent ?? 'var(--accent)'};"
							onclick={() => addNodeOfType(def)}
							title={def.description || `Add ${def.label} node`}
						>
							{#if def.icon}
								<span class="palette-icon" aria-hidden="true">{def.icon}</span>
							{:else}
								<span class="palette-dot" aria-hidden="true"></span>
							{/if}
							<span>+ {def.label}</span>
						</button>
					{/each}
				</div>
			{/if}
		</div>

		<div class="toolbar-group">
			{#if !readonly}
				<button
					type="button"
					class="tb-btn"
					class:active={snapToGrid}
					aria-pressed={snapToGrid}
					onclick={() => (snapToGrid = !snapToGrid)}
					title={`Snap node positions to ${gridSize}px grid`}
				>
					Snap {gridSize}px
				</button>
			{/if}

			<div class="zoom-group" role="group" aria-label="Zoom controls">
				<button
					type="button"
					class="tb-seg"
					onclick={() => stepZoom(-0.1)}
					disabled={zoom <= MIN_ZOOM}
					aria-label="Zoom out"
					title="Zoom out"
				>
					−
				</button>
				<button
					type="button"
					class="tb-seg tb-zoom-val"
					onclick={fitToView}
					aria-label="Fit flow to view"
					title="Fit to view"
				>
					{Math.round(zoom * 100)}%
				</button>
				<button
					type="button"
					class="tb-seg"
					onclick={() => stepZoom(0.1)}
					disabled={zoom >= MAX_ZOOM}
					aria-label="Zoom in"
					title="Zoom in"
				>
					+
				</button>
			</div>

			<button type="button" class="tb-btn" onclick={fitToView} title="Fit graph to view">
				Fit
			</button>

			{#if !readonly}
				<button
					type="button"
					class="tb-btn"
					onclick={runAutoLayout}
					title="Arrange nodes in a clean left-to-right DAG"
				>
					Auto-Layout
				</button>
			{/if}

			{@render toolbarExtra?.()}

			{#if onTestRun}
				<button
					type="button"
					class="tb-btn"
					disabled={testing}
					onclick={handleTestRun}
					title="Run a test evaluation of the active flow"
				>
					{testing ? 'Running…' : 'Test Run'}
				</button>
			{/if}

			{#if !readonly && onReset}
				<button type="button" class="tb-btn" disabled={resetting} onclick={handleReset}>
					{resetting ? 'Resetting…' : 'Reset'}
				</button>
			{/if}

			{#if !readonly && onSave}
				<button type="button" class="tb-btn tb-btn-primary" disabled={saving} onclick={handleSave}>
					{saving ? 'Saving…' : 'Save'}
				</button>
			{/if}
		</div>
	</div>

	<div class="flow-body" class:has-inspector={showInspector && selectedNode !== null}>
		<!-- Interactive Pan/Zoom/Snap Canvas -->
		<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
		<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
		<div
			bind:this={viewportEl}
			class="flow-viewport"
			class:is-panning={panning}
			class:is-wiring={wireDraft !== null}
			style="height: {height}; background-size: {gridSize * zoom}px {gridSize * zoom}px; background-position: {panX}px {panY}px;"
			role="application"
			tabindex="0"
			aria-label="Interactive flow canvas"
			onpointerdown={startCanvasPan}
			onpointermove={handleViewportPointerMove}
			onpointerup={handleViewportPointerUp}
			onpointercancel={handleViewportPointerUp}
			onwheel={handleWheel}
			onkeydown={handleKeyDown}
		>
			<div
				class="flow-stage"
				style="transform: translate({panX}px, {panY}px) scale({zoom});"
			>
				<!-- SVG Wires, Live Magnetic Wire Preview & Smart Alignment Guides -->
				<svg class="flow-svg" width="1" height="1" aria-hidden="true">
					<!-- Smart Alignment Guide Lines -->
					{#each activeGuides as guide, idx (`${guide.axis}-${guide.pos}-${idx}`)}
						{#if guide.axis === 'x'}
							<line
								x1={guide.pos}
								y1={guide.start}
								x2={guide.pos}
								y2={guide.end}
								class="flow-align-guide"
							/>
						{:else}
							<line
								x1={guide.start}
								y1={guide.pos}
								x2={guide.end}
								y2={guide.pos}
								class="flow-align-guide"
							/>
						{/if}
					{/each}

					<!-- Committed Edges -->
					{#each currentGraph.edges as edge (edge.id)}
						{@const geom = getEdgeGeometry(edge)}
						{@const isSelected = selectedEdgeId === edge.id}
						{#if geom}
							<g class="flow-wire-group">
								<path
									d={geom.d}
									class="flow-wire-hit"
									onpointerdown={(ev) => {
										ev.stopPropagation();
										selectedEdgeId = edge.id;
										selectedNodeId = null;
									}}
								/>
								<path
									d={geom.d}
									class="flow-wire-path"
									class:selected={isSelected}
									class:inactive={edge.active === false}
									style={edge.color && !isSelected ? `stroke: ${edge.color};` : ''}
								/>
								{#if edge.label}
									<g transform="translate({geom.mx}, {geom.my})">
										<rect
											x="-44"
											y="-11"
											width="88"
											height="22"
											rx="11"
											class="flow-wire-pill"
											class:selected={isSelected}
										/>
										<text x="0" y="4" text-anchor="middle" class="flow-wire-text">
											{edge.label.length > 14 ? `${edge.label.slice(0, 13)}…` : edge.label}
										</text>
									</g>
								{/if}
								{#if isSelected && !readonly}
									<g
										class="flow-wire-del"
										transform="translate({geom.mx}, {edge.label ? geom.my - 24 : geom.my})"
										role="button"
										tabindex="0"
										aria-label="Delete wire"
										onpointerdown={(ev) => {
											ev.stopPropagation();
											deleteEdge(edge.id);
										}}
									>
										<circle r="11" class="flow-wire-del-bg" />
										<text x="0" y="4" text-anchor="middle" class="flow-wire-del-x">×</text>
									</g>
								{/if}
							</g>
						{/if}
					{/each}

					<!-- Live Wire Drag Preview -->
					{#if wireDraft && liveWireGeom}
						<path
							d={liveWireGeom.d}
							class="flow-wire-preview"
							class:snapped={wireDraft.snapped !== null}
						/>
						{#if wireDraft.snapped}
							<circle
								cx={wireDraft.snapped.x}
								cy={wireDraft.snapped.y}
								r="14"
								class="flow-snap-halo"
							/>
						{/if}
					{/if}
				</svg>

				<!-- Draggable Nodes Layer -->
				{#each currentGraph.nodes as node (node.id)}
					{@const def = nodeTypeMap.get(node.kind)}
					{@const ports = resolveNodePorts(node, nodeTypes)}
					{@const isSelected = selectedNodeId === node.id}
					{@const isDragging = draggingNodeId === node.id}
					{@const w = nodeWidth(node)}
					{@const h = nodeHeight(node)}
					<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
					<div
						class="flow-node"
						class:selected={isSelected}
						class:dragging={isDragging}
						class:disabled={node.enabled === false}
						style="left: {node.x}px; top: {node.y}px; width: {w}px; min-height: {h}px; --node-accent: {resolveAccent(node)};"
						role="group"
						aria-label={`${node.title} (${def?.label ?? node.kind})`}
						onpointerdown={(ev) => startNodeDrag(ev, node)}
					>
						<!-- Input Ports (28px+ invisible hit ring around visible dot) -->
						{#each ports.inputs as port, pIdx (port.id)}
							{@const topPct = ((pIdx + 1) / (ports.inputs.length + 1)) * 100}
							{@const isSnapTarget =
								wireDraft?.snapped?.nodeId === node.id &&
								wireDraft?.snapped?.portId === port.id}
							<div
								class="flow-port-hit flow-port-in"
								style="top: {topPct}%;"
								title={port.label || 'Input port'}
								aria-label={port.label ? `Input port: ${port.label}` : 'Input port'}
							>
								<span class="flow-port-dot" class:snapped={isSnapTarget}></span>
							</div>
						{/each}

						<!-- Node Content -->
						{#if renderNodeBody}
							{@render renderNodeBody(node, def)}
						{:else}
							<div class="node-head">
								<span class="node-kind-tag">
									{#if def?.icon}
										<span aria-hidden="true">{def.icon}</span>
									{/if}
									{def?.label ?? node.kind}
								</span>
								{#if node.badge}
									<span class="node-badge">{node.badge}</span>
								{/if}
							</div>
							<div class="node-title">{node.title}</div>
							{#if node.subtitle}
								<div class="node-sub">{node.subtitle}</div>
							{/if}
						{/if}

						<!-- Output Ports (28px+ invisible hit ring; drag to wire) -->
						{#each ports.outputs as port, pIdx (port.id)}
							{@const topPct = ((pIdx + 1) / (ports.outputs.length + 1)) * 100}
							{@const isWiringFrom =
								wireDraft?.fromNodeId === node.id && wireDraft?.fromPortId === port.id}
							<button
								type="button"
								class="flow-port-hit flow-port-out"
								style="top: {topPct}%;"
								disabled={readonly}
								title={port.label ? `Drag to connect (${port.label})` : 'Drag to connect'}
								aria-label={port.label ? `Output port: ${port.label}` : 'Output port'}
								onpointerdown={(ev) => startWireDrag(ev, node, port, pIdx, ports.outputs.length)}
							>
								<span class="flow-port-dot" class:active={isWiringFrom}></span>
							</button>
						{/each}
					</div>
				{/each}
			</div>

			{#if currentGraph.nodes.length === 0}
				<div class="flow-empty">
					<p>No nodes yet. Use the palette above to add your first node.</p>
				</div>
			{/if}
		</div>

		<!-- Optional Inspector Sidebar -->
		{#if showInspector && selectedNode}
			<aside class="flow-inspector" aria-label="Selected node inspector">
				{#if renderInspector}
					{@render renderInspector(
						selectedNode,
						(patch) => updateNode(selectedNode.id, patch),
						() => deleteNode(selectedNode.id)
					)}
				{:else}
					<div class="insp-head">
						<div>
							<span class="node-kind-tag">{nodeTypeMap.get(selectedNode.kind)?.label ?? selectedNode.kind}</span>
							<h3 class="insp-title">{selectedNode.title}</h3>
						</div>
						{#if !readonly}
							<button
								type="button"
								class="tb-btn tb-btn-danger"
								onclick={() => deleteNode(selectedNode.id)}
							>
								Delete
							</button>
						{/if}
					</div>

					<label class="insp-field">
						<span>Title</span>
						<input
							class="mwap-input"
							type="text"
							value={selectedNode.title}
							disabled={readonly}
							oninput={(ev) =>
								updateNode(selectedNode.id, { title: (ev.currentTarget as HTMLInputElement).value })
							}
						/>
					</label>

					<label class="insp-field">
						<span>Subtitle</span>
						<input
							class="mwap-input"
							type="text"
							value={selectedNode.subtitle ?? ''}
							disabled={readonly}
							oninput={(ev) =>
								updateNode(selectedNode.id, { subtitle: (ev.currentTarget as HTMLInputElement).value })
							}
						/>
					</label>

					<label class="insp-toggle">
						<input
							type="checkbox"
							checked={selectedNode.enabled !== false}
							disabled={readonly}
							onchange={(ev) =>
								updateNode(selectedNode.id, { enabled: (ev.currentTarget as HTMLInputElement).checked })
							}
						/>
						<span>Enabled</span>
					</label>

					<div class="insp-section">
						<div class="insp-section-title">Connections ({selectedNodeEdges.length})</div>
						{#if selectedNodeEdges.length === 0}
							<p class="insp-muted">Drag from an output port to connect this node.</p>
						{:else}
							<div class="insp-wire-list">
								{#each selectedNodeEdges as edge (edge.id)}
									{@const otherId = edge.from === selectedNode.id ? edge.to : edge.from}
									{@const otherNode = nodeById.get(otherId)}
									<div class="insp-wire-row">
										<span class="insp-wire-label">
											{edge.from === selectedNode.id ? '→' : '←'} {otherNode?.title ?? otherId}
										</span>
										{#if !readonly}
											<button
												type="button"
												class="insp-wire-rm"
												aria-label="Remove connection"
												onclick={() => deleteEdge(edge.id)}
											>
												×
											</button>
										{/if}
									</div>
								{/each}
							</div>
						{/if}
					</div>
				{/if}
			</aside>
		{/if}
	</div>

	{#if isMultiTab && tabBarPosition === 'bottom'}
		{@render flowTabsBar()}
	{/if}
</div>

<style>
	.flow-builder {
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
		display: flex;
		flex-direction: column;
		gap: var(--sp-3, 12px);
	}

	.flow-tabs-bar {
		display: flex;
		align-items: center;
		gap: 6px;
		padding: 6px 8px;
		border-radius: var(--r-lg, 14px);
		background: var(--surface-subtle, var(--surface));
		border: 1px solid var(--border-subtle);
		overflow-x: auto;
		scrollbar-width: thin;
	}

	.flow-tab {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		min-height: 34px;
		padding: 2px 6px 2px 10px;
		border-radius: var(--r-pill, 999px);
		border: 1px solid var(--border-subtle);
		background: var(--surface);
		color: var(--text-muted);
		flex-shrink: 0;
		transition:
			background var(--dur-fast, 120ms) var(--ease-out, ease-out),
			border-color var(--dur-fast, 120ms) var(--ease-out, ease-out),
			color var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.flow-tab:hover {
		background: var(--hover);
		color: var(--text);
	}

	.flow-tab.active {
		background: var(--accent-soft);
		border-color: var(--accent);
		color: var(--text);
		box-shadow: var(--shadow-sm);
	}

	.flow-tab.disabled {
		opacity: 0.65;
	}

	.flow-tab-btn {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-height: 28px;
		padding: 0 2px;
		border: none;
		background: transparent;
		color: inherit;
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
		cursor: pointer;
		white-space: nowrap;
	}

	.flow-tab-dot {
		width: 8px;
		height: 8px;
		border-radius: 50%;
		background: var(--text-muted);
		flex-shrink: 0;
	}

	.flow-tab-dot.is-enabled {
		background: var(--ok);
	}

	.flow-tab-name {
		max-width: 180px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.flow-tab-lock {
		color: var(--text-muted);
		flex-shrink: 0;
	}

	.flow-tab-rename-input {
		box-sizing: border-box;
		width: 140px;
		height: 26px;
		padding: 2px 8px;
		border-radius: var(--r-sm, 6px);
		border: 1px solid var(--accent);
		background: var(--surface);
		color: var(--text);
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
	}

	.flow-tab-actions {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		margin-inline-start: 2px;
	}

	.flow-tab-action {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		padding: 0;
		border: none;
		border-radius: 50%;
		background: transparent;
		color: var(--text-muted);
		font-size: 13px;
		font-weight: 700;
		cursor: pointer;
		transition: background var(--dur-fast, 120ms), color var(--dur-fast, 120ms);
	}

	.flow-tab-action:hover {
		background: var(--hover);
		color: var(--text);
	}

	.flow-tab-action-danger:hover {
		background: var(--danger-bg);
		color: var(--danger);
	}

	.flow-tab-add {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		min-width: 32px;
		padding: 0;
		border-radius: 50%;
		border: 1px dashed var(--border);
		background: var(--surface);
		color: var(--text);
		font-size: 16px;
		font-weight: 700;
		cursor: pointer;
		flex-shrink: 0;
		transition: background var(--dur-fast, 120ms), border-color var(--dur-fast, 120ms);
	}

	.flow-tab-add:hover {
		background: var(--accent-soft);
		border-color: var(--accent);
		color: var(--accent);
	}

	.flow-toolbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--sp-2, 8px);
		flex-wrap: wrap;
		padding: var(--sp-2, 8px) var(--sp-3, 12px);
		border-radius: var(--r-lg, 14px);
		background: var(--surface);
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-sm);
	}

	.toolbar-group {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
		min-width: 0;
	}

	.flow-title {
		font-size: var(--text-base, 1rem);
		color: var(--text);
		margin-inline-end: 6px;
	}

	.palette-group {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
	}

	.palette-chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 32px;
		padding: 4px 10px;
		border-radius: var(--r-pill, 999px);
		border: 1px solid var(--border-subtle);
		background: var(--surface-raised, var(--surface));
		color: var(--text);
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
		cursor: pointer;
		transition:
			background var(--dur-fast, 120ms) var(--ease-out, ease-out),
			border-color var(--dur-fast, 120ms) var(--ease-out, ease-out);
	}

	.palette-chip:hover {
		background: var(--hover);
		border-color: var(--chip-accent, var(--accent));
	}

	.palette-dot {
		width: 8px;
		height: 8px;
		border-radius: 50%;
		background: var(--chip-accent, var(--accent));
		flex-shrink: 0;
	}

	.palette-icon {
		font-size: 0.85rem;
		line-height: 1;
	}

	.tb-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 32px;
		padding: 4px 10px;
		border-radius: var(--r-md, 10px);
		border: 1px solid var(--border-subtle);
		background: var(--surface-raised, var(--surface));
		color: var(--text);
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
		cursor: pointer;
		transition: background var(--dur-fast, 120ms), border-color var(--dur-fast, 120ms);
	}

	.tb-btn:hover:not(:disabled) {
		background: var(--hover);
	}

	.tb-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.tb-btn.active {
		background: var(--accent-soft);
		border-color: var(--accent);
		color: var(--accent);
	}

	.tb-btn-primary {
		background: var(--accent);
		border-color: transparent;
		color: var(--accent-ink);
	}

	.tb-btn-primary:hover:not(:disabled) {
		background: color-mix(in oklab, var(--accent) 88%, var(--text));
	}

	.tb-btn-danger {
		background: var(--danger-bg);
		border-color: var(--danger);
		color: var(--danger);
	}

	.zoom-group {
		display: inline-flex;
		border-radius: var(--r-md, 10px);
		border: 1px solid var(--border-subtle);
		overflow: hidden;
		background: var(--surface-raised, var(--surface));
	}

	.tb-seg {
		min-height: 32px;
		min-width: 30px;
		padding: 0 8px;
		border: none;
		background: transparent;
		color: var(--text);
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
		cursor: pointer;
	}

	.tb-seg:hover:not(:disabled) {
		background: var(--hover);
	}

	.tb-seg:disabled {
		opacity: 0.4;
		cursor: not-allowed;
	}

	.tb-zoom-val {
		min-width: 48px;
		font-variant-numeric: tabular-nums;
		border-inline: 1px solid var(--border-subtle);
	}

	.flow-body {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--sp-3, 12px);
		align-items: start;
	}

	.flow-body.has-inspector {
		grid-template-columns: minmax(0, 1fr) 296px;
	}

	.flow-viewport {
		position: relative;
		width: 100%;
		min-width: 0;
		border-radius: var(--r-lg, 14px);
		border: 1px solid var(--border-subtle);
		background-color: var(--surface-subtle, var(--bg));
		background-image: radial-gradient(
			color-mix(in oklab, var(--border) 55%, transparent) 1.15px,
			transparent 1.15px
		);
		overflow: hidden;
		cursor: grab;
		touch-action: none;
		user-select: none;
	}

	.flow-viewport.is-panning {
		cursor: grabbing;
	}

	.flow-viewport.is-wiring {
		cursor: crosshair;
	}

	.flow-stage {
		position: relative;
		width: 1px;
		height: 1px;
		transform-origin: 0 0;
	}

	.flow-svg {
		position: absolute;
		inset: 0;
		overflow: visible;
		pointer-events: none;
	}

	.flow-align-guide {
		stroke: var(--accent);
		stroke-width: 1.25;
		stroke-dasharray: 4 4;
		opacity: 0.85;
	}

	.flow-wire-hit {
		fill: none;
		stroke: transparent;
		stroke-width: 16;
		pointer-events: stroke;
		cursor: pointer;
	}

	.flow-wire-path {
		fill: none;
		stroke: var(--border);
		stroke-width: 2.5;
		stroke-linecap: round;
		transition: stroke 120ms ease, stroke-width 120ms ease;
	}

	.flow-wire-path.selected {
		stroke: var(--accent);
		stroke-width: 3.2;
	}

	.flow-wire-path.inactive {
		stroke-dasharray: 5 5;
		opacity: 0.5;
	}

	.flow-wire-pill {
		fill: var(--surface);
		stroke: var(--border-subtle);
		stroke-width: 1.2;
	}

	.flow-wire-pill.selected {
		stroke: var(--accent);
	}

	.flow-wire-text {
		fill: var(--text);
		font-size: 11px;
		font-weight: 600;
	}

	.flow-wire-del {
		pointer-events: all;
		cursor: pointer;
	}

	.flow-wire-del-bg {
		fill: var(--danger);
		stroke: var(--surface);
		stroke-width: 2;
	}

	.flow-wire-del-x {
		fill: #ffffff;
		font-size: 13px;
		font-weight: 700;
	}

	.flow-wire-preview {
		fill: none;
		stroke: var(--accent);
		stroke-width: 2.5;
		stroke-dasharray: 6 4;
		opacity: 0.85;
	}

	.flow-wire-preview.snapped {
		stroke-dasharray: none;
		stroke-width: 3;
		opacity: 1;
	}

	.flow-snap-halo {
		fill: color-mix(in oklab, var(--accent) 22%, transparent);
		stroke: var(--accent);
		stroke-width: 2;
		animation: mwap-port-pulse 0.9s ease-in-out infinite;
	}

	@keyframes mwap-port-pulse {
		0%,
		100% {
			opacity: 0.95;
		}
		50% {
			opacity: 0.45;
		}
	}

	.flow-node {
		box-sizing: border-box;
		position: absolute;
		padding: 10px 14px;
		border-radius: 12px;
		border: 1.5px solid var(--border-subtle);
		border-inline-start: 4px solid var(--node-accent, var(--accent));
		background: var(--surface);
		color: var(--text);
		box-shadow: var(--shadow-sm);
		cursor: move;
		transition: box-shadow 120ms ease, border-color 120ms ease;
	}

	.flow-node.selected {
		border-color: var(--accent);
		box-shadow: 0 0 0 3px color-mix(in oklab, var(--accent) 22%, transparent);
		z-index: 5;
	}

	.flow-node.dragging {
		box-shadow: var(--shadow-md);
		z-index: 10;
	}

	.flow-node.disabled {
		opacity: 0.55;
	}

	/* Enlarged 28px x 28px magnetic port hit target around visible dot */
	.flow-port-hit {
		position: absolute;
		width: 28px;
		height: 28px;
		margin-top: -14px;
		padding: 0;
		border: none;
		background: transparent;
		display: flex;
		align-items: center;
		justify-content: center;
		cursor: crosshair;
		z-index: 4;
	}

	.flow-port-in {
		inset-inline-start: -15px;
	}

	.flow-port-out {
		inset-inline-end: -15px;
	}

	.flow-port-dot {
		width: 11px;
		height: 11px;
		border-radius: 50%;
		background: var(--surface);
		border: 2.2px solid var(--node-accent, var(--accent));
		box-shadow: 0 0 0 1px var(--surface);
		transition: transform 110ms ease, background 110ms ease, box-shadow 110ms ease;
	}

	.flow-port-hit:hover .flow-port-dot,
	.flow-port-dot.active {
		transform: scale(1.28);
		background: var(--accent);
		border-color: var(--accent);
	}

	.flow-port-dot.snapped {
		transform: scale(1.45);
		background: var(--accent);
		border-color: var(--accent-ink);
		box-shadow: 0 0 0 4px color-mix(in oklab, var(--accent) 35%, transparent);
	}

	.node-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		margin-bottom: 4px;
	}

	.node-kind-tag {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		font-size: 10px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		padding: 2px 7px;
		border-radius: var(--r-pill, 999px);
		background: var(--surface-subtle);
		color: var(--text-muted);
		border: 1px solid var(--border-subtle);
	}

	.node-badge {
		font-size: 12px;
		font-weight: 700;
		color: var(--text);
		font-variant-numeric: tabular-nums;
	}

	.node-title {
		font-size: 13px;
		font-weight: 700;
		color: var(--text);
		line-height: 1.25;
	}

	.node-sub {
		font-size: 11.5px;
		color: var(--text-muted);
		margin-top: 2px;
		line-height: 1.3;
	}

	.flow-empty {
		position: absolute;
		inset: 0;
		display: flex;
		align-items: center;
		justify-content: center;
		pointer-events: none;
		padding: var(--sp-4, 16px);
		text-align: center;
		color: var(--text-muted);
		font-size: var(--text-sm, 0.875rem);
	}

	.flow-inspector {
		box-sizing: border-box;
		padding: var(--sp-4, 16px);
		border-radius: var(--r-lg, 14px);
		background: var(--surface);
		border: 1px solid var(--border-subtle);
		box-shadow: var(--shadow-sm);
		display: flex;
		flex-direction: column;
		gap: var(--sp-3, 12px);
	}

	.insp-head {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 8px;
	}

	.insp-title {
		margin: 6px 0 0;
		font-size: var(--text-base, 1rem);
		color: var(--text);
	}

	.insp-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		font-size: var(--text-xs, 0.75rem);
		font-weight: 600;
		color: var(--text-muted);
	}

	.insp-toggle {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		font-size: var(--text-sm, 0.875rem);
		color: var(--text);
		cursor: pointer;
	}

	.insp-section {
		padding-top: var(--sp-2, 8px);
		border-top: 1px solid var(--border-subtle);
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.insp-section-title {
		font-size: var(--text-xs, 0.75rem);
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--text-muted);
	}

	.insp-muted {
		margin: 0;
		font-size: var(--text-xs, 0.75rem);
		color: var(--text-muted);
	}

	.insp-wire-list {
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.insp-wire-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 8px;
		border-radius: var(--r-sm, 6px);
		background: var(--surface-subtle);
		border: 1px solid var(--border-subtle);
		font-size: var(--text-xs, 0.75rem);
	}

	.insp-wire-label {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--text);
	}

	.insp-wire-rm {
		width: 22px;
		height: 22px;
		border: none;
		border-radius: 50%;
		background: transparent;
		color: var(--text-muted);
		font-weight: 700;
		cursor: pointer;
		flex-shrink: 0;
	}

	.insp-wire-rm:hover {
		background: var(--danger-bg);
		color: var(--danger);
	}

	@media (prefers-reduced-motion: reduce) {
		.flow-snap-halo {
			animation: none;
		}
	}

	@media (max-width: 960px) {
		.flow-body.has-inspector {
			grid-template-columns: 1fr;
		}
	}
</style>
