<script lang="ts">
  import { untrack } from "svelte";
  import type { JsonObject, JsonValue } from "@bufbuild/protobuf";
  import { Button, Checkbox, Label, Select, Switch } from "bits-ui";
  import type { FieldSchema, FormSchema } from "../../gen/ygg/ui/v1/schema_pb";
  import type { FieldErrorInfo } from "../rpc";

  interface Props {
    schema: FormSchema;
    fieldErrors?: Record<string, FieldErrorInfo>;
    submitting?: boolean;
    onsubmit: (payload: JsonObject) => Promise<void> | void;
  }

  let { schema, fieldErrors = {}, submitting = false, onsubmit }: Props = $props();

  const KNOWN_WIDGETS = new Set([
    "text",
    "textarea",
    "select",
    "switch",
    "checkbox",
    "number",
    "decimal",
    "datetime",
  ]);

  let values = $state<Record<string, string | boolean>>({});

  $effect(() => {
    const fields = schema.fields;
    untrack(() => {
      const next: Record<string, string | boolean> = {};
      for (const field of fields) {
        next[field.name] =
          field.name in values
            ? values[field.name]
            : field.protoType === "bool"
              ? false
              : "";
      }
      values = next;
    });
  });

  const sections = $derived.by(() => {
    const visible = schema.fields
      .filter((f) => !f.hidden)
      .slice()
      .sort((a, b) => a.order - b.order || a.number - b.number);

    const grouped = new Map<string, FieldSchema[]>();
    for (const field of visible) {
      const groupName = field.group || "general";
      const list = grouped.get(groupName);
      if (list) {
        list.push(field);
      } else {
        grouped.set(groupName, [field]);
      }
    }

    return Array.from(grouped.entries()).map(([group, fields]) => ({
      group,
      label: group.replace(/[_-]+/g, " ").replace(/\b\w/g, (c) => c.toUpperCase()),
      fields,
    }));
  });

  function resolveWidgetKind(field: FieldSchema): string {
    if (field.widget) {
      return field.widget;
    }
    switch (field.protoType) {
      case "enum":
        return "select";
      case "bool":
        return "switch";
      case "timestamp":
        return "datetime";
      case "int32":
      case "int64":
      case "uint32":
      case "uint64":
      case "double":
        return "number";
      default:
        return "text";
    }
  }

  function buildPayload(): JsonObject {
    const payload: JsonObject = {};

    for (const field of schema.fields) {
      if (field.hidden) {
        continue;
      }

      const raw = values[field.name];
      const key = field.jsonName || field.name;

      if (field.protoType === "bool") {
        payload[key] = typeof raw === "string" ? raw.trim() === "true" : Boolean(raw);
        continue;
      }

      const strVal = typeof raw === "string" ? raw.trim() : "";
      if (strVal === "") {
        continue;
      }

      if (
        field.protoType === "int32" ||
        field.protoType === "uint32" ||
        field.protoType === "double"
      ) {
        const parsed = Number(strVal);
        if (!Number.isNaN(parsed)) {
          payload[key] = parsed;
        }
        continue;
      }

      if (field.protoType === "int64" || field.protoType === "uint64") {
        payload[key] = strVal;
        continue;
      }

      if (field.protoType === "timestamp") {
        const parsedDate = new Date(strVal);
        if (!Number.isNaN(parsedDate.getTime())) {
          payload[key] = parsedDate.toISOString();
        }
        continue;
      }

      payload[key] = strVal as JsonValue;
    }

    return payload;
  }

  async function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    await onsubmit(buildPayload());
  }

  function selectedEnumLabel(field: FieldSchema, current: string | boolean): string {
    const str = typeof current === "string" ? current : "";
    const found = field.enumOptions.find((opt) => opt.value === str);
    return found ? found.label : field.placeholder || `Select ${field.label}`;
  }
</script>

