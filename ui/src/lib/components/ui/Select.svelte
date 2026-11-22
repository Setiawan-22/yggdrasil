<script lang="ts">
  import { Label, Select as BitsSelect } from "bits-ui";
  import Icon from "./Icon.svelte";

  export interface SelectOption {
    value: string;
    label: string;
    disabled?: boolean;
  }

  interface Props {
    id?: string;
    name?: string;
    label?: string;
    options: SelectOption[];
    value?: string;
    placeholder?: string;
    required?: boolean;
    disabled?: boolean;
    errors?: string[];
    class?: string;
    onValueChange?: (value: string) => void;
  }

  let {
    id,
    name,
    label,
    options,
    value = $bindable(""),
    placeholder = "Select...",
    required = false,
    disabled = false,
    errors = [],
    class: className = "",
    onValueChange,
  }: Props = $props();

  const generatedId = $props.id();
  const selectId = $derived(id ?? generatedId);
  const errorId = $derived(errors.length > 0 ? `${selectId}-errors` : undefined);
  const selectedLabel = $derived(options.find((o) => o.value === value)?.label ?? "");
</script>

<div class="flex flex-col gap-1.5 {className}">
  {#if label}
    <Label.Root for={selectId} class="text-sm font-medium text-ygg-text">
      {label}
      {#if required}
        <span class="text-ygg-danger" aria-hidden="true">*</span>
      {/if}
    </Label.Root>
  {/if}

  <BitsSelect.Root
    type="single"
    {name}
    {disabled}
    {required}
    items={options}
    {value}
    onValueChange={(next) => {
      value = next;
      onValueChange?.(next);
    }}
  >
    <BitsSelect.Trigger
      id={selectId}
      aria-invalid={errors.length > 0 ? "true" : "false"}
      aria-describedby={errorId}
      class="flex h-10 w-full cursor-pointer items-center justify-between gap-2 rounded-md border bg-ygg-surface px-3 text-sm transition focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-60 {errors.length > 0 ? 'border-ygg-danger focus:border-ygg-danger focus:ring-ygg-danger/25' : 'border-ygg-border focus:border-ygg-border-focus focus:ring-ygg-border-focus/25'}"
    >
      <span class="truncate {selectedLabel ? 'text-ygg-text' : 'text-ygg-text-muted'}">
        {selectedLabel || placeholder}
      </span>
      <Icon name="chevron-down" size={14} class="text-ygg-text-muted" />
    </BitsSelect.Trigger>

    <BitsSelect.Portal>
      <BitsSelect.Content
        sideOffset={4}
        class="z-50 min-w-[var(--bits-select-anchor-width)] rounded-md border border-ygg-border bg-ygg-surface p-1 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
      >
        <BitsSelect.Viewport class="max-h-60 overflow-y-auto">
          {#each options as opt (opt.value)}
            <BitsSelect.Item
              value={opt.value}
              label={opt.label}
              disabled={opt.disabled}
              class="flex cursor-pointer items-center justify-between rounded px-2.5 py-2 text-sm text-ygg-text outline-none data-[disabled]:cursor-not-allowed data-[disabled]:opacity-50 data-[highlighted]:bg-ygg-surface-muted data-[selected]:bg-ygg-primary-subtle data-[selected]:font-medium data-[selected]:text-ygg-primary"
            >
              {#snippet children({ selected })}
                <span class="truncate">{opt.label}</span>
                {#if selected}
                  <Icon name="check" size={14} class="text-ygg-primary" />
                {/if}
              {/snippet}
            </BitsSelect.Item>
          {/each}
        </BitsSelect.Viewport>
      </BitsSelect.Content>
    </BitsSelect.Portal>
  </BitsSelect.Root>

  {#if errors.length > 0}
    <ul id={errorId} class="flex flex-col gap-1">
      {#each errors as errMsg, idx (`${idx}-${errMsg}`)}
        <li class="rounded bg-ygg-danger-bg px-2.5 py-1 text-xs font-medium text-ygg-danger">
          {errMsg}
        </li>
      {/each}
    </ul>
  {/if}
</div>
