<script lang="ts">
  import { Dialog as BitsDialog } from "bits-ui";
  import type { Snippet } from "svelte";
  import { translate } from "$lib/locale/i18n";
  import Icon from "./Icon.svelte";

  interface Props {
    open?: boolean;
    onOpenChange?: (open: boolean) => void;
    title: string;
    description?: string;
    size?: "sm" | "md" | "lg";
    showClose?: boolean;
    class?: string;
    children: Snippet;
    footer?: Snippet;
  }

  let {
    open = $bindable(false),
    onOpenChange,
    title,
    description,
    size = "md",
    showClose = true,
    class: className = "",
    children,
    footer,
  }: Props = $props();

  const sizeClasses: Record<"sm" | "md" | "lg", string> = {
    sm: "max-w-md",
    md: "max-w-lg",
    lg: "max-w-2xl",
  };
</script>

<BitsDialog.Root
  {open}
  onOpenChange={(next) => {
    open = next;
    onOpenChange?.(next);
  }}
>
  <BitsDialog.Portal>
    <BitsDialog.Overlay
      class="fixed inset-0 z-50 bg-ygg-text/40 backdrop-blur-[2px]"
    />
    <BitsDialog.Content
      class="fixed top-1/2 left-1/2 z-50 w-[calc(100%-2rem)] -translate-x-1/2 -translate-y-1/2 rounded-lg border border-ygg-border bg-ygg-surface p-6 text-ygg-text [box-shadow:var(--ygg-shadow-modal)] {sizeClasses[size]} {className}"
    >
      <div class="flex items-start justify-between gap-4">
        <div class="min-w-0">
          <BitsDialog.Title class="text-lg font-semibold leading-7 text-ygg-text">
            {title}
          </BitsDialog.Title>
          {#if description}
            <BitsDialog.Description class="mt-1 text-sm text-ygg-text-muted">
              {description}
            </BitsDialog.Description>
          {/if}
        </div>
        {#if showClose}
          <BitsDialog.Close
            aria-label={translate("ui.action.close")}
            class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
          >
            <Icon name="x" size={16} />
          </BitsDialog.Close>
        {/if}
      </div>

      <div class="mt-4">
        {@render children()}
      </div>

      {#if footer}
        <div class="mt-6 flex items-center justify-end gap-2 border-t border-ygg-border pt-4">
          {@render footer()}
        </div>
      {/if}
    </BitsDialog.Content>
  </BitsDialog.Portal>
</BitsDialog.Root>