{#snippet renderField(field: FieldSchema)}
  {@const inputId = `field-${field.name}`}
  {@const widget = resolveWidgetKind(field)}
  {@const err = fieldErrors[field.name]}
  {@const isFallback = !KNOWN_WIDGETS.has(widget)}
  {@const errorId = err ? `${inputId}-error` : undefined}

  <div class="flex flex-col gap-1.5" data-field-wrapper={field.name} data-field-order={field.order}>
    {#if widget !== "switch" && widget !== "checkbox"}
      <Label.Root for={inputId} class="text-sm font-medium text-fg">
        {field.label}
        {#if field.required}
          <span class="text-danger" aria-hidden="true">*</span>
        {/if}
      </Label.Root>
    {/if}

    {#if widget === "select"}
      <Select.Root
        type="single"
        value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
        onValueChange={(next) => {
          values[field.name] = next;
        }}
        disabled={field.readonly}
        items={field.enumOptions.map((opt) => ({ value: opt.value, label: opt.label }))}
      >
        <Select.Trigger
          id={inputId}
          data-field-input={field.name}
          aria-invalid={Boolean(err)}
          aria-describedby={errorId}
          class="flex w-full items-center justify-between rounded-md border bg-surface px-3 py-2 text-sm text-fg transition focus:outline-none focus:ring-2 focus:ring-border-focus disabled:cursor-not-allowed disabled:opacity-60 {err ? 'border-danger' : 'border-border'}"
        >
          <span class={values[field.name] ? "text-fg" : "text-fg-muted"}>
            {selectedEnumLabel(field, values[field.name])}
          </span>
          <span class="text-xs text-fg-muted" aria-hidden="true">▼</span>
        </Select.Trigger>
        <Select.Portal>
          <Select.Content
            sideOffset={4}
            class="z-50 min-w-[var(--bits-select-anchor-width)] rounded-md border border-border bg-surface p-1 shadow-lg"
          >
            <Select.Viewport>
              {#each field.enumOptions as opt (opt.value)}
                <Select.Item
                  value={opt.value}
                  label={opt.label}
                  data-select-option={opt.value}
                  class="flex cursor-pointer items-center justify-between rounded px-2.5 py-1.5 text-sm text-fg outline-none data-[highlighted]:bg-surface-muted data-[selected]:font-semibold data-[selected]:text-primary"
                >
                  {#snippet children({ selected })}
                    <span>{opt.label}</span>
                    {#if selected}
                      <span class="text-xs text-primary">✓</span>
                    {/if}
                  {/snippet}
                </Select.Item>
              {/each}
            </Select.Viewport>
          </Select.Content>
        </Select.Portal>
      </Select.Root>
    {:else if widget === "switch"}
      <div class="flex items-center justify-between rounded-md border border-border bg-surface px-3 py-2">
        <Label.Root for={inputId} class="text-sm font-medium text-fg">
          {field.label}
        </Label.Root>
        <Switch.Root
          id={inputId}
          data-field-input={field.name}
          checked={Boolean(values[field.name])}
          onCheckedChange={(checked) => {
            values[field.name] = checked;
          }}
          disabled={field.readonly}
          aria-invalid={Boolean(err)}
          aria-describedby={errorId}
          class="relative inline-flex h-6 w-11 shrink-0 cursor-pointer items-center rounded-full border border-border bg-surface-muted transition-colors data-[state=checked]:bg-primary disabled:cursor-not-allowed disabled:opacity-60"
        >
          <Switch.Thumb
            class="pointer-events-none block h-5 w-5 translate-x-0.5 rounded-full bg-surface shadow transition-transform data-[state=checked]:translate-x-5"
          />
        </Switch.Root>
      </div>
    {:else if widget === "checkbox"}
      <div class="flex items-center gap-2.5 rounded-md border border-border bg-surface px-3 py-2">
        <Checkbox.Root
          id={inputId}
          data-field-input={field.name}
          checked={Boolean(values[field.name])}
          onCheckedChange={(checked) => {
            values[field.name] = Boolean(checked);
          }}
          disabled={field.readonly}
          aria-invalid={Boolean(err)}
          aria-describedby={errorId}
          class="flex h-4 w-4 items-center justify-center rounded border border-border bg-surface text-primary-fg data-[state=checked]:border-primary data-[state=checked]:bg-primary"
        >
          {#snippet children({ checked })}
            {#if checked}
              <span class="text-xs leading-none">✓</span>
            {/if}
          {/snippet}
        </Checkbox.Root>
        <Label.Root for={inputId} class="text-sm font-medium text-fg">
          {field.label}
        </Label.Root>
      </div>
    {:else if widget === "textarea"}
      <textarea
        id={inputId}
        name={field.name}
        data-field-input={field.name}
        rows={3}
        placeholder={field.placeholder}
        readonly={field.readonly}
        aria-invalid={Boolean(err)}
        aria-describedby={errorId}
        value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
        oninput={(e) => {
          values[field.name] = e.currentTarget.value;
        }}
        class="w-full rounded-md border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-muted focus:border-border-focus focus:outline-none focus:ring-2 focus:ring-border-focus read-only:bg-surface-muted {err ? 'border-danger' : 'border-border'}"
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
        aria-invalid={Boolean(err)}
        aria-describedby={errorId}
        value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
        oninput={(e) => {
          values[field.name] = e.currentTarget.value;
        }}
        class="w-full rounded-md border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-muted focus:border-border-focus focus:outline-none focus:ring-2 focus:ring-border-focus read-only:bg-surface-muted {err ? 'border-danger' : 'border-border'}"
      />
    {:else if widget === "datetime"}
      <input
        type="datetime-local"
        id={inputId}
        name={field.name}
        data-field-input={field.name}
        readonly={field.readonly}
        aria-invalid={Boolean(err)}
        aria-describedby={errorId}
        value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
        oninput={(e) => {
          values[field.name] = e.currentTarget.value;
        }}
        class="w-full rounded-md border bg-surface px-3 py-2 text-sm text-fg focus:border-border-focus focus:outline-none focus:ring-2 focus:ring-border-focus read-only:bg-surface-muted {err ? 'border-danger' : 'border-border'}"
      />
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
        aria-invalid={Boolean(err)}
        aria-describedby={errorId}
        value={typeof values[field.name] === "string" ? String(values[field.name]) : ""}
        oninput={(e) => {
          values[field.name] = e.currentTarget.value;
        }}
        class="w-full rounded-md border bg-surface px-3 py-2 text-sm text-fg placeholder:text-fg-muted focus:border-border-focus focus:outline-none focus:ring-2 focus:ring-border-focus read-only:bg-surface-muted {err ? 'border-danger' : 'border-border'}"
      />
      {#if isFallback}
        <p class="text-xs text-warning">
          Fallback text input rendered for unknown widget "{widget}".
        </p>
      {/if}
    {/if}

    {#if err}
      <p
        id={`${inputId}-error`}
        role="alert"
        data-error-for={field.name}
        class="rounded bg-danger-bg px-2 py-1 text-xs font-medium text-danger"
      >
        {err.message}
      </p>
    {/if}
  </div>
{/snippet}

<form novalidate onsubmit={handleSubmit} class="flex flex-col gap-6">
  {#each sections as section (section.group)}
    <fieldset
      data-group={section.group}
      class="rounded-md border border-border bg-surface p-4 shadow-sm"
    >
      <legend class="px-1.5 text-xs font-semibold tracking-wider text-fg-muted uppercase">
        {section.label}
      </legend>
      <div class="mt-2 grid grid-cols-1 gap-4">
        {#each section.fields as field (field.name)}
          {@render renderField(field)}
        {/each}
      </div>
    </fieldset>
  {/each}

  <div class="flex items-center justify-end">
    <Button.Root
      type="submit"
      disabled={submitting}
      class="inline-flex cursor-pointer items-center justify-center rounded-md bg-primary px-4 py-2 text-sm font-semibold text-primary-fg transition hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-60"
    >
      {submitting ? "Submitting..." : "Create Ticket"}
    </Button.Root>
  </div>
</form>
