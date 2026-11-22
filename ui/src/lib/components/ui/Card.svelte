<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    title?: string;
    subtitle?: string;
    padding?: "none" | "sm" | "md" | "lg";
    class?: string;
    headerAction?: Snippet;
    footer?: Snippet;
    children: Snippet;
  }

  let {
    title,
    subtitle,
    padding = "md",
    class: className = "",
    headerAction,
    footer,
    children,
  }: Props = $props();

  const padClasses: Record<"none" | "sm" | "md" | "lg", string> = {
    none: "",
    sm: "p-3",
    md: "p-5",
    lg: "p-6",
  };
</script>

<section
  class="rounded-lg border border-ygg-border bg-ygg-surface text-ygg-text [box-shadow:var(--ygg-shadow-sm)] {className}"
>
  {#if title || subtitle || headerAction}
    <header class="flex items-start justify-between gap-4 border-b border-ygg-border px-5 py-4">
      <div class="min-w-0">
        {#if title}
          <h2 class="text-base font-semibold text-ygg-text leading-[22px]">{title}</h2>
        {/if}
        {#if subtitle}
          <p class="mt-0.5 text-xs text-ygg-text-muted">{subtitle}</p>
        {/if}
      </div>
      {#if headerAction}
        <div class="shrink-0">{@render headerAction()}</div>
      {/if}
    </header>
  {/if}

  <div class={padClasses[padding]}>
    {@render children()}
  </div>

  {#if footer}
    <footer class="border-t border-ygg-border px-5 py-3">
      {@render footer()}
    </footer>
  {/if}
</section>
