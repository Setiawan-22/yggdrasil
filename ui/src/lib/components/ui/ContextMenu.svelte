<script lang="ts">
  import { ContextMenu as BitsContextMenu } from "bits-ui";
  import type { Snippet } from "svelte";
  import Icon from "./Icon.svelte";

  export interface ContextMenuItemDef {
    id: string;
    label: string;
    icon?: string;
    shortcut?: string;
    danger?: boolean;
    disabled?: boolean;
    separatorBefore?: boolean;
    onSelect: () => void | Promise<void>;
  }

  interface Props {
    items?: ContextMenuItemDef[];
    disabled?: boolean;
    class?: string;
    menuContent?: Snippet;
    children: Snippet;
  }

  let {
    items = [],
    disabled = false,
    class: className = "",
    menuContent,
    children,
  }: Props = $props();
</script>

<BitsContextMenu.Root>
  <BitsContextMenu.Trigger {disabled} class={className}>
    {@render children()}
  </BitsContextMenu.Trigger>

  <BitsContextMenu.Portal>
    <BitsContextMenu.Content
      class="z-50 min-w-52 rounded-md border border-ygg-border bg-ygg-surface p-1 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
    >
      {#if menuContent}
        {@render menuContent()}
      {:else}
        {#each items as item (item.id)}
          {#if item.separatorBefore}
            <BitsContextMenu.Separator class="my-1 h-px bg-ygg-border" />
          {/if}
          <BitsContextMenu.Item
            disabled={item.disabled}
            onSelect={() => item.onSelect()}
            class="flex cursor-pointer items-center justify-between gap-3 rounded px-2.5 py-2 text-sm outline-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50 data-[highlighted]:bg-ygg-surface-muted {item.danger ? 'text-ygg-danger data-[highlighted]:bg-ygg-danger-bg' : 'text-ygg-text'}"
          >
            <span class="flex items-center gap-2">
              {#if item.icon}
                <Icon name={item.icon} size={14} />
              {/if}
              <span>{item.label}</span>
            </span>
            {#if item.shortcut}
              <span class="text-xs text-ygg-text-muted">{item.shortcut}</span>
            {/if}
          </BitsContextMenu.Item>
        {/each}
      {/if}
    </BitsContextMenu.Content>
  </BitsContextMenu.Portal>
</BitsContextMenu.Root>
