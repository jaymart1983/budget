<script lang="ts">
	import { fmtMoney } from '$lib/api';

	const WEEKDAYS = [
		{ idx: 0, short: 'Sun', plural: 'Sundays' },
		{ idx: 1, short: 'Mon', plural: 'Mondays' },
		{ idx: 2, short: 'Tue', plural: 'Tuesdays' },
		{ idx: 3, short: 'Wed', plural: 'Wednesdays' },
		{ idx: 4, short: 'Thu', plural: 'Thursdays' },
		{ idx: 5, short: 'Fri', plural: 'Fridays' },
		{ idx: 6, short: 'Sat', plural: 'Saturdays' }
	];

	export type AmountType = 'fixed' | 'variable';
	export type BudgetCadence = 'weekly' | 'biweekly' | 'monthly' | 'quarterly' | 'semi_annual' | 'annual';
	export type ScheduleMode = 'day_of_month' | 'weekdays' | 'nth_weekday';

	interface Props {
		idPrefix: string;
		monthIso: string;
		amountType: AmountType;
		cadence: BudgetCadence;
		expectedAmount: number;
		perOccurrenceAmount: number;
		dueDay: string;
		scheduleMode: ScheduleMode;
		scheduleWeekdays: number[];
		scheduleNth: number;
		scaleFiveWeekends: boolean;
		matchPattern: string;
		matchMinAmount: string;
		matchMaxAmount: string;
		matchDayTolerance: number;
	}

	let {
		idPrefix,
		monthIso,
		amountType = $bindable(),
		cadence = $bindable(),
		expectedAmount = $bindable(),
		perOccurrenceAmount = $bindable(),
		dueDay = $bindable(),
		scheduleMode = $bindable(),
		scheduleWeekdays = $bindable(),
		scheduleNth = $bindable(),
		scaleFiveWeekends = $bindable(),
		matchPattern = $bindable(),
		matchMinAmount = $bindable(),
		matchMaxAmount = $bindable(),
		matchDayTolerance = $bindable()
	}: Props = $props();

	let isSubMonthly = $derived(cadence === 'weekly' || cadence === 'biweekly');

	function toggleWeekday(dayIdx: number) {
		if (scheduleWeekdays.includes(dayIdx)) {
			scheduleWeekdays = scheduleWeekdays.filter((d) => d !== dayIdx);
		} else {
			scheduleWeekdays = [...scheduleWeekdays, dayIdx].sort((a, b) => a - b);
		}
	}

	function handleCadenceChange(next: BudgetCadence) {
		cadence = next;
		if (next === 'weekly' || next === 'biweekly') {
			scheduleMode = 'weekdays';
			if (scheduleWeekdays.length === 0) {
				scheduleWeekdays = [5]; // default Friday
			}
			if (perOccurrenceAmount <= 0 && expectedAmount > 0) {
				perOccurrenceAmount = expectedAmount;
			}
		} else if (scheduleMode === 'weekdays') {
			scheduleMode = 'day_of_month';
		}
	}

	function countWeekdaysInIsoMonth(iso: string, days: number[]): number {
		const [yStr, mStr] = (iso || '2027-01').split('-');
		const y = Number(yStr) || new Date().getFullYear();
		const m = (Number(mStr) || new Date().getMonth() + 1) - 1;
		const dim = new Date(Date.UTC(y, m + 1, 0)).getUTCDate();
		const set = new Set(days);
		let c = 0;
		for (let d = 1; d <= dim; d++) {
			if (set.has(new Date(Date.UTC(y, m, d)).getUTCDay())) c++;
		}
		return c;
	}

	let livePreviewBadge = $derived.by(() => {
		if (cadence === 'weekly') {
			const days = scheduleWeekdays.length > 0 ? scheduleWeekdays : [5];
			const count = countWeekdaysInIsoMonth(monthIso, days);
			const base = perOccurrenceAmount > 0 ? perOccurrenceAmount : expectedAmount;
			const total = Math.round(base * count * 100) / 100;
			const label = days.length === 1 ? WEEKDAYS[days[0]].plural : `${days.map((d) => WEEKDAYS[d].short).join('/')}`;
			return `${count} ${label} × ${fmtMoney(base, true)} = ${fmtMoney(total, true)} in ${monthIso}`;
		}
		if (cadence === 'biweekly') {
			const days = scheduleWeekdays.length > 0 ? scheduleWeekdays : [5];
			const occ = Math.ceil(countWeekdaysInIsoMonth(monthIso, days) / 2);
			const base = perOccurrenceAmount > 0 ? perOccurrenceAmount : expectedAmount;
			const total = Math.round(base * occ * 100) / 100;
			return `${occ} biweekly × ${fmtMoney(base, true)} = ${fmtMoney(total, true)} in ${monthIso}`;
		}
		if (cadence === 'monthly' && scaleFiveWeekends) {
			const wknds = countWeekdaysInIsoMonth(monthIso, [6]);
			if (wknds >= 5) {
				const scaled = Math.round(expectedAmount * 1.25 * 100) / 100;
				return `5-weekend month (${monthIso}): ${fmtMoney(expectedAmount, true)} × 5/4 = ${fmtMoney(scaled, true)}`;
			}
			return `4-weekend month (${monthIso}): base ${fmtMoney(expectedAmount, true)}`;
		}
		return '';
	});
