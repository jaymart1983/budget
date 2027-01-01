<script lang="ts">
	import {
		FlowBuilder,
		type FlowEdge,
		type FlowGraph,
		type FlowNode,
		type FlowNodeTypeDef,
		type FlowTab
	} from '@mwap/ui';
	import { apiFetch, ApiError, fmtMoney, monthLabel, type Account } from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';
	import { appState } from '$lib/state.svelte';

	interface FlowLiveInputs {
		checking_balance: number;
		expected_first_paychecks: number;
		remaining_this_month: number;
		next_month_budget_total: number;
		credit_card_balance: number;
		cc_budget_total: number;
	}

	interface FlowNodeRuntime {
		value: number;
		display: string;
		active: boolean;
		note?: string;
	}

	interface FlowEdgeRuntime {
		amount: number;
		display: string;
		active: boolean;
	}

	interface FlowEvaluationResult {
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

	interface BudgetFlowPayload {
		month: string;
		name: string;
		persisted: boolean;
		graph: FlowGraph;
		live_inputs: FlowLiveInputs;
		evaluation: FlowEvaluationResult;
	}

	interface AutomationFlowDTO {
		id: string;
		name: string;
		description: string;
		kind: 'surplus_cashflow' | 'transaction_rule' | string;
		enabled: boolean;
		locked: boolean;
		graph: FlowGraph;
		sort_order: number;
		last_run_at?: string | null;
	}

	interface CategoryOption {
		id: number;
		name: string;
		group_name: string;
		kind: string;
	}

	interface BudgetItemOption {
		id: number;
		name: string;
		item_kind: string;
		expected_amount: number;
	}

	interface HouseholdMemberOption {
		id: string;
		name: string;
		email: string;
		phone: string;
	}

	interface FlowsListPayload {
		flows: AutomationFlowDTO[];
		categories: CategoryOption[];
		budget_items: BudgetItemOption[];
		household_members: HouseholdMemberOption[];
		comms_status: { sms: string; email: string };
	}

	interface PlannedActionPreview {
		node_id: string;
		kind: string;
		title: string;
		recipients?: string[];
		subject?: string;
		body?: string;
		category_name?: string;
		budget_item_name?: string;
	}

	interface TestRunMatch {
		transaction_id: number;
		posted_date: string;
		account_name: string;
		merchant_name: string;
		amount: number;
		category_name: string;
		is_pending: boolean;
		actions: PlannedActionPreview[];
	}

	interface TestRunResponse {
		ok: boolean;
		dry_run: boolean;
		kind: string;
		days?: number;
		evaluated?: number;
		matched?: number;
		summary?: string;
		matches?: TestRunMatch[];
		evaluation?: FlowEvaluationResult;
	}

	interface FlowRunEntry {
		id: string;
		flow_id: string;
		transaction_id?: number | null;
		status: string;
		summary: string;
		details: Record<string, unknown>;
		created_at: string;
		merchant_name?: string;
		account_name?: string;
		amount?: number | null;
		posted_date?: string;
	}

	interface Props {
		monthIso: string;
		accounts: Account[];
		onFlowSaved: () => void | Promise<void>;
	}

	let { monthIso, accounts, onFlowSaved }: Props = $props();

	const BUILTIN_CASHFLOW_IDS = new Set([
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

	const TEMPLATE_VARS = [
		'{{merchant}}',
		'{{amount}}',
		'{{account}}',
		'{{date}}',
		'{{category}}',
		'{{status}}'
	];

	// Node Type Palettes: Surplus Cashflow vs Transaction Automation Rules
	const SURPLUS_NODE_TYPES: FlowNodeTypeDef[] = [
		{
			kind: 'input',
			label: 'Input',
			accent: 'var(--ok)',
			inputs: [],
			outputs: [{ id: 'out', label: 'Out' }],
			creatable: false
		},
		{
			kind: 'formula',
			label: 'Formula',
			accent: 'var(--info, #0284c7)',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [{ id: 'out', label: 'Out' }],
			creatable: false
		},
		{
			kind: 'condition',
			label: 'Condition',
			accent: 'var(--warn)',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [{ id: 'out', label: 'Branch' }],
			creatable: false
		},
		{
			kind: 'rule',
			label: 'Rule',
			accent: '#7c3aed',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [{ id: 'out', label: 'Out' }],
			creatable: false
		},
		{
			kind: 'split',
			label: 'Split %',
			accent: '#0d9488',
			description: 'Route a percentage of remaining surplus to a custom destination',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [{ id: 'out', label: 'Out' }],
			defaultTitle: 'Custom Surplus Split',
			defaultSubtitle: 'Percentage allocation',
			defaultConfig: { percent: 15 },
			creatable: true
		},
		{
			kind: 'reserve',
			label: 'Reserve $',
			accent: '#d97706',
			description: 'Hold a fixed dollar reserve from distributable surplus',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [{ id: 'out', label: 'Out' }],
			defaultTitle: 'Fixed Dollar Reserve',
			defaultSubtitle: 'Reserve target',
			defaultConfig: { fixed_amount: 500 },
			creatable: true
		},
		{
			kind: 'output',
			label: 'Destination',
			accent: 'var(--accent)',
			description: 'Named destination bucket for remaining flow',
			inputs: [{ id: 'in', label: 'In' }],
			outputs: [],
			defaultTitle: 'Savings Goal',
			defaultSubtitle: 'Custom destination',
			defaultConfig: { percent: 10 },
			creatable: true
		}
	];

	const TRANSACTION_NODE_TYPES: FlowNodeTypeDef[] = [
		{
			kind: 'account_source',
			label: 'Account Selector',
			accent: 'var(--ok)',
			description: 'Watch 1 or more accounts or quick presets (All Credit Cards, All Checking, Any Account)',
			inputs: [],
			outputs: [{ id: 'on_transaction', label: 'On Transaction', type: 'tx' }],
			defaultTitle: 'Account Selector',
			defaultSubtitle: 'All Credit Cards',
			defaultConfig: { preset: 'all_credit_cards', account_ids: [] },
			creatable: true
		},
		{
			kind: 'tx_condition',
			label: 'Tx Condition',
			accent: 'var(--warn)',
			description: 'Filter by amount, uncategorized/category, merchant contains/regex, pending, debit/credit',
			inputs: [{ id: 'in', label: 'Tx', type: 'tx' }],
			outputs: [{ id: 'match', label: 'Match', type: 'tx' }],
			defaultTitle: 'Transaction Condition',
			defaultSubtitle: 'Amount > $1 & Uncategorized',
			defaultConfig: {
				amount_enabled: true,
				amount_op: '>',
				amount_value: 1,
				category_mode: 'uncategorized',
				category_id: null,
				merchant_mode: 'any',
				merchant_pattern: '',
				pending_mode: 'any',
				direction: 'any'
			},
			creatable: true
		},
		{
			kind: 'action_sms',
			label: 'Send SMS',
			accent: 'var(--accent)',
			description: 'Send Telnyx SMS alert with {{merchant}}, {{amount}}, {{account}}, {{date}}, {{category}}',
			inputs: [{ id: 'in', label: 'Match', type: 'tx' }],
			outputs: [],
			defaultTitle: 'Send SMS',
			defaultSubtitle: 'Telnyx SMS alert',
			defaultConfig: {
				recipients: '',
				member_user_ids: [],
				template: 'Budget Alert: Uncategorized {{account}} charge of {{amount}} at {{merchant}} on {{date}}.'
			},
			creatable: true
		},
		{
			kind: 'action_email',
			label: 'Send Email',
			accent: 'var(--info, #0284c7)',
			description: 'Send formatted email alert via platform comms',
			inputs: [{ id: 'in', label: 'Match', type: 'tx' }],
			outputs: [],
			defaultTitle: 'Send Email',
			defaultSubtitle: 'Email notification',
			defaultConfig: {
				recipients: '',
				member_user_ids: [],
				subject: 'Budget Alert: {{merchant}} ({{amount}})',
				body: 'Transaction detected on {{account}}: {{merchant}} for {{amount}} on {{date}} ({{category}}).'
			},
			creatable: true
		},
		{
			kind: 'action_categorize',
			label: 'Auto-Categorize',
			accent: '#7c3aed',
			description: 'Automatically assign a category to matched transactions',
			inputs: [{ id: 'in', label: 'Match', type: 'tx' }],
			outputs: [],
			defaultTitle: 'Auto-Categorize',
			defaultSubtitle: 'Set category',
			defaultConfig: { category_id: null, category_name: '', only_if_uncategorized: true },
			creatable: true
		},
		{
			kind: 'action_attach_budget',
			label: 'Attach Budget Item',
			accent: '#0d9488',
			description: 'Link matched transaction to a monthly budget item',
			inputs: [{ id: 'in', label: 'Match', type: 'tx' }],
			outputs: [],
			defaultTitle: 'Attach to Budget Item',
			defaultSubtitle: 'Link to budget line',
			defaultConfig: { budget_item_id: null, budget_item_name: '' },
			creatable: true
		}
	];

	let loading = $state(true);
	let errorMsg = $state('');
	let flowTabs = $state<FlowTab[]>([]);
	let activeTabId = $state('');
	let selectedNodeId = $state<string | null>(null);
	let selectedEdgeId = $state<string | null>(null);
	let dirtyTabIds = $state<Record<string, boolean>>({});

	// Metadata from /api/flows
	let categories = $state<CategoryOption[]>([]);
	let budgetItems = $state<BudgetItemOption[]>([]);
	let householdMembers = $state<HouseholdMemberOption[]>([]);
	let commsStatus = $state<{ sms: string; email: string }>({ sms: 'log', email: 'log' });

	// Cashflow live state for Tab 1 (Surplus & CC Payoff)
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
	let simulateOpen = $state(false);
	let simTimer: ReturnType<typeof setTimeout> | null = null;

	// Dry-run Test Results & Run History Drawer
	let testResult = $state<TestRunResponse | null>(null);
	let runsDrawerOpen = $state(false);
	let runsLoading = $state(false);
	let flowRuns = $state<FlowRunEntry[]>([]);
	let creatingTemplate = $state(false);

	let activeTab = $derived.by(
		() => flowTabs.find((t) => t.id === activeTabId) ?? flowTabs[0] ?? null
	);
	let isSurplusTab = $derived(activeTab?.kind === 'surplus_cashflow');
	let activeNodeTypes = $derived(isSurplusTab ? SURPLUS_NODE_TYPES : TRANSACTION_NODE_TYPES);
	let activeDirty = $derived(activeTab ? Boolean(dirtyTabIds[activeTab.id]) : false);

	let checkingAccounts = $derived(
		accounts.filter((a) => a.account_type === 'checking' || a.account_type === 'savings')
	);
	let activeAccounts = $derived(accounts.filter((a) => a.is_active !== false));

	function normalizeGraphForUI(g: FlowGraph | undefined, kind: string): FlowGraph {
		const nodes: FlowNode[] = (g?.nodes ?? []).map((n) => ({
			...n,
			enabled: n.enabled !== false,
			config: n.config ? { ...n.config } : {}
		}));
		const edges: FlowEdge[] = (g?.edges ?? []).map((e) => {
			if (kind === 'surplus_cashflow' && evaluation?.edge_values?.[e.id]) {
				const rt = evaluation.edge_values[e.id];
				return { ...e, active: rt.active, label: rt.display || e.label };
			}
			return { ...e };
		});
		return { version: g?.version ?? 1, nodes, edges };
	}

	async function loadAllFlows(silent = false) {
		if (!silent) loading = true;
		errorMsg = '';
		try {
			const [flowsRes, budgetFlowRes] = await Promise.all([
				apiFetch<FlowsListPayload>('/api/flows'),
				apiFetch<BudgetFlowPayload>(`/api/budget/flow?month=${encodeURIComponent(monthIso)}`)
			]);

			categories = flowsRes.categories ?? [];
			budgetItems = flowsRes.budget_items ?? [];
			householdMembers = flowsRes.household_members ?? [];
			commsStatus = flowsRes.comms_status ?? { sms: 'log', email: 'log' };

			liveInputs = { ...budgetFlowRes.live_inputs };
			if (!simulateOpen) {
				simInputs = { ...budgetFlowRes.live_inputs };
			}
			evaluation = budgetFlowRes.evaluation;

			const mapped: FlowTab[] = (flowsRes.flows ?? []).map((f) => ({
				id: f.id,
				name: f.name,
				description: f.description,
				enabled: f.enabled,
				locked: f.locked || f.kind === 'surplus_cashflow',
				kind: f.kind,
				graph: normalizeGraphForUI(
					f.kind === 'surplus_cashflow' && budgetFlowRes.graph?.nodes?.length
						? budgetFlowRes.graph
						: f.graph,
					f.kind
				)
			}));

			flowTabs = mapped;
			if (!activeTabId || !mapped.some((t) => t.id === activeTabId)) {
				activeTabId = mapped[0]?.id ?? '';
			}
			dirtyTabIds = {};
		} catch (err) {
			errorMsg = err instanceof ApiError ? err.detail : 'Failed to load automation flows.';
		} finally {
			if (!silent) loading = false;
		}
	}

	$effect(() => {
		void monthIso;
		void appState.dataVersion;
		void loadAllFlows(flowTabs.length > 0);
	});

	$effect(() => {
		// Clear test preview & refresh runs drawer if open when switching tabs
		const id = activeTabId;
		testResult = null;
		if (runsDrawerOpen && id) {
			void loadFlowRuns(id);
		}
	});

	function scheduleCashflowSim(nextGraph: FlowGraph) {
		if (!isSurplusTab) return;
		if (simTimer) clearTimeout(simTimer);
		simTimer = setTimeout(() => {
			void runCashflowSimulation(nextGraph);
		}, 180);
	}

	async function runCashflowSimulation(targetGraph?: FlowGraph) {
		const g = targetGraph ?? activeTab?.graph;
		if (!g || g.nodes.length === 0) return;
		try {
			const body: Record<string, unknown> = {
				month: monthIso,
				graph: g
			};
			if (simulateOpen) {
				body.inputs_override = simInputs;
			}
			const res = await apiFetch<{ evaluation: FlowEvaluationResult }>(
				'/api/budget/flow/simulate',
				{ method: 'POST', body: JSON.stringify(body) }
			);
			evaluation = res.evaluation;
		} catch {
			// Ignore transient preview errors while typing
		}
	}

	function handleGraphChange(nextGraph: FlowGraph) {
		if (!activeTab) return;
		dirtyTabIds = { ...dirtyTabIds, [activeTab.id]: true };
		if (activeTab.kind === 'surplus_cashflow') {
			scheduleCashflowSim(nextGraph);
		}
	}

	async function handleSaveActiveFlow(graphToSave: FlowGraph) {
		if (!activeTab) return;
		try {
			const res = await apiFetch<{ ok: boolean; flow: AutomationFlowDTO }>(
				`/api/flows/${encodeURIComponent(activeTab.id)}`,
				{
					method: 'PUT',
					body: JSON.stringify({
						name: activeTab.name,
						description: activeTab.description ?? '',
						enabled: activeTab.enabled,
						graph: graphToSave,
						month: monthIso
					})
				}
			);
			dirtyTabIds = { ...dirtyTabIds, [activeTab.id]: false };
			if (activeTab.kind === 'surplus_cashflow') {
				appState.notify('Surplus & CC Payoff flow saved — Budget Home updated live');
				await onFlowSaved();
				await runCashflowSimulation(res.flow.graph);
			} else {
				appState.notify(`Saved automation flow "${res.flow.name}"`);
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save flow', 'err');
		}
	}

	async function handleResetSurplusFlow() {
		if (!isSurplusTab) return;
		if (!confirm('Reset Surplus & CC Payoff back to default household rules?')) return;
		try {
			const res = await apiFetch<BudgetFlowPayload>(
				`/api/budget/flow/reset?month=${encodeURIComponent(monthIso)}`,
				{ method: 'POST', body: '{}' }
			);
			evaluation = res.evaluation;
			liveInputs = { ...res.live_inputs };
			simInputs = { ...res.live_inputs };
			simulateOpen = false;
			if (activeTab) {
				flowTabs = flowTabs.map((t) =>
					t.id === activeTab.id
						? { ...t, graph: normalizeGraphForUI(res.graph, 'surplus_cashflow') }
						: t
				);
				dirtyTabIds = { ...dirtyTabIds, [activeTab.id]: false };
			}
			appState.notify('Reset to Default Cashflow Rules');
			await onFlowSaved();
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to reset flow', 'err');
		}
	}

	async function createNewFlowTab(template?: string) {
		creatingTemplate = true;
		try {
			const payload: Record<string, unknown> = template
				? { template }
				: { name: `Rule Flow ${flowTabs.length}` };
			const res = await apiFetch<{ ok: boolean; flow: AutomationFlowDTO }>('/api/flows', {
				method: 'POST',
				body: JSON.stringify(payload)
			});
			const f = res.flow;
			const created: FlowTab = {
				id: f.id,
				name: f.name,
				description: f.description,
				enabled: f.enabled,
				locked: f.locked,
				kind: f.kind,
				graph: normalizeGraphForUI(f.graph, f.kind)
			};
			flowTabs = [...flowTabs, created];
			activeTabId = created.id;
			selectedNodeId = created.graph.nodes[0]?.id ?? null;
			appState.notify(`Created flow "${created.name}"`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to create flow', 'err');
		} finally {
			creatingTemplate = false;
		}
	}

	async function handleRenameTab(id: string, name: string) {
		try {
			await apiFetch(`/api/flows/${encodeURIComponent(id)}`, {
				method: 'PUT',
				body: JSON.stringify({ name })
			});
			appState.notify(`Renamed flow to "${name}"`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to rename flow', 'err');
		}
	}

	async function handleToggleTabEnabled(id: string, enabled: boolean) {
		try {
			await apiFetch(`/api/flows/${encodeURIComponent(id)}`, {
				method: 'PUT',
				body: JSON.stringify({ enabled })
			});
			appState.notify(enabled ? 'Automation flow enabled' : 'Automation flow paused');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update flow status', 'err');
		}
	}

	async function handleDeleteTab(id: string) {
		try {
			await apiFetch(`/api/flows/${encodeURIComponent(id)}`, { method: 'DELETE' });
			appState.notify('Automation flow deleted');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete flow', 'err');
			await loadAllFlows(true);
		}
	}

	async function handleTestRun(tab?: FlowTab) {
		const target = tab ?? activeTab;
		if (!target) return;
		try {
			const res = await apiFetch<TestRunResponse>(
				`/api/flows/${encodeURIComponent(target.id)}/test`,
				{
					method: 'POST',
					body: JSON.stringify({ graph: target.graph, days: 30 })
				}
			);
			testResult = res;
			if (res.evaluation) {
				evaluation = res.evaluation;
			}
			appState.notify(res.summary || 'Dry-run test completed');
			if (runsDrawerOpen) {
				void loadFlowRuns(target.id);
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Test run failed', 'err');
		}
	}

	async function loadFlowRuns(flowId: string) {
		runsLoading = true;
		try {
			const res = await apiFetch<{ runs: FlowRunEntry[] }>(
				`/api/flows/${encodeURIComponent(flowId)}/runs`
			);
			flowRuns = res.runs ?? [];
		} catch {
			flowRuns = [];
		} finally {
			runsLoading = false;
		}
	}

	function toggleRunsDrawer() {
		runsDrawerOpen = !runsDrawerOpen;
		if (runsDrawerOpen && activeTab) {
			void loadFlowRuns(activeTab.id);
		}
	}

	// Helpers for cleanly patching node config inside custom inspector
	function patchConfig(
		node: FlowNode,
		update: (patch: Partial<FlowNode>) => void,
		cfgPatch: Record<string, unknown>,
		subtitleOverride?: string
	) {
		const nextCfg = { ...(node.config ?? {}), ...cfgPatch };
		const patch: Partial<FlowNode> = { config: nextCfg };
		if (subtitleOverride !== undefined) {
			patch.subtitle = subtitleOverride;
		}
		update(patch);
	}

	function toggleAccountInConfig(
		node: FlowNode,
		update: (patch: Partial<FlowNode>) => void,
		accountId: number
	) {
		const existing = Array.isArray(node.config?.account_ids)
			? (node.config.account_ids as number[]).map(Number)
			: [];
		const next = existing.includes(accountId)
			? existing.filter((id) => id !== accountId)
			: [...existing, accountId];
		patchConfig(
			node,
			update,
			{ preset: 'custom', account_ids: next },
			next.length === 0 ? 'No accounts selected' : `${next.length} account(s) selected`
		);
	}

	function toggleMemberInConfig(
		node: FlowNode,
		update: (patch: Partial<FlowNode>) => void,
		memberId: string
	) {
		const existing = Array.isArray(node.config?.member_user_ids)
			? (node.config.member_user_ids as string[]).map(String)
			: [];
		const next = existing.includes(memberId)
			? existing.filter((id) => id !== memberId)
			: [...existing, memberId];
		patchConfig(node, update, { member_user_ids: next });
	}

	function appendTemplateVar(
		node: FlowNode,
		update: (patch: Partial<FlowNode>) => void,
		field: 'template' | 'body' | 'subject',
		token: string
	) {
		const current = String(node.config?.[field] ?? '');
		const next = current ? `${current} ${token}` : token;
		patchConfig(node, update, { [field]: next });
	}

	function summarizeRuleNode(node: FlowNode): string {
		const cfg = node.config ?? {};
		if (node.kind === 'account_source') {
			const preset = String(cfg.preset ?? 'custom');
			if (preset === 'all_credit_cards') return 'All Credit Cards';
			if (preset === 'all_checking') return 'All Checking';
			if (preset === 'any_account') return 'Any Account';
			const ids = Array.isArray(cfg.account_ids) ? cfg.account_ids : [];
			return ids.length > 0 ? `${ids.length} selected account(s)` : 'Select accounts…';
		}
		if (node.kind === 'tx_condition') {
			const parts: string[] = [];
			if (cfg.amount_enabled !== false) {
				parts.push(`Amt ${String(cfg.amount_op ?? '>')} $${Number(cfg.amount_value ?? 0).toFixed(2)}`);
			}
			const cm = String(cfg.category_mode ?? 'any');
			if (cm === 'uncategorized') parts.push('Uncategorized');
			else if (cm === 'specific') parts.push('Specific cat');
			else if (cm === 'not_specific') parts.push('Excl. cat');
			if (String(cfg.merchant_pattern ?? '').trim()) {
				parts.push(`"${String(cfg.merchant_pattern).trim()}"`);
			}
			return parts.join(' • ') || 'All transactions';
		}
		if (node.kind === 'action_sms') {
			const rec = String(cfg.recipients ?? '').trim();
			const mem = Array.isArray(cfg.member_user_ids) ? cfg.member_user_ids.length : 0;
			const count = (rec ? rec.split(/[,;\n]/).filter(Boolean).length : 0) + mem;
			return count > 0 ? `SMS → ${count} recipient(s)` : 'Configure SMS recipient';
		}
		if (node.kind === 'action_email') {
			const rec = String(cfg.recipients ?? '').trim();
			const mem = Array.isArray(cfg.member_user_ids) ? cfg.member_user_ids.length : 0;
			const count = (rec ? rec.split(/[,;\n]/).filter(Boolean).length : 0) + mem;
			return count > 0 ? `Email → ${count} recipient(s)` : 'Configure Email recipient';
		}
		if (node.kind === 'action_categorize') {
			return String(cfg.category_name ?? '') || 'Select category…';
		}
		if (node.kind === 'action_attach_budget') {
			return String(cfg.budget_item_name ?? '') || 'Select budget item…';
		}
		return node.subtitle ?? '';
	}
</script>

<section class="stack flow-page">
	{#if errorMsg}
		<div class="banner banner-red">
			<span>{errorMsg}</span>
			<button type="button" class="btn btn-xs" onclick={() => loadAllFlows()}>Retry</button>
		</div>
	{/if}

	<!-- Top Header Strip -->
	<div class="card flow-header-card">
		<div class="flow-header-row">
			<div>
				<h2 style="margin: 0;">Flow &amp; Rules Automation Engine</h2>
				<p class="muted small" style="margin: 2px 0 0;">
					Multi-tab visual canvas: live <strong>Surplus &amp; CC Payoff</strong> cashflow rules +
					unlimited <strong>Transaction Automation Flows</strong> hooked into SimpleFIN &amp; Plaid sync.
				</p>
			</div>

			<div class="flow-header-actions">
				<span class="comms-pill" title="Active outbound messaging providers (platform/pkg/comms)">
					SMS: <strong>{commsStatus.sms}</strong> · Email: <strong>{commsStatus.email}</strong>
				</span>
				<button
					type="button"
					class="btn btn-sm"
					disabled={creatingTemplate}
					onclick={() => createNewFlowTab('uncategorized_cc_alert')}
					title="Create a ready-to-use Uncategorized Credit Card Charge ($1+) SMS Alert flow"
				>
					+ Uncategorized CC Alert ($1+)
				</button>
				{#if activeDirty}
					<span class="dirty-badge">Unsaved changes</span>
				{/if}
			</div>
		</div>

		{#if isSurplusTab && evaluation}
			<div class="cashflow-kpi-strip">
				<div class="kpi-chip">
					<span class="kpi-label">Raw Surplus ({monthLabel(monthIso)})</span>
					<strong class="num" class:pos={evaluation.raw_surplus >= 0} class:neg={evaluation.raw_surplus < 0}>
						{fmtMoney(evaluation.raw_surplus)}
					</strong>
				</div>
				<div class="kpi-chip">
					<span class="kpi-label">Est. CC Payment</span>
					<strong class="num">{fmtMoney(evaluation.est_cc_payment)}</strong>
				</div>
				<div class="kpi-chip">
					<span class="kpi-label">Snowball Surplus</span>
					<strong class="num pos">{fmtMoney(evaluation.snowball_surplus)}</strong>
				</div>
				<div class="kpi-chip">
					<span class="kpi-label">Checking Cushion</span>
					<strong class="num">{fmtMoney(evaluation.checking_cushion)}</strong>
				</div>
				<button
					type="button"
					class="btn btn-xs"
					onclick={() => {
						simulateOpen = !simulateOpen;
						if (!simulateOpen) {
							simInputs = { ...liveInputs };
							void runCashflowSimulation();
						}
					}}
				>
					{simulateOpen ? 'Close What-If' : 'What-If Simulator'}
				</button>
			</div>

			{#if simulateOpen}
				<div class="sim-bar">
					<label class="sim-field">
						<span>Checking Balance</span>
						<MoneyInput
							bind:value={simInputs.checking_balance}
							onchange={() => activeTab && scheduleCashflowSim(activeTab.graph)}
						/>
					</label>
					<label class="sim-field">
						<span>1st-of-Mo Paychecks</span>
						<MoneyInput
							bind:value={simInputs.expected_first_paychecks}
							onchange={() => activeTab && scheduleCashflowSim(activeTab.graph)}
						/>
					</label>
					<label class="sim-field">
						<span>Remaining This Month</span>
						<MoneyInput
							bind:value={simInputs.remaining_this_month}
							onchange={() => activeTab && scheduleCashflowSim(activeTab.graph)}
						/>
					</label>
					<label class="sim-field">
						<span>Next Month Budget</span>
						<MoneyInput
							bind:value={simInputs.next_month_budget_total}
							onchange={() => activeTab && scheduleCashflowSim(activeTab.graph)}
						/>
					</label>
					<label class="sim-field">
						<span>Credit Card Balance</span>
						<MoneyInput
							bind:value={simInputs.credit_card_balance}
							onchange={() => activeTab && scheduleCashflowSim(activeTab.graph)}
						/>
					</label>
					<button
						type="button"
						class="btn btn-xs"
						onclick={() => {
							simInputs = { ...liveInputs };
							void runCashflowSimulation();
						}}
					>
						Reset Inputs
					</button>
				</div>
			{/if}
		{/if}
	</div>

	<!-- Multi-Tab @mwap/ui v0.14.2 <FlowBuilder /> -->
	{#if loading && flowTabs.length === 0}
		<div class="card">
			<p class="muted" style="margin: 0;">Loading visual flow engine…</p>
		</div>
	{:else if flowTabs.length > 0}
		{#snippet toolbarExtra()}
			<button
				type="button"
				class="btn btn-xs"
				onclick={toggleRunsDrawer}
				title="View recent execution & dry-run history for this flow"
			>
				{runsDrawerOpen ? 'Hide History' : 'Run History'}
			</button>
		{/snippet}

		{#snippet renderNodeBody(node: FlowNode, def: FlowNodeTypeDef | undefined)}
			{@const cashRt = isSurplusTab ? evaluation?.node_values?.[node.id] : undefined}
			<div class="bf-node-head">
				<span class="bf-kind-tag">{def?.label ?? node.kind}</span>
				{#if cashRt?.display}
					<span class="bf-val-pill" class:active={cashRt.active}>{cashRt.display}</span>
				{:else if node.enabled === false}
					<span class="bf-val-pill muted">Off</span>
				{/if}
			</div>
			<div class="bf-node-title">{node.title}</div>
			<div class="bf-node-sub">
				{#if isSurplusTab}
					{cashRt?.note || node.subtitle || ''}
				{:else}
					{summarizeRuleNode(node)}
				{/if}
			</div>
		{/snippet}

		{#snippet renderInspector(
			node: FlowNode,
			update: (patch: Partial<FlowNode>) => void,
			remove: () => void
		)}
			{@const isLockedBuiltin = isSurplusTab && BUILTIN_CASHFLOW_IDS.has(node.id)}
			{@const cfg = node.config ?? {}}

			<div class="bf-insp-head">
				<div>
					<span class="bf-kind-tag">
						{activeNodeTypes.find((t) => t.kind === node.kind)?.label ?? node.kind}
					</span>
					<h3 style="margin: 4px 0 0; font-size: 0.98rem;">{node.title}</h3>
				</div>
				{#if !isLockedBuiltin}
					<button type="button" class="btn btn-xs btn-danger" onclick={remove}>Delete</button>
				{/if}
			</div>

			<label class="bf-field">
				<span>Node Title</span>
				<input
					type="text"
					value={node.title}
					oninput={(e) => update({ title: (e.currentTarget as HTMLInputElement).value })}
				/>
			</label>

			<label class="bf-check">
				<input
					type="checkbox"
					checked={node.enabled !== false}
					onchange={(e) => update({ enabled: (e.currentTarget as HTMLInputElement).checked })}
				/>
				<span>Node Enabled</span>
			</label>

			<!-- =============================================================
			     TRANSACTION AUTOMATION NODE INSPECTORS
			     ============================================================= -->
			{#if node.kind === 'account_source'}
				<label class="bf-field">
					<span>Account Scope Preset</span>
					<select
						value={String(cfg.preset ?? 'custom')}
						onchange={(e) => {
							const p = (e.currentTarget as HTMLSelectElement).value;
							const labels: Record<string, string> = {
								all_credit_cards: 'All Credit Cards',
								all_checking: 'All Checking',
								any_account: 'Any Account',
								custom: 'Custom Account Selection'
							};
							patchConfig(node, update, { preset: p }, labels[p] ?? p);
						}}
					>
						<option value="all_credit_cards">All Credit Cards</option>
						<option value="all_checking">All Checking</option>
						<option value="any_account">Any Account</option>
						<option value="custom">Custom Account Selection (1 or n+1)</option>
					</select>
				</label>

				<div class="bf-field">
					<span>Select Specific Accounts (Multi-Select)</span>
					<div class="acct-checklist">
						{#each activeAccounts as acct (acct.id)}
							{@const selected =
								Array.isArray(cfg.account_ids) &&
								(cfg.account_ids as number[]).map(Number).includes(acct.id)}
							<label class="acct-check-row">
								<input
									type="checkbox"
									checked={selected}
									onchange={() => toggleAccountInConfig(node, update, acct.id)}
								/>
								<span class="acct-name">{acct.name}</span>
								<span class="acct-type">{acct.account_type.replace('_', ' ')}</span>
							</label>
						{/each}
					</div>
				</div>

			{:else if node.kind === 'tx_condition'}
				<label class="bf-check">
					<input
						type="checkbox"
						checked={cfg.amount_enabled !== false}
						onchange={(e) =>
							patchConfig(node, update, {
								amount_enabled: (e.currentTarget as HTMLInputElement).checked
							})
						}
					/>
					<span>Filter by Transaction Amount (Abs $)</span>
				</label>

				{#if cfg.amount_enabled !== false}
					<div class="bf-row-2">
						<label class="bf-field">
							<span>Operator</span>
							<select
								value={String(cfg.amount_op ?? '>')}
								onchange={(e) =>
									patchConfig(node, update, {
										amount_op: (e.currentTarget as HTMLSelectElement).value
									})
								}
							>
								<option value=">">&gt; Greater than</option>
								<option value=">=">&gt;= At least</option>
								<option value="<">&lt; Less than</option>
								<option value="<=">&lt;= At most</option>
								<option value="=">= Exactly</option>
							</select>
						</label>
						<label class="bf-field">
							<span>Threshold ($)</span>
							<input
								type="number"
								step="0.01"
								min="0"
								value={Number(cfg.amount_value ?? 1)}
								oninput={(e) =>
									patchConfig(node, update, {
										amount_value: Number((e.currentTarget as HTMLInputElement).value) || 0
									})
								}
							/>
						</label>
					</div>
				{/if}

				<label class="bf-field">
					<span>Category Rule</span>
					<select
						value={String(cfg.category_mode ?? 'uncategorized')}
						onchange={(e) =>
							patchConfig(node, update, {
								category_mode: (e.currentTarget as HTMLSelectElement).value
							})
						}
					>
						<option value="uncategorized">Is Uncategorized</option>
						<option value="any">Any Category</option>
						<option value="specific">Is Specific Category</option>
						<option value="not_specific">Is NOT Specific Category</option>
					</select>
				</label>

				{#if cfg.category_mode === 'specific' || cfg.category_mode === 'not_specific'}
					<label class="bf-field">
						<span>Category</span>
						<select
							value={cfg.category_id ? String(cfg.category_id) : ''}
							onchange={(e) => {
								const id = Number((e.currentTarget as HTMLSelectElement).value) || null;
								patchConfig(node, update, { category_id: id });
							}}
						>
							<option value="">Choose category…</option>
							{#each categories as cat (cat.id)}
								<option value={String(cat.id)}>{cat.name} ({cat.group_name})</option>
							{/each}
						</select>
					</label>
				{/if}

				<div class="bf-row-2">
					<label class="bf-field">
						<span>Merchant Filter</span>
						<select
							value={String(cfg.merchant_mode ?? 'any')}
							onchange={(e) =>
								patchConfig(node, update, {
									merchant_mode: (e.currentTarget as HTMLSelectElement).value
								})
							}
						>
							<option value="any">Any Merchant</option>
							<option value="contains">Contains</option>
							<option value="regex">Regex</option>
						</select>
					</label>
					<label class="bf-field">
						<span>Pending State</span>
						<select
							value={String(cfg.pending_mode ?? 'any')}
							onchange={(e) =>
								patchConfig(node, update, {
									pending_mode: (e.currentTarget as HTMLSelectElement).value
								})
							}
						>
							<option value="any">Pending or Posted</option>
							<option value="posted_only">Posted Only</option>
							<option value="pending_only">Pending Only</option>
						</select>
					</label>
				</div>

				{#if cfg.merchant_mode === 'contains' || cfg.merchant_mode === 'regex'}
					<label class="bf-field">
						<span>Merchant Pattern</span>
						<input
							type="text"
							placeholder={cfg.merchant_mode === 'regex' ? 'e.g. coffee|bakery' : 'e.g. hardware'}
							value={String(cfg.merchant_pattern ?? '')}
							oninput={(e) =>
								patchConfig(node, update, {
									merchant_pattern: (e.currentTarget as HTMLInputElement).value
								})
							}
						/>
					</label>
				{/if}

				<label class="bf-field">
					<span>Flow Direction</span>
					<select
						value={String(cfg.direction ?? 'any')}
						onchange={(e) =>
							patchConfig(node, update, {
								direction: (e.currentTarget as HTMLSelectElement).value
							})
						}
					>
						<option value="any">Debit or Credit</option>
						<option value="debit">Debit / Spend Only</option>
						<option value="credit">Credit / Refund / Deposit Only</option>
					</select>
				</label>

			{:else if node.kind === 'action_sms'}
				<label class="bf-field">
					<span>Recipient Phone Number(s)</span>
					<input
						type="text"
						placeholder="+15550100123, +15550100456"
						value={String(cfg.recipients ?? '')}
						oninput={(e) =>
							patchConfig(node, update, {
								recipients: (e.currentTarget as HTMLInputElement).value
							})
						}
					/>
				</label>

				{#if householdMembers.length > 0}
					<div class="bf-field">
						<span>Household Members</span>
						<div class="acct-checklist">
							{#each householdMembers as m (m.id)}
								{@const checked =
									Array.isArray(cfg.member_user_ids) &&
									(cfg.member_user_ids as string[]).includes(m.id)}
								<label class="acct-check-row">
									<input
										type="checkbox"
										{checked}
										onchange={() => toggleMemberInConfig(node, update, m.id)}
									/>
									<span class="acct-name">{m.name}</span>
									<span class="acct-type">{m.phone || 'no phone set'}</span>
								</label>
							{/each}
						</div>
					</div>
				{/if}

				<label class="bf-field">
					<span>SMS Template</span>
					<textarea
						rows="3"
						value={String(cfg.template ?? '')}
						oninput={(e) =>
							patchConfig(node, update, {
								template: (e.currentTarget as HTMLTextAreaElement).value
							})
						}
					></textarea>
				</label>
				<div class="var-chips">
					{#each TEMPLATE_VARS as tv (tv)}
						<button
							type="button"
							class="var-chip"
							onclick={() => appendTemplateVar(node, update, 'template', tv)}
						>
							{tv}
						</button>
					{/each}
				</div>

			{:else if node.kind === 'action_email'}
				<label class="bf-field">
					<span>Recipient Email(s)</span>
					<input
						type="text"
						placeholder="name@example.test"
						value={String(cfg.recipients ?? '')}
						oninput={(e) =>
							patchConfig(node, update, {
								recipients: (e.currentTarget as HTMLInputElement).value
							})
						}
					/>
				</label>

				{#if householdMembers.length > 0}
					<div class="bf-field">
						<span>Household Members</span>
						<div class="acct-checklist">
							{#each householdMembers as m (m.id)}
								{@const checked =
									Array.isArray(cfg.member_user_ids) &&
									(cfg.member_user_ids as string[]).includes(m.id)}
								<label class="acct-check-row">
									<input
										type="checkbox"
										{checked}
										onchange={() => toggleMemberInConfig(node, update, m.id)}
									/>
									<span class="acct-name">{m.name}</span>
									<span class="acct-type">{m.email}</span>
								</label>
							{/each}
						</div>
					</div>
				{/if}

				<label class="bf-field">
					<span>Subject Template</span>
					<input
						type="text"
						value={String(cfg.subject ?? '')}
						oninput={(e) =>
							patchConfig(node, update, {
								subject: (e.currentTarget as HTMLInputElement).value
							})
						}
					/>
				</label>
				<label class="bf-field">
					<span>Body Template</span>
					<textarea
						rows="3"
						value={String(cfg.body ?? '')}
						oninput={(e) =>
							patchConfig(node, update, {
								body: (e.currentTarget as HTMLTextAreaElement).value
							})
						}
					></textarea>
				</label>
				<div class="var-chips">
					{#each TEMPLATE_VARS as tv (tv)}
						<button
							type="button"
							class="var-chip"
							onclick={() => appendTemplateVar(node, update, 'body', tv)}
						>
							{tv}
						</button>
					{/each}
				</div>

			{:else if node.kind === 'action_categorize'}
				<label class="bf-field">
					<span>Target Category</span>
					<select
						value={cfg.category_id ? String(cfg.category_id) : ''}
						onchange={(e) => {
							const id = Number((e.currentTarget as HTMLSelectElement).value) || null;
							const found = categories.find((c) => c.id === id);
							patchConfig(
								node,
								update,
								{ category_id: id, category_name: found?.name ?? '' },
								found ? `Set → ${found.name}` : 'Select category…'
							);
						}}
					>
						<option value="">Choose category…</option>
						{#each categories as cat (cat.id)}
							<option value={String(cat.id)}>{cat.name} ({cat.group_name})</option>
						{/each}
					</select>
				</label>
				<label class="bf-check">
					<input
						type="checkbox"
						checked={cfg.only_if_uncategorized !== false}
						onchange={(e) =>
							patchConfig(node, update, {
								only_if_uncategorized: (e.currentTarget as HTMLInputElement).checked
							})
						}
					/>
					<span>Only apply if currently uncategorized</span>
				</label>

			{:else if node.kind === 'action_attach_budget'}
				<label class="bf-field">
					<span>Master Budget Item</span>
					<select
						value={cfg.budget_item_id ? String(cfg.budget_item_id) : ''}
						onchange={(e) => {
							const id = Number((e.currentTarget as HTMLSelectElement).value) || null;
							const found = budgetItems.find((b) => b.id === id);
							patchConfig(
								node,
								update,
								{ budget_item_id: id, budget_item_name: found?.name ?? '' },
								found ? `Attach → ${found.name}` : 'Select budget item…'
							);
						}}
					>
						<option value="">Choose budget item…</option>
						{#each budgetItems as item (item.id)}
							<option value={String(item.id)}>
								{item.name} ({fmtMoney(item.expected_amount)})
							</option>
						{/each}
					</select>
				</label>

			<!-- =============================================================
			     SURPLUS & CC PAYOFF BUILT-IN NODE INSPECTORS (TAB 1)
			     ============================================================= -->
			{:else if node.id === 'out_cushion'}
				<label class="bf-field">
					<span>Checking Buffer Reserve ($)</span>
					<input
						type="number"
						step="50"
						min="0"
						value={Number(cfg.cushion_amount ?? 0)}
						oninput={(e) =>
							patchConfig(node, update, {
								cushion_amount: Number((e.currentTarget as HTMLInputElement).value) || 0
							})
						}
					/>
				</label>

			{:else if node.id === 'cond_cc_check'}
				<div class="bf-row-2">
					<label class="bf-field">
						<span>CC Condition</span>
						<select
							value={String(cfg.op ?? '>')}
							onchange={(e) =>
								patchConfig(node, update, { op: (e.currentTarget as HTMLSelectElement).value })
							}
						>
							<option value=">">&gt; Greater than</option>
							<option value=">=">&gt;= At least</option>
							<option value="<">&lt; Less than</option>
							<option value="==">== Equal to</option>
						</select>
					</label>
					<label class="bf-field">
						<span>Balance Threshold ($)</span>
						<input
							type="number"
							step="50"
							min="0"
							value={Number(cfg.threshold ?? 0)}
							oninput={(e) =>
								patchConfig(node, update, {
									threshold: Number((e.currentTarget as HTMLInputElement).value) || 0
								})
							}
						/>
					</label>
				</div>

				<label class="bf-field">
					<span>Surplus Split to CC ({Number(cfg.split_pct ?? 100)}%)</span>
					<input
						type="range"
						min="0"
						max="100"
						step="5"
						value={Number(cfg.split_pct ?? 100)}
						oninput={(e) =>
							patchConfig(node, update, {
								split_pct: Number((e.currentTarget as HTMLInputElement).value)
							})
						}
					/>
				</label>

				<label class="bf-check">
					<input
						type="checkbox"
						checked={cfg.cap_at_balance !== false}
						onchange={(e) =>
							patchConfig(node, update, {
								cap_at_balance: (e.currentTarget as HTMLInputElement).checked
							})
						}
					/>
					<span>Cap CC payment at current CC balance</span>
				</label>

				<label class="bf-field">
					<span>Optional Max Payment Cap ($; 0 = unlimited)</span>
					<input
						type="number"
						step="100"
						min="0"
						value={Number(cfg.max_payment_cap ?? 0)}
						oninput={(e) =>
							patchConfig(node, update, {
								max_payment_cap: Number((e.currentTarget as HTMLInputElement).value) || 0
							})
						}
					/>
				</label>

			{:else if node.id === 'rule_settlement'}
				<label class="bf-field">
					<span>Auto-Clear Min Debit Threshold ($)</span>
					<input
						type="number"
						step="100"
						min="0"
						value={Number(cfg.debit_threshold ?? 1000)}
						oninput={(e) =>
							patchConfig(node, update, {
								debit_threshold: Number((e.currentTarget as HTMLInputElement).value) || 0
							})
						}
					/>
				</label>
				<label class="bf-field">
					<span>Primary Checking Account</span>
					<select
						value={cfg.account_id ? String(cfg.account_id) : ''}
						onchange={(e) => {
							const v = Number((e.currentTarget as HTMLSelectElement).value) || null;
							patchConfig(node, update, { account_id: v });
						}}
					>
						<option value="">Any Checking Account</option>
						{#each checkingAccounts as ca (ca.id)}
							<option value={String(ca.id)}>{ca.name}</option>
						{/each}
					</select>
				</label>

			{:else if node.id === 'rule_scaling'}
				<label class="bf-check">
					<input
						type="checkbox"
						checked={cfg.scale_five_weeks !== false}
						onchange={(e) =>
							patchConfig(node, update, {
								scale_five_weeks: (e.currentTarget as HTMLInputElement).checked
							})
						}
					/>
					<span>Auto-scale 5-week months</span>
				</label>
				<label class="bf-check">
					<input
						type="checkbox"
						checked={cfg.scale_five_weekends !== false}
						onchange={(e) =>
							patchConfig(node, update, {
								scale_five_weekends: (e.currentTarget as HTMLInputElement).checked
							})
						}
					/>
					<span>Auto-scale 5-weekend months</span>
				</label>

			{:else if node.id === 'rule_automatch'}
				<label class="bf-field">
					<span>Bill Auto-Match Date Tolerance (days)</span>
					<input
						type="number"
						min="0"
						max="14"
						value={Number(cfg.day_tolerance ?? 5)}
						oninput={(e) =>
							patchConfig(node, update, {
								day_tolerance: Number((e.currentTarget as HTMLInputElement).value) || 5
							})
						}
					/>
				</label>

			{:else if node.kind === 'split' || node.kind === 'output'}
				<label class="bf-field">
					<span>Allocation % of Remaining Surplus</span>
					<input
						type="number"
						min="0"
						max="100"
						step="1"
						value={Number(cfg.percent ?? 10)}
						oninput={(e) =>
							patchConfig(node, update, {
								percent: Number((e.currentTarget as HTMLInputElement).value) || 0
							})
						}
					/>
				</label>

			{:else if node.kind === 'reserve'}
				<label class="bf-field">
					<span>Fixed Reserve Amount ($)</span>
					<input
						type="number"
						min="0"
						step="25"
						value={Number(cfg.fixed_amount ?? 250)}
						oninput={(e) =>
							patchConfig(node, update, {
								fixed_amount: Number((e.currentTarget as HTMLInputElement).value) || 0
							})
						}
					/>
				</label>
			{/if}
		{/snippet}

		<FlowBuilder
			bind:tabs={flowTabs}
			bind:activeTabId={activeTabId}
			tabBarPosition="top"
			allowAddTab={true}
			nodeTypes={activeNodeTypes}
			bind:selectedNodeId={selectedNodeId}
			bind:selectedEdgeId={selectedEdgeId}
			height="640px"
			title={isSurplusTab ? 'Cashflow Rules' : 'Event Automation'}
			onCreateTab={() => {
				void createNewFlowTab();
			}}
			onRenameTab={handleRenameTab}
			onToggleTabEnabled={handleToggleTabEnabled}
			onDeleteTab={handleDeleteTab}
			onChange={handleGraphChange}
			onSave={handleSaveActiveFlow}
			onReset={isSurplusTab ? handleResetSurplusFlow : undefined}
			onTestRun={handleTestRun}
			{toolbarExtra}
			{renderNodeBody}
			{renderInspector}
		/>
	{/if}

	<!-- Dry-Run Test Results Preview Panel -->
	{#if testResult && testResult.kind === 'transaction_rule'}
		<div class="card test-results-card">
			<div class="panel-head">
				<div>
					<h3 style="margin: 0;">Dry-Run Test Preview (Zero Real SMS / Emails Sent)</h3>
					<p class="muted small" style="margin: 2px 0 0;">{testResult.summary}</p>
				</div>
				<button type="button" class="btn btn-xs" onclick={() => (testResult = null)}>Close</button>
			</div>

			{#if !testResult.matches || testResult.matches.length === 0}
				<p class="muted small" style="margin: 8px 0 0;">
					No transactions in the last {testResult.days ?? 30} days matched this flow's account &amp;
					condition rules.
				</p>
			{:else}
				<div class="match-list">
					{#each testResult.matches as m (m.transaction_id)}
						<div class="match-card">
							<div class="match-top">
								<strong>{m.merchant_name}</strong>
								<span class="num">{fmtMoney(Math.abs(m.amount))}</span>
							</div>
							<div class="muted small">
								{m.posted_date} · {m.account_name} · {m.category_name}
								{#if m.is_pending} · <em>Pending</em>{/if}
							</div>
							<div class="match-actions">
								{#each m.actions as act, idx (`${m.transaction_id}-${act.node_id}-${idx}`)}
									<div class="action-preview">
										<span class="act-badge">{act.title}</span>
										{#if act.kind === 'action_sms'}
											<span>
												To: <strong>{(act.recipients ?? []).join(', ') || '(household members)'}</strong> —
												“{act.body}”
											</span>
										{:else if act.kind === 'action_email'}
											<span>
												To: <strong>{(act.recipients ?? []).join(', ') || '(household members)'}</strong> —
												<strong>{act.subject}</strong>: {act.body}
											</span>
										{:else if act.kind === 'action_categorize'}
											<span>Set category → <strong>{act.category_name || 'Unset'}</strong></span>
										{:else if act.kind === 'action_attach_budget'}
											<span>Attach to budget item → <strong>{act.budget_item_name || 'Unset'}</strong></span>
										{/if}
									</div>
								{/each}
							</div>
						</div>
					{/each}
				</div>
			{/if}
		</div>
	{/if}

	<!-- Run History Drawer -->
	{#if runsDrawerOpen && activeTab}
		<div class="card runs-drawer">
			<div class="panel-head">
				<div>
					<h3 style="margin: 0;">Run History — {activeTab.name}</h3>
					<p class="muted small" style="margin: 2px 0 0;">
						Live executions are strictly deduplicated per (flow, transaction) and limited to
						transactions posted within the last 7 days.
					</p>
				</div>
				<div style="display: flex; gap: 6px;">
					<button type="button" class="btn btn-xs" onclick={() => loadFlowRuns(activeTab.id)}>
						Refresh
					</button>
					<button type="button" class="btn btn-xs" onclick={() => (runsDrawerOpen = false)}>
						Close
					</button>
				</div>
			</div>

			{#if runsLoading}
				<p class="muted small" style="margin: 8px 0 0;">Loading run history…</p>
			{:else if flowRuns.length === 0}
				<p class="muted small" style="margin: 8px 0 0;">
					No runs recorded yet. Click <strong>Test Run</strong> to dry-run against the last 30 days,
					or sync SimpleFIN/Plaid to trigger live automation.
				</p>
			{:else}
				<div class="table-wrap" style="margin-top: 8px;">
					<table>
						<thead>
							<tr>
								<th>When</th>
								<th>Status</th>
								<th>Transaction</th>
								<th>Summary</th>
							</tr>
						</thead>
						<tbody>
							{#each flowRuns as run (run.id)}
								<tr>
									<td class="small muted">{new Date(run.created_at).toLocaleString()}</td>
									<td>
										<span class="run-status status-{run.status}">{run.status}</span>
									</td>
									<td class="small">
										{#if run.merchant_name}
											<strong>{run.merchant_name}</strong>
											{#if run.amount !== null && run.amount !== undefined}
												({fmtMoney(Math.abs(run.amount))})
											{/if}
											<div class="muted">{run.account_name} · {run.posted_date}</div>
										{:else}
											<span class="muted">—</span>
										{/if}
									</td>
									<td class="small">{run.summary}</td>
								</tr>
							{/each}
						</tbody>
					</table>
				</div>
			{/if}
		</div>
	{/if}
</section>

<style>
	.flow-page {
		gap: 12px;
	}
	.flow-header-card {
		display: flex;
		flex-direction: column;
		gap: 10px;
	}
	.flow-header-row {
		display: flex;
		flex-wrap: wrap;
		justify-content: space-between;
		align-items: center;
		gap: 10px;
	}
	.flow-header-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
	}
	.comms-pill {
		font-size: 0.78rem;
		padding: 4px 10px;
		border-radius: 999px;
		border: 1px solid var(--border);
		background: var(--surface-2, var(--bg-subtle));
		color: var(--text-muted);
	}
	.dirty-badge {
		font-size: 0.75rem;
		font-weight: 600;
		padding: 3px 9px;
		border-radius: 999px;
		background: color-mix(in srgb, var(--warn) 18%, transparent);
		color: var(--warn);
	}
	.cashflow-kpi-strip {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px;
		padding-top: 8px;
		border-top: 1px solid var(--border);
	}
	.kpi-chip {
		display: flex;
		flex-direction: column;
		padding: 6px 10px;
		border-radius: 8px;
		background: var(--surface-2, var(--bg-subtle));
		border: 1px solid var(--border);
		min-width: 132px;
	}
	.kpi-label {
		font-size: 0.72rem;
		color: var(--text-muted);
	}
	.sim-bar {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
		gap: 8px;
		align-items: end;
		padding: 10px;
		border-radius: 8px;
		border: 1px dashed var(--accent);
		background: color-mix(in srgb, var(--accent) 6%, transparent);
	}
	.sim-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		font-size: 0.76rem;
	}

	/* Custom FlowBuilder Node Body */
	.bf-node-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		margin-bottom: 4px;
	}
	.bf-kind-tag {
		font-size: 0.68rem;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.04em;
		color: var(--node-accent, var(--accent));
	}
	.bf-val-pill {
		font-size: 0.72rem;
		font-weight: 700;
		padding: 1px 7px;
		border-radius: 999px;
		background: var(--surface-2, var(--bg-subtle));
		border: 1px solid var(--border);
		font-variant-numeric: tabular-nums;
	}
	.bf-val-pill.active {
		border-color: var(--ok);
		color: var(--ok);
	}
	.bf-node-title {
		font-weight: 700;
		font-size: 0.88rem;
		line-height: 1.25;
	}
	.bf-node-sub {
		font-size: 0.74rem;
		color: var(--text-muted);
		margin-top: 2px;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Custom Inspector Controls */
	.bf-insp-head {
		display: flex;
		justify-content: space-between;
		align-items: flex-start;
		gap: 8px;
		padding-bottom: 8px;
		border-bottom: 1px solid var(--border);
		margin-bottom: 10px;
	}
	.bf-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		margin-bottom: 10px;
		font-size: 0.78rem;
	}
	.bf-field > span {
		font-weight: 600;
		color: var(--text-muted);
	}
	.bf-row-2 {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 8px;
	}
	.bf-check {
		display: flex;
		align-items: center;
		gap: 7px;
		font-size: 0.82rem;
		margin-bottom: 10px;
		cursor: pointer;
	}
	.acct-checklist {
		max-height: 150px;
		overflow-y: auto;
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 6px;
		display: flex;
		flex-direction: column;
		gap: 4px;
		background: var(--surface);
	}
	.acct-check-row {
		display: flex;
		align-items: center;
		gap: 6px;
		font-size: 0.78rem;
		cursor: pointer;
	}
	.acct-name {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.acct-type {
		font-size: 0.7rem;
		color: var(--text-muted);
		text-transform: capitalize;
	}
	.var-chips {
		display: flex;
		flex-wrap: wrap;
		gap: 4px;
		margin-bottom: 10px;
	}
	.var-chip {
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
		font-size: 0.7rem;
		padding: 2px 6px;
		border-radius: 6px;
		border: 1px solid var(--border);
		background: var(--surface-2, var(--bg-subtle));
		cursor: pointer;
	}
	.var-chip:hover {
		border-color: var(--accent);
	}

	/* Dry-Run Preview & Run History */
	.panel-head {
		display: flex;
		justify-content: space-between;
		align-items: flex-start;
		gap: 10px;
	}
	.match-list {
		display: flex;
		flex-direction: column;
		gap: 8px;
		margin-top: 10px;
		max-height: 360px;
		overflow-y: auto;
	}
	.match-card {
		border: 1px solid var(--border);
		border-radius: 8px;
		padding: 10px;
		background: var(--surface-2, var(--bg-subtle));
	}
	.match-top {
		display: flex;
		justify-content: space-between;
		align-items: center;
		gap: 8px;
	}
	.match-actions {
		display: flex;
		flex-direction: column;
		gap: 4px;
		margin-top: 6px;
		padding-top: 6px;
		border-top: 1px dashed var(--border);
		font-size: 0.8rem;
	}
	.action-preview {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 6px;
	}
	.act-badge {
		font-size: 0.7rem;
		font-weight: 700;
		padding: 1px 6px;
		border-radius: 6px;
		background: color-mix(in srgb, var(--accent) 16%, transparent);
		color: var(--accent);
	}
	.run-status {
		font-size: 0.72rem;
		font-weight: 700;
		text-transform: uppercase;
		padding: 2px 7px;
		border-radius: 999px;
	}
	.status-executed {
		background: color-mix(in srgb, var(--ok) 18%, transparent);
		color: var(--ok);
	}
	.status-dry_run {
		background: color-mix(in srgb, var(--info, #0284c7) 18%, transparent);
		color: var(--info, #0284c7);
	}
	.status-error {
		background: color-mix(in srgb, var(--danger, #dc2626) 18%, transparent);
		color: var(--danger, #dc2626);
	}
	.status-skipped,
	.status-matched {
		background: var(--surface-2, var(--bg-subtle));
		color: var(--text-muted);
	}
</style>
