<script lang="ts">
  import { Button as BitsButton } from "bits-ui";
  import type { Snippet } from "svelte";

  export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";
  export type ButtonSize = "sm" | "md" | "lg" | "icon";

  interface Props {
    variant?: ButtonVariant;
    size?: ButtonSize;
    type?: "button" | "submit" | "reset";
    href?: string;
    disabled?: boolean;
    loading?: boolean;
    title?: string;
    class?: string;
    children?: Snippet;
    onclick?: (e: MouseEvent) => void;
    [key: string]: unknown;
  }

  let {
    variant = "primary",
    size = "md",
    type = "button",
    href,
    disabled = false,
    loading = false,
    title,
    class: className = "",
    children,
    onclick,
    ...rest
  }: Props = $props();

  const variantClasses: Record<ButtonVariant, string> = {
    primary:
      "bg-ygg-primary text-ygg-primary-fg border-ygg-primary hover:opacity-90",
    secondary:
      "bg-ygg-surface text-ygg-text border-ygg-border hover:bg-ygg-surface-muted",
    ghost:
      "bg-transparent text-ygg-text border-transparent hover:bg-ygg-surface-muted",
    danger:
      "bg-ygg-danger text-ygg-primary-fg border-ygg-danger hover:opacity-90",
  };

  const sizeClasses: Record<ButtonSize, string> = {
    sm: "h-8 px-3 text-xs rounded-md",
    md: "h-[38px] px-4 text-sm rounded-md",
    lg: "h-10 px-5 text-sm rounded-md",
    icon: "h-[34px] w-[34px] p-0 rounded-md",
  };

  const baseClass = $derived(
    `inline-flex items-center justify-center gap-2 border font-medium whitespace-nowrap transition select-none cursor-pointer focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus/40 focus-visible:border-ygg-border-focus disabled:cursor-not-allowed disabled:opacity-55 aria-disabled:cursor-not-allowed aria-disabled:opacity-55 ${variantClasses[variant]} ${sizeClasses[size]} ${className}`,
  );
</script>

{#if href}
  <BitsButton.Root
    {href}
    disabled={disabled || loading}
    {title}
    class={baseClass}
    {onclick}
    {...rest}
  >
    {#if children}
      {@render children()}
    {/if}
  </BitsButton.Root>
{:else}
  <BitsButton.Root
    {type}
    disabled={disabled || loading}
    {title}
    class={baseClass}
    {onclick}
    {...rest}
  >
    {#if loading}
      <span
        class="inline-block h-3.5 w-3.5 animate-spin rounded-full border-2 border-current border-t-transparent"
        aria-hidden="true"
      ></span>
    {/if}
    {#if children}
      {@render children()}
    {/if}
  </BitsButton.Root>
{/if}
