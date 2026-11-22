<script lang="ts">
  import { Label } from "bits-ui";
  import type { Snippet } from "svelte";
  import type { HTMLInputAttributes } from "svelte/elements";
  import { translate } from "$lib/locale/i18n";

  interface Props {
    id?: string;
    name?: string;
    type?: HTMLInputAttributes["type"];
    label?: string;
    value?: string;
    placeholder?: string;
    required?: boolean;
    readonly?: boolean;
    disabled?: boolean;
    errors?: string[];
    hint?: string;
    autocomplete?: HTMLInputAttributes["autocomplete"];
    inputmode?: HTMLInputAttributes["inputmode"];
    class?: string;
    trailing?: Snippet;
    inputRef?: HTMLInputElement | null;
    oninput?: (e: Event & { currentTarget: HTMLInputElement }) => void;
    onblur?: (e: FocusEvent & { currentTarget: HTMLInputElement }) => void;
  }

  let {
    id,
    name,
    type = "text",
    label,
    value = $bindable(""),
    placeholder = "",
    required = false,
    readonly = false,
    disabled = false,
    errors = [],
    hint,
    autocomplete,
    inputmode,
    class: className = "",
    trailing,
    inputRef = $bindable<HTMLInputElement | null>(null),
    oninput,
    onblur,
  }: Props = $props();

  const generatedId = $props.id();
  const inputId = $derived(id ?? generatedId);
  const errorId = $derived(errors.length > 0 ? `${inputId}-errors` : undefined);
  const hintId = $derived(hint && errors.length === 0 ? `${inputId}-hint` : undefined);
</script>

<div class="flex flex-col gap-1.5 {className}">
  {#if label}
    <div class="flex items-center justify-between gap-2">
      <Label.Root for={inputId} class="text-sm font-medium text-ygg-text">
        {label}
        {#if required}
          <span class="text-ygg-danger" aria-hidden="true">*</span>
        {/if}
      </Label.Root>
      {#if readonly}
        <span class="rounded bg-ygg-surface-muted px-1.5 py-0.5 text-[10px] font-semibold tracking-wider text-ygg-text-muted uppercase">
          {translate("ui.readonly")}
        </span>
      {/if}
    </div>
  {/if}

  <div class="relative flex items-center">
    <input
      bind:this={inputRef}
      id={inputId}
      {name}
      {type}
      bind:value
      {placeholder}
      {required}
      {readonly}
      {disabled}
      {autocomplete}
      {inputmode}
      aria-invalid={errors.length > 0 ? "true" : "false"}
      aria-describedby={errorId ?? hintId}
      {oninput}
      {onblur}
      class="h-10 w-full rounded-md border px-3 text-sm text-ygg-text transition placeholder:text-ygg-text-muted focus:outline-none focus:ring-2 disabled:cursor-not-allowed disabled:opacity-60 read-only:bg-ygg-surface-muted read-only:text-ygg-text-muted {trailing ? 'pr-11' : ''} {errors.length > 0 ? 'border-ygg-danger bg-ygg-surface focus:border-ygg-danger focus:ring-ygg-danger/25' : 'border-ygg-border bg-ygg-surface focus:border-ygg-border-focus focus:ring-ygg-border-focus/25'}"
    />
    {#if trailing}
      <div class="absolute right-1.5 flex items-center">
        {@render trailing()}
      </div>
    {/if}
  </div>

  {#if errors.length > 0}
    <ul id={errorId} class="flex flex-col gap-1" data-error-list-for={name ?? inputId}>
      {#each errors as errMsg, idx (`${idx}-${errMsg}`)}
        <li class="rounded bg-ygg-danger-bg px-2.5 py-1 text-xs font-medium text-ygg-danger">
          {errMsg}
        </li>
      {/each}
    </ul>
  {:else if hint}
    <p id={hintId} class="text-xs text-ygg-text-muted">{hint}</p>
  {/if}
</div>
