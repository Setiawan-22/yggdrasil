<script lang="ts">
  import { Combobox, Label } from "bits-ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";
  import Button from "./Button.svelte";
  import Dialog from "./Dialog.svelte";
  import Icon from "./Icon.svelte";
  import {
    filterAutocompleteOptions,
    splitHighlightMatch,
    type AutocompleteOption,
  } from "./autocomplete-utils";

  interface Props {
    id?: string;
    name?: string;
    label?: string;
    options?: AutocompleteOption[];
    value?: string;
    inputValue?: string;
    placeholder?: string;
    emptyText?: string;
    allowCreate?: boolean;
    confirmCreate?: boolean;
    createActionLabel?: string;
    createDialogTitle?: string;
    createDialogMessage?: string;
    debounceMs?: number;
    required?: boolean;
    disabled?: boolean;
    errors?: string[];
    class?: string;
    onSearch?: (query: string) => Promise<AutocompleteOption[]>;
    onValueChange?: (value: string, option?: AutocompleteOption) => void;
    onCreateNew?: (query: string) => void | Promise<void>;
  }

  let {
    id,
    name,
    label,
    options = [],
    value = $bindable(""),
    inputValue = $bindable(""),
    placeholder,
    emptyText,
    allowCreate = false,
    confirmCreate = true,
    createActionLabel,
    createDialogTitle,
    createDialogMessage,
    debounceMs = 200,
    required = false,
    disabled = false,
    errors = [],
    class: className = "",
    onSearch,
    onValueChange,
    onCreateNew,
  }: Props = $props();

  const generatedId = $props.id();
  const inputId = $derived(id ?? generatedId);
  const errorId = $derived(errors.length > 0 ? `${inputId}-errors` : undefined);
  const activeLocale = $derived(authStore.locale);

  let open = $state(false);
  let searching = $state(false);
  let asyncResults = $state<AutocompleteOption[] | null>(null);
  let confirmOpen = $state(false);
  let pendingCreateQuery = $state("");
  let creating = $state(false);

  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  let searchSeq = 0;

  const displayedOptions = $derived.by(() => {
    if (onSearch && asyncResults !== null) {
      return asyncResults;
    }
    return filterAutocompleteOptions(options, inputValue);
  });

  const comboboxItems = $derived(
    displayedOptions.map((opt) => ({
      value: opt.value,
      label: opt.code ? `${opt.code} — ${opt.label}` : opt.label,
      disabled: opt.disabled,
    })),
  );

  const trimmedQuery = $derived(inputValue.trim());
  const canPromptCreate = $derived(
    allowCreate && Boolean(onCreateNew) && trimmedQuery.length > 0 && displayedOptions.length === 0 && !searching,
  );

  $effect(() => {
    if (!value) return;
    const pool = asyncResults ?? options;
    const found = pool.find((o) => o.value === value);
    if (found && !open) {
      inputValue = found.code ? `${found.code} — ${found.label}` : found.label;
    }
  });

  function triggerSearch(query: string) {
    if (!onSearch) return;
    if (debounceTimer) clearTimeout(debounceTimer);
    const seq = ++searchSeq;
    searching = true;
    debounceTimer = setTimeout(async () => {
      try {
        const res = await onSearch(query);
        if (seq === searchSeq) {
          asyncResults = res;
        }
      } finally {
        if (seq === searchSeq) {
          searching = false;
        }
      }
    }, debounceMs);
  }

  function handleInputChange(next: string) {
    inputValue = next;
    open = true;
    if (value) {
      value = "";
    }
    if (onSearch) {
      triggerSearch(next);
    }
  }

  function handleSelect(nextValue: string) {
    value = nextValue;
    const pool = asyncResults ?? options;
    const opt = pool.find((o) => o.value === nextValue);
    if (opt) {
      inputValue = opt.code ? `${opt.code} — ${opt.label}` : opt.label;
    }
    open = false;
    onValueChange?.(nextValue, opt);
  }

  function requestCreate() {
    if (!canPromptCreate || !onCreateNew) return;
    open = false;
    if (confirmCreate) {
      pendingCreateQuery = trimmedQuery;
      confirmOpen = true;
      return;
    }
    void onCreateNew(trimmedQuery);
  }

  async function confirmCreateAction() {
    if (!onCreateNew || !pendingCreateQuery) return;
    creating = true;
    try {
      await onCreateNew(pendingCreateQuery);
      confirmOpen = false;
      pendingCreateQuery = "";
    } finally {
      creating = false;
    }
  }

  function clearSelection() {
    value = "";
    inputValue = "";
    asyncResults = null;
    onValueChange?.("", undefined);
  }
