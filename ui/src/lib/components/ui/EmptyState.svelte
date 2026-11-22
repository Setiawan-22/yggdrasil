<script lang="ts">
  import type { Snippet } from "svelte";
  import { translate } from "$lib/locale/i18n";
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";

  interface Props {
    icon?: string;
    title?: string;
    description?: string;
    actionLabel?: string;
    class?: string;
    onaction?: () => void;
    action?: Snippet;
  }

  let {
    icon = "inbox",
    title = translate("ui.empty.default_title"),
    description,
    actionLabel,
    class: className = "",
    onaction,
    action,
  }: Props = $props();
</script>

<div
  class="flex flex-col items-center justify-center rounded-lg border border-dashed border-ygg-border bg-ygg-surface px-6 py-10 text-center {className}"
>
  <div class="mb-3 flex h-11 w-11 items-center justify-center rounded-full bg-ygg-surface-muted text-ygg-text-muted">
    <Icon name={icon} size={22} />
  </div>
  <h3 class="text-sm font-semibold text-ygg-text">{title}</h3>
  {#if description}
    <p class="mt-1 max-w-sm text-xs text-ygg-text-muted">{description}</p>
  {/if}

  {#if action}
    <div class="mt-4">{@render action()}</div>
  {:else if actionLabel && onaction}
    <div class="mt-4">
      <Button variant="secondary" size="sm" onclick={onaction}>
        {actionLabel}
      </Button>
    </div>
  {/if}
</div>
