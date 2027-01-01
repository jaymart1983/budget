<script lang="ts">
	import { onMount } from 'svelte';
	import { apiFetch, ApiError, fmtMoney, fmtSignedMoney, monthLabel, type Account } from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import { appState } from '$lib/state.svelte';

	export interface FlowNode {
		id: string;
		kind: 'input' | 'formula' | 'condition' | 'rule' | 'split' | 'reserve' | 'output' | string;
		title: string;
		subtitle: string;
		x: number;
		y: number;
		enabled: boolean;
		config: Record<string, unknown>;
	}

	export interface FlowEdge {
		id: string;
		from: string;
		to: string;
		label: string;
		branch?: string;
	}

	export interface BudgetFlowGraph {
		version: number;
		nodes: FlowNode[];
		edges: FlowEdge[];
	}

	export interface FlowLiveInputs {
		checking_balance: number;
		expected_first_paychecks: number;
		remaining_this_month: number;
		next_month_budget_total: number;
		credit_card_balance: number;
		cc_budget_total: number;
	}

	export interface FlowNodeRuntime {
		value: number;
		display: string;
		active: boolean;
		note?: string;
	}

	export interface FlowEdgeRuntime {
		amount: number;
		display: string;
		active: boolean;
	}

	export interface FlowEvaluationResult {
		raw_surplus: number;
		checking_cushion: number;
		distributable_surplus: number;
		cc_condition_matched: boolean;
		surplus_to_cc: number;
		est_cc_payment: number;
		snowball_surplus: number;
		custom_outputs: { node_id: string; title: string; amount: number; kind: string }[];
		settlement_debit_threshold: number;
		auto_match_day_tolerance: number;
		node_values: Record<string, FlowNodeRuntime>;
		edge_values: Record<string, FlowEdgeRuntime>;
	}

	interface FlowPayload {
		month: string;
		name: string;
		persisted: boolean;
		graph: BudgetFlowGraph;
		live_inputs: FlowLiveInputs;
		evaluation: FlowEvaluationResult;
	}

	interface Props {
		monthIso: string;
		accounts: Account[];
		onFlowSaved: () => void | Promise<void>;
	}

	let { monthIso, accounts, onFlowSaved }: Props = $props();

	const NODE_W = 248;
	const NODE_H = 88;
	const CANVAS_W = 1280;
	const CANVAS_H = 720;

	const BUILTIN_IDS = new Set([
		'in_checking',
		'in_paychecks',
		'in_remaining',
		'in_next_month',
		'in_cc_balance',
		'in_cc_budget',
		'fn_raw_surplus',
		'cond_cc_check',
		'rule_settlement',
		'rule_scaling',
		'rule_automatch',
		'out_cushion',
		'out_cc_payment',
		'out_snowball'
	]);

	let loading = $state(true);
	let errorMsg = $state('');
	let flowName = $state('Household Cashflow Engine');
	let graph = $state<BudgetFlowGraph>({ version: 1, nodes: [], edges: [] });
	let liveInputs = $state<FlowLiveInputs>({
		checking_balance: 0,
		expected_first_paychecks: 0,
		remaining_this_month: 0,
		next_month_budget_total: 0,
		credit_card_balance: 0,
		cc_budget_total: 0
	});
	let simInputs = $state<FlowLiveInputs>({
		checking_balance: 0,
		expected_first_paychecks: 0,
		remaining_this_month: 0,
		next_month_budget_total: 0,
		credit_card_balance: 0,
		cc_budget_total: 0
	});
	let evaluation = $state<FlowEvaluationResult | null>(null);

	let viewMode = $state<'canvas' | 'list'>('canvas');
	let selectedNodeId = $state<string>('cond_cc_check');
	let simulateOpen = $state(false);
	let dirty = $state(false);
	let saving = $state(false);
	let resetting = $state(false);
	let simulating = $state(false);

	// Canvas zoom & pan state
	let zoom = $state(0.92);
	let panX = $state(12);
	let panY = $state(12);

	// Drag state
	let draggingNodeId = $state<string | null>(null);
	let dragOffsetX = 0;
	let dragOffsetY = 0;
	let panning = $state(false);
	let panStartX = 0;
	let panStartY = 0;
	let panOrigX = 0;
	let panOrigY = 0;

	// Wire connector draft
	let connectTargetId = $state('');
	let connectLabel = $state('Flow');

	let simTimer: ReturnType<typeof setTimeout> | null = null;

	let checkingAccounts = $derived(
		accounts.filter((a) => a.account_type === 'checking' || a.account_type === 'savings')
	);

	let selectedNode = $derived.by(
		() => graph.nodes.find((n) => n.id === selectedNodeId) ?? graph.nodes[0] ?? null
	);

	let selectedNodeEdges = $derived.by(() =>
		selectedNode ? graph.edges.filter((e) => e.from === selectedNode.id) : []
	);

	let nodeById = $derived.by(() => {
		const m = new Map<string, FlowNode>();
		for (const n of graph.nodes) m.set(n.id, n);
		return m;
	});

	onMount(() => {
		if (typeof window !== 'undefined' && window.innerWidth < 860) {
			viewMode = 'list';
		}
	});

	async function loadFlow(silent = false) {
		if (!silent) loading = true;
		errorMsg = '';
		try {
			const res = await apiFetch<FlowPayload>(
				`/api/budget/flow?month=${encodeURIComponent(monthIso)}`
			);
			flowName = res.name || 'Household Cashflow Engine';
			graph = res.graph;
			liveInputs = { ...res.live_inputs };
			if (!simulateOpen) {
				simInputs = { ...res.live_inputs };
			}
			evaluation = res.evaluation;
			dirty = false;
			if (!graph.nodes.some((n) => n.id === selectedNodeId) && graph.nodes.length > 0) {
				selectedNodeId = graph.nodes[0].id;
			}
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load Budget Flow & Rules.';
		} finally {
			if (!silent) loading = false;
		}
	}

	$effect(() => {
		void monthIso;
		void appState.dataVersion;
		void loadFlow(graph.nodes.length > 0);
	});

	function scheduleSimulate() {
		if (simTimer) clearTimeout(simTimer);
		simTimer = setTimeout(() => {
			void runSimulation();
		}, 160);
	}

	async function runSimulation() {
		if (graph.nodes.length === 0) return;
		simulating = true;
		try {
			const body: Record<string, unknown> = {
				month: monthIso,
				graph
			};
			if (simulateOpen) {
				body.inputs_override = simInputs;
			}
			const res = await apiFetch<{ evaluation: FlowEvaluationResult }>(
				'/api/budget/flow/simulate',
				{
					method: 'POST',
					body: JSON.stringify(body)
				}
			);
			evaluation = res.evaluation;
		} catch {
			// Ignore transient preview errors while typing
		} finally {
			simulating = false;
		}
	}

	async function saveFlow() {
		saving = true;
		try {
			const res = await apiFetch<FlowPayload>('/api/budget/flow', {
				method: 'PUT',
				body: JSON.stringify({
					name: flowName.trim() || 'Household Cashflow Engine',
					month: monthIso,
					graph
				})
			});
			graph = res.graph;
			liveInputs = { ...res.live_inputs };
			if (!simulateOpen) {
				simInputs = { ...res.live_inputs };
				evaluation = res.evaluation;
			}
			dirty = false;
			appState.notify('Budget Flow saved — Budget Home updated live');
			await onFlowSaved();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save flow', 'err');
		} finally {
			saving = false;
		}
	}

	async function resetFlow() {
		if (!confirm('Reset the Budget Flow & Rules back to the default household rules?')) return;
		resetting = true;
		try {
			const res = await apiFetch<FlowPayload>(
				`/api/budget/flow/reset?month=${encodeURIComponent(monthIso)}`,
				{ method: 'POST', body: '{}' }
			);
			flowName = res.name;
			graph = res.graph;
			liveInputs = { ...res.live_inputs };
			simInputs = { ...res.live_inputs };
			simulateOpen = false;
			evaluation = res.evaluation;
			dirty = false;
			selectedNodeId = 'cond_cc_check';
			appState.notify('Reset to Default Flow');
			await onFlowSaved();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to reset flow', 'err');
		} finally {
			resetting = false;
		}
	}

	// ---------------------------------------------------------------------------
	// Node & Edge Mutations
	// ---------------------------------------------------------------------------

	function updateNodeField(nodeId: string, patch: Partial<FlowNode>) {
		graph = {
			...graph,
			nodes: graph.nodes.map((n) => (n.id === nodeId ? { ...n, ...patch } : n))
		};
		dirty = true;
		scheduleSimulate();
	}

	function updateNodeConfig(nodeId: string, key: string, value: unknown) {
		graph = {
			...graph,
			nodes: graph.nodes.map((n) => {
				if (n.id !== nodeId) return n;
				const nextCfg = { ...(n.config ?? {}), [key]: value };
				let nextTitle = n.title;
				let nextSub = n.subtitle;
				if (nodeId === 'cond_cc_check') {
					const op = String(nextCfg.operator ?? '>');
					const th = Number(nextCfg.threshold ?? 0);
					const sp = Number(nextCfg.split_pct ?? 100);
					nextTitle = `IF Credit Card Balance ${op} ${fmtMoney(th, true)}`;
					nextSub = `Split ${Math.round(sp)}% + CC Budget${nextCfg.cap_at_balance ? ', Cap at Balance' : ''}`;
				} else if (nodeId === 'rule_settlement') {
					const dt = Number(nextCfg.debit_threshold ?? 1000);
					nextSub = `HOLD prior-month card until Checking debit >= ${fmtMoney(dt, true)}`;
				} else if (nodeId === 'rule_automatch') {
					const tol = Number(nextCfg.day_tolerance ?? 3);
					nextSub = `Match term + min/max $ within ±${tol} days`;
				}
				return { ...n, title: nextTitle, subtitle: nextSub, config: nextCfg };
			})
		};
		dirty = true;
		scheduleSimulate();
	}

	function addCustomNode(kind: 'condition' | 'split' | 'reserve' | 'output') {
		const id = `custom_${kind}_${Date.now().toString(36)}`;
		const customCount = graph.nodes.filter((n) => !BUILTIN_IDS.has(n.id)).length;
		const presets: Record<string, { title: string; subtitle: string; cfg: Record<string, unknown> }> = {
			condition: {
				title: 'IF Surplus > $500',
				subtitle: 'Custom conditional branch',
				cfg: { operator: '>', threshold: 500, split_pct: 50 }
			},
			split: {
				title: 'Savings Split (25%)',
				subtitle: 'Route % of remaining surplus',
				cfg: { split_pct: 25, max_cap: 0 }
			},
			reserve: {
				title: 'Emergency Reserve',
				subtitle: 'Set aside fixed dollar reserve',
				cfg: { amount: 250 }
			},
			output: {
				title: 'Custom Destination',
				subtitle: 'Target account / goal',
				cfg: { amount: 0 }
			}
		};
		const p = presets[kind];
		const newNode: FlowNode = {
			id,
			kind,
			title: p.title,
			subtitle: p.subtitle,
			x: 980,
			y: 500 + customCount * 104,
			enabled: true,
			config: p.cfg
		};
		const newEdge: FlowEdge = {
			id: `e_${id}`,
			from: 'cond_cc_check',
			to: id,
			label: kind === 'reserve' ? 'Reserve' : kind === 'split' ? 'Split' : 'Flow'
		};
		graph = {
			...graph,
			nodes: [...graph.nodes, newNode],
			edges: [...graph.edges, newEdge]
		};
		selectedNodeId = id;
		dirty = true;
		scheduleSimulate();
	}

	function deleteCustomNode(nodeId: string) {
		if (BUILTIN_IDS.has(nodeId)) return;
		graph = {
			...graph,
			nodes: graph.nodes.filter((n) => n.id !== nodeId),
			edges: graph.edges.filter((e) => e.from !== nodeId && e.to !== nodeId)
		};
		selectedNodeId = 'cond_cc_check';
		dirty = true;
		scheduleSimulate();
	}

	function addWire(fromId: string, toId: string) {
		if (!fromId || !toId || fromId === toId) return;
		if (graph.edges.some((e) => e.from === fromId && e.to === toId)) return;
		const id = `e_${fromId}_${toId}_${Date.now().toString(36)}`;
		graph = {
			...graph,
			edges: [
				...graph.edges,
				{ id, from: fromId, to: toId, label: connectLabel.trim() || 'Flow' }
			]
		};
		connectTargetId = '';
		dirty = true;
		scheduleSimulate();
	}

	function removeWire(edgeId: string) {
		graph = {
			...graph,
			edges: graph.edges.filter((e) => e.id !== edgeId)
		};
		dirty = true;
		scheduleSimulate();
	}

	// ---------------------------------------------------------------------------
	// Canvas Drag / Pan / Bezier Wire Geometry
	// ---------------------------------------------------------------------------

	function startNodeDrag(e: PointerEvent, node: FlowNode) {
		e.stopPropagation();
		selectedNodeId = node.id;
		draggingNodeId = node.id;
		dragOffsetX = e.clientX / zoom - node.x;
		dragOffsetY = e.clientY / zoom - node.y;
		(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
	}

	function onNodePointerMove(e: PointerEvent) {
		if (!draggingNodeId) return;
		const nx = Math.max(8, Math.min(CANVAS_W - NODE_W - 8, Math.round(e.clientX / zoom - dragOffsetX)));
		const ny = Math.max(8, Math.min(CANVAS_H - NODE_H - 8, Math.round(e.clientY / zoom - dragOffsetY)));
		graph = {
			...graph,
			nodes: graph.nodes.map((n) => (n.id === draggingNodeId ? { ...n, x: nx, y: ny } : n))
		};
		dirty = true;
	}

	function stopNodeDrag() {
		draggingNodeId = null;
	}

	function startPan(e: PointerEvent) {
		if ((e.target as HTMLElement).closest('.flow-node')) return;
		panning = true;
		panStartX = e.clientX;
		panStartY = e.clientY;
		panOrigX = panX;
		panOrigY = panY;
		(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
	}

	function onCanvasPointerMove(e: PointerEvent) {
		if (draggingNodeId) {
			onNodePointerMove(e);
			return;
		}
		if (!panning) return;
		panX = panOrigX + (e.clientX - panStartX);
		panY = panOrigY + (e.clientY - panStartY);
	}

	function stopPan() {
		panning = false;
		draggingNodeId = null;
	}

	function fitView() {
		zoom = 0.88;
		panX = 12;
		panY = 12;
	}

	function wireGeometry(edge: FlowEdge): { d: string; mx: number; my: number } | null {
		const src = nodeById.get(edge.from);
		const dst = nodeById.get(edge.to);
		if (!src || !dst) return null;
		const x1 = src.x + NODE_W;
		const y1 = src.y + NODE_H / 2;
		const x2 = dst.x;
		const y2 = dst.y + NODE_H / 2;
		const dx = Math.max(54, Math.abs(x2 - x1) * 0.48);
		const d = `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`;
		const mx = (x1 + x2) / 2;
		const my = (y1 + y2) / 2;
		return { d, mx, my };
	}

	function nodeKindBadge(kind: string): string {
		switch (kind) {
			case 'input':
				return 'Input';
			case 'formula':
				return 'Formula';
			case 'condition':
				return 'IF / THEN';
			case 'rule':
				return 'Rule';
			case 'split':
				return 'Split';
			case 'reserve':
				return 'Reserve';
			default:
				return 'Output';
		}
	}

	function toggleSimulate() {
		simulateOpen = !simulateOpen;
		if (simulateOpen) {
			simInputs = { ...liveInputs };
		}
		void runSimulation();
	}
</script>

<div class="flow-shell">
	<!-- Top Toolbar -->
	<section class="card card-compact flow-toolbar">
		<div class="row-between" style="gap: 10px; flex-wrap: wrap;">
			<div class="row" style="gap: 8px; flex-wrap: wrap;">
				<h2 style="margin: 0; font-size: 18px; letter-spacing: -0.02em;">Flow &amp; Rules</h2>
				{#if simulateOpen}
					<span class="badge badge-amber">What-If Sandbox (Unsaved)</span>
				{:else}
					<span class="badge badge-green">Live Engine · {monthLabel(monthIso)}</span>
				{/if}
				{#if dirty}
					<span class="badge badge-amber">Unsaved Changes</span>
				{/if}
			</div>

			<div class="row" style="gap: 6px; flex-wrap: wrap;">
				<div class="seg-group" role="group" aria-label="Flow View Mode">
					<button
						type="button"
						class="seg-btn"
						class:active={viewMode === 'canvas'}
						onclick={() => (viewMode = 'canvas')}
					>
						Canvas
					</button>
					<button
						type="button"
						class="seg-btn"
						class:active={viewMode === 'list'}
						onclick={() => (viewMode = 'list')}
					>
						List View
					</button>
				</div>

				{#if viewMode === 'canvas'}
					<div class="seg-group" role="group" aria-label="Zoom Controls">
						<button
							type="button"
							class="seg-btn"
							title="Zoom out"
							onclick={() => (zoom = Math.max(0.55, Math.round((zoom - 0.1) * 100) / 100))}
						>
							−
						</button>
						<button type="button" class="seg-btn num" title="Fit view" onclick={fitView}>
							{Math.round(zoom * 100)}%
						</button>
						<button
							type="button"
							class="seg-btn"
							title="Zoom in"
							onclick={() => (zoom = Math.min(1.35, Math.round((zoom + 0.1) * 100) / 100))}
						>
							+
						</button>
					</div>
				{/if}

				<button
					type="button"
					class="btn btn-sm"
					class:btn-amber-active={simulateOpen}
					onclick={toggleSimulate}
				>
					{simulateOpen ? 'Exit What-If' : 'Simulate / What-If'}
				</button>

				<button type="button" class="btn btn-sm" disabled={resetting} onclick={resetFlow}>
					{resetting ? 'Resetting…' : 'Reset to Default'}
				</button>

				<button
					type="button"
					class="btn btn-primary btn-sm"
					disabled={saving}
					onclick={saveFlow}
				>
					{saving ? 'Saving…' : 'Save Flow'}
				</button>
			</div>
		</div>

		<!-- Quick Add Node + Live Output Summary Strip -->
		<div class="flow-subbar">
			<div class="row" style="gap: 6px; flex-wrap: wrap;">
				<span class="dim" style="font-size: 12px; font-weight: 600;">+ Add Node:</span>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => addCustomNode('condition')}>
					+ IF/THEN
				</button>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => addCustomNode('split')}>
					+ Split %
				</button>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => addCustomNode('reserve')}>
					+ Reserve $
				</button>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => addCustomNode('output')}>
					+ Destination
				</button>
			</div>

			{#if evaluation}
				<div class="flow-live-pills num">
					<span class="live-pill">
						<span class="dim">Raw Surplus</span>
						<strong class:pos={evaluation.raw_surplus >= 0} class:neg={evaluation.raw_surplus < 0}>
							{fmtSignedMoney(evaluation.raw_surplus)}
						</strong>
					</span>
					{#if evaluation.checking_cushion > 0}
						<span class="live-pill">
							<span class="dim">Cushion</span>
							<strong class="warn">{fmtMoney(evaluation.checking_cushion)}</strong>
						</span>
					{/if}
					<span class="live-pill">
						<span class="dim">Est. CC Payment</span>
						<strong style="color: var(--sky);">{fmtMoney(evaluation.est_cc_payment)}</strong>
					</span>
					<span class="live-pill">
						<span class="dim">Snowball</span>
						<strong class="pos">{fmtMoney(Math.max(0, evaluation.snowball_surplus))}</strong>
					</span>
				</div>
			{/if}
		</div>

		<!-- Optional What-If Simulation Sandbox Bar -->
		{#if simulateOpen}
			<div class="whatif-bar">
				<div class="row-between" style="margin-bottom: 8px;">
					<div>
						<strong style="font-size: 13px;">What-If Sandbox</strong>
						<span class="dim" style="font-size: 12px; margin-left: 8px;">
							Test hypothetical balances without modifying your live data
						</span>
					</div>
					<button
						type="button"
						class="btn btn-ghost btn-xs"
						onclick={() => {
							simInputs = { ...liveInputs };
							void runSimulation();
						}}
					>
						Reset Inputs to Live
					</button>
				</div>
				<div class="whatif-grid">
					<div class="field">
						<label for="wi-chk">Checking Balance</label>
						<MoneyInput id="wi-chk" bind:value={simInputs.checking_balance} />
					</div>
					<div class="field">
						<label for="wi-pay">1st Paychecks</label>
						<MoneyInput id="wi-pay" bind:value={simInputs.expected_first_paychecks} />
					</div>
					<div class="field">
						<label for="wi-rem">Remaining This Mo</label>
						<MoneyInput id="wi-rem" bind:value={simInputs.remaining_this_month} />
					</div>
					<div class="field">
						<label for="wi-nxt">Next Month Budget</label>
						<MoneyInput id="wi-nxt" bind:value={simInputs.next_month_budget_total} />
					</div>
					<div class="field">
						<label for="wi-cc">Credit Card Bal</label>
						<MoneyInput id="wi-cc" bind:value={simInputs.credit_card_balance} />
					</div>
					<div class="field">
						<label for="wi-ccb">CC Budget Items</label>
						<MoneyInput id="wi-ccb" bind:value={simInputs.cc_budget_total} />
					</div>
				</div>
				<div class="row" style="justify-content: flex-end; margin-top: 8px;">
					<button
						type="button"
						class="btn btn-primary btn-xs"
						disabled={simulating}
						onclick={runSimulation}
					>
						{simulating ? 'Simulating…' : 'Apply What-If Values'}
					</button>
				</div>
			</div>
		{/if}
	</section>

	{#if errorMsg}
		<div class="banner banner-red">
			<span>{errorMsg}</span>
			<button type="button" class="btn btn-xs" onclick={() => loadFlow()}>Retry</button>
		</div>
	{/if}

	{#if loading && graph.nodes.length === 0}
		<div class="card">
			<p class="muted" style="margin: 0;">Loading visual Budget Flow &amp; Rules…</p>
		</div>
	{:else}
		<div class="flow-workspace">
			<!-- LEFT / MAIN: Interactive Node-RED SVG Canvas OR Accessible List View -->
			{#if viewMode === 'canvas'}
				<div
					class="canvas-viewport"
					role="application"
					aria-label="Interactive Budget Flow Graph"
					onpointerdown={startPan}
					onpointermove={onCanvasPointerMove}
					onpointerup={stopPan}
					onpointercancel={stopPan}
				>
					<div
						class="canvas-stage"
						style="width: {CANVAS_W}px; height: {CANVAS_H}px; transform: translate({panX}px, {panY}px) scale({zoom});"
					>
						<!-- SVG Bezier Wires Layer -->
						<svg
							class="wires-svg"
							width={CANVAS_W}
							height={CANVAS_H}
							viewBox="0 0 {CANVAS_W} {CANVAS_H}"
							aria-hidden="true"
						>
							{#each graph.edges as edge (edge.id)}
								{@const geom = wireGeometry(edge)}
								{@const rt = evaluation?.edge_values?.[edge.id]}
								{#if geom}
									<path
										d={geom.d}
										class="wire-path"
										class:wire-then={edge.branch === 'then'}
										class:wire-else={edge.branch === 'else'}
										class:wire-reserve={edge.branch === 'reserve'}
										class:wire-inactive={rt && !rt.active}
									/>
									<g transform="translate({geom.mx}, {geom.my})">
										<rect
											x="-54"
											y="-11"
											width="108"
											height="22"
											rx="11"
											class="wire-pill-bg"
											class:active={rt?.active}
										/>
										<text
											x="0"
											y="4"
											text-anchor="middle"
											class="wire-pill-text"
										>
											{rt ? rt.display : edge.label}
										</text>
									</g>
								{/if}
							{/each}
						</svg>

						<!-- Draggable Nodes Layer -->
						{#each graph.nodes as node (node.id)}
							{@const rt = evaluation?.node_values?.[node.id]}
							{@const isSelected = selectedNode?.id === node.id}
							<div
								class="flow-node kind-{node.kind}"
								class:selected={isSelected}
								class:disabled={!node.enabled}
								style="left: {node.x}px; top: {node.y}px; width: {NODE_W}px; min-height: {NODE_H}px;"
								role="button"
								tabindex="0"
								aria-pressed={isSelected}
								onpointerdown={(e) => startNodeDrag(e, node)}
								onkeydown={(e) => {
									if (e.key === 'Enter' || e.key === ' ') {
										e.preventDefault();
										selectedNodeId = node.id;
									}
								}}
							>
								{#if node.kind !== 'input'}
									<span class="port port-in" aria-hidden="true"></span>
								{/if}
								{#if node.kind !== 'output'}
									<span class="port port-out" aria-hidden="true"></span>
								{/if}

								<div class="node-head">
									<span class="node-kind-tag">{nodeKindBadge(node.kind)}</span>
									<strong class="node-val num" class:dim={!rt?.active}>
										{rt ? rt.display : '—'}
									</strong>
								</div>
								<div class="node-title">{node.title}</div>
								<div class="node-sub">{rt?.note || node.subtitle}</div>
							</div>
						{/each}
					</div>
				</div>
			{:else}
				<!-- Mobile / Accessible List View -->
				<div class="flow-list-view">
					{#each [
						{ label: '1. Live Inputs', kinds: ['input'] },
						{ label: '2. Formula, IF/THEN & Operational Rules', kinds: ['formula', 'condition', 'rule', 'split', 'reserve'] },
						{ label: '3. Live Outputs', kinds: ['output'] }
					] as group (group.label)}
						{@const items = graph.nodes.filter((n) => group.kinds.includes(n.kind))}
						<section class="card card-compact">
							<h3 class="card-title" style="margin-bottom: 10px; font-size: 14px;">{group.label}</h3>
							<div class="list-node-stack">
								{#each items as node (node.id)}
									{@const rt = evaluation?.node_values?.[node.id]}
									{@const outs = graph.edges.filter((e) => e.from === node.id)}
									<button
										type="button"
										class="list-node-row kind-{node.kind}"
										class:selected={selectedNode?.id === node.id}
										onclick={() => (selectedNodeId = node.id)}
									>
										<div style="min-width: 0; flex: 1; text-align: left;">
											<div class="row" style="gap: 6px;">
												<span class="node-kind-tag">{nodeKindBadge(node.kind)}</span>
												<strong style="font-size: 13.5px;">{node.title}</strong>
												{#if !node.enabled}
													<span class="badge">Paused</span>
												{/if}
											</div>
											<div class="dim" style="font-size: 12px; margin-top: 2px;">
												{rt?.note || node.subtitle}
											</div>
											{#if outs.length > 0}
												<div class="row" style="gap: 5px; margin-top: 6px; flex-wrap: wrap;">
													{#each outs as e (e.id)}
														{@const target = nodeById.get(e.to)}
														{@const ert = evaluation?.edge_values?.[e.id]}
														{#if target}
															<span class="badge badge-sky num" style="font-size: 11px;">
																→ {target.title} ({ert?.display ?? e.label})
															</span>
														{/if}
													{/each}
												</div>
											{/if}
										</div>
										<strong class="num" style="font-size: 15px; white-space: nowrap;">
											{rt ? rt.display : '—'}
										</strong>
									</button>
								{/each}
							</div>
						</section>
					{/each}
				</div>
			{/if}

			<!-- RIGHT: Node Inspector Panel -->
			{#if selectedNode}
				{@const rt = evaluation?.node_values?.[selectedNode.id]}
				<aside class="card flow-inspector" aria-label="Node Inspector">
					<div class="row-between" style="margin-bottom: 10px;">
						<div>
							<span class="node-kind-tag">{nodeKindBadge(selectedNode.kind)}</span>
							<h3 style="margin: 4px 0 0; font-size: 15.5px;">Node Inspector</h3>
						</div>
						<strong class="num" style="font-size: 17px; color: var(--sky);">
							{rt ? rt.display : '—'}
						</strong>
					</div>

					<div class="inspector-stack">
						<div class="field">
							<label for="insp-title">Node Label</label>
							<input
								id="insp-title"
								type="text"
								value={selectedNode.title}
								oninput={(e) =>
									updateNodeField(selectedNode.id, {
										title: (e.currentTarget as HTMLInputElement).value
									})}
							/>
						</div>

						{#if selectedNode.kind !== 'input' && selectedNode.id !== 'fn_raw_surplus'}
							<label class="checkbox-row" style="font-size: 13px;">
								<input
									type="checkbox"
									checked={selectedNode.enabled}
									onchange={(e) =>
										updateNodeField(selectedNode.id, {
											enabled: (e.currentTarget as HTMLInputElement).checked
										})}
								/>
								<span>Rule Enabled</span>
							</label>
						{/if}

						<!-- Context-Aware Rule Controls -->
						{#if selectedNode.id === 'fn_raw_surplus' || selectedNode.id === 'out_cushion'}
							<div class="insp-box">
								<div class="field">
									<label for="insp-cushion">Checking Cushion / Reserve ($)</label>
									<input
										id="insp-cushion"
										type="number"
										min="0"
										step="50"
										value={Number(
											graph.nodes.find((n) => n.id === 'fn_raw_surplus')?.config?.checking_cushion ?? 0
										)}
										oninput={(e) =>
											updateNodeConfig(
												'fn_raw_surplus',
												'checking_cushion',
												Math.max(0, Number((e.currentTarget as HTMLInputElement).value) || 0)
											)}
									/>
								</div>
								<p class="dim" style="margin: 6px 0 0; font-size: 11.5px;">
									Held back inside Primary Checking before routing surplus to Credit Card or Snowball.
								</p>
							</div>
						{:else if selectedNode.id === 'cond_cc_check'}
							<div class="insp-box">
								<div class="form-row">
									<div class="field">
										<label for="insp-cc-op">IF CC Balance</label>
										<select
											id="insp-cc-op"
											value={String(selectedNode.config?.operator ?? '>')}
											onchange={(e) =>
												updateNodeConfig(
													selectedNode.id,
													'operator',
													(e.currentTarget as HTMLSelectElement).value
												)}
										>
											<option value=">">&gt; Greater than</option>
											<option value=">=">&gt;= At least</option>
											<option value="<">&lt; Less than</option>
											<option value="==">== Equals</option>
										</select>
									</div>
									<div class="field">
										<label for="insp-cc-thresh">Threshold ($)</label>
										<input
											id="insp-cc-thresh"
											type="number"
											min="0"
											step="50"
											value={Number(selectedNode.config?.threshold ?? 0)}
											oninput={(e) =>
												updateNodeConfig(
													selectedNode.id,
													'threshold',
													Math.max(0, Number((e.currentTarget as HTMLInputElement).value) || 0)
												)}
										/>
									</div>
								</div>

								<div class="field" style="margin-top: 8px;">
									<div class="row-between">
										<label for="insp-cc-split">THEN Surplus Split to CC</label>
										<strong class="num">{Math.round(Number(selectedNode.config?.split_pct ?? 100))}%</strong>
									</div>
									<input
										id="insp-cc-split"
										type="range"
										min="0"
										max="100"
										step="5"
										value={Number(selectedNode.config?.split_pct ?? 100)}
										oninput={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'split_pct',
												Number((e.currentTarget as HTMLInputElement).value)
											)}
									/>
								</div>

								<label class="checkbox-row" style="font-size: 12.5px; margin-top: 8px;">
									<input
										type="checkbox"
										checked={selectedNode.config?.cap_at_balance !== false}
										onchange={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'cap_at_balance',
												(e.currentTarget as HTMLInputElement).checked
											)}
									/>
									<span>Cap payment at current Credit Card balance</span>
								</label>

								<div class="field" style="margin-top: 8px;">
									<label for="insp-cc-cap">Optional Max Dollar Cap ($0 = no cap)</label>
									<input
										id="insp-cc-cap"
										type="number"
										min="0"
										step="100"
										value={Number(selectedNode.config?.max_cap ?? 0)}
										oninput={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'max_cap',
												Math.max(0, Number((e.currentTarget as HTMLInputElement).value) || 0)
											)}
									/>
								</div>
							</div>
						{:else if selectedNode.id === 'rule_settlement'}
							<div class="insp-box">
								<div class="field">
									<label for="insp-settle-thresh">Auto-Clear Checking Debit Threshold ($)</label>
									<input
										id="insp-settle-thresh"
										type="number"
										min="50"
										step="50"
										value={Number(selectedNode.config?.debit_threshold ?? 1000)}
										oninput={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'debit_threshold',
												Math.max(50, Number((e.currentTarget as HTMLInputElement).value) || 1000)
											)}
									/>
								</div>
								<div class="field" style="margin-top: 8px;">
									<label for="insp-settle-acct">Watched Checking Account</label>
									<select
										id="insp-settle-acct"
										value={selectedNode.config?.account_id ? String(selectedNode.config.account_id) : ''}
										onchange={(e) => {
											const v = (e.currentTarget as HTMLSelectElement).value;
											updateNodeConfig(selectedNode.id, 'account_id', v ? Number(v) : null);
										}}
									>
										<option value="">Default (Primary Checking)</option>
										{#each checkingAccounts as a (a.id)}
											<option value={String(a.id)}>{a.name}</option>
										{/each}
									</select>
								</div>
								<p class="dim" style="margin: 6px 0 0; font-size: 11.5px;">
									Prior-month Settlement card stays pinned on Budget Home until a Checking outflow ≥ this
									amount clears after month-end (or you click Mark Settled).
								</p>
							</div>
						{:else if selectedNode.id === 'rule_scaling'}
							<div class="insp-box">
								<label class="checkbox-row" style="font-size: 12.5px;">
									<input
										type="checkbox"
										checked={selectedNode.config?.scale_five_weeks !== false}
										onchange={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'scale_five_weeks',
												(e.currentTarget as HTMLInputElement).checked
											)}
									/>
									<span>Auto-scale Weekly/Biweekly items in 5-weekday months</span>
								</label>
								<label class="checkbox-row" style="font-size: 12.5px; margin-top: 8px;">
									<input
										type="checkbox"
										checked={selectedNode.config?.scale_five_weekends !== false}
										onchange={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'scale_five_weekends',
												(e.currentTarget as HTMLInputElement).checked
											)}
									/>
									<span>Allow opt-in 5-weekend (5/4×) monthly variable scaling</span>
								</label>
							</div>
						{:else if selectedNode.id === 'rule_automatch'}
							<div class="insp-box">
								<div class="field">
									<label for="insp-tol">Default Auto-Match Tolerance (±days)</label>
									<input
										id="insp-tol"
										type="number"
										min="0"
										max="14"
										value={Number(selectedNode.config?.day_tolerance ?? 3)}
										oninput={(e) =>
											updateNodeConfig(
												selectedNode.id,
												'day_tolerance',
												Math.max(0, Math.min(14, Number((e.currentTarget as HTMLInputElement).value) || 0))
											)}
									/>
								</div>
							</div>
						{:else if !BUILTIN_IDS.has(selectedNode.id)}
							<div class="insp-box">
								{#if selectedNode.kind === 'reserve' || selectedNode.kind === 'output'}
									<div class="field">
										<label for="insp-custom-amt">Target Allocation ($)</label>
										<input
											id="insp-custom-amt"
											type="number"
											min="0"
											step="25"
											value={Number(selectedNode.config?.amount ?? 0)}
											oninput={(e) =>
												updateNodeConfig(
													selectedNode.id,
													'amount',
													Math.max(0, Number((e.currentTarget as HTMLInputElement).value) || 0)
												)}
										/>
									</div>
								{:else if selectedNode.kind === 'split'}
									<div class="field">
										<label for="insp-custom-pct">Split Percentage (%)</label>
										<input
											id="insp-custom-pct"
											type="number"
											min="0"
											max="100"
											step="5"
											value={Number(selectedNode.config?.split_pct ?? 25)}
											oninput={(e) =>
												updateNodeConfig(
													selectedNode.id,
													'split_pct',
													Math.max(0, Math.min(100, Number((e.currentTarget as HTMLInputElement).value) || 0))
												)}
										/>
									</div>
									<div class="field" style="margin-top: 8px;">
										<label for="insp-custom-cap">Optional Dollar Cap ($0 = none)</label>
										<input
											id="insp-custom-cap"
											type="number"
											min="0"
											step="50"
											value={Number(selectedNode.config?.max_cap ?? 0)}
											oninput={(e) =>
												updateNodeConfig(
													selectedNode.id,
													'max_cap',
													Math.max(0, Number((e.currentTarget as HTMLInputElement).value) || 0)
												)}
										/>
									</div>
								{:else if selectedNode.kind === 'condition'}
									<div class="form-row">
										<div class="field">
											<label for="insp-c-op">Condition</label>
											<select
												id="insp-c-op"
												value={String(selectedNode.config?.operator ?? '>')}
												onchange={(e) =>
													updateNodeConfig(
														selectedNode.id,
														'operator',
														(e.currentTarget as HTMLSelectElement).value
													)}
											>
												<option value=">">&gt;</option>
												<option value=">=">&gt;=</option>
												<option value="<">&lt;</option>
												<option value="==">==</option>
											</select>
										</div>
										<div class="field">
											<label for="insp-c-th">Threshold ($)</label>
											<input
												id="insp-c-th"
												type="number"
												min="0"
												step="50"
												value={Number(selectedNode.config?.threshold ?? 0)}
												oninput={(e) =>
													updateNodeConfig(
														selectedNode.id,
														'threshold',
														Number((e.currentTarget as HTMLInputElement).value) || 0
													)}
											/>
										</div>
									</div>
								{/if}

								<button
									type="button"
									class="btn btn-danger btn-xs"
									style="margin-top: 10px; width: 100%;"
									onclick={() => deleteCustomNode(selectedNode.id)}
								>
									Delete Custom Node
								</button>
							</div>
						{:else}
							<p class="dim" style="margin: 0; font-size: 12.5px;">
								Live input/output node fed automatically by {monthLabel(monthIso)} accounts and budget
								lines. Use <strong>Simulate / What-If</strong> to test alternate values.
							</p>
						{/if}

						<!-- Outgoing Wires Section -->
						<div class="insp-wires">
							<div class="dim" style="font-size: 11.5px; font-weight: 700; text-transform: uppercase; letter-spacing: 0.04em;">
								Outgoing Wires ({selectedNodeEdges.length})
							</div>
							{#if selectedNodeEdges.length > 0}
								<div class="wire-list">
									{#each selectedNodeEdges as e (e.id)}
										{@const target = nodeById.get(e.to)}
										{@const ert = evaluation?.edge_values?.[e.id]}
										<div class="wire-row">
											<div style="min-width: 0; flex: 1;">
												<div style="font-size: 12.5px; font-weight: 600;">
													→ {target?.title ?? e.to}
												</div>
												<div class="dim num" style="font-size: 11px;">
													{e.label} · {ert?.display ?? '$0.00'}
												</div>
											</div>
											<button
												type="button"
												class="btn btn-ghost btn-xs neg"
												title="Disconnect wire"
												onclick={() => removeWire(e.id)}
											>
												×
											</button>
										</div>
									{/each}
								</div>
							{/if}

							{#if selectedNode.kind !== 'output'}
								<div class="row" style="gap: 6px; margin-top: 8px;">
									<select
										aria-label="Connect wire to target node"
										style="flex: 1; min-width: 0; font-size: 12px;"
										bind:value={connectTargetId}
									>
										<option value="">Connect to node…</option>
										{#each graph.nodes.filter((n) => n.id !== selectedNode.id) as cand (cand.id)}
											<option value={cand.id}>{cand.title}</option>
										{/each}
									</select>
									<button
										type="button"
										class="btn btn-xs"
										disabled={!connectTargetId}
										onclick={() => addWire(selectedNode.id, connectTargetId)}
									>
										+ Wire
									</button>
								</div>
							{/if}
						</div>
					</div>
				</aside>
			{/if}
		</div>
	{/if}
</div>

<style>
	.flow-shell {
		display: flex;
		flex-direction: column;
		gap: 14px;
	}

	.flow-toolbar {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.flow-subbar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		flex-wrap: wrap;
		padding-top: 8px;
		border-top: 1px solid var(--border);
	}

	.flow-live-pills {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}

	.live-pill {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 4px 10px;
		border-radius: 999px;
		border: 1px solid var(--border);
		background: var(--bg-soft);
		font-size: 12px;
	}

	.seg-group {
		display: inline-flex;
		border: 1px solid var(--border-strong);
		border-radius: 8px;
		overflow: hidden;
		background: var(--bg-soft);
	}

	.seg-btn {
		padding: 5px 10px;
		border: none;
		background: transparent;
		color: var(--text-muted);
		font-size: 12px;
		font-weight: 600;
		cursor: pointer;
	}

	.seg-btn.active {
		background: var(--accent);
		color: var(--accent-ink);
	}

	.btn-amber-active {
		border-color: var(--amber);
		color: var(--amber);
	}

	.whatif-bar {
		padding: 12px;
		border-radius: 10px;
		border: 1px solid var(--amber);
		background: color-mix(in srgb, var(--amber) 7%, var(--bg-soft));
	}

	.whatif-grid {
		display: grid;
		grid-template-columns: repeat(6, minmax(0, 1fr));
		gap: 8px;
	}

	.flow-workspace {
		display: grid;
		grid-template-columns: minmax(0, 1fr) 310px;
		gap: 14px;
		align-items: start;
	}

	.canvas-viewport {
		position: relative;
		height: 640px;
		border-radius: 14px;
		border: 1px solid var(--border-strong);
		background-color: var(--bg-soft);
		background-image: radial-gradient(var(--border-strong) 1px, transparent 1px);
		background-size: 22px 22px;
		overflow: hidden;
		cursor: grab;
		touch-action: none;
		user-select: none;
	}

	.canvas-viewport:active {
		cursor: grabbing;
	}

	.canvas-stage {
		position: relative;
		transform-origin: 0 0;
	}

	.wires-svg {
		position: absolute;
		inset: 0;
		pointer-events: none;
		overflow: visible;
	}

	.wire-path {
		fill: none;
		stroke: var(--sky);
		stroke-width: 2.5;
		opacity: 0.85;
	}

	.wire-path.wire-then {
		stroke: var(--sky);
		stroke-width: 3;
	}

	.wire-path.wire-else {
		stroke: var(--green);
		stroke-width: 2.5;
	}

	.wire-path.wire-reserve {
		stroke: var(--amber);
		stroke-width: 2.5;
	}

	.wire-path.wire-inactive {
		stroke: var(--text-dim);
		stroke-dasharray: 5 5;
		opacity: 0.5;
	}

	.wire-pill-bg {
		fill: var(--surface);
		stroke: var(--border-strong);
		stroke-width: 1.2;
	}

	.wire-pill-bg.active {
		stroke: var(--sky);
	}

	.wire-pill-text {
		fill: var(--text);
		font-size: 11px;
		font-weight: 700;
		font-variant-numeric: tabular-nums;
	}

	.flow-node {
		position: absolute;
		padding: 10px 12px;
		border-radius: 12px;
		border: 1.5px solid var(--border-strong);
		border-left-width: 4px;
		background: var(--surface);
		box-shadow: var(--shadow-sm);
		cursor: move;
		transition: box-shadow 120ms ease, border-color 120ms ease;
	}

	.flow-node.kind-input {
		border-left-color: var(--green);
	}
	.flow-node.kind-formula {
		border-left-color: var(--sky);
	}
	.flow-node.kind-condition {
		border-left-color: var(--amber);
	}
	.flow-node.kind-rule {
		border-left-color: var(--violet);
	}
	.flow-node.kind-split,
	.flow-node.kind-reserve {
		border-left-color: var(--sky);
	}
	.flow-node.kind-output {
		border-left-color: var(--accent);
	}

	.flow-node.selected {
		border-color: var(--accent);
		box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 22%, transparent);
		z-index: 5;
	}

	.flow-node.disabled {
		opacity: 0.55;
	}

	.port {
		position: absolute;
		top: 50%;
		width: 10px;
		height: 10px;
		margin-top: -5px;
		border-radius: 50%;
		background: var(--surface);
		border: 2px solid var(--sky);
	}

	.port-in {
		left: -6px;
	}

	.port-out {
		right: -6px;
	}

	.node-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		margin-bottom: 4px;
	}

	.node-kind-tag {
		font-size: 10px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		padding: 2px 6px;
		border-radius: 999px;
		background: var(--bg-soft);
		color: var(--text-muted);
		border: 1px solid var(--border);
	}

	.node-val {
		font-size: 13px;
		color: var(--text);
	}

	.node-title {
		font-size: 13px;
		font-weight: 700;
		color: var(--text);
		line-height: 1.25;
	}

	.node-sub {
		font-size: 11px;
		color: var(--text-muted);
		margin-top: 2px;
		line-height: 1.3;
	}

	.flow-list-view {
		display: flex;
		flex-direction: column;
		gap: 12px;
	}

	.list-node-stack {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.list-node-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		border-left: 4px solid var(--sky);
		background: var(--bg-soft);
		color: var(--text);
		cursor: pointer;
	}

	.list-node-row.kind-input {
		border-left-color: var(--green);
	}
	.list-node-row.kind-condition {
		border-left-color: var(--amber);
	}
	.list-node-row.kind-rule {
		border-left-color: var(--violet);
	}
	.list-node-row.kind-output {
		border-left-color: var(--accent);
	}

	.list-node-row.selected {
		border-color: var(--accent);
		background: var(--surface);
	}

	.flow-inspector {
		position: sticky;
		top: 12px;
	}

	.inspector-stack {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.insp-box {
		padding: 10px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--bg-soft);
	}

	.insp-wires {
		padding-top: 10px;
		border-top: 1px solid var(--border);
	}

	.wire-list {
		display: flex;
		flex-direction: column;
		gap: 6px;
		margin-top: 6px;
	}

	.wire-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 8px;
		border-radius: 8px;
		border: 1px solid var(--border);
		background: var(--bg-soft);
	}

	@media (max-width: 1040px) {
		.flow-workspace {
			grid-template-columns: 1fr;
		}
		.flow-inspector {
			position: static;
		}
		.whatif-grid {
			grid-template-columns: repeat(3, minmax(0, 1fr));
		}
	}

	@media (max-width: 640px) {
		.whatif-grid {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		.canvas-viewport {
			height: 480px;
		}
	}
</style>
