<script lang="ts">
  interface Props {
    variant?: "text" | "table" | "form" | "card";
    rows?: number;
    class?: string;
  }

  let { variant = "text", rows = 4, class: className = "" }: Props = $props();
  const rowList = $derived(Array.from({ length: Math.max(1, rows) }, (_, i) => i));
</script>

<div class="w-full {className}" aria-busy="true" aria-live="polite">
  {#if variant === "table"}
    <div class="rounded-lg border border-ygg-border bg-ygg-surface p-4">
      <div class="mb-3 h-4 w-48 animate-pulse rounded bg-ygg-surface-muted"></div>
      <div class="flex flex-col gap-3">
        {#each rowList as idx (idx)}
          <div class="grid grid-cols-4 gap-3">
            <div class="h-4 animate-pulse rounded bg-ygg-surface-muted"></div>
            <div class="col-span-2 h-4 animate-pulse rounded bg-ygg-surface-muted"></div>
            <div class="h-4 animate-pulse rounded bg-ygg-surface-muted"></div>
          </div>
        {/each}
      </div>
    </div>
  {:else if variant === "form"}
    <div class="flex flex-col gap-4 rounded-lg border border-ygg-border bg-ygg-surface p-5">
      {#each rowList as idx (idx)}
        <div class="flex flex-col gap-1.5">
          <div class="h-3.5 w-28 animate-pulse rounded bg-ygg-surface-muted"></div>
          <div class="h-10 w-full animate-pulse rounded-md bg-ygg-surface-muted"></div>
        </div>
      {/each}
    </div>
  {:else if variant === "card"}
    <div class="rounded-lg border border-ygg-border bg-ygg-surface p-5">
      <div class="h-5 w-40 animate-pulse rounded bg-ygg-surface-muted"></div>
      <div class="mt-3 h-4 w-full animate-pulse rounded bg-ygg-surface-muted"></div>
      <div class="mt-2 h-4 w-3/4 animate-pulse rounded bg-ygg-surface-muted"></div>
    </div>
  {:else}
    <div class="flex flex-col gap-2">
      {#each rowList as idx (idx)}
        <div class="h-4 w-full animate-pulse rounded bg-ygg-surface-muted"></div>
      {/each}
    </div>
  {/if}
</div>
