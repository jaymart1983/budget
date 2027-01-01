<script lang="ts">
	import { fmtMoney } from '$lib/api';
	import MoneyInput from '$lib/components/MoneyInput.svelte';

	const WEEKDAYS = [
		{ idx: 0, short: 'Sun', plural: 'Sundays' },
		{ idx: 1, short: 'Mon', plural: 'Mondays' },
		{ idx: 2, short: 'Tue', plural: 'Tuesdays' },
		{ idx: 3, short: 'Wed', plural: 'Wednesdays' },
		{ idx: 4, short: 'Thu', plural: 'Thursdays' },
		{ idx: 5, short: 'Fri', plural: 'Fridays' },
		{ idx: 6, short: 'Sat', plural: 'Saturdays' }
	];

	const MONTHS = [
		{ num: '1', label: 'January' },
		{ num: '2', label: 'February' },
		{ num: '3', label: 'March' },
		{ num: '4', label: 'April' },
		{ num: '5', label: 'May' },
		{ num: '6', label: 'June' },
		{ num: '7', label: 'July' },
		{ num: '8', label: 'August' },
		{ num: '9', label: 'September' },
		{ num: '10', label: 'October' },
		{ num: '11', label: 'November' },
		{ num: '12', label: 'December' }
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
		dueMonth?: string;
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
		dueMonth = $bindable(''),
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
	let isPeriodicAnnual = $derived(
		cadence === 'annual' || cadence === 'semi_annual' || cadence === 'quarterly'
	);

	// Standard 4-week base occurrence count: Weekly = 4 * selected weekdays, Biweekly = 2
	let standardOccCount = $derived.by(() => {
		if (cadence === 'weekly') {
			return 4 * Math.max(1, scheduleWeekdays.length);
		}
		if (cadence === 'biweekly') {
			return 2;
		}
		return 1;
	});

	let computedPerOcc = $derived.by(() => {
		if (!isSubMonthly || expectedAmount <= 0) return 0;
		return Math.round((expectedAmount / standardOccCount) * 100) / 100;
	});

	// Keep perOccurrenceAmount synced to total_monthly / standardOccCount for sub-monthly cadences
	$effect(() => {
		if (isSubMonthly) {
			perOccurrenceAmount = computedPerOcc;
		} else {
			perOccurrenceAmount = 0;
		}
	});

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
		} else {
			if (scheduleMode === 'weekdays') {
				scheduleMode = 'day_of_month';
			}
			if ((next === 'annual' || next === 'semi_annual' || next === 'quarterly') && !dueMonth) {
				const mPart = Number((monthIso || '').split('-')[1]);
				dueMonth = String(Number.isFinite(mPart) && mPart >= 1 && mPart <= 12 ? mPart : 1);
			}
		}
	}

	let amountLabel = $derived.by(() => {
		if (cadence === 'annual') return 'Full Annual Amount ($)';
		if (cadence === 'semi_annual') return 'Semi-Annual Payment ($)';
		if (cadence === 'quarterly') return 'Quarterly Payment ($)';
		return 'Total Monthly Budget ($)';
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

	<!-- Always-Visible Total Monthly Budget / Full Annual Amount Input -->
	<div class="field">
		<label for="{idPrefix}-amount">{amountLabel}</label>
		<MoneyInput id="{idPrefix}-amount" bind:value={expectedAmount} />
		{#if isSubMonthly && expectedAmount > 0}
			<div class="dim num" style="font-size: 11.5px; margin-top: 3px;">
				Based on a standard {cadence === 'weekly' ? '4-week' : '2-occurrence'} month ·
				<strong>{fmtMoney(computedPerOcc)}</strong> / occurrence
				(auto-adds 1 extra occurrence in {cadence === 'weekly' ? '5-week' : '3-occurrence'} months)
			</div>
		{:else if isPeriodicAnnual}
			<div class="dim" style="font-size: 11.5px; margin-top: 3px;">
				Included in full in its due month only ($0 in non-due months — no monthly sinking fund).
			</div>
		{/if}
	</div>

	<!-- Context-Aware Schedule Picker -->
	{#if isSubMonthly}
		<div class="sched-box stack" style="gap: 6px;">
			<div class="row-between" style="gap: 6px;">
				<span class="muted" style="font-size: 12px; font-weight: 600;">
					Scheduled Weekday(s) — auto-groups matching entries each month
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
		</div>
	{:else if isPeriodicAnnual}
		<div class="sched-box">
			<div class="form-row">
				<div class="field">
					<label for="{idPrefix}-due-month">Due Month</label>
					<select id="{idPrefix}-due-month" bind:value={dueMonth}>
						<option value="">Select month…</option>
						{#each MONTHS as m (m.num)}
							<option value={m.num}>{m.label}</option>
						{/each}
					</select>
				</div>
				<div class="field">
					<label for="{idPrefix}-annual-due-day">Due Day (1–31)</label>
					<input
						id="{idPrefix}-annual-due-day"
						type="number"
						min="1"
						max="31"
						placeholder="Optional"
						bind:value={dueDay}
					/>
				</div>
			</div>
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
				placeholder="e.g. Utility Co, Sample Market"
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
		border: 0;
		background: transparent;
		color: var(--text-muted);
		font-size: 12.5px;
		font-weight: 600;
		padding: 6px 10px;
		border-radius: 7px;
		cursor: pointer;
		transition: background 120ms ease, color 120ms ease;
	}
	.seg-btn.active {
		background: var(--accent);
		color: var(--accent-ink);
	}
	.sched-box {
		padding: 10px 12px;
		border-radius: 10px;
		border: 1px solid var(--border);
		background: var(--bg-soft);
	}
	.weekday-strip {
		display: flex;
		flex-wrap: nowrap;
		gap: 4px;
		overflow-x: auto;
	}
	.wd-chip {
		flex: 1 0 auto;
		min-width: 38px;
		padding: 6px 6px;
		border-radius: 7px;
		border: 1px solid var(--border-strong);
		background: var(--surface);
		color: var(--text-muted);
		font-size: 12px;
		font-weight: 600;
		cursor: pointer;
		text-align: center;
	}
	.wd-chip.checked {
		background: var(--accent);
		border-color: var(--accent);
		color: var(--accent-ink);
	}
	.nth-single-line {
		display: flex;
		align-items: center;
		gap: 8px;
		flex-wrap: nowrap;
	}
	.nth-select {
		width: 82px;
		flex-shrink: 0;
	}
	@media (max-width: 560px) {
		.nth-single-line {
			flex-wrap: wrap;
		}
	}
</style>
