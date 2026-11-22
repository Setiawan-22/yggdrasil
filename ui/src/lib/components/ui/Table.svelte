<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    ariaLabel?: string;
    class?: string;
    head?: Snippet;
    children: Snippet;
  }

  let { ariaLabel = "Data table", class: className = "", head, children }: Props = $props();
</script>

<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
<div
  role="region"
  tabindex="0"
  aria-label={ariaLabel}
  class="w-full overflow-x-auto rounded-lg border border-ygg-border bg-ygg-surface [box-shadow:var(--ygg-shadow-sm)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus {className}"
>
  <table class="w-full border-collapse text-left text-sm text-ygg-text tabular-nums">
    {#if head}
      <thead class="sticky top-0 z-10 border-b border-ygg-border bg-ygg-surface-muted text-[11px] font-semibold tracking-wider text-ygg-text-muted uppercase">
        {@render head()}
      </thead>
    {/if}
    <tbody class="divide-y divide-ygg-border">
      {@render children()}
    </tbody>
  </table>
</div>