</script>

<div class="flex flex-col gap-1.5 {className}">
  {#if label}
    <Label.Root for={inputId} class="text-sm font-medium text-ygg-text">
      {label}
      {#if required}
        <span class="text-ygg-danger" aria-hidden="true">*</span>
      {/if}
    </Label.Root>
  {/if}

  <Combobox.Root
    type="single"
    {name}
    {disabled}
    {required}
    items={comboboxItems}
    {value}
    bind:open
    onValueChange={handleSelect}
  >
    <div class="relative flex items-center">
      <Icon
        name="search"
        size={15}
        class="pointer-events-none absolute left-3 text-ygg-text-muted"
      />
      <Combobox.Input
        id={inputId}
        {disabled}
        aria-invalid={errors.length > 0 ? "true" : "false"}
        aria-describedby={errorId}
        placeholder={placeholder ??
          translate("ui.autocomplete.placeholder", {}, undefined, activeLocale)}
        defaultValue={inputValue}
        oninput={(e) => handleInputChange(e.currentTarget.value)}
        onfocus={() => {
          open = true;
          if (onSearch && asyncResults === null) {
            triggerSearch(inputValue);
          }
        }}
        onkeydown={(e) => {
          if (e.key === "Enter" && canPromptCreate) {
            e.preventDefault();
            requestCreate();
          }
        }}
        class="h-10 w-full rounded-md border bg-ygg-surface pr-16 pl-9 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-60 {errors.length > 0 ? 'border-ygg-danger focus:border-ygg-danger focus:ring-ygg-danger/25' : 'border-ygg-border focus:border-ygg-border-focus focus:ring-ygg-border-focus/25'}"
      />
      <div class="absolute right-2 flex items-center gap-1">
        {#if searching}
          <span class="h-3.5 w-3.5 animate-spin rounded-full border-2 border-ygg-border border-t-ygg-primary"></span>
        {:else if inputValue && !disabled}
          <button
            type="button"
            onclick={clearSelection}
            aria-label={translate("ui.autocomplete.clear", {}, undefined, activeLocale)}
            class="inline-flex h-6 w-6 cursor-pointer items-center justify-center rounded text-ygg-text-muted hover:bg-ygg-surface-muted hover:text-ygg-text"
          >
            <Icon name="x" size={13} />
          </button>
        {/if}
        <Combobox.Trigger
          {disabled}
          class="inline-flex h-6 w-6 cursor-pointer items-center justify-center rounded text-ygg-text-muted hover:bg-ygg-surface-muted hover:text-ygg-text"
        >
          <Icon name="chevron-down" size={14} />
        </Combobox.Trigger>
      </div>
    </div>

    <Combobox.Portal>
      <Combobox.Content
        sideOffset={4}
        class="z-50 w-[var(--bits-combobox-anchor-width)] rounded-md border border-ygg-border bg-ygg-surface p-1 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
      >
        <Combobox.Viewport class="max-h-64 overflow-y-auto">
          {#if searching}
            <div class="px-3 py-2 text-xs text-ygg-text-muted">
              {translate("ui.autocomplete.searching", {}, undefined, activeLocale)}
            </div>
          {:else if displayedOptions.length > 0}
            {#each displayedOptions as opt (opt.value)}
              <Combobox.Item
                value={opt.value}
                label={opt.code ? `${opt.code} — ${opt.label}` : opt.label}
                disabled={opt.disabled}
                class="flex cursor-pointer items-center justify-between gap-2 rounded px-2.5 py-2 text-sm text-ygg-text outline-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50 data-[highlighted]:bg-ygg-surface-muted data-[selected]:bg-ygg-primary-subtle data-[selected]:font-medium data-[selected]:text-ygg-primary"
              >
                {#snippet children({ selected })}
                  <div class="min-w-0 flex-1">
                    <div class="flex items-center gap-2 truncate">
                      {#if opt.code}
                        <span class="shrink-0 rounded bg-ygg-surface-muted px-1.5 py-0.5 font-mono text-xs text-ygg-text-muted">
                          {#each splitHighlightMatch(opt.code, trimmedQuery) as seg, idx (idx)}
                            {#if seg.match}
                              <mark class="rounded bg-ygg-primary-subtle px-0.5 font-semibold text-ygg-primary">{seg.text}</mark>
                            {:else}
                              {seg.text}
                            {/if}
                          {/each}
                        </span>
                      {/if}
                      <span class="truncate">
                        {#each splitHighlightMatch(opt.label, trimmedQuery) as seg, idx (idx)}
                          {#if seg.match}
                            <mark class="rounded bg-ygg-primary-subtle px-0.5 font-semibold text-ygg-primary">{seg.text}</mark>
                          {:else}
                            {seg.text}
                          {/if}
                        {/each}
                      </span>
                    </div>
                    {#if opt.description}
                      <p class="truncate text-xs text-ygg-text-muted">{opt.description}</p>
                    {/if}
                  </div>
                  {#if selected}
                    <Icon name="check" size={14} class="shrink-0 text-ygg-primary" />
                  {/if}
                {/snippet}
              </Combobox.Item>
            {/each}
          {:else}
            <div class="px-3 py-2 text-xs text-ygg-text-muted">
              {emptyText ?? translate("ui.autocomplete.empty", {}, undefined, activeLocale)}
            </div>
            {#if canPromptCreate}
              <button
                type="button"
                data-testid="autocomplete-create-trigger"
                onclick={requestCreate}
                class="mt-1 flex w-full cursor-pointer items-center gap-2 rounded border border-dashed border-ygg-primary/40 bg-ygg-primary-subtle/50 px-2.5 py-2 text-left text-xs font-medium text-ygg-primary transition hover:bg-ygg-primary-subtle"
              >
                <Icon name="plus" size={14} />
                <span>
                  {createActionLabel ??
                    translate(
                      "ui.autocomplete.create_action",
                      { query: trimmedQuery },
                      undefined,
                      activeLocale,
                    )}
                </span>
              </button>
            {/if}
          {/if}
        </Combobox.Viewport>
      </Combobox.Content>
    </Combobox.Portal>
  </Combobox.Root>

  {#if errors.length > 0}
    <div id={errorId} class="flex flex-col gap-0.5">
      {#each errors as err, idx (idx)}
        <p class="text-xs text-ygg-danger">{err}</p>
      {/each}
    </div>
  {/if}
</div>

<Dialog
  bind:open={confirmOpen}
  size="sm"
  title={createDialogTitle ??
    translate("ui.autocomplete.create_title", {}, undefined, activeLocale)}
>
  <p class="text-sm text-ygg-text-muted">
    {createDialogMessage ??
      translate(
        "ui.autocomplete.create_message",
        { query: pendingCreateQuery },
        undefined,
        activeLocale,
      )}
  </p>
  {#snippet footer()}
    <Button variant="secondary" onclick={() => (confirmOpen = false)}>
      {translate("ui.action.cancel", {}, undefined, activeLocale)}
    </Button>
    <Button variant="primary" loading={creating} onclick={confirmCreateAction}>
      {translate("ui.autocomplete.create_confirm", {}, undefined, activeLocale)}
    </Button>
  {/snippet}
</Dialog>
