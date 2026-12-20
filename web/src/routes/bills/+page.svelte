<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';

	onMount(() => {
		void goto('/budget', { replaceState: true });
	});
</script>

<div class="card">
	<p class="muted" style="margin: 0;">Redirecting to <a href="/budget">Budget</a>…</p>
</div>
