<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { AiChatComposer, type AiComposerModel } from '@mwap/ui';
	import { apiFetch, ApiError, fmtDateTime, fmtMoney } from '$lib/api';
	import SafeChatMarkdown from '$lib/components/SafeChatMarkdown.svelte';
	import { appState } from '$lib/state.svelte';

	// -------------------------------------------------------------------------
	// Types
	// -------------------------------------------------------------------------
	interface TaxMetric {
		label: string;
		value: string;
		tone?: string;
	}

	interface TaxHomeCard {
		id: string;
		title: string;
		kind: string;
		summary: string;
		metrics?: TaxMetric[];
		items?: string[];
		updated_at?: string;
	}

	interface TaxFormLine {
		line: string;
		label: string;
		amount: number;
		source: 'estimated' | 'verified' | string;
		doc_ref?: string;
		notes?: string;
	}

	interface TaxFormDTO {
		form_code: string;
		title: string;
		status: 'estimated' | 'verified' | string;
		lines: TaxFormLine[];
	}

	interface TaxYearStateDTO {
		id: number;
		tax_year_id: number;
		state_code: string;
		state_name: string;
		residency_type: 'full_year' | 'part_year' | 'non_resident';
		start_date?: string;
		end_date?: string;
		is_estimated_dates: boolean;
		target_refund: number;
		forms: TaxFormDTO[];
		verified: boolean;
		sort_order: number;
	}

	interface TaxDocumentDTO {
		id: number;
		tax_year_id: number;
		doc_type: string;
		title: string;
		issuer_name: string;
		account_id?: number | null;
		scope: 'federal' | 'state' | 'both' | string;
		state_code?: string;
		required: boolean;
		status: 'missing' | 'uploaded' | 'parsed' | 'verified' | string;
		file_name?: string;
		mime_type?: string;
		extracted_data?: Record<string, unknown>;
		notes?: string;
		updated_at?: string;
	}

	interface TaxAIMessage {
		id: number;
		role: 'user' | 'assistant' | string;
		content: string;
		actions_applied?: string[];
		created_at: string;
		isError?: boolean;
		retryPrompt?: string;
	}

	interface TaxVerificationStatus {
		federal_needs_attention: boolean;
		state_needs_attention: boolean;
		states_need_attention: Record<string, boolean>;
		missing_required_count: number;
		unverified_required_count: number;
		verified_required_count: number;
		total_required_count: number;
		readiness_pct: number;
	}

	interface TaxYearSummary {
		id: number;
		tax_year: number;
		status: 'planning' | 'preparing' | 'filed' | string;
		filed_at?: string;
		filing_status: string;
		dependents_count: number;
		target_federal_refund: number;
		target_state_refund: number;
		never_owe: boolean;
		federal_verified: boolean;
		verification: TaxVerificationStatus;
	}

	interface TaxYearRecord {
		id: number;
		tax_year: number;
		status: 'planning' | 'preparing' | 'filed';
		filed_at?: string | null;
		filing_status: 'mfj' | 'single' | 'mfs' | 'hoh' | string;
		dependents_count: number;
		target_federal_refund: number;
		target_state_refund: number;
		never_owe: boolean;
		about_narrative: string;
		home_cards: TaxHomeCard[];
		federal_forms: TaxFormDTO[];
		federal_verified: boolean;
		w4_recommendations?: Record<string, unknown>;
	}

	interface TaxWorkspaceResponse {
		year: TaxYearRecord;
		states: TaxYearStateDTO[];
		documents: TaxDocumentDTO[];
		messages: TaxAIMessage[];
		verification: TaxVerificationStatus;
		ai_enabled?: boolean;
		added_count?: number;
		uploaded_count?: number;
	}

	const US_STATES: Array<[string, string]> = [
		['AL', 'Alabama'], ['AK', 'Alaska'], ['AZ', 'Arizona'], ['AR', 'Arkansas'], ['CA', 'California'],
		['CO', 'Colorado'], ['CT', 'Connecticut'], ['DE', 'Delaware'], ['DC', 'District of Columbia'],
		['FL', 'Florida'], ['GA', 'Georgia'], ['HI', 'Hawaii'], ['ID', 'Idaho'], ['IL', 'Illinois'],
		['IN', 'Indiana'], ['IA', 'Iowa'], ['KS', 'Kansas'], ['KY', 'Kentucky'], ['LA', 'Louisiana'],
		['ME', 'Maine'], ['MD', 'Maryland'], ['MA', 'Massachusetts'], ['MI', 'Michigan'], ['MN', 'Minnesota'],
		['MS', 'Mississippi'], ['MO', 'Missouri'], ['MT', 'Montana'], ['NE', 'Nebraska'], ['NV', 'Nevada'],
		['NH', 'New Hampshire'], ['NJ', 'New Jersey'], ['NM', 'New Mexico'], ['NY', 'New York'],
		['NC', 'North Carolina'], ['ND', 'North Dakota'], ['OH', 'Ohio'], ['OK', 'Oklahoma'], ['OR', 'Oregon'],
		['PA', 'Pennsylvania'], ['RI', 'Rhode Island'], ['SC', 'South Carolina'], ['SD', 'South Dakota'],
		['TN', 'Tennessee'], ['TX', 'Texas'], ['UT', 'Utah'], ['VT', 'Vermont'], ['VA', 'Virginia'],
		['WA', 'Washington'], ['WV', 'West Virginia'], ['WI', 'Wisconsin'], ['WY', 'Wyoming']
	];

	const DOC_TYPE_LABELS: Record<string, string> = {
		w2: 'W-2',
		'1099_int': '1099-INT',
		'1099_div': '1099-DIV',
		'1099_b': '1099-B',
		'1099_nec': '1099-NEC',
		'1098': '1098',
		'5498': '5498',
		'529': '529 Plan',
		childcare: 'Childcare',
		prior_return: 'Prior Return',
		receipt: 'Receipt',
		other: 'Other'
	};

	const cpaModels: AiComposerModel[] = [
		{ id: 'agy-cpa', label: 'AI CPA', tier: 'Multi-Year' }
	];

	// -------------------------------------------------------------------------
	// State
	// -------------------------------------------------------------------------
	let years = $state<TaxYearSummary[]>([]);
	let activeYear = $state<number>(2026);
	let activeTab = $state<'home' | 'federal' | 'state' | 'about' | 'files'>('home');
	let activeStateCode = $state<string>('');
	let loadingYears = $state(true);
	let loadingYear = $state(false);
	let aiEnabled = $state(true);

	// Workspace data for selected year
	let yearData = $state<TaxYearRecord | null>(null);
	let states = $state<TaxYearStateDTO[]>([]);
	let documents = $state<TaxDocumentDTO[]>([]);
	let messages = $state<TaxAIMessage[]>([]);
	let verification = $state<TaxVerificationStatus>({
		federal_needs_attention: true,
		state_needs_attention: false,
		states_need_attention: {},
		missing_required_count: 0,
		unverified_required_count: 0,
		verified_required_count: 0,
		total_required_count: 0,
		readiness_pct: 0
	});

	// Add Year state
	let showAddYear = $state(false);
	let newYearInput = $state(2028);
	let creatingYear = $state(false);

	// AI CPA Chat
	let chatInput = $state('');
	let sendingChat = $state(false);

	// Federal edits
	let federalFormsDraft = $state<TaxFormDTO[]>([]);
	let savingFederal = $state(false);
	let newSchedCode = $state('');
	let newSchedTitle = $state('');

	// State edits & Add State
	let showAddState = $state(false);
	let addStateCode = $state('CO');
	let addStateResidency = $state<'full_year' | 'part_year' | 'non_resident'>('full_year');
	let addStateStart = $state('');
	let addStateEnd = $state('');
	let addStateEst = $state(true);
	let addStateTarget = $state(500);
	let savingState = $state(false);

	// About & Targets
	let aboutFilingStatus = $state<'mfj' | 'single' | 'mfs' | 'hoh'>('mfj');
	let aboutDependents = $state(0);
	let aboutTargetFed = $state(1000);
	let aboutTargetState = $state(500);
	let aboutNeverOwe = $state(true);
	let aboutNarrative = $state('');
	let savingAbout = $state(false);
	let cpaThreadEl = $state<HTMLDivElement | null>(null);

	function normalizeFilingStatus(raw: string | null | undefined): 'mfj' | 'single' | 'mfs' | 'hoh' {
		const s = (raw ?? '')
			.trim()
			.replace(/^["']|["']$/g, '')
			.toLowerCase()
			.replace(/[-\s]+/g, '_');
		if (s === 'mfj' || s === 'married_filing_jointly' || s === 'married_jointly' || s === 'joint') {
			return 'mfj';
		}
		if (s === 'single' || s === 's' || s === 'individual') {
			return 'single';
		}
		if (s === 'mfs' || s === 'married_filing_separately' || s === 'married_separately') {
			return 'mfs';
		}
		if (s === 'hoh' || s === 'head_of_household' || s === 'head_household') {
			return 'hoh';
		}
		return 'mfj';
	}

	async function scrollChatToBottom(smooth = false) {
		await tick();
		if (cpaThreadEl) {
			cpaThreadEl.scrollTo({
				top: cpaThreadEl.scrollHeight,
				behavior: smooth ? 'smooth' : 'auto'
			});
		}
	}

	// Files & Upload
	let scanningAccounts = $state(false);
	let uploadingFiles = $state(false);
	let dragOver = $state(false);
	let showAddDoc = $state(false);
	let newDocType = $state('w2');
	let newDocTitle = $state('');
	let newDocIssuer = $state('');
	let newDocScope = $state<'federal' | 'state' | 'both'>('both');
	let newDocState = $state('');
	let expandedDocId = $state<number | null>(null);
	let busyDocId = $state<number | null>(null);

	let activeState = $derived(
		states.find((s) => s.state_code === activeStateCode) ?? states[0] ?? null
	);

	// -------------------------------------------------------------------------
	// Data Loading & Hydration
	// -------------------------------------------------------------------------
	function hydrateWorkspace(res: TaxWorkspaceResponse) {
		yearData = res.year;
		states = Array.isArray(res.states) ? res.states : [];
		documents = Array.isArray(res.documents) ? res.documents : [];
		messages = Array.isArray(res.messages) ? res.messages : [];
		verification = res.verification;
		if (typeof res.ai_enabled === 'boolean') aiEnabled = res.ai_enabled;

		federalFormsDraft = structuredClone(res.year.federal_forms ?? []);
		aboutFilingStatus = normalizeFilingStatus(res.year.filing_status);
		aboutDependents = Number(res.year.dependents_count || 0);
		aboutTargetFed = Number(res.year.target_federal_refund ?? 1000);
		aboutTargetState = Number(res.year.target_state_refund ?? 500);
		aboutNeverOwe = res.year.never_owe !== false;
		aboutNarrative = res.year.about_narrative || '';

		if (states.length > 0 && !states.some((s) => s.state_code === activeStateCode)) {
			activeStateCode = states[0].state_code;
		} else if (states.length === 0) {
			activeStateCode = '';
		}
		void scrollChatToBottom(false);
	}

	async function loadYearsList(preserveSelection = false) {
		loadingYears = true;
		try {
			const res = await apiFetch<{
				years: TaxYearSummary[];
				default_year: number;
				ai_enabled?: boolean;
			}>('/api/taxes/years');
			years = Array.isArray(res.years) ? res.years : [];
			if (typeof res.ai_enabled === 'boolean') aiEnabled = res.ai_enabled;
			if (!preserveSelection || !years.some((y) => y.tax_year === activeYear)) {
				activeYear = res.default_year || years[0]?.tax_year || 2026;
			}
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : 'Failed to load tax years',
				'err'
			);
		} finally {
			loadingYears = false;
		}
	}

	async function loadYearWorkspace(yr: number) {
		loadingYear = true;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${yr}`);
			hydrateWorkspace(res);
		} catch (err) {
			appState.notify(
				err instanceof ApiError ? err.detail : `Failed to load tax year ${yr}`,
				'err'
			);
		} finally {
			loadingYear = false;
		}
	}

	async function selectYear(yr: number) {
		activeYear = yr;
		await loadYearWorkspace(yr);
	}

	async function createNewYear(e: SubmitEvent) {
		e.preventDefault();
		creatingYear = true;
		try {
			await apiFetch('/api/taxes/years', {
				method: 'POST',
				body: JSON.stringify({ tax_year: Number(newYearInput) })
			});
			const target = Number(newYearInput);
			showAddYear = false;
			appState.notify(`Created ${target} tax year`);
			await loadYearsList(true);
			await selectYear(target);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add tax year', 'err');
		} finally {
			creatingYear = false;
		}
	}

	async function toggleFiledStatus() {
		if (!yearData) return;
		const nextStatus = yearData.status === 'filed' ? 'preparing' : 'filed';
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}`, {
				method: 'PATCH',
				body: JSON.stringify({ status: nextStatus })
			});
			hydrateWorkspace(res);
			appState.notify(
				nextStatus === 'filed'
					? `Marked ${activeYear} as Filed`
					: `Reopened ${activeYear} as Preparing`
			);
			await loadYearsList(true);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update year status', 'err');
		}
	}

	// -------------------------------------------------------------------------
	// AI CPA Chat (Instant Optimistic Bubble + Thinking Indicator)
	// -------------------------------------------------------------------------
	async function sendCPAChat(payload: { text: string; attachments: File[]; model: string }) {
		const msg = payload.text.trim();
		if (!msg || sendingChat) return;

		// Instant 0ms UX: clear composer, append optimistic user bubble, show thinking indicator
		chatInput = '';
		sendingChat = true;
		const optimisticId = -Date.now();
		messages = [
			...messages.filter((m) => !m.isError),
			{
				id: optimisticId,
				role: 'user',
				content: msg,
				actions_applied: [],
				created_at: new Date().toISOString()
			}
		];
		await scrollChatToBottom(true);

		try {
			const res = await apiFetch<TaxWorkspaceResponse & { actions_applied?: string[] }>(
				`/api/taxes/${activeYear}/chat`,
				{
					method: 'POST',
					body: JSON.stringify({ message: msg })
				}
			);
			hydrateWorkspace(res);
			await scrollChatToBottom(true);
			await loadYearsList(true);
			if (res.actions_applied && res.actions_applied.length > 0) {
				appState.notify(`AI CPA applied ${res.actions_applied.length} update(s) to ${activeYear}`);
			}
		} catch (err) {
			const detail = err instanceof ApiError ? err.detail : 'AI CPA request failed';
			messages = [
				...messages,
				{
					id: optimisticId - 1,
					role: 'assistant',
					content: `Could not reach your ${activeYear} AI CPA (${detail}). Click **Retry** below or adjust your message.`,
					actions_applied: [],
					created_at: new Date().toISOString(),
					isError: true,
					retryPrompt: msg
				}
			];
			await scrollChatToBottom(true);
			appState.notify(detail, 'err');
		} finally {
			sendingChat = false;
		}
	}

	async function triggerQuickCPAPrompt(prompt: string) {
		activeTab = 'home';
		await sendCPAChat({ text: prompt, attachments: [], model: 'agy-cpa' });
	}

	async function removeHomeCard(cardId: string) {
		if (!yearData) return;
		const nextCards = (yearData.home_cards ?? []).filter((c) => c.id !== cardId);
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}`, {
				method: 'PATCH',
				body: JSON.stringify({ home_cards: nextCards })
			});
			hydrateWorkspace(res);
			appState.notify('Removed Home card');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove card', 'err');
		}
	}

	// -------------------------------------------------------------------------
	// Federal Actions
	// -------------------------------------------------------------------------
	function addFederalLine(formIdx: number) {
		federalFormsDraft[formIdx].lines = [
			...federalFormsDraft[formIdx].lines,
			{ line: '', label: 'New Line Item', amount: 0, source: 'estimated' }
		];
	}

	function addFederalSchedule(e: SubmitEvent) {
		e.preventDefault();
		const code = newSchedCode.trim();
		if (!code) return;
		federalFormsDraft = [
			...federalFormsDraft,
			{
				form_code: code,
				title: newSchedTitle.trim() || code,
				status: 'estimated',
				lines: [{ line: '1', label: 'Line 1', amount: 0, source: 'estimated' }]
			}
		];
		newSchedCode = '';
		newSchedTitle = '';
	}

	async function saveFederalForms(markVerified?: boolean) {
		if (!yearData) return;
		savingFederal = true;
		try {
			const body: Record<string, unknown> = { federal_forms: federalFormsDraft };
			if (typeof markVerified === 'boolean') {
				body.federal_verified = markVerified;
			}
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}`, {
				method: 'PATCH',
				body: JSON.stringify(body)
			});
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(
				markVerified === true
					? `Marked ${activeYear} Federal return as Verified`
					: 'Saved Federal form lines'
			);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save Federal forms', 'err');
		} finally {
			savingFederal = false;
		}
	}

	async function downloadExport(endpoint: string, fallbackFilename: string) {
		try {
			const resp = await fetch(endpoint, { method: 'GET', credentials: 'include' });
			if (!resp.ok) throw new Error(`Export failed (${resp.status})`);
			const blob = await resp.blob();
			const url = URL.createObjectURL(blob);
			const a = document.createElement('a');
			a.href = url;
			a.download = fallbackFilename;
			document.body.appendChild(a);
			a.click();
			a.remove();
			URL.revokeObjectURL(url);
			appState.notify(`Downloaded ${fallbackFilename}`);
		} catch (err) {
			appState.notify(err instanceof Error ? err.message : 'Export failed', 'err');
		}
	}

	// -------------------------------------------------------------------------
	// State Actions
	// -------------------------------------------------------------------------
	async function addStateReturn(e: SubmitEvent) {
		e.preventDefault();
		savingState = true;
		try {
			const code = addStateCode.toUpperCase();
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}/states`, {
				method: 'POST',
				body: JSON.stringify({
					state_code: code,
					residency_type: addStateResidency,
					start_date: addStateStart || '',
					end_date: addStateEnd || '',
					is_estimated_dates: addStateEst,
					target_refund: Number(addStateTarget) || 500
				})
			});
			hydrateWorkspace(res);
			activeStateCode = code;
			showAddState = false;
			await loadYearsList(true);
			appState.notify(`Added ${code} state return`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add state', 'err');
		} finally {
			savingState = false;
		}
	}

	async function saveActiveState(overrideVerified?: boolean) {
		if (!activeState) return;
		savingState = true;
		try {
			const st = activeState;
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/states/${encodeURIComponent(st.state_code)}`,
				{
					method: 'PUT',
					body: JSON.stringify({
						state_code: st.state_code,
						state_name: st.state_name,
						residency_type: st.residency_type,
						start_date: st.start_date || '',
						end_date: st.end_date || '',
						is_estimated_dates: st.is_estimated_dates,
						target_refund: Number(st.target_refund) || 0,
						forms: st.forms,
						verified: typeof overrideVerified === 'boolean' ? overrideVerified : st.verified,
						sort_order: st.sort_order
					})
				}
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Saved ${st.state_code} state return`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save state', 'err');
		} finally {
			savingState = false;
		}
	}

	async function deleteActiveState() {
		if (!activeState) return;
		const code = activeState.state_code;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/states/${encodeURIComponent(code)}`,
				{ method: 'DELETE' }
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Removed ${code} state return`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to remove state', 'err');
		}
	}

	// -------------------------------------------------------------------------
	// About & Targets Actions
	// -------------------------------------------------------------------------
	async function saveAboutSection(andAskCPA = false) {
		savingAbout = true;
		const normalizedFS = normalizeFilingStatus(aboutFilingStatus);
		aboutFilingStatus = normalizedFS;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}`, {
				method: 'PATCH',
				body: JSON.stringify({
					filing_status: normalizedFS,
					dependents_count: Math.max(0, Number(aboutDependents) || 0),
					target_federal_refund: Number(aboutTargetFed) || 0,
					target_state_refund: Number(aboutTargetState) || 0,
					never_owe: aboutNeverOwe,
					about_narrative: aboutNarrative
				})
			});
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Saved ${activeYear} About & tax targets`);
			if (andAskCPA) {
				await triggerQuickCPAPrompt(
					`I updated our ${activeYear} About narrative and refund targets (Filing ${normalizedFS.toUpperCase()}, ${aboutDependents} dependent(s), Federal target $${aboutTargetFed}, State target $${aboutTargetState}, Never Owe: ${aboutNeverOwe}). Please recalculate Federal Form 1040, update/add any required State returns mentioned in our narrative, update Home cards, and give W-4 recommendations.`
				);
			}
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to save About', 'err');
		} finally {
			savingAbout = false;
		}
	}

	// -------------------------------------------------------------------------
	// Files & Checklist Actions
	// -------------------------------------------------------------------------
	async function scanAccountsForDocs() {
		scanningAccounts = true;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/documents/scan-accounts`,
				{ method: 'POST', body: '{}' }
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			const added = res.added_count ?? 0;
			appState.notify(
				added > 0
					? `Added ${added} required tax document${added === 1 ? '' : 's'} from your household accounts`
					: 'All expected tax documents from your active accounts are already on the checklist'
			);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Account scan failed', 'err');
		} finally {
			scanningAccounts = false;
		}
	}

	async function uploadTaxFiles(filesList: FileList | File[]) {
		const arr = Array.from(filesList);
		if (arr.length === 0) return;
		uploadingFiles = true;
		try {
			const fd = new FormData();
			for (const f of arr) {
				fd.append('files', f);
			}
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}/documents`, {
				method: 'POST',
				body: fd
			});
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(
				`Uploaded & AI-parsed ${res.uploaded_count ?? arr.length} tax document${arr.length === 1 ? '' : 's'}`
			);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Document upload failed', 'err');
		} finally {
			uploadingFiles = false;
		}
	}

	async function uploadFileForChecklistDoc(docId: number, files: FileList | null) {
		const f = files?.[0];
		if (!f) return;
		busyDocId = docId;
		try {
			const fd = new FormData();
			fd.append('file', f);
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/documents/${docId}/upload`,
				{ method: 'POST', body: fd }
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Uploaded & parsed "${f.name}"`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Upload failed', 'err');
		} finally {
			busyDocId = null;
		}
	}

	async function addManualDoc(e: SubmitEvent) {
		e.preventDefault();
		if (!newDocTitle.trim()) return;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(`/api/taxes/${activeYear}/documents`, {
				method: 'POST',
				body: JSON.stringify({
					doc_type: newDocType,
					title: newDocTitle.trim(),
					issuer_name: newDocIssuer.trim(),
					scope: newDocScope,
					state_code: newDocScope === 'state' ? newDocState.toUpperCase() : '',
					required: true
				})
			});
			hydrateWorkspace(res);
			await loadYearsList(true);
			newDocTitle = '';
			newDocIssuer = '';
			showAddDoc = false;
			appState.notify('Added required document to checklist');
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to add document', 'err');
		}
	}

	async function setDocStatus(doc: TaxDocumentDTO, status: string) {
		busyDocId = doc.id;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/documents/${doc.id}`,
				{ method: 'PATCH', body: JSON.stringify({ status }) }
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Updated "${doc.title}" -> ${status}`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to update document', 'err');
		} finally {
			busyDocId = null;
		}
	}

	async function deleteDoc(doc: TaxDocumentDTO) {
		busyDocId = doc.id;
		try {
			const res = await apiFetch<TaxWorkspaceResponse>(
				`/api/taxes/${activeYear}/documents/${doc.id}`,
				{ method: 'DELETE' }
			);
			hydrateWorkspace(res);
			await loadYearsList(true);
			appState.notify(`Removed "${doc.title}"`);
		} catch (err) {
			appState.notify(err instanceof ApiError ? err.detail : 'Failed to delete document', 'err');
		} finally {
			busyDocId = null;
		}
	}

	function prettyJSON(v: unknown): string {
		try {
			return JSON.stringify(v ?? {}, null, 2);
		} catch {
			return '{}';
		}
	}

	onMount(async () => {
		await loadYearsList(false);
		await loadYearWorkspace(activeYear);
	});
</script>

<div class="stack taxes-page" class:home-locked={activeTab === 'home'}>
	<!-- Top Year Tabs Bar (Left = Newest/Next Year -> Right = Older/Filed Years) -->
	<section class="card card-compact year-bar-card">
		<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
			<div class="year-tabs" role="tablist" aria-label="Tax Years">
				{#each years as y (y.tax_year)}
					{@const isActive = y.tax_year === activeYear}
					{@const isFiled = y.status === 'filed'}
					<button
						type="button"
						role="tab"
						aria-selected={isActive}
						class="year-tab"
						class:active={isActive}
						class:filed={isFiled}
						onclick={() => selectYear(y.tax_year)}
					>
						<span class="year-tab-num">{y.tax_year}</span>
						<span
							class="badge"
							class:badge-green={isFiled}
							class:badge-sky={y.status === 'planning'}
							class:badge-amber={y.status === 'preparing'}
							style="font-size: 10px;"
						>
							{isFiled ? 'Filed' : y.status === 'planning' ? 'Next / Plan' : 'Preparing'}
						</span>
					</button>
				{/each}
				<button
					type="button"
					class="btn btn-ghost btn-xs"
					onclick={() => {
						const maxYr = years.reduce((m, y) => Math.max(m, y.tax_year), 2027);
						newYearInput = maxYr + 1;
						showAddYear = !showAddYear;
					}}
				>
					+ Add Year
				</button>
			</div>

			<div class="row" style="gap: 8px; flex-wrap: wrap;">
				{#if yearData}
					<button
						type="button"
						class={yearData.status === 'filed' ? 'btn btn-ghost btn-xs' : 'btn btn-xs'}
						onclick={toggleFiledStatus}
					>
						{yearData.status === 'filed' ? 'Reopen Year' : `Mark ${activeYear} Filed`}
					</button>
				{/if}
				<a class="btn btn-ghost btn-xs" href="/income-taxes">Income &amp; W-4 Estimator ↗</a>
			</div>
		</div>

		{#if showAddYear}
			<form class="row" style="gap: 8px; margin-top: 10px; flex-wrap: wrap;" onsubmit={createNewYear}>
				<input
					class="input"
					type="number"
					min="2000"
					max="2100"
					style="width: 110px;"
					bind:value={newYearInput}
					required
				/>
				<button type="submit" class="btn btn-primary btn-xs" disabled={creatingYear}>
					{creatingYear ? 'Creating…' : 'Create Tax Year'}
				</button>
				<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddYear = false)}>
					Cancel
				</button>
			</form>
		{/if}
	</section>

	<!-- 5 Sub-Tabs Navigation with Red Verification Alert / Green Verified Highlights -->
	<nav class="subtab-bar" role="tablist" aria-label="Tax Year Sections">
		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'home'}
			class="subtab-btn"
			class:active={activeTab === 'home'}
			onclick={() => (activeTab = 'home')}
		>
			Home
		</button>

		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'federal'}
			class="subtab-btn"
			class:active={activeTab === 'federal'}
			class:alert-red={verification.federal_needs_attention}
			class:verified-green={!verification.federal_needs_attention}
			onclick={() => (activeTab = 'federal')}
		>
			Federal
			<span class="ver-dot" class:red={verification.federal_needs_attention} class:green={!verification.federal_needs_attention}>
				{verification.federal_needs_attention ? 'Unverified' : 'Verified'}
			</span>
		</button>

		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'state'}
			class="subtab-btn"
			class:active={activeTab === 'state'}
			class:alert-red={verification.state_needs_attention}
			class:verified-green={states.length > 0 && !verification.state_needs_attention}
			onclick={() => (activeTab = 'state')}
		>
			State ({states.length})
			{#if states.length > 0}
				<span class="ver-dot" class:red={verification.state_needs_attention} class:green={!verification.state_needs_attention}>
					{verification.state_needs_attention ? 'Needs Review' : 'Verified'}
				</span>
			{/if}
		</button>

		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'about'}
			class="subtab-btn"
			class:active={activeTab === 'about'}
			onclick={() => (activeTab = 'about')}
		>
			About
		</button>

		<button
			type="button"
			role="tab"
			aria-selected={activeTab === 'files'}
			class="subtab-btn"
			class:active={activeTab === 'files'}
			class:alert-red={verification.missing_required_count > 0}
			onclick={() => (activeTab = 'files')}
		>
			Files
			{#if verification.total_required_count > 0}
				<span class="ver-dot" class:red={verification.missing_required_count > 0} class:green={verification.missing_required_count === 0}>
					{verification.verified_required_count}/{verification.total_required_count}
				</span>
			{/if}
		</button>
	</nav>

	{#if loadingYears || (loadingYear && !yearData)}
		<div class="card"><p class="muted" style="margin: 0;">Loading {activeYear} AI CPA workspace…</p></div>
	{:else if yearData}
		<!-- ================================================================= -->
		<!-- TAB 1: HOME (2-Column: AI-Configurable Cards + AI CPA Chat)       -->
		<!-- ================================================================= -->
		{#if activeTab === 'home'}
			<div class="taxes-home-grid">
				<!-- Left Column: Independently Scrollable AI-Configurable Cards -->
				<div class="stack taxes-home-cards-col" style="gap: 12px;">
					<!-- Always-Live Readiness Progress Card -->
					<section class="card stack" style="gap: 8px;">
						<div class="row-between">
							<div>
								<h3 class="card-title">{activeYear} Filing Readiness</h3>
								<p class="card-subtitle">
									Filing {yearData.filing_status.toUpperCase()} · {yearData.dependents_count} dependent{yearData.dependents_count === 1 ? '' : 's'}
									{#if yearData.never_owe} · Never-Owe Guard ON{/if}
								</p>
							</div>
							<span class={verification.federal_needs_attention || verification.state_needs_attention ? 'badge badge-red' : 'badge badge-green'}>
								{Math.round(verification.readiness_pct)}% Ready
							</span>
						</div>
						<div class="readiness-track">
							<div class="readiness-fill" style:width={`${Math.min(100, Math.max(4, verification.readiness_pct))}%`}></div>
						</div>
						<div class="row-between dim" style="font-size: 12px; flex-wrap: wrap; gap: 6px;">
							<span>
								Federal: <strong class={verification.federal_needs_attention ? 'neg' : 'pos'}>
									{verification.federal_needs_attention ? 'Needs Verification' : 'Verified'}
								</strong>
							</span>
							<span>
								States: <strong>{states.length}</strong>
							</span>
							<span>
								Required Docs: <strong>{verification.verified_required_count}/{verification.total_required_count}</strong>
								{#if verification.missing_required_count > 0}
									<span class="neg">({verification.missing_required_count} missing)</span>
								{/if}
							</span>
						</div>
					</section>

					<!-- AI-Configurable Cards -->
					{#each yearData.home_cards ?? [] as card (card.id)}
						<section class="card stack" style="gap: 10px;">
							<div class="row-between" style="align-items: flex-start; gap: 8px;">
								<div>
									<h3 class="card-title">{card.title}</h3>
									{#if card.summary}
										<p class="card-subtitle">{card.summary}</p>
									{/if}
								</div>
								<button
									type="button"
									class="btn btn-ghost btn-xs"
									title="Remove card"
									onclick={() => removeHomeCard(card.id)}
								>
									×
								</button>
							</div>

							{#if card.metrics && card.metrics.length > 0}
								<div class="card-metrics-grid">
									{#each card.metrics as m, idx (`${card.id}-${idx}`)}
										<div class="metric-tile">
											<span class="dim" style="font-size: 11.5px;">{m.label}</span>
											<strong
												class="num"
												class:pos={m.tone === 'pos'}
												class:neg={m.tone === 'neg'}
												style="font-size: 16px;"
											>
												{m.value}
											</strong>
										</div>
									{/each}
								</div>
							{/if}

							{#if card.items && card.items.length > 0}
								<ul class="card-bullets">
									{#each card.items as item, idx (`${card.id}-i-${idx}`)}
										<li>{item}</li>
									{/each}
								</ul>
							{/if}
						</section>
					{/each}
				</div>

				<!-- Right Column: Viewport-Locked Year-Scoped AI CPA Thread (<AiChatComposer />) -->
				<aside class="card cpa-chat-panel" aria-label="AI CPA Chat Thread">
					<div class="cpa-chat-head">
						<div class="row-between" style="gap: 8px;">
							<div>
								<h3 class="card-title">{activeYear} AI CPA Command Thread</h3>
								<p class="card-subtitle">
									Live access to Budget accounts, income, transactions, About narrative &amp; tax forms
								</p>
							</div>
							<span class={aiEnabled ? 'badge badge-green' : 'badge badge-amber'}>
								{aiEnabled ? 'AI Ready' : 'AI Unconfigured'}
							</span>
						</div>

						<div class="row" style="gap: 6px; flex-wrap: wrap;">
							<button
								type="button"
								class="chip"
								disabled={sendingChat}
								onclick={() =>
									triggerQuickCPAPrompt(
										`Analyze our ${activeYear} household income and recommend W-4 withholding adjustments to target a ~$${aboutTargetFed} Federal refund without owing.`
									)}
							>
								Optimize W-4
							</button>
							<button
								type="button"
								class="chip"
								disabled={sendingChat}
								onclick={() =>
									triggerQuickCPAPrompt(
										`Recalculate ${activeYear} Federal Form 1040 and any State returns from our live Budget accounts, income sources, and YTD transactions, and update the Home cards.`
									)}
							>
								Recalculate From Budget
							</button>
							<button
								type="button"
								class="chip"
								disabled={sendingChat}
								onclick={() =>
									triggerQuickCPAPrompt(
										`Identify the highest-impact ${activeYear} tax minimization opportunities (401k, HSA, 529, SALT, deductions, credits) and add a summary card to Home.`
									)}
							>
								Find Tax Savings
							</button>
						</div>
					</div>

					<div class="cpa-thread" bind:this={cpaThreadEl}>
						{#if messages.length === 0 && !sendingChat}
							<div class="empty-state" style="font-size: 12.5px;">
								Ask your {activeYear} AI CPA anything — e.g. calibrate W-4 withholding, model a
								mid-year state move, estimate Federal &amp; State lines from Budget data, or customize
								the Home cards on the left.
							</div>
						{:else}
							{#each messages as m (m.id)}
								<div
									class="cpa-bubble"
									class:user={m.role === 'user'}
									class:assistant={m.role !== 'user'}
									class:error-bubble={Boolean(m.isError)}
								>
									<div class="row-between" style="gap: 6px; margin-bottom: 4px;">
										<strong style="font-size: 11.5px;">
											{m.role === 'user' ? 'You' : `${activeYear} AI CPA`}
										</strong>
										<span class="dim" style="font-size: 10.5px;">{fmtDateTime(m.created_at)}</span>
									</div>
									{#if m.role === 'user'}
										<div class="cpa-msg-body">{m.content}</div>
									{:else}
										<SafeChatMarkdown content={m.content} />
									{/if}
									{#if m.actions_applied && m.actions_applied.length > 0}
										<div class="row" style="gap: 4px; flex-wrap: wrap; margin-top: 6px;">
											{#each m.actions_applied as act, idx (`${m.id}-a-${idx}`)}
												<span class="badge badge-green" style="font-size: 10.5px;">✓ {act}</span>
											{/each}
										</div>
									{/if}
									{#if m.isError && m.retryPrompt}
										<div style="margin-top: 6px;">
											<button
												type="button"
												class="btn btn-xs"
												disabled={sendingChat}
												onclick={() =>
													sendCPAChat({
														text: m.retryPrompt ?? '',
														attachments: [],
														model: 'agy-cpa'
													})}
											>
												Retry
											</button>
										</div>
									{/if}
								</div>
							{/each}
						{/if}

						{#if sendingChat}
							<div class="cpa-bubble assistant cpa-thinking-bubble" role="status" aria-live="polite">
								<div class="row-between" style="gap: 6px; margin-bottom: 4px;">
									<strong style="font-size: 11.5px;">{activeYear} AI CPA</strong>
									<span class="dim" style="font-size: 10.5px;">Thinking…</span>
								</div>
								<div class="cpa-thinking-row">
									<span class="thinking-dots" aria-hidden="true">
										<span></span><span></span><span></span>
									</span>
									<span>AI CPA is reviewing your budget &amp; tax forms…</span>
								</div>
							</div>
						{/if}
					</div>

					<div class="cpa-composer-wrap">
						<AiChatComposer
							bind:value={chatInput}
							placeholder={`Ask your ${activeYear} AI CPA to update forms, add states, tune W-4, or model scenarios…`}
							loading={sendingChat}
							models={cpaModels}
							allowAttachments={false}
							ariaLabel={`Ask ${activeYear} AI CPA`}
							onSend={sendCPAChat}
						/>
					</div>
				</aside>
			</div>

		<!-- ================================================================= -->
		<!-- TAB 2: FEDERAL (Form 1040 + Schedules + .TXF / Filing Packet)     -->
		<!-- ================================================================= -->
		{:else if activeTab === 'federal'}
			<section class="card stack" style="gap: 14px;">
				<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
					<div>
						<div class="row" style="gap: 8px; align-items: center;">
							<h3 class="card-title">{activeYear} Federal Tax Return (Form 1040 &amp; Schedules)</h3>
							<span class={verification.federal_needs_attention ? 'badge badge-red' : 'badge badge-green'}>
								{verification.federal_needs_attention ? 'Estimated / Needs Verification' : 'Verified'}
							</span>
						</div>
						<p class="card-subtitle">
							Edit lines inline or upload W-2/1099/1098 files in the Files tab to flip Estimated lines to Verified
						</p>
					</div>

					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-xs"
							onclick={() =>
								downloadExport(`/api/taxes/${activeYear}/export/txf`, `taxes-${activeYear}-turbotax.txf`)}
						>
							Export .TXF (TurboTax Desktop)
						</button>
						<button
							type="button"
							class="btn btn-xs"
							onclick={() =>
								downloadExport(
									`/api/taxes/${activeYear}/export/packet`,
									`taxes-${activeYear}-filing-packet.json`
								)}
						>
							Export Filing Packet (JSON)
						</button>
						<button type="button" class="btn btn-ghost btn-xs" onclick={() => window.print()}>
							Print Packet
						</button>
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={savingFederal}
							onclick={() => saveFederalForms()}
						>
							{savingFederal ? 'Saving…' : 'Save Lines'}
						</button>
						<button
							type="button"
							class={yearData.federal_verified ? 'btn btn-ghost btn-xs' : 'btn btn-xs'}
							disabled={savingFederal}
							onclick={() => saveFederalForms(!yearData?.federal_verified)}
						>
							{yearData.federal_verified ? 'Unmark Verified' : 'Mark Federal Verified'}
						</button>
					</div>
				</div>

				{#each federalFormsDraft as form, fi (form.form_code)}
					<div class="form-card stack" style="gap: 8px;">
						<div class="row-between">
							<div class="row" style="gap: 8px;">
								<span class="badge badge-sky">{form.form_code}</span>
								<strong>{form.title}</strong>
							</div>
							<button type="button" class="btn btn-ghost btn-xs" onclick={() => addFederalLine(fi)}>
								+ Add Line
							</button>
						</div>

						<div class="table-wrap">
							<table class="tax-form-table">
								<thead>
									<tr>
										<th style="width: 10%;">Line</th>
										<th style="width: 42%;">Description</th>
										<th style="width: 18%;" class="right">Amount ($)</th>
										<th style="width: 14%;">Source</th>
										<th style="width: 16%;">Notes / Doc</th>
									</tr>
								</thead>
								<tbody>
									{#each form.lines as ln, li (`${form.form_code}-${li}`)}
										<tr>
											<td>
												<input class="input tax-inline-input mono" bind:value={ln.line} />
											</td>
											<td>
												<input class="input tax-inline-input" bind:value={ln.label} />
											</td>
											<td class="right">
												<input
													class="input tax-inline-input num right"
													type="number"
													step="0.01"
													bind:value={ln.amount}
												/>
											</td>
											<td>
												<select
													class="input tax-inline-input"
													class:source-verified={ln.source === 'verified'}
													class:source-estimated={ln.source !== 'verified'}
													bind:value={ln.source}
												>
													<option value="estimated">Estimated</option>
													<option value="verified">Verified</option>
												</select>
											</td>
											<td>
												<input
													class="input tax-inline-input"
													placeholder={ln.doc_ref || 'Notes'}
													bind:value={ln.notes}
												/>
											</td>
										</tr>
									{/each}
								</tbody>
							</table>
						</div>
					</div>
				{/each}

				<form class="row" style="gap: 8px; flex-wrap: wrap;" onsubmit={addFederalSchedule}>
					<input
						class="input"
						style="width: 150px;"
						placeholder="Schedule code (e.g. Schedule D)"
						bind:value={newSchedCode}
					/>
					<input
						class="input"
						style="flex: 1 1 220px;"
						placeholder="Schedule title (e.g. Capital Gains and Losses)"
						bind:value={newSchedTitle}
					/>
					<button type="submit" class="btn btn-xs">+ Add Schedule</button>
				</form>
			</section>

		<!-- ================================================================= -->
		<!-- TAB 3: STATE (Dynamic Multi-State Sub-Tabs + Residency Splits)    -->
		<!-- ================================================================= -->
		{:else if activeTab === 'state'}
			<section class="card stack" style="gap: 14px;">
				<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
					<div>
						<h3 class="card-title">{activeYear} Multi-State Tax Returns</h3>
						<p class="card-subtitle">
							Track Full-Year, Part-Year (mid-year state move), or Non-Resident returns side-by-side
						</p>
					</div>
					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-xs"
							onclick={() => (showAddState = !showAddState)}
						>
							+ Add State
						</button>
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={sendingChat}
							onclick={() =>
								triggerQuickCPAPrompt(
									`Recalculate all ${activeYear} State returns (including any part-year residency dates & income splits from our About life events) and update each state's forms & schedules.`
								)}
						>
							Ask AI CPA to Recalculate States
						</button>
					</div>
				</div>

				{#if showAddState}
					<form class="state-add-box stack" style="gap: 10px;" onsubmit={addStateReturn}>
						<div class="form-grid">
							<label class="stack" style="gap: 4px; font-size: 12.5px;">
								<span class="muted">State</span>
								<select class="input" bind:value={addStateCode}>
									{#each US_STATES as [code, name] (code)}
										<option value={code}>{code} — {name}</option>
									{/each}
								</select>
							</label>
							<label class="stack" style="gap: 4px; font-size: 12.5px;">
								<span class="muted">Residency Type</span>
								<select class="input" bind:value={addStateResidency}>
									<option value="full_year">Full-Year Resident</option>
									<option value="part_year">Part-Year Resident</option>
									<option value="non_resident">Non-Resident</option>
								</select>
							</label>
							<label class="stack" style="gap: 4px; font-size: 12.5px;">
								<span class="muted">Start Date</span>
								<input class="input" type="date" bind:value={addStateStart} />
							</label>
							<label class="stack" style="gap: 4px; font-size: 12.5px;">
								<span class="muted">End Date</span>
								<input class="input" type="date" bind:value={addStateEnd} />
							</label>
							<label class="stack" style="gap: 4px; font-size: 12.5px;">
								<span class="muted">Target State Refund ($)</span>
								<input class="input num" type="number" step="1" bind:value={addStateTarget} />
							</label>
						</div>
						<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
							<label class="row" style="gap: 6px; font-size: 12.5px;">
								<input type="checkbox" bind:checked={addStateEst} />
								<span>Residency dates are estimated</span>
							</label>
							<div class="row" style="gap: 8px;">
								<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddState = false)}>
									Cancel
								</button>
								<button type="submit" class="btn btn-primary btn-xs" disabled={savingState}>
									{savingState ? 'Adding…' : 'Save State Return'}
								</button>
							</div>
						</div>
					</form>
				{/if}

				{#if states.length === 0}
					<div class="empty-state">
						No state returns added for {activeYear} yet. Click <strong>+ Add State</strong> or tell
						the AI CPA which state(s) you lived or moved between.
					</div>
				{:else}
					<!-- Dynamic State Sub-Tabs -->
					<div class="row" style="gap: 6px; flex-wrap: wrap;">
						{#each states as st (st.state_code)}
							{@const needsAttn = Boolean(verification.states_need_attention?.[st.state_code])}
							<button
								type="button"
								class="subtab-btn"
								class:active={activeState?.state_code === st.state_code}
								class:alert-red={needsAttn}
								class:verified-green={!needsAttn}
								onclick={() => (activeStateCode = st.state_code)}
							>
								{st.state_code} · {st.state_name}
								<span class="ver-dot" class:red={needsAttn} class:green={!needsAttn}>
									{needsAttn ? 'Estimated' : 'Verified'}
								</span>
							</button>
						{/each}
					</div>

					{#if activeState}
						<div class="form-card stack" style="gap: 12px;">
							<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
								<div class="row" style="gap: 8px; flex-wrap: wrap;">
									<strong style="font-size: 16px;">
										{activeState.state_name} ({activeState.state_code})
									</strong>
									<span class="badge badge-sky">
										{activeState.residency_type.replace('_', ' ')}
									</span>
									{#if activeState.is_estimated_dates}
										<span class="badge badge-amber">Estimated Dates</span>
									{/if}
								</div>
								<div class="row" style="gap: 8px; flex-wrap: wrap;">
									<button
										type="button"
										class="btn btn-primary btn-xs"
										disabled={savingState}
										onclick={() => saveActiveState()}
									>
										{savingState ? 'Saving…' : 'Save State'}
									</button>
									<button
										type="button"
										class={activeState.verified ? 'btn btn-ghost btn-xs' : 'btn btn-xs'}
										disabled={savingState}
										onclick={() => saveActiveState(!activeState?.verified)}
									>
										{activeState.verified ? 'Unmark Verified' : 'Mark State Verified'}
									</button>
									<button type="button" class="btn btn-ghost btn-xs" onclick={deleteActiveState}>
										Remove
									</button>
								</div>
							</div>

							<div class="form-grid">
								<label class="stack" style="gap: 4px; font-size: 12px;">
									<span class="muted">Residency Type</span>
									<select class="input" bind:value={activeState.residency_type}>
										<option value="full_year">Full-Year Resident</option>
										<option value="part_year">Part-Year Resident</option>
										<option value="non_resident">Non-Resident</option>
									</select>
								</label>
								<label class="stack" style="gap: 4px; font-size: 12px;">
									<span class="muted">Start Date</span>
									<input class="input" type="date" bind:value={activeState.start_date} />
								</label>
								<label class="stack" style="gap: 4px; font-size: 12px;">
									<span class="muted">End Date</span>
									<input class="input" type="date" bind:value={activeState.end_date} />
								</label>
								<label class="stack" style="gap: 4px; font-size: 12px;">
									<span class="muted">Target Refund ($)</span>
									<input class="input num" type="number" step="1" bind:value={activeState.target_refund} />
								</label>
							</div>

							{#each activeState.forms as sf (sf.form_code)}
								<div class="stack" style="gap: 6px;">
									<strong style="font-size: 13.5px;">{sf.title}</strong>
									<div class="table-wrap">
										<table class="tax-form-table">
											<thead>
												<tr>
													<th style="width: 10%;">Line</th>
													<th style="width: 46%;">Description</th>
													<th style="width: 18%;" class="right">Amount ($)</th>
													<th style="width: 14%;">Source</th>
													<th style="width: 12%;">Notes</th>
												</tr>
											</thead>
											<tbody>
												{#each sf.lines as ln, li (`${sf.form_code}-${li}`)}
													<tr>
														<td><input class="input tax-inline-input mono" bind:value={ln.line} /></td>
														<td><input class="input tax-inline-input" bind:value={ln.label} /></td>
														<td>
															<input
																class="input tax-inline-input num right"
																type="number"
																step="0.01"
																bind:value={ln.amount}
															/>
														</td>
														<td>
															<select class="input tax-inline-input" bind:value={ln.source}>
																<option value="estimated">Estimated</option>
																<option value="verified">Verified</option>
															</select>
														</td>
														<td><input class="input tax-inline-input" bind:value={ln.notes} /></td>
													</tr>
												{/each}
											</tbody>
										</table>
									</div>
								</div>
							{/each}
						</div>
					{/if}
				{/if}
			</section>

		<!-- ================================================================= -->
		<!-- TAB 4: ABOUT (Filing Status, Refund Targets, Never-Owe & Story)   -->
		<!-- ================================================================= -->
		{:else if activeTab === 'about'}
			<section class="card stack" style="gap: 16px;">
				<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
					<div>
						<h3 class="card-title">About Our {activeYear} Tax Year</h3>
						<p class="card-subtitle">
							Configure filing status, dependents, refund targets, Never-Owe guard, and natural narrative context for your {activeYear} AI CPA
						</p>
					</div>
					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-xs"
							disabled={savingAbout}
							onclick={() => saveAboutSection(false)}
						>
							{savingAbout ? 'Saving…' : 'Save About & Targets'}
						</button>
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={savingAbout || sendingChat}
							onclick={() => saveAboutSection(true)}
						>
							Sync &amp; Recalculate with AI CPA
						</button>
					</div>
				</div>

				<div class="form-grid">
					<label class="stack" style="gap: 4px; font-size: 12.5px;">
						<span class="muted">Filing Status</span>
						<select class="input" bind:value={aboutFilingStatus}>
							<option value="mfj">Married Filing Jointly (MFJ)</option>
							<option value="single">Single</option>
							<option value="mfs">Married Filing Separately (MFS)</option>
							<option value="hoh">Head of Household (HOH)</option>
						</select>
					</label>
					<label class="stack" style="gap: 4px; font-size: 12.5px;">
						<span class="muted">Dependents Count</span>
						<input class="input num" type="number" min="0" bind:value={aboutDependents} />
					</label>
					<label class="stack" style="gap: 4px; font-size: 12.5px;">
						<span class="muted">Target Federal Refund ($)</span>
						<input class="input num" type="number" step="50" bind:value={aboutTargetFed} />
					</label>
					<label class="stack" style="gap: 4px; font-size: 12.5px;">
						<span class="muted">Target State Refund ($)</span>
						<input class="input num" type="number" step="50" bind:value={aboutTargetState} />
					</label>
				</div>

				<label class="row" style="gap: 8px; font-size: 13px; cursor: pointer;">
					<input type="checkbox" bind:checked={aboutNeverOwe} />
					<strong>Never-Owe Guard</strong>
					<span class="dim">(Bias W-4 withholding recommendations so you never owe at filing)</span>
				</label>

				<label class="stack" style="gap: 6px; font-size: 13px;">
					<span style="font-weight: 600;">About Our Year</span>
					<span class="dim" style="font-size: 12px;">
						Write naturally in plain English — this narrative is passed directly to your {activeYear} AI CPA alongside your live Budget accounts, income, and tax forms.
					</span>
					<textarea
						class="input about-year-textarea"
						rows="10"
						placeholder="Tell your AI CPA about this tax year in plain English — expected bonuses or stock vests, a planned or actual move between states (and approximate dates), job changes, home purchase/sale, childcare, 529/HSA/401k plans, charitable giving, or special goals…"
						bind:value={aboutNarrative}
					></textarea>
				</label>
			</section>

		<!-- ================================================================= -->
		<!-- TAB 5: FILES (Checklist + Account Scan + Multi-File AI Parsing)   -->
		<!-- ================================================================= -->
		{:else}
			<section class="card stack" style="gap: 14px;">
				<div class="row-between" style="flex-wrap: wrap; gap: 10px;">
					<div>
						<h3 class="card-title">{activeYear} Tax Documents &amp; AI Parser</h3>
						<p class="card-subtitle">
							Upload W-2s, 1099s, 1098s, 5498s, or prior returns — AI extracts exact box values and flips lines to Verified
						</p>
					</div>
					<div class="row" style="gap: 8px; flex-wrap: wrap;">
						<button
							type="button"
							class="btn btn-primary btn-xs"
							disabled={scanningAccounts}
							onclick={scanAccountsForDocs}
						>
							{scanningAccounts ? 'Scanning…' : 'Scan Accounts for Required Tax Docs'}
						</button>
						<button type="button" class="btn btn-xs" onclick={() => (showAddDoc = !showAddDoc)}>
							+ Add Required Doc
						</button>
					</div>
				</div>

				<!-- Drag-and-Drop Multi-File Upload Zone -->
				<label
					class="tax-dropzone"
					class:dragging={dragOver}
					ondragover={(e) => {
						e.preventDefault();
						dragOver = true;
					}}
					ondragleave={() => (dragOver = false)}
					ondrop={(e) => {
						e.preventDefault();
						dragOver = false;
						if (e.dataTransfer?.files) void uploadTaxFiles(e.dataTransfer.files);
					}}
				>
					<input
						type="file"
						multiple
						accept=".pdf,.png,.jpg,.jpeg,.csv"
						style="display: none;"
						onchange={(e) => {
							const files = (e.currentTarget as HTMLInputElement).files;
							if (files) void uploadTaxFiles(files);
							(e.currentTarget as HTMLInputElement).value = '';
						}}
					/>
					<strong>
						{uploadingFiles
							? 'Uploading & parsing with AI CPA…'
							: 'Drop W-2 / 1099 / 1098 PDFs, images, or CSVs here — or click to browse'}
					</strong>
					<span class="dim" style="font-size: 12px;">
						Supports multi-file upload (PDF, PNG, JPG, CSV up to 25 MB). Automatically parses box values via pkg/ai.
					</span>
				</label>

				{#if showAddDoc}
					<form class="state-add-box stack" style="gap: 10px;" onsubmit={addManualDoc}>
						<div class="form-grid">
							<label class="stack" style="gap: 4px; font-size: 12px;">
								<span class="muted">Document Type</span>
								<select class="input" bind:value={newDocType}>
									{#each Object.entries(DOC_TYPE_LABELS) as [k, lbl] (k)}
										<option value={k}>{lbl}</option>
									{/each}
								</select>
							</label>
							<label class="stack" style="gap: 4px; font-size: 12px;">
								<span class="muted">Title</span>
								<input class="input" placeholder="e.g. Form W-2 — Employer" bind:value={newDocTitle} required />
							</label>
							<label class="stack" style="gap: 4px; font-size: 12px;">
								<span class="muted">Issuer</span>
								<input class="input" placeholder="Employer / Bank" bind:value={newDocIssuer} />
							</label>
							<label class="stack" style="gap: 4px; font-size: 12px;">
								<span class="muted">Scope</span>
								<select class="input" bind:value={newDocScope}>
									<option value="both">Federal &amp; State</option>
									<option value="federal">Federal Only</option>
									<option value="state">State Only</option>
								</select>
							</label>
						</div>
						<div class="row" style="gap: 8px; justify-content: flex-end;">
							<button type="button" class="btn btn-ghost btn-xs" onclick={() => (showAddDoc = false)}>
								Cancel
							</button>
							<button type="submit" class="btn btn-primary btn-xs">Add to Checklist</button>
						</div>
					</form>
				{/if}

				{#if documents.length === 0}
					<div class="empty-state">
						No documents on your {activeYear} checklist yet. Click
						<strong>Scan Accounts for Required Tax Docs</strong> or drop a tax PDF above.
					</div>
				{:else}
					<div class="stack" style="gap: 8px;">
						{#each documents as doc (doc.id)}
							<div class="doc-row stack" style="gap: 6px;">
								<div class="row-between" style="flex-wrap: wrap; gap: 8px;">
									<div class="row" style="gap: 6px; flex-wrap: wrap; align-items: center;">
										<span class="badge badge-sky">{DOC_TYPE_LABELS[doc.doc_type] ?? doc.doc_type}</span>
										<strong>{doc.title}</strong>
										<span
											class="badge"
											class:badge-red={doc.status === 'missing'}
											class:badge-sky={doc.status === 'uploaded'}
											class:badge-violet={doc.status === 'parsed'}
											class:badge-green={doc.status === 'verified'}
										>
											{doc.status}
										</span>
										<span class="badge">{doc.scope}</span>
										{#if doc.file_name}
											<span class="dim mono" style="font-size: 11.5px;">{doc.file_name}</span>
										{/if}
									</div>

									<div class="row" style="gap: 6px; flex-wrap: wrap;">
										<label class="btn btn-xs" style="cursor: pointer;">
											{busyDocId === doc.id ? 'Uploading…' : doc.file_name ? 'Replace File' : 'Upload File'}
											<input
												type="file"
												accept=".pdf,.png,.jpg,.jpeg,.csv"
												style="display: none;"
												onchange={(e) => {
													void uploadFileForChecklistDoc(doc.id, (e.currentTarget as HTMLInputElement).files);
													(e.currentTarget as HTMLInputElement).value = '';
												}}
											/>
										</label>
										{#if doc.status !== 'verified'}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												disabled={busyDocId === doc.id}
												onclick={() => setDocStatus(doc, 'verified')}
											>
												Mark Verified
											</button>
										{/if}
										{#if doc.extracted_data && Object.keys(doc.extracted_data).length > 0}
											<button
												type="button"
												class="btn btn-ghost btn-xs"
												onclick={() => (expandedDocId = expandedDocId === doc.id ? null : doc.id)}
											>
												{expandedDocId === doc.id ? 'Hide Data' : 'Extracted Data'}
											</button>
										{/if}
										<button
											type="button"
											class="btn btn-ghost btn-xs"
											disabled={busyDocId === doc.id}
											onclick={() => deleteDoc(doc)}
										>
											Delete
										</button>
									</div>
								</div>

								{#if doc.notes}
									<span class="dim" style="font-size: 12px;">{doc.notes}</span>
								{/if}

								{#if expandedDocId === doc.id && doc.extracted_data}
									<pre class="extracted-pre">{prettyJSON(doc.extracted_data)}</pre>
								{/if}
							</div>
						{/each}
					</div>
				{/if}
			</section>
		{/if}
	{/if}
</div>

<style>
	.year-tabs {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: wrap;
	}
	.year-tab {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 6px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: transparent;
		color: var(--text);
		font-weight: 700;
		cursor: pointer;
		transition: opacity 0.16s ease, filter 0.16s ease, border-color 0.16s ease;
	}
	.year-tab.active {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}
	.year-tab.filed:not(.active) {
		opacity: 0.56;
		filter: blur(0.45px);
	}
	.year-tab.filed:hover {
		opacity: 0.92;
		filter: none;
	}
	.year-tab-num {
		font-size: 15px;
		font-variant-numeric: tabular-nums;
	}

	.subtab-bar {
		display: flex;
		gap: 6px;
		flex-wrap: wrap;
	}
	.subtab-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 7px 13px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--surface);
		color: var(--text);
		font-size: 13px;
		font-weight: 600;
		cursor: pointer;
	}
	.subtab-btn.active {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
		color: var(--emerald-bright);
	}
	.subtab-btn.alert-red {
		border-color: rgba(239, 68, 68, 0.55);
	}
	.subtab-btn.verified-green:not(.active) {
		border-color: rgba(16, 185, 129, 0.45);
	}
	.ver-dot {
		font-size: 10.5px;
		padding: 1px 6px;
		border-radius: 999px;
		font-weight: 600;
	}
	.ver-dot.red {
		background: rgba(239, 68, 68, 0.15);
		color: #ef4444;
	}
	.ver-dot.green {
		background: rgba(16, 185, 129, 0.16);
		color: #10b981;
	}

	.taxes-page {
		gap: 14px;
	}
	.taxes-page.home-locked {
		height: calc(100dvh - var(--topbar-h, 62px) - 64px);
		overflow: hidden;
		display: flex;
		flex-direction: column;
	}
	.taxes-page.home-locked .year-bar-card,
	.taxes-page.home-locked .subtab-bar {
		flex-shrink: 0;
	}

	.taxes-home-grid {
		display: grid;
		grid-template-columns: minmax(0, 1.05fr) minmax(0, 1fr);
		gap: 16px;
		align-items: stretch;
		flex: 1;
		min-height: 0;
		overflow: hidden;
	}
	.taxes-home-cards-col {
		min-height: 0;
		overflow-y: auto;
		padding-right: 4px;
	}
	@media (max-width: 980px) {
		.taxes-page.home-locked {
			height: auto;
			overflow: visible;
		}
		.taxes-home-grid {
			grid-template-columns: 1fr;
			overflow: visible;
		}
		.taxes-home-cards-col {
			overflow-y: visible;
			padding-right: 0;
		}
	}

	.readiness-track {
		height: 8px;
		border-radius: 999px;
		background: var(--surface-2);
		overflow: hidden;
	}
	.readiness-fill {
		height: 100%;
		border-radius: 999px;
		background: var(--emerald-bright, #10b981);
		transition: width 0.25s ease;
	}
	.card-metrics-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(120px, 1fr));
		gap: 8px;
	}
	.metric-tile {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 8px 10px;
		border-radius: 8px;
		border: 1px solid var(--border);
	}
	.card-bullets {
		margin: 0;
		padding-left: 18px;
		display: flex;
		flex-direction: column;
		gap: 4px;
		font-size: 13px;
	}

	.cpa-chat-panel {
		display: flex;
		flex-direction: column;
		gap: 10px;
		min-height: 0;
		height: 100%;
		overflow: hidden;
	}
	.cpa-chat-head {
		display: flex;
		flex-direction: column;
		gap: 8px;
		flex-shrink: 0;
	}
	.cpa-composer-wrap {
		flex-shrink: 0;
	}
	.cpa-thread {
		display: flex;
		flex-direction: column;
		gap: 10px;
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		padding-right: 4px;
	}
	@media (max-width: 980px) {
		.cpa-chat-panel {
			height: auto;
			overflow: visible;
		}
		.cpa-thread {
			max-height: 460px;
		}
	}
	.cpa-bubble {
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		font-size: 13px;
		line-height: 1.45;
	}
	.cpa-bubble.user {
		background: var(--emerald-bg);
		border-color: var(--emerald-border);
	}
	.cpa-bubble.assistant {
		background: var(--surface-2);
	}
	.cpa-bubble.error-bubble {
		border-color: rgba(239, 68, 68, 0.5);
		background: rgba(239, 68, 68, 0.08);
	}
	.cpa-msg-body {
		white-space: pre-wrap;
		word-break: break-word;
	}
	.cpa-thinking-row {
		display: flex;
		align-items: center;
		gap: 8px;
		font-size: 12.5px;
		color: var(--text-muted);
	}
	.thinking-dots {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}
	.thinking-dots span {
		width: 6px;
		height: 6px;
		border-radius: 50%;
		background: var(--emerald-bright, #10b981);
		animation: cpaPulse 1.2s ease-in-out infinite;
	}
	.thinking-dots span:nth-child(2) {
		animation-delay: 0.2s;
	}
	.thinking-dots span:nth-child(3) {
		animation-delay: 0.4s;
	}
	@keyframes cpaPulse {
		0%,
		80%,
		100% {
			opacity: 0.25;
			transform: scale(0.85);
		}
		40% {
			opacity: 1;
			transform: scale(1.1);
		}
	}
	.about-year-textarea {
		min-height: 210px;
		line-height: 1.55;
		resize: vertical;
	}

	.form-card,
	.state-add-box,
	.doc-row {
		padding: 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
	}
	.form-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(185px, 1fr));
		gap: 10px;
	}
	.tax-form-table {
		width: 100%;
		border-collapse: collapse;
		font-size: 12.5px;
	}
	.tax-form-table th,
	.tax-form-table td {
		padding: 5px 6px;
		border-bottom: 1px solid var(--border);
	}
	.tax-inline-input {
		width: 100%;
		font-size: 12.5px;
		padding: 4px 7px;
	}
	.source-verified {
		border-color: rgba(16, 185, 129, 0.55);
	}
	.source-estimated {
		border-color: rgba(239, 68, 68, 0.45);
	}

	.tax-dropzone {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: center;
		gap: 4px;
		padding: 22px 16px;
		border-radius: 12px;
		border: 2px dashed var(--border-strong, var(--border));
		text-align: center;
		cursor: pointer;
		transition: border-color 0.15s ease, background 0.15s ease;
	}
	.tax-dropzone.dragging,
	.tax-dropzone:hover {
		border-color: var(--emerald-border);
		background: var(--emerald-bg);
	}
	.extracted-pre {
		margin: 4px 0 0;
		padding: 8px 10px;
		border-radius: 8px;
		background: var(--surface-2);
		border: 1px solid var(--border);
		font-family: var(--font-mono, monospace);
		font-size: 11px;
		max-height: 200px;
		overflow: auto;
		white-space: pre-wrap;
	}
</style>
