<script lang="ts">
  import { Tabs } from "bits-ui";
  import type { FormSchema } from "$gen/ygg/ui/v1/schema_pb";
  import type { EntityTab } from "$lib/contracts";
  import { translate } from "$lib/locale/i18n";
  import DynamicGrid from "./DynamicGrid.svelte";
  import {
    filterPermittedTabs,
    formatDetailFieldValue,
    isDetailNumericField,
    resolveBuiltinOrFallback,
    STATUS_BADGE_CLASSES,
    type BuiltinResolution,
    type DetailStatusVariant,
  } from "./detail-utils";
  import { getFieldLabel, groupFormFields } from "./form-utils";
  import { isBuiltinActionPermitted } from "./grid-utils";

  interface StatusBadge {
    label: string;
    variant?: DetailStatusVariant;
  }

  interface Props {
    title: string;
    code?: string;
    status?: StatusBadge;
    schema: FormSchema;
    record: Record<string, unknown>;
    tabs?: EntityTab[];
    grantedPermissions?: string[];
    onEdit?: () => void;
    onDelete?: () => void;
    onPrint?: () => void;
  }

  let {
    title,
    code,
    status,
    schema,
    record,
    tabs = [],
    grantedPermissions = [],
    onEdit,
    onDelete,
    onPrint,
  }: Props = $props();

  const sections = $derived(groupFormFields(schema));
  const permittedTabs = $derived(filterPermittedTabs(tabs, grantedPermissions));

  const canEdit = $derived(
    Boolean(onEdit) && isBuiltinActionPermitted(schema.name, "edit", grantedPermissions),
  );
  const canPrint = $derived(
    isBuiltinActionPermitted(schema.name, "print", grantedPermissions),
  );
  const canDelete = $derived(
    Boolean(onDelete) && isBuiltinActionPermitted(schema.name, "delete", grantedPermissions),
  );

  let activeTabId = $state("");
  let builtinResolutions = $state<Record<string, BuiltinResolution>>({});
  let copiedCode = $state(false);
  let copyTimer: ReturnType<typeof setTimeout> | null = null;

  $effect(() => {
    const list = permittedTabs;
    if (list.length === 0) {
      activeTabId = "";
      return;
    }
    if (!list.some((t) => t.id === activeTabId)) {
      activeTabId = list[0].id;
    }
  });

  $effect(() => {
    const builtinTabs = permittedTabs.filter((t) => t.renderMode === "builtin");
    const fallbackSchema = schema;
    if (builtinTabs.length === 0) {
      builtinResolutions = {};
      return;
    }

    let cancelled = false;
    void (async () => {
      const entries = await Promise.all(
        builtinTabs.map(async (tab) => {
          const res = await resolveBuiltinOrFallback(
            tab.componentKey,
            tab.schema ?? fallbackSchema,
          );
          return [tab.id, res] as const;
        }),
      );
      if (!cancelled) {
        builtinResolutions = Object.fromEntries(entries);
      }
    })();

    return () => {
      cancelled = true;
    };
  });

  $effect(() => {
    return () => {
      if (copyTimer) clearTimeout(copyTimer);
    };
  });

  async function handleCopyCode() {
    if (!code) return;
    try {
      if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(code);
      }
    } catch {
      // Clipboard may be unavailable in non-secure environments; keep visual indicator.
    }
    copiedCode = true;
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      copiedCode = false;
    }, 2000);
  }

  function handlePrint() {
    if (onPrint) {
      onPrint();
      return;
    }
    if (typeof window !== "undefined" && typeof window.print === "function") {
      window.print();
    }
  }

  function resolveTabRecord(tab: EntityTab): Record<string, unknown> {
    if (tab.data && !Array.isArray(tab.data)) {
      return tab.data;
    }
    return record;
  }

  function resolveTabRows(tab: EntityTab): Record<string, unknown>[] {
    if (Array.isArray(tab.data)) {
      return tab.data;
    }
    return [];
  }
</script>

