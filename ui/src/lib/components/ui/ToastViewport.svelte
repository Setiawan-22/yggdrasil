<script lang="ts">
  import { toastStore } from "$lib/stores/toast.svelte";
  import Toast from "./Toast.svelte";
</script>

{#if toastStore.items.length > 0}
  <section
    aria-label="Notifications"
    aria-live="polite"
    class="ygg-no-print fixed right-4 bottom-4 z-50 flex w-[calc(100%-2rem)] max-w-md flex-col gap-2"
  >
    {#each toastStore.items as item (item.id)}
      <Toast toast={item} ondismiss={(id) => toastStore.dismiss(id)} />
    {/each}
  </section>
{/if}