</script>

<div class="sched-editor stack" style="gap: 10px;">
	<!-- Amount Type (Fixed vs Variable) + Frequency -->
	<div class="form-row">
		<div class="field">
			<span class="field-lbl">Amount Type</span>
			<div class="seg-toggle" role="radiogroup" aria-label="Amount Type">
				<button
					type="button"
					class="seg-btn"
					class:active={amountType === 'fixed'}
					aria-pressed={amountType === 'fixed'}
					onclick={() => (amountType = 'fixed')}
				>
					Fixed
				</button>
				<button
					type="button"
					class="seg-btn"
					class:active={amountType === 'variable'}
					aria-pressed={amountType === 'variable'}
					onclick={() => (amountType = 'variable')}
				>
					Variable
				</button>
			</div>
		</div>

		<div class="field">
			<label for="{idPrefix}-cadence">Frequency</label>
			<select
				id="{idPrefix}-cadence"
				value={cadence}
				onchange={(e) => handleCadenceChange((e.currentTarget as HTMLSelectElement).value as BudgetCadence)}
			>
				<option value="weekly">Weekly (Multi-Entry)</option>
				<option value="biweekly">Biweekly (Multi-Entry)</option>
				<option value="monthly">Monthly</option>
				<option value="quarterly">Quarterly</option>
				<option value="semi_annual">Semi-Annual</option>
				<option value="annual">Annual</option>
			</select>
		</div>
	</div>

	<!-- Single-Line Context-Aware Schedule Picker -->
	{#if isSubMonthly}
		<div class="sched-box stack" style="gap: 6px;">
			<div class="row-between" style="gap: 6px;">
				<span class="muted" style="font-size: 12px; font-weight: 600;">
					Scheduled Weekday(s) — auto-groups all matching entries each month
				</span>
			</div>
			<div class="weekday-strip" role="group" aria-label="Scheduled Weekdays">
				{#each WEEKDAYS as wd (wd.idx)}
					<button
						type="button"
						class="wd-chip"
						class:checked={scheduleWeekdays.includes(wd.idx)}
						aria-pressed={scheduleWeekdays.includes(wd.idx)}
						onclick={() => toggleWeekday(wd.idx)}
					>
						{wd.short}
					</button>
				{/each}
			</div>
			{#if livePreviewBadge}
				<div class="badge badge-sky num" style="align-self: flex-start;">
					{livePreviewBadge}
				</div>
			{/if}
		</div>
	{:else if cadence === 'monthly'}
		<div class="sched-box stack" style="gap: 8px;">
			<div class="row-between" style="gap: 8px;">
				<span class="muted" style="font-size: 12px; font-weight: 600;">Monthly Schedule</span>
				<div class="seg-toggle compact" role="radiogroup" aria-label="Monthly Schedule Mode">
					<button
						type="button"
						class="seg-btn"
						class:active={scheduleMode !== 'nth_weekday'}
						onclick={() => (scheduleMode = 'day_of_month')}
					>
						Day of Month
					</button>
					<button
						type="button"
						class="seg-btn"
						class:active={scheduleMode === 'nth_weekday'}
						onclick={() => {
							scheduleMode = 'nth_weekday';
							if (!scheduleNth) scheduleNth = 1;
							if (scheduleWeekdays.length === 0) scheduleWeekdays = [1];
						}}
					>
						Nth Weekday
					</button>
				</div>
			</div>

			{#if scheduleMode === 'nth_weekday'}
				<!-- Single-Line Nth-Weekday Picker: Nth Dropdown + Weekday Checkboxes on ONE line -->
				<div class="nth-single-line">
					<select
						id="{idPrefix}-nth"
						aria-label="Nth occurrence in month"
						class="nth-select"
						bind:value={scheduleNth}
					>
						<option value={1}>1st</option>
						<option value={2}>2nd</option>
						<option value={3}>3rd</option>
						<option value={4}>4th</option>
						<option value={5}>5th</option>
						<option value={-1}>Last</option>
					</select>
					<div class="weekday-strip" role="group" aria-label="Nth Weekday Selection">
						{#each WEEKDAYS as wd (wd.idx)}
							<button
								type="button"
								class="wd-chip"
								class:checked={scheduleWeekdays.includes(wd.idx)}
								aria-pressed={scheduleWeekdays.includes(wd.idx)}
								onclick={() => toggleWeekday(wd.idx)}
							>
								{wd.short}
							</button>
						{/each}
					</div>
				</div>
			{:else}
				<div class="row" style="gap: 10px;">
					<label for="{idPrefix}-due" class="dim" style="font-size: 12px;">Due Day (1–31)</label>
					<input
						id="{idPrefix}-due"
						type="number"
						min="1"
						max="31"
						placeholder="Optional"
						style="width: 110px;"
						bind:value={dueDay}
					/>
				</div>
			{/if}

			{#if amountType === 'variable'}
				<label class="checkbox-row" style="font-size: 12.5px;">
					<input type="checkbox" bind:checked={scaleFiveWeekends} />
					<span>Scale for 5-weekend months (5/4× base budget)</span>
				</label>
				{#if livePreviewBadge}
					<div class="badge badge-amber num" style="align-self: flex-start;">
						{livePreviewBadge}
					</div>
				{/if}
			{/if}
		</div>
	{/if}

	<!-- Auto-Matching Rules (Term + Min/Max Range + Near-Day Tolerance) -->
	<div class="sched-box stack" style="gap: 8px;">
		<span class="muted" style="font-size: 12px; font-weight: 600;">
			Ledger Auto-Matching Rules (Optional)
		</span>
		<div class="field">
			<label for="{idPrefix}-pattern">Ledger Match Term</label>
			<input
				id="{idPrefix}-pattern"
				type="text"
				placeholder="e.g. Venmo, Utility Co, Sample Market"
				bind:value={matchPattern}
			/>
		</div>
		<div class="form-row-3">
			<div class="field">
				<label for="{idPrefix}-min">Min Amount ($)</label>
				<input
					id="{idPrefix}-min"
					type="number"
					step="0.01"
					min="0"
					placeholder="e.g. 200"
					bind:value={matchMinAmount}
				/>
			</div>
			<div class="field">
				<label for="{idPrefix}-max">Max Amount ($)</label>
				<input
					id="{idPrefix}-max"
					type="number"
					step="0.01"
					min="0"
					placeholder="e.g. 400"
					bind:value={matchMaxAmount}
				/>
			</div>
			<div class="field">
				<label for="{idPrefix}-tol">Day Window (±)</label>
				<input
					id="{idPrefix}-tol"
					type="number"
					min="0"
					max="14"
					bind:value={matchDayTolerance}
				/>
			</div>
		</div>
	</div>
</div>

<style>
	.field-lbl {
		display: block;
		font-size: 12px;
		font-weight: 600;
		color: var(--text-muted);
		margin-bottom: 4px;
	}
	.seg-toggle {
		display: grid;
		grid-template-columns: 1fr 1fr;
		gap: 4px;
		padding: 3px;
		border-radius: 9px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}
	.seg-toggle.compact {
		display: inline-grid;
		width: auto;
	}
	.seg-btn {
		border: none;
		border-radius: 6px;
		background: transparent;
		color: var(--text-muted);
		font-size: 12.5px;
		font-weight: 600;
		padding: 6px 10px;
		cursor: pointer;
	}
	.seg-btn.active {
		background: var(--emerald-bg);
		color: var(--emerald-bright);
	}
	.sched-box {
		padding: 10px 12px;
		border-radius: 10px;
		background: var(--surface-2);
		border: 1px solid var(--border);
	}
	.nth-single-line {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: nowrap;
		overflow-x: auto;
	}
	.nth-select {
		width: 82px;
		flex-shrink: 0;
		padding: 5px 6px;
		font-size: 12.5px;
	}
	.weekday-strip {
		display: flex;
		align-items: center;
		gap: 4px;
		flex-wrap: wrap;
	}
	.wd-chip {
		border: 1px solid var(--border-strong);
		border-radius: 7px;
		background: var(--surface);
		color: var(--text-muted);
		font-size: 11.5px;
		font-weight: 600;
		padding: 5px 7px;
		cursor: pointer;
		line-height: 1;
	}
	.wd-chip.checked {
		background: var(--sky-bg);
		border-color: var(--sky-border);
		color: var(--sky);
	}
</style>
