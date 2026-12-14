<script lang="ts">
  import { tick, untrack, type Component } from "svelte";
  import type { JsonObject } from "@bufbuild/protobuf";
  import { Button, Checkbox, Select, Switch } from "bits-ui";
  import type { FieldSchema, FormSchema } from "$gen/ygg/ui/v1/schema_pb";
  import {
    deleteFormDraft,
    getFormDraft,
    putFormDraft,
    type FormDraftRecord,
  } from "$lib/cache/offline-store";
  import YggBarcode from "$lib/components/barcode/YggBarcode.svelte";
  import type { FieldErrorInfo, FormWidgetProps } from "$lib/contracts";
  import { translate } from "$lib/locale/i18n";
  import {
    buildFormPayload,
    buildSectionRenderItems,
    formatFieldErrorMessage,
    getEnumOptionLabel,
    getFieldLabel,
    groupFormFields,
    guardDecimalFields,
    initFormState,
    mergeFieldErrors,
    resolveWidgetComponent,
    resolveWidgetKind,
    validateFieldValue,
    validateFormValues,
  } from "./form-utils";

  interface Props {
    schema: FormSchema;
    initialValues?: Record<string, unknown>;
    fieldErrors?: Record<string, FieldErrorInfo[]>;
    submitting?: boolean;
    widgetRegistry?: Record<string, Component<FormWidgetProps>>;
    submitLabel?: string;
    draftKey?: string;
    autoSaveDraft?: boolean;
    onsubmit: (payload: JsonObject) => Promise<void> | void;
    oncancel?: () => void;
  }

  let {
    schema,
    initialValues = {},
    fieldErrors = {},
    submitting = false,
    widgetRegistry = {},
    submitLabel,
    draftKey,
    autoSaveDraft = true,
    onsubmit,
    oncancel,
  }: Props = $props();

  const KNOWN_WIDGETS = new Set([
    "text",
    "textarea",
    "select",
    "switch",
    "checkbox",
    "number",
    "decimal",
    "datetime",
    "qrcode",
    "barcode_code128",
  ]);

  const formUid = $props.id();

  let values = $state<Record<string, unknown>>({});
  let activeOneofs = $state<Record<string, string>>({});
  let clientErrors = $state<Record<string, FieldErrorInfo[]>>({});
  let liveAnnouncement = $state("");
  let formEl = $state<HTMLFormElement | null>(null);
  let pendingDraft = $state<FormDraftRecord | null>(null);
  let initialSnapshot = $state("");
  let draftTimer: ReturnType<typeof setTimeout> | undefined;

  const resolvedDraftKey = $derived(
    autoSaveDraft ? (draftKey ?? (schema.name ? `draft:${schema.name}` : "")) : "",
  );

  const sections = $derived(groupFormFields(schema));
  const resolvedSubmitLabel = $derived(
    submitLabel ?? translate("ui.action.save", undefined, "Save"),
  );

  $effect(() => {
    const currentSchema = schema;
    const currentInitial = initialValues;
    const key = resolvedDraftKey;
    untrack(() => {
      const initialized = initFormState(currentSchema, currentInitial);
      values = initialized.values;
      activeOneofs = initialized.activeOneofs;
      initialSnapshot = JSON.stringify({ values: initialized.values, activeOneofs: initialized.activeOneofs });
      clientErrors = {};
      liveAnnouncement = "";
      pendingDraft = null;
      if (key) {
        void getFormDraft(key).then((found) => {
          if (found) pendingDraft = found;
        });
      }
    });
  });

  $effect(() => {
    const key = resolvedDraftKey;
    if (!key || !initialSnapshot) return;
    const snap = JSON.stringify({ values, activeOneofs });
    if (snap === initialSnapshot) return;
    if (draftTimer) clearTimeout(draftTimer);
    const schemaName = schema.name;
    const vClone = $state.snapshot(values);
    const oClone = $state.snapshot(activeOneofs);
    draftTimer = setTimeout(() => {
      void putFormDraft({
        key,
        schemaName,
        values: vClone,
        activeOneofs: oClone,
        updatedAt: new Date().toISOString(),
      });
    }, 800);
    return () => {
      if (draftTimer) clearTimeout(draftTimer);
    };
  });

  function restorePendingDraft() {
    if (!pendingDraft) return;
    values = { ...values, ...pendingDraft.values };
    activeOneofs = { ...activeOneofs, ...pendingDraft.activeOneofs };
    pendingDraft = null;
  }

  function discardPendingDraft() {
    pendingDraft = null;
    if (resolvedDraftKey) {
      void deleteFormDraft(resolvedDraftKey);
    }
  }

  $effect(() => {
    const currentServerErrors = fieldErrors;
    const hasErrors = Object.values(currentServerErrors).some((list) => list && list.length > 0);
    if (!hasErrors) {
      return;
    }
    untrack(() => {
      void announceAndFocusFirstInvalid(currentServerErrors);
    });
  });

  function inputIdFor(fieldName: string): string {
    return `${formUid}-field-${fieldName}`;
  }

  function errorIdFor(fieldName: string): string {
    return `${inputIdFor(fieldName)}-error`;
  }

  function handleFieldInput(field: FieldSchema, nextValue: unknown) {
    values[field.name] = nextValue;
    if (clientErrors[field.name]?.length) {
      const nextErrors = { ...clientErrors };
      delete nextErrors[field.name];
      clientErrors = nextErrors;
    }
  }

  function handleFieldBlur(field: FieldSchema) {
    if (field.readonly || field.hidden) {
      return;
    }
    const errs = validateFieldValue(field, values[field.name], activeOneofs);
    const nextErrors = { ...clientErrors };
    if (errs.length > 0) {
      nextErrors[field.name] = errs;
    } else {
      delete nextErrors[field.name];
    }
    clientErrors = nextErrors;
  }

  function selectOneofBranch(oneofName: string, fieldName: string) {
    activeOneofs = { ...activeOneofs, [oneofName]: fieldName };
    const nextErrors = { ...clientErrors };
    for (const field of schema.fields) {
      if (field.oneof === oneofName && field.name !== fieldName) {
        delete nextErrors[field.name];
      }
    }
    clientErrors = nextErrors;
  }

  function addRepeatedItem(field: FieldSchema) {
    if (field.readonly || submitting) {
      return;
    }
    const current = Array.isArray(values[field.name]) ? (values[field.name] as unknown[]) : [];
    const emptyItem = field.protoType === "bool" ? false : "";
    handleFieldInput(field, [...current, emptyItem]);
  }

  function updateRepeatedItem(field: FieldSchema, index: number, nextItemValue: unknown) {
    if (field.readonly || submitting) {
      return;
    }
    const current = Array.isArray(values[field.name]) ? [...(values[field.name] as unknown[])] : [];
    current[index] = nextItemValue;
    handleFieldInput(field, current);
  }

  function removeRepeatedItem(field: FieldSchema, index: number) {
    if (field.readonly || submitting) {
      return;
    }
    const current = Array.isArray(values[field.name]) ? [...(values[field.name] as unknown[])] : [];
    current.splice(index, 1);
    handleFieldInput(field, current);
  }

  function getMergedErrors(field: FieldSchema): FieldErrorInfo[] {
    return mergeFieldErrors(field, fieldErrors, clientErrors);
  }

  async function announceAndFocusFirstInvalid(combinedSource?: Record<string, FieldErrorInfo[]>) {
    let firstInvalidField: FieldSchema | undefined;
    let totalErrors = 0;

    for (const section of sections) {
      for (const field of section.fields) {
        const merged = combinedSource
          ? mergeFieldErrors(field, combinedSource, clientErrors)
          : getMergedErrors(field);
        if (merged.length > 0) {
          totalErrors += merged.length;
          if (!firstInvalidField) {
            firstInvalidField = field;
          }
        }
      }
    }

    if (!firstInvalidField) {
      liveAnnouncement = "";
      return;
    }

    const firstLabel = getFieldLabel(firstInvalidField);
    liveAnnouncement = translate(
      "ui.form.validation_summary",
      { count: totalErrors, field: firstLabel },
      `Form has ${totalErrors} validation error(s). Focus moved to ${firstLabel}.`,
    );

    await tick();
    const targetId = inputIdFor(firstInvalidField.name);
    const selector =
      typeof CSS !== "undefined" && typeof CSS.escape === "function"
        ? `#${CSS.escape(targetId)}`
        : `[id="${targetId.replace(/"/g, '\\"')}"]`;
    const el = formEl?.querySelector<HTMLElement>(selector) ?? null;
    el?.focus();
  }

  async function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    if (submitting) {
      return;
    }

    const validationErrors = validateFormValues(schema, values, activeOneofs);
    const decimalCheck = guardDecimalFields(schema, values, activeOneofs);

    const combinedClientErrors: Record<string, FieldErrorInfo[]> = { ...validationErrors };
    if (!decimalCheck.ok) {
      for (const [key, decErrs] of Object.entries(decimalCheck.errors)) {
        const existing = combinedClientErrors[key] ?? [];
        const missing = decErrs.filter(
          (candidate) => !existing.some((e) => e.code === candidate.code && e.message === candidate.message),
        );
        combinedClientErrors[key] = [...existing, ...missing];
      }
    }

    clientErrors = combinedClientErrors;

    if (Object.keys(combinedClientErrors).length > 0 || !decimalCheck.ok) {
      await announceAndFocusFirstInvalid();
      return;
    }

    liveAnnouncement = "";
    const payload = buildFormPayload(schema, values, activeOneofs);
    await onsubmit(payload);
    if (resolvedDraftKey) {
      await deleteFormDraft(resolvedDraftKey);
    }
    pendingDraft = null;
  }

  function selectedEnumText(field: FieldSchema, current: unknown): string {
    const str = typeof current === "string" ? current : "";
    const found = field.enumOptions.find((opt) => opt.value === str);
    if (found) {
      return getEnumOptionLabel(found);
    }
    return field.placeholder || translate("ui.form.select_placeholder", { label: getFieldLabel(field) }, `Select ${getFieldLabel(field)}`);
  }
