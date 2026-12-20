<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';

	onMount(() => {
		void goto('/net-worth?tab=planning', { replaceState: true });
	});
</script>

<div class="card">
	<p class="muted" style="margin: 0;">
		Redirecting to <a href="/net-worth?tab=planning">Debt &amp; Mortgage Planning</a>…
	</p>
</div>
