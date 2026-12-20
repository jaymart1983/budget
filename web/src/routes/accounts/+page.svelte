<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';

	onMount(() => {
		const search = typeof window !== 'undefined' ? window.location.search : '';
		void goto(`/net-worth${search}`, { replaceState: true });
	});
</script>

<div class="card">
	<p class="muted" style="margin: 0;">Redirecting to <a href="/net-worth">Assets &amp; Debts</a>…</p>
</div>
