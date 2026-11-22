<script lang="ts">
  import { translate } from "$lib/locale/i18n";
  import type { ToastItem, ToastVariant } from "$lib/stores/toast.svelte";
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";

  interface Props {
    toast: ToastItem;
    ondismiss: (id: string) => void;
  }

  let { toast, ondismiss }: Props = $props();
  let copied = $state(false);
  let retrying = $state(false);

  const variantStyles: Record<ToastVariant, string> = {
    info: "border-ygg-border bg-ygg-surface text-ygg-text",
    success: "border-ygg-success/40 bg-ygg-success-bg text-ygg-text",
    warning: "border-ygg-warning/40 bg-ygg-warning-bg text-ygg-text",
    danger: "border-ygg-danger/40 bg-ygg-danger-bg text-ygg-text",
  };

  const iconNames: Record<ToastVariant, string> = {
    info: "info",
    success: "check-circle",
    warning: "alert-triangle",
    danger: "alert-circle",
  };

  const iconColors: Record<ToastVariant, string> = {
    info: "text-ygg-primary",
    success: "text-ygg-success",
    warning: "text-ygg-warning",
    danger: "text-ygg-danger",
  };

  async function copyTraceId() {
    if (!toast.traceId) return;
    try {
      await navigator.clipboard?.writeText(toast.traceId);
      copied = true;
      setTimeout(() => {
        copied = false;
      }, 2000);
    } catch {
      copied = false;
    }
  }

  async function handleRetry() {
    if (!toast.onRetry || retrying) return;
    retrying = true;
    try {
      await toast.onRetry();
      ondismiss(toast.id);
    } finally {
      retrying = false;
    }
  }
</script>

<div
  role={toast.variant === "danger" ? "alert" : "status"}
  class="flex w-full max-w-md items-start gap-3 rounded-lg border p-3.5 [box-shadow:var(--ygg-shadow-modal)] {variantStyles[toast.variant]}"
>
  <Icon name={iconNames[toast.variant]} size={18} class="mt-0.5 {iconColors[toast.variant]}" />

  <div class="min-w-0 flex-1">
    <p class="text-sm font-medium text-ygg-text">{toast.title}</p>
    {#if toast.message}
      <p class="mt-0.5 text-xs text-ygg-text-muted">{toast.message}</p>
    {/if}

    {#if toast.traceId || toast.onRetry}
      <div class="mt-2 flex flex-wrap items-center gap-2">
        {#if toast.traceId}
          <div class="inline-flex items-center gap-1.5 rounded border border-ygg-border bg-ygg-surface px-2 py-0.5 text-[11px] font-mono text-ygg-text-muted tabular-nums">
            <span>trace_id: {toast.traceId}</span>
            <button
              type="button"
              onclick={copyTraceId}
              class="inline-flex cursor-pointer items-center gap-1 rounded px-1 py-0.5 font-sans text-[11px] font-medium text-ygg-primary hover:bg-ygg-primary-subtle"
              aria-label={`${translate("ui.action.copy")} trace_id`}
            >
              <Icon name={copied ? "check" : "copy"} size={12} />
              <span>{copied ? translate("ui.action.copied") : translate("ui.action.copy")}</span>
            </button>
          </div>
        {/if}

        {#if toast.onRetry}
          <Button
            variant="secondary"
            size="sm"
            loading={retrying}
            onclick={handleRetry}
          >
            <Icon name="refresh" size={12} />
            <span>{translate("ui.action.retry")}</span>
          </Button>
        {/if}
      </div>
    {/if}
  </div>

  <button
    type="button"
    onclick={() => ondismiss(toast.id)}
    aria-label={translate("ui.action.dismiss")}
    class="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text"
  >
    <Icon name="x" size={14} />
  </button>
</div>
