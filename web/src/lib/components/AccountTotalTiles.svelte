<script lang="ts">
	import { fmtMoney } from '$lib/api';

	export interface AccountTotalTileItem {
		key: string;
		accountName: string;
		accountType?: string;
		isCreditCard?: boolean;
		budgeted: number;
		paid?: number;
		remaining?: number;
		itemCount: number;
	}

	interface Props {
		tiles: AccountTotalTileItem[];
		showProgress?: boolean;
		title?: string;
	}

	let { tiles, showProgress = false, title = 'Totals by Funding Account' }: Props = $props();
</script>

{#if tiles.length > 0}
	<section class="acct-tiles-wrap" aria-label={title}>
		<div class="acct-tiles-head">
			<span class="acct-tiles-title">{title}</span>
			<span class="dim num" style="font-size: 11.5px;">
				{tiles.length} {tiles.length === 1 ? 'account' : 'accounts'}
			</span>
		</div>
		<div class="acct-tiles-grid">
			{#each tiles as tile (tile.key)}
				<div class="acct-tile" class:is-cc={tile.isCreditCard}>
					<div class="acct-tile-top">
						<span class="acct-tile-name" title={tile.accountName}>{tile.accountName}</span>
						{#if tile.isCreditCard}
							<span class="badge badge-amber" style="font-size: 10px; padding: 1px 6px;">CC</span>
						{:else if tile.accountType}
							<span class="badge" style="font-size: 10px; padding: 1px 6px;">
								{tile.accountType.replaceAll('_', ' ')}
							</span>
						{/if}
					</div>
					<div class="acct-tile-val num">{fmtMoney(tile.budgeted)}</div>
					<div class="acct-tile-meta num">
						{#if showProgress && tile.paid != null && tile.remaining != null}
							<span class="pos">Paid {fmtMoney(tile.paid, true)}</span>
							<span class:warn={tile.remaining > 0}>Left {fmtMoney(tile.remaining, true)}</span>
						{:else}
							<span>{tile.itemCount} {tile.itemCount === 1 ? 'item' : 'items'}</span>
							<span class="dim">Monthly total</span>
						{/if}
					</div>
				</div>
			{/each}
		</div>
	</section>
{/if}

<style>
	.acct-tiles-wrap {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.acct-tiles-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 0 2px;
	}

	.acct-tiles-title {
		font-size: 12px;
		font-weight: 700;
		text-transform: uppercase;
		letter-spacing: 0.05em;
		color: var(--text-muted);
	}

	.acct-tiles-grid {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
		gap: 10px;
	}

	.acct-tile {
		display: flex;
		flex-direction: column;
		gap: 5px;
		padding: 12px 14px;
		border-radius: 12px;
		border: 1px solid var(--border);
		background: var(--surface);
		min-width: 0;
	}

	.acct-tile.is-cc {
		border-color: color-mix(in srgb, var(--amber) 40%, var(--border));
	}

	.acct-tile-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		min-width: 0;
	}

	.acct-tile-name {
		font-size: 12.5px;
		font-weight: 600;
		color: var(--text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.acct-tile-val {
		font-size: 19px;
		font-weight: 700;
		letter-spacing: -0.02em;
		color: var(--text);
	}

	.acct-tile-meta {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		font-size: 11.5px;
		color: var(--text-muted);
	}
</style>
