<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';

	onMount(() => {
		void goto('/ledger?tab=docs', { replaceState: true });
	});
</script>

<div class="card">
	<p class="muted" style="margin: 0;">
		Redirecting to <a href="/ledger?tab=docs">Receipts &amp; Documents</a>…
	</p>
</div>
