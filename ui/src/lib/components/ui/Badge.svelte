<script lang="ts">
  import type { Snippet } from "svelte";

  export type BadgeVariant = "default" | "primary" | "success" | "warning" | "danger" | "muted";
  export type BadgeSize = "sm" | "md";

  interface Props {
    variant?: BadgeVariant;
    size?: BadgeSize;
    label?: string;
    class?: string;
    children?: Snippet;
  }

  let {
    variant = "default",
    size = "sm",
    label,
    class: className = "",
    children,
  }: Props = $props();

  const variantClasses: Record<BadgeVariant, string> = {
    default: "border-ygg-border bg-ygg-surface text-ygg-text",
    primary: "border-ygg-primary/25 bg-ygg-primary-subtle text-ygg-primary",
    success: "border-ygg-success/25 bg-ygg-success-bg text-ygg-success",
    warning: "border-ygg-warning/25 bg-ygg-warning-bg text-ygg-warning",
    danger: "border-ygg-danger/25 bg-ygg-danger-bg text-ygg-danger",
    muted: "border-ygg-border bg-ygg-surface-muted text-ygg-text-muted",
  };

  const sizeClasses: Record<BadgeSize, string> = {
    sm: "px-2 py-0.5 text-[11px] leading-4",
    md: "px-2.5 py-1 text-xs leading-4",
  };
</script>

<span
  class="inline-flex items-center gap-1 rounded-full border font-medium whitespace-nowrap {variantClasses[variant]} {sizeClasses[size]} {className}"
>
  {#if children}
    {@render children()}
  {:else if label}
    {label}
  {/if}
</span>
