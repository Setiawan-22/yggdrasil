<script lang="ts">
  import { Dialog as BitsDialog } from "bits-ui";
  import { onMount } from "svelte";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";
  import Icon from "$lib/components/ui/Icon.svelte";
  import { filterCommandItems, type CommandPaletteItem } from "./command-palette-utils";

  interface Props {
    open?: boolean;
    items: CommandPaletteItem[];
  }

  let { open = $bindable(false), items }: Props = $props();

  let query = $state("");
  let activeIndex = $state(0);
  let inputRef = $state<HTMLInputElement | null>(null);

  const activeLocale = $derived(authStore.locale);
  const filteredItems = $derived(filterCommandItems(items, query));

  $effect(() => {
    if (open) {
      query = "";
      activeIndex = 0;
      setTimeout(() => inputRef?.focus(), 10);
    }
  });

  $effect(() => {
    if (activeIndex >= filteredItems.length) {
      activeIndex = Math.max(0, filteredItems.length - 1);
    }
  });

  onMount(() => {
    function handleGlobalKeydown(e: KeyboardEvent) {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        open = !open;
      }
    }
    window.addEventListener("keydown", handleGlobalKeydown);
    return () => window.removeEventListener("keydown", handleGlobalKeydown);
  });

  async function executeItem(item: CommandPaletteItem | undefined) {
    if (!item) return;
    open = false;
    await item.run();
  }

  function handleInputKeydown(e: KeyboardEvent) {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (filteredItems.length > 0) {
        activeIndex = (activeIndex + 1) % filteredItems.length;
      }
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      if (filteredItems.length > 0) {
        activeIndex = (activeIndex - 1 + filteredItems.length) % filteredItems.length;
      }
    } else if (e.key === "Enter") {
      e.preventDefault();
      void executeItem(filteredItems[activeIndex]);
    }
  }
</script>

<BitsDialog.Root bind:open>
  <BitsDialog.Portal>
    <BitsDialog.Overlay class="fixed inset-0 z-50 bg-ygg-bg-overlay/60 backdrop-blur-[1px]" />
    <BitsDialog.Content
      aria-label={translate("shell.palette.title", {}, undefined, activeLocale)}
      class="fixed top-[16%] left-1/2 z-50 w-[min(92vw,36rem)] -translate-x-1/2 overflow-hidden rounded-xl border border-ygg-border bg-ygg-surface text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
    >
      <div class="flex items-center gap-2.5 border-b border-ygg-border px-3.5 py-2.5">
        <Icon name="search" size={16} class="shrink-0 text-ygg-text-muted" />
        <input
          bind:this={inputRef}
          type="text"
          bind:value={query}
          onkeydown={handleInputKeydown}
          placeholder={translate("shell.palette.placeholder", {}, undefined, activeLocale)}
          class="h-8 w-full bg-transparent text-sm text-ygg-text placeholder:text-ygg-text-muted focus:outline-none"
        />
        <kbd class="hidden rounded border border-ygg-border bg-ygg-surface-muted px-1.5 py-0.5 font-mono text-[10px] text-ygg-text-muted sm:inline">
          ESC
        </kbd>
      </div>

      <div class="max-h-80 overflow-y-auto p-1.5">
        {#if filteredItems.length === 0}
          <p class="px-3 py-6 text-center text-xs text-ygg-text-muted">
            {translate("shell.palette.empty", {}, undefined, activeLocale)}
          </p>
        {:else}
          {#each filteredItems as item, idx (item.id)}
            <button
              type="button"
              onmouseenter={() => (activeIndex = idx)}
              onclick={() => void executeItem(item)}
              class="flex w-full cursor-pointer items-center justify-between gap-3 rounded-lg px-3 py-2 text-left text-sm transition {idx === activeIndex ? 'bg-ygg-primary-subtle text-ygg-primary' : 'text-ygg-text hover:bg-ygg-surface-muted'}"
            >
              <div class="flex min-w-0 items-center gap-2.5">
                <Icon
                  name={item.icon ?? "chevron-right"}
                  size={15}
                  class={idx === activeIndex ? "text-ygg-primary" : "text-ygg-text-muted"}
                />
                <div class="min-w-0">
                  <p class="truncate font-medium">{item.label}</p>
                  {#if item.subtitle}
                    <p class="truncate text-[11px] text-ygg-text-muted">{item.subtitle}</p>
                  {/if}
                </div>
              </div>
              <span class="shrink-0 rounded bg-ygg-surface-muted px-1.5 py-0.5 text-[10px] font-medium text-ygg-text-muted">
                {item.group}
              </span>
            </button>
          {/each}
        {/if}
      </div>
    </BitsDialog.Content>
  </BitsDialog.Portal>
</BitsDialog.Root>