{#snippet renderSchemaSummary(targetSchema: FormSchema, targetRecord: Record<string, unknown>)}
  {@const targetSections = groupFormFields(targetSchema)}
  <div class="grid grid-cols-1 gap-4">
    {#each targetSections as section (section.group)}
      <section
        data-detail-group={section.group}
        class="rounded-lg border border-ygg-border bg-ygg-surface p-4 shadow-xs"
      >
        <h3 class="mb-3 text-xs font-semibold tracking-wider text-ygg-text-muted uppercase">
          {section.label}
        </h3>
        <dl class="grid grid-cols-1 gap-x-6 gap-y-3 sm:grid-cols-2">
          {#each section.fields as field (field.name)}
            {@const numeric = isDetailNumericField(field)}
            <div class="flex flex-col gap-0.5 border-b border-ygg-border/50 pb-2 last:border-b-0 sm:last:border-b-0">
              <dt class="text-xs font-medium text-ygg-text-muted">
                {getFieldLabel(field)}
              </dt>
              <dd class="text-sm font-medium text-ygg-text {numeric ? 'tabular-nums' : 'break-words'}">
                {formatDetailFieldValue(field, targetRecord)}
              </dd>
            </div>
          {/each}
        </dl>
      </section>
    {/each}
  </div>
{/snippet}

<article class="flex flex-col gap-5" data-detail-schema={schema.name}>
  <!-- Status Header -->
  <header class="flex flex-wrap items-start justify-between gap-4 rounded-lg border border-ygg-border bg-ygg-surface p-4 shadow-xs">
    <div class="flex flex-col gap-2">
      <div class="flex flex-wrap items-center gap-2.5">
        <h1 class="text-xl font-semibold text-ygg-text">{title}</h1>

        {#if code}
          <button
            type="button"
            onclick={handleCopyCode}
            aria-label={translate("ui.detail.copy_code", { code }, `Copy code ${code}`)}
            class="tabular-nums inline-flex cursor-pointer items-center gap-1.5 rounded-full border border-ygg-border bg-ygg-surface-muted px-2.5 py-0.5 text-xs font-semibold text-ygg-text transition hover:border-ygg-primary hover:bg-ygg-primary-subtle hover:text-ygg-primary focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
          >
            <span>{code}</span>
            <span class="text-[11px] text-ygg-text-muted">
              {copiedCode
                ? translate("ui.action.copied", undefined, "Copied")
                : translate("ui.action.copy", undefined, "Copy")}
            </span>
          </button>
        {/if}

        {#if status}
          <span
            class="inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-semibold {STATUS_BADGE_CLASSES[status.variant ?? 'default']}"
          >
            {status.label}
          </span>
        {/if}
      </div>
    </div>

    <div class="ygg-no-print flex flex-wrap items-center gap-2">
      {#if canEdit}
        <button
          type="button"
          onclick={onEdit}
          class="cursor-pointer rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
        >
          {translate("ui.action.edit", undefined, "Edit")}
        </button>
      {/if}
      {#if canPrint}
        <button
          type="button"
          onclick={handlePrint}
          class="cursor-pointer rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
        >
          {translate("ui.action.print", undefined, "Print")}
        </button>
      {/if}
      {#if canDelete}
        <button
          type="button"
          onclick={onDelete}
          class="cursor-pointer rounded-md border border-ygg-danger bg-ygg-danger-bg px-3 py-1.5 text-xs font-semibold text-ygg-danger transition hover:opacity-90 focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
        >
          {translate("ui.action.delete", undefined, "Delete")}
        </button>
      {/if}
    </div>
  </header>

  <!-- Primary Grouped Field Summary -->
  {#if sections.length > 0}
    {@render renderSchemaSummary(schema, record)}
  {/if}

  <!-- Cross-Module Entity Tabs -->
  {#if permittedTabs.length > 0}
    <Tabs.Root
      value={activeTabId}
      onValueChange={(next) => {
        activeTabId = next;
      }}
      class="flex flex-col gap-3"
    >
      <Tabs.List class="ygg-no-print flex flex-wrap gap-1 border-b border-ygg-border">
        {#each permittedTabs as tab (tab.id)}
          <Tabs.Trigger
            value={tab.id}
            class="cursor-pointer border-b-2 border-transparent px-3 py-2 text-sm font-medium text-ygg-text-muted transition hover:text-ygg-text focus:outline-none data-[state=active]:border-ygg-primary data-[state=active]:text-ygg-primary"
          >
            {tab.label}
          </Tabs.Trigger>
        {/each}
      </Tabs.List>

      {#each permittedTabs as tab (tab.id)}
        <Tabs.Content value={tab.id} class="focus:outline-none">
          {#if tab.renderMode === "builtin"}
            {@const resolution = builtinResolutions[tab.id]}
            {#if !resolution}
              <div class="rounded-lg border border-ygg-border bg-ygg-surface p-4 text-sm text-ygg-text-muted">
                {translate("ui.detail.loading_tab", undefined, "Loading view...")}
              </div>
            {:else if resolution.mode === "builtin"}
              {@const BuiltinComp = resolution.component}
              <BuiltinComp
                {record}
                data={tab.data}
                schema={tab.schema ?? schema}
                {grantedPermissions}
              />
            {:else}
              <div class="flex flex-col gap-3">
                <div
                  role="status"
                  class="rounded-md border border-ygg-warning bg-ygg-warning-bg px-3 py-2 text-xs font-medium text-ygg-warning"
                >
                  {resolution.message}
                </div>
                {#if tab.gridSchema}
                  <DynamicGrid
                    schema={tab.gridSchema}
                    rows={resolveTabRows(tab)}
                    {grantedPermissions}
                  />
                {:else}
                  {@render renderSchemaSummary(resolution.fallbackSchema, resolveTabRecord(tab))}
                {/if}
              </div>
            {/if}
          {:else if tab.gridSchema}
            <DynamicGrid
              schema={tab.gridSchema}
              rows={resolveTabRows(tab)}
              {grantedPermissions}
            />
          {:else}
            {@render renderSchemaSummary(tab.schema ?? schema, resolveTabRecord(tab))}
          {/if}
        </Tabs.Content>
      {/each}
    </Tabs.Root>
  {/if}
</article>