</script>

{#snippet renderControl(field: FieldSchema, errs: FieldErrorInfo[])}
  {@const inputId = inputIdFor(field.name)}
  {@const errorId = errs.length > 0 ? errorIdFor(field.name) : undefined}
  {@const hasError = errs.length > 0}
  {@const widget = resolveWidgetKind(field)}
  {@const CustomWidget = resolveWidgetComponent(field, widgetRegistry)}
  {@const isFallback = !CustomWidget && !KNOWN_WIDGETS.has(widget)}
  {@const isDisabled = field.readonly || submitting}

  {#if CustomWidget}
    <CustomWidget
      {field}
      value={values[field.name]}
      errors={errs}
      disabled={isDisabled}
      {inputId}
      {errorId}
      onChange={(nextValue) => handleFieldInput(field, nextValue)}
      onBlur={() => handleFieldBlur(field)}
    />
  {:else if field.repeated}
    {@const items = Array.isArray(values[field.name]) ? (values[field.name] as unknown[]) : []}
    <div
      id={inputId}
      tabindex="-1"
      aria-invalid={hasError ? "true" : "false"}
      aria-describedby={errorId}
      class="flex flex-col gap-2 rounded-md border bg-ygg-surface p-3 {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
    >
      {#if items.length === 0}
        <p class="text-xs text-ygg-text-muted">
          {translate("ui.form.repeated_empty", undefined, "No items added yet.")}
        </p>
      {/if}
      {#each items as item, idx (`${field.name}-${idx}`)}
        <div class="flex items-center gap-2">
          {#if field.protoType === "bool"}
            <Checkbox.Root
              checked={Boolean(item)}
              onCheckedChange={(checked) => updateRepeatedItem(field, idx, Boolean(checked))}
              disabled={isDisabled}
              aria-label={`${getFieldLabel(field)} #${idx + 1}`}
              class="flex h-4 w-4 shrink-0 items-center justify-center rounded border border-ygg-border bg-ygg-surface text-ygg-primary-fg data-[state=checked]:border-ygg-primary data-[state=checked]:bg-ygg-primary disabled:cursor-not-allowed disabled:opacity-60"
            >
              {#snippet children({ checked })}
                {#if checked}
                  <span class="text-xs leading-none" aria-hidden="true">✓</span>
                {/if}
              {/snippet}
            </Checkbox.Root>
          {:else}
            <input
              type={widget === "number" ? "number" : widget === "datetime" ? "datetime-local" : "text"}
              inputmode={widget === "decimal" ? "decimal" : undefined}
              readonly={field.readonly}
              disabled={submitting}
              placeholder={field.placeholder}
              aria-label={`${getFieldLabel(field)} #${idx + 1}`}
              value={item == null ? "" : String(item)}
              oninput={(e) => updateRepeatedItem(field, idx, e.currentTarget.value)}
              onblur={() => handleFieldBlur(field)}
              class="w-full rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus read-only:cursor-not-allowed read-only:bg-ygg-surface-muted {widget === 'number' || widget === 'decimal' || widget === 'datetime' ? 'tabular-nums' : ''}"
            />
          {/if}
          {#if !field.readonly}
            <button
              type="button"
              disabled={submitting}
              onclick={() => removeRepeatedItem(field, idx)}
              aria-label={translate("ui.form.remove_item", { index: idx + 1 }, `Remove item ${idx + 1}`)}
              class="inline-flex shrink-0 cursor-pointer items-center rounded border border-ygg-border bg-ygg-surface-muted px-2 py-1 text-xs font-medium text-ygg-text-muted transition hover:border-ygg-danger hover:bg-ygg-danger-bg hover:text-ygg-danger disabled:cursor-not-allowed disabled:opacity-50"
            >
              {translate("ui.action.remove", undefined, "Remove")}
            </button>
          {/if}
        </div>
      {/each}
      {#if !field.readonly}
        <div>
          <button
            type="button"
            disabled={submitting}
            onclick={() => addRepeatedItem(field)}
            class="inline-flex cursor-pointer items-center rounded border border-ygg-border bg-ygg-surface-muted px-2.5 py-1 text-xs font-medium text-ygg-text transition hover:border-ygg-primary hover:bg-ygg-primary-subtle hover:text-ygg-primary disabled:cursor-not-allowed disabled:opacity-50"
          >
            + {translate("ui.form.add_item", { label: getFieldLabel(field) }, `Add ${getFieldLabel(field)}`)}
          </button>
        </div>
      {/if}
    </div>
  {:else if widget === "select"}
    <Select.Root
      type="single"
      value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
      onValueChange={(next) => {
        handleFieldInput(field, next);
        handleFieldBlur(field);
      }}
      disabled={isDisabled}
      items={field.enumOptions.map((opt) => ({ value: opt.value, label: getEnumOptionLabel(opt) }))}
    >
      <Select.Trigger
        id={inputId}
        data-field-input={field.name}
        aria-invalid={hasError ? "true" : "false"}
        aria-describedby={errorId}
        class="flex w-full items-center justify-between rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text transition focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus disabled:cursor-not-allowed disabled:bg-ygg-surface-muted disabled:opacity-70 {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
      >
        <span class={values[field.name] ? "text-ygg-text" : "text-ygg-text-muted"}>
          {selectedEnumText(field, values[field.name])}
        </span>
        <span class="text-xs text-ygg-text-muted" aria-hidden="true">▼</span>
      </Select.Trigger>
      <Select.Portal>
        <Select.Content
          sideOffset={4}
          class="z-50 min-w-[var(--bits-select-anchor-width)] rounded-md border border-ygg-border bg-ygg-surface p-1 shadow-md"
        >
          <Select.Viewport>
            {#each field.enumOptions as opt (opt.value)}
              <Select.Item
                value={opt.value}
                label={getEnumOptionLabel(opt)}
                data-select-option={opt.value}
                class="flex cursor-pointer items-center justify-between rounded px-2.5 py-1.5 text-sm text-ygg-text outline-none data-[highlighted]:bg-ygg-surface-muted data-[selected]:font-semibold data-[selected]:text-ygg-primary"
              >
                {#snippet children({ selected })}
                  <span>{getEnumOptionLabel(opt)}</span>
                  {#if selected}
                    <span class="text-xs text-ygg-primary" aria-hidden="true">✓</span>
                  {/if}
                {/snippet}
              </Select.Item>
            {/each}
          </Select.Viewport>
        </Select.Content>
      </Select.Portal>
    </Select.Root>
  {:else if widget === "switch"}
    <div class="flex items-center justify-between rounded-md border bg-ygg-surface px-3 py-2 {hasError ? 'border-ygg-danger' : 'border-ygg-border'}">
      <span class="text-xs text-ygg-text-muted">
        {Boolean(values[field.name])
          ? translate("ui.common.enabled", undefined, "Enabled")
          : translate("ui.common.disabled", undefined, "Disabled")}
      </span>
      <Switch.Root
        id={inputId}
        data-field-input={field.name}
        checked={Boolean(values[field.name])}
        onCheckedChange={(checked) => {
          handleFieldInput(field, checked);
          handleFieldBlur(field);
        }}
        disabled={isDisabled}
        aria-invalid={hasError ? "true" : "false"}
        aria-describedby={errorId}
        class="relative inline-flex h-6 w-11 shrink-0 cursor-pointer items-center rounded-full border border-ygg-border bg-ygg-surface-muted transition-colors focus:outline-none focus:ring-2 focus:ring-ygg-border-focus data-[state=checked]:border-ygg-primary data-[state=checked]:bg-ygg-primary disabled:cursor-not-allowed disabled:opacity-60"
      >
        <Switch.Thumb
          class="pointer-events-none block h-5 w-5 translate-x-0.5 rounded-full bg-ygg-surface shadow-sm transition-transform data-[state=checked]:translate-x-5"
        />
      </Switch.Root>
    </div>
  {:else if widget === "checkbox"}
    <div class="flex items-center gap-2.5 rounded-md border bg-ygg-surface px-3 py-2 {hasError ? 'border-ygg-danger' : 'border-ygg-border'}">
      <Checkbox.Root
        id={inputId}
        data-field-input={field.name}
        checked={Boolean(values[field.name])}
        onCheckedChange={(checked) => {
          handleFieldInput(field, Boolean(checked));
          handleFieldBlur(field);
        }}
        disabled={submitting}
        readonly={field.readonly}
        aria-invalid={hasError ? "true" : "false"}
        aria-describedby={errorId}
        class="flex h-4 w-4 shrink-0 items-center justify-center rounded border border-ygg-border bg-ygg-surface text-ygg-primary-fg focus:outline-none focus:ring-2 focus:ring-ygg-border-focus data-[state=checked]:border-ygg-primary data-[state=checked]:bg-ygg-primary disabled:cursor-not-allowed disabled:opacity-60"
      >
        {#snippet children({ checked })}
          {#if checked}
            <span class="text-xs leading-none" aria-hidden="true">✓</span>
          {/if}
        {/snippet}
      </Checkbox.Root>
      <label for={inputId} class="cursor-pointer text-sm font-medium text-ygg-text">
        {getFieldLabel(field)}
        {#if field.required}
          <span class="text-ygg-danger" aria-hidden="true">*</span>
        {/if}
      </label>
    </div>
  {:else if widget === "textarea"}
    <textarea
      id={inputId}
      name={field.name}
      data-field-input={field.name}
      rows={3}
      placeholder={field.placeholder}
      readonly={field.readonly}
      disabled={submitting}
      aria-readonly={field.readonly ? "true" : undefined}
      aria-invalid={hasError ? "true" : "false"}
      aria-describedby={errorId}
      value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
      oninput={(e) => handleFieldInput(field, e.currentTarget.value)}
      onblur={() => handleFieldBlur(field)}
      class="w-full rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus read-only:cursor-not-allowed read-only:bg-ygg-surface-muted read-only:text-ygg-text-muted {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
    ></textarea>
  {:else if widget === "number"}
    <input
      type="number"
      id={inputId}
      name={field.name}
      data-field-input={field.name}
      step={field.protoType === "double" || field.protoType === "float" ? "any" : "1"}
      placeholder={field.placeholder}
      readonly={field.readonly}
      disabled={submitting}
      aria-readonly={field.readonly ? "true" : undefined}
      aria-invalid={hasError ? "true" : "false"}
      aria-describedby={errorId}
      value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
      oninput={(e) => handleFieldInput(field, e.currentTarget.value)}
      onblur={() => handleFieldBlur(field)}
      class="tabular-nums w-full rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus read-only:cursor-not-allowed read-only:bg-ygg-surface-muted read-only:text-ygg-text-muted {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
    />
  {:else if widget === "datetime"}
    <input
      type="datetime-local"
      id={inputId}
      name={field.name}
      data-field-input={field.name}
      readonly={field.readonly}
      disabled={submitting}
      aria-readonly={field.readonly ? "true" : undefined}
      aria-invalid={hasError ? "true" : "false"}
      aria-describedby={errorId}
      value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
      oninput={(e) => handleFieldInput(field, e.currentTarget.value)}
      onblur={() => handleFieldBlur(field)}
      class="tabular-nums w-full rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus read-only:cursor-not-allowed read-only:bg-ygg-surface-muted read-only:text-ygg-text-muted {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
    />
  {:else if widget === "qrcode" || widget === "barcode_code128"}
    {@const valStr = typeof values[field.name] === "string" ? String(values[field.name]) : ""}
    <div class="flex flex-col gap-2">
      {#if !field.readonly}
        <input
          type="text"
          id={inputId}
          name={field.name}
          data-field-input={field.name}
          placeholder={field.placeholder}
          disabled={submitting}
          aria-invalid={hasError ? "true" : "false"}
          aria-describedby={errorId}
          value={valStr}
          oninput={(e) => handleFieldInput(field, e.currentTarget.value)}
          onblur={() => handleFieldBlur(field)}
          class="w-full rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
        />
      {/if}
      {#if valStr.trim()}
        <div>
          <YggBarcode
            format={widget === "qrcode" ? "qr" : "code128"}
            content={valStr}
            width={widget === "qrcode" ? 120 : 220}
            height={widget === "qrcode" ? 120 : 72}
          />
        </div>
      {/if}
    </div>
  {:else}
    <input
      type="text"
      id={inputId}
      name={field.name}
      data-field-input={field.name}
      data-fallback-widget={isFallback ? widget : undefined}
      inputmode={widget === "decimal" ? "decimal" : undefined}
      placeholder={field.placeholder}
      readonly={field.readonly}
      disabled={submitting}
      aria-readonly={field.readonly ? "true" : undefined}
      aria-invalid={hasError ? "true" : "false"}
      aria-describedby={errorId}
      value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
      oninput={(e) => handleFieldInput(field, e.currentTarget.value)}
      onblur={() => handleFieldBlur(field)}
      class="w-full rounded-md border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus read-only:cursor-not-allowed read-only:bg-ygg-surface-muted read-only:text-ygg-text-muted {widget === 'decimal' ? 'tabular-nums' : ''} {hasError ? 'border-ygg-danger' : 'border-ygg-border'}"
    />
    {#if isFallback}
      <p class="text-xs text-ygg-warning">
        {translate(
          "ui.form.fallback_widget",
          { widget },
          `Fallback text input rendered for unknown widget "${widget}".`,
        )}
      </p>
    {/if}
  {/if}
{/snippet}

{#snippet renderField(field: FieldSchema)}
  {@const inputId = inputIdFor(field.name)}
  {@const errorId = errorIdFor(field.name)}
  {@const widget = resolveWidgetKind(field)}
  {@const CustomWidget = resolveWidgetComponent(field, widgetRegistry)}
  {@const errs = getMergedErrors(field)}

  <div class="flex flex-col gap-1.5" data-field-wrapper={field.name} data-field-order={field.order}>
    {#if CustomWidget || widget !== "checkbox"}
      <div class="flex items-center justify-between gap-2">
        <label for={inputId} class="text-sm font-medium text-ygg-text">
          {getFieldLabel(field)}
          {#if field.required}
            <span class="text-ygg-danger" aria-hidden="true">*</span>
          {/if}
        </label>
        {#if field.readonly}
          <span class="rounded border border-ygg-border bg-ygg-surface-muted px-1.5 py-0.5 text-[10px] font-semibold tracking-wide text-ygg-text-muted uppercase">
            {translate("ui.readonly", undefined, "READONLY")}
          </span>
        {/if}
      </div>
    {/if}

    {@render renderControl(field, errs)}

    {#if errs.length > 0}
      <ul
        id={errorId}
        data-error-for={field.name}
        class="mt-0.5 flex flex-col gap-1"
      >
        {#each errs as err, idx (`${field.name}-${err.code}-${idx}`)}
          <li class="rounded bg-ygg-danger-bg px-2.5 py-1 text-xs font-medium text-ygg-danger">
            {formatFieldErrorMessage(err)}
          </li>
        {/each}
      </ul>
    {/if}
  </div>
{/snippet}

<form
  bind:this={formEl}
  novalidate
  onsubmit={handleSubmit}
  class="flex flex-col gap-6"
  data-schema-name={schema.name}
>
  <div class="visually-hidden" aria-live="polite" aria-atomic="true">
    {liveAnnouncement}
  </div>

  {#if pendingDraft}
    <div
      role="status"
      data-testid="form-draft-banner"
      class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-ygg-primary/40 bg-ygg-primary-subtle px-4 py-2.5 text-xs text-ygg-text"
    >
      <span>
        {translate(
          "ui.form.draft_found",
          { time: new Date(pendingDraft.updatedAt).toLocaleTimeString() },
          undefined,
        )}
      </span>
      <div class="flex items-center gap-2">
        <button
          type="button"
          onclick={discardPendingDraft}
          class="cursor-pointer rounded border border-ygg-border bg-ygg-surface px-2.5 py-1 font-medium text-ygg-text-muted hover:bg-ygg-surface-muted hover:text-ygg-text"
        >
          {translate("ui.form.draft_discard", undefined, "Discard")}
        </button>
        <button
          type="button"
          onclick={restorePendingDraft}
          class="cursor-pointer rounded bg-ygg-primary px-2.5 py-1 font-medium text-white hover:opacity-90"
        >
          {translate("ui.form.draft_restore", undefined, "Restore Draft")}
        </button>
      </div>
    </div>
  {/if}

  {#each sections as section (section.group)}
    {@const renderItems = buildSectionRenderItems(section.fields)}
    <fieldset
      data-group={section.group}
      class="rounded-lg border border-ygg-border bg-ygg-surface p-4 shadow-xs"
    >
      <legend class="px-1.5 text-xs font-semibold tracking-wider text-ygg-text-muted uppercase">
        {section.label}
      </legend>
      <div class="mt-2 grid grid-cols-1 gap-4">
        {#each renderItems as item (item.kind === "field" ? item.field.name : `oneof-${item.oneofName}`)}
          {#if item.kind === "field"}
            {@render renderField(item.field)}
          {:else}
            {@const selectedBranch = activeOneofs[item.oneofName] ?? item.fields[0]?.name}
            {@const activeField = item.fields.find((f) => f.name === selectedBranch) ?? item.fields[0]}
            <fieldset
              data-oneof-group={item.oneofName}
              class="flex flex-col gap-3 rounded-md border border-ygg-border bg-ygg-surface-muted/40 p-3"
            >
              <legend class="px-1 text-xs font-semibold text-ygg-text-muted">
                {item.label}
              </legend>
              <div
                role="radiogroup"
                aria-label={item.label}
                class="flex flex-wrap gap-1.5"
              >
                {#each item.fields as branch (branch.name)}
                  {@const isSelected = branch.name === activeField?.name}
                  <button
                    type="button"
                    role="radio"
                    aria-checked={isSelected ? "true" : "false"}
                    disabled={submitting}
                    onclick={() => selectOneofBranch(item.oneofName, branch.name)}
                    class="cursor-pointer rounded-md border px-3 py-1 text-xs font-medium transition focus:outline-none focus:ring-2 focus:ring-ygg-border-focus {isSelected
                      ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary'
                      : 'border-ygg-border bg-ygg-surface text-ygg-text-muted hover:text-ygg-text'}"
                  >
                    {getFieldLabel(branch)}
                  </button>
                {/each}
              </div>
              {#if activeField}
                {@render renderField(activeField)}
              {/if}
            </fieldset>
          {/if}
        {/each}
      </div>
    </fieldset>
  {/each}

  <div class="flex items-center justify-end gap-2">
    {#if oncancel}
      <Button.Root
        type="button"
        disabled={submitting}
        onclick={oncancel}
        class="inline-flex cursor-pointer items-center justify-center rounded-md border border-ygg-border bg-ygg-surface px-4 py-2 text-sm font-medium text-ygg-text transition hover:bg-ygg-surface-muted disabled:cursor-not-allowed disabled:opacity-60"
      >
        {translate("ui.action.cancel", undefined, "Cancel")}
      </Button.Root>
    {/if}
    <Button.Root
      type="submit"
      disabled={submitting}
      class="inline-flex cursor-pointer items-center justify-center rounded-md bg-ygg-primary px-4 py-2 text-sm font-semibold text-ygg-primary-fg transition hover:opacity-90 focus:outline-none focus:ring-2 focus:ring-ygg-border-focus disabled:cursor-not-allowed disabled:opacity-60"
    >
      {submitting
        ? translate("ui.form.submitting", undefined, "Submitting...")
        : resolvedSubmitLabel}
    </Button.Root>
  </div>
</form>
