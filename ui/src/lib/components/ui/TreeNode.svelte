<script lang="ts">
  import type { Snippet } from "svelte";
  import Badge from "./Badge.svelte";
  import Icon from "./Icon.svelte";

  interface Props {
    label: string;
    code?: string;
    icon?: string;
    level?: number;
    expanded?: boolean;
    selected?: boolean;
    hasChildren?: boolean;
    onToggle?: () => void;
    onSelect?: () => void;
    children?: Snippet;
  }

  let {
    label,
    code,
    icon = "folder",
    level = 0,
    expanded = false,
    selected = false,
    hasChildren = false,
    onToggle,
    onSelect,
    children,
  }: Props = $props();
</script>

<div class="flex flex-col">
  <div
    class="flex min-h-[34px] items-center gap-1.5 rounded-md border pr-2 transition {selected ? 'border-ygg-primary/40 bg-ygg-primary-subtle text-ygg-primary' : 'border-transparent text-ygg-text hover:bg-ygg-surface-muted'}"
    style="padding-left: {level * 16 + 8}px"
  >
    {#if hasChildren}
      <button
        type="button"
        onclick={onToggle}
        aria-expanded={expanded}
        aria-label={expanded ? `Collapse ${label}` : `Expand ${label}`}
        class="inline-flex h-5 w-5 shrink-0 cursor-pointer items-center justify-center rounded text-ygg-text-muted hover:bg-ygg-surface"
      >
        <Icon name={expanded ? "chevron-down" : "chevron-right"} size={13} />
      </button>
    {:else}
      <span class="inline-block w-5 shrink-0" aria-hidden="true"></span>
    {/if}

    <button
      type="button"
      onclick={onSelect}
      class="flex min-w-0 flex-1 cursor-pointer items-center justify-between gap-2 py-1 text-left text-sm font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
    >
      <span class="flex min-w-0 items-center gap-2">
        <Icon name={icon} size={15} class={selected ? "text-ygg-primary" : "text-ygg-text-muted"} />
        <span class="truncate">{label}</span>
      </span>
      {#if code}
        <Badge variant={selected ? "primary" : "muted"} size="sm" class="font-mono tabular-nums">
          {code}
        </Badge>
      {/if}
    </button>
  </div>

  {#if expanded && children}
    <div class="flex flex-col">
      {@render children()}
    </div>
  {/if}
</div>
