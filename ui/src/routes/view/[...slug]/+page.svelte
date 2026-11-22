<script lang="ts">
  import type { Component } from "svelte";
  import { untrack } from "svelte";
  import { fromJson, toJson, type JsonObject } from "@bufbuild/protobuf";
  import { page } from "$app/state";
  import { RenderMode, type NavItem } from "$gen/ygg/shell/v1/shell_pb";
  import {
    FormSchemaSchema,
    GridSchemaSchema,
    type FormSchema,
    type GridSchema,
  } from "$gen/ygg/ui/v1/schema_pb";
  import { DynamicDetail, DynamicForm, DynamicGrid } from "$lib/components/dynamic";
  import { Badge, Button, Card, EmptyState, Icon, Skeleton } from "$lib/components/ui";
  import { getCachedSchema, putCachedSchema } from "$lib/cache/offline-store";
  import { loadBuiltinComponent } from "$lib/component-registry";
  import type { SchemaBundle } from "$lib/contracts";
  import { translate } from "$lib/locale/i18n";
  import { fetchSchemaBundle, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";

  function findMatchingNavItem(items: NavItem[], pathname: string, slug: string): NavItem | null {
    const cleanSlug = slug.replace(/^\/+/, "");
    for (const item of items) {
      const route = item.route.replace(/\/+$/, "");
      if (
        (route && route === pathname.replace(/\/+$/, "")) ||
        item.id === cleanSlug ||
        item.schemaName === cleanSlug
      ) {
        return item;
      }
      if (item.children.length > 0) {
        const childMatch = findMatchingNavItem(item.children, pathname, slug);
        if (childMatch) return childMatch;
      }
    }
    return null;
  }

  const slug = $derived(page.params.slug ?? "");
  const activeLocale = $derived(authStore.locale);
  const navItem = $derived(
    findMatchingNavItem(shellStore.manifest?.navigation ?? [], page.url.pathname, slug),
  );

  let loadingView = $state(false);
  let loadedBuiltin = $state<Component<any> | null>(null);
  let fallbackBanner = $state("");
  let schemaBundle = $state<SchemaBundle | null>(null);
  let staleCacheBanner = $state(false);

  let viewMode = $state<"grid" | "form" | "detail">("grid");
  let rows = $state<Record<string, unknown>[]>([]);
  let selectedRecord = $state<Record<string, unknown> | null>(null);
  let editingRecord = $state<Record<string, unknown> | null>(null);

  async function loadSchemaForName(schemaName: string, signal: { cancelled: boolean }) {
    const cached = await getCachedSchema(schemaName);
    if (signal.cancelled) return;

    try {
      const res = await fetchSchemaBundle(schemaName, authStore.accessToken, cached?.etag);
      if (signal.cancelled) return;

      if (res.notModified && cached) {
        schemaBundle = {
          name: cached.name,
          etag: cached.etag,
          form: fromJson(FormSchemaSchema, cached.formJson, { ignoreUnknownFields: true }) as FormSchema,
          grid: fromJson(GridSchemaSchema, cached.gridJson, { ignoreUnknownFields: true }) as GridSchema,
        };
        staleCacheBanner = false;
        return;
      }

      if (!res.notModified) {
        schemaBundle = res.bundle;
        staleCacheBanner = false;
        await putCachedSchema({
          name: res.bundle.name,
          etag: res.bundle.etag,
          formJson: toJson(FormSchemaSchema, res.bundle.form) as JsonObject,
          gridJson: toJson(GridSchemaSchema, res.bundle.grid) as JsonObject,
          updatedAt: new Date().toISOString(),
        });
      }
    } catch (err) {
      if (signal.cancelled) return;
      if (cached) {
        schemaBundle = {
          name: cached.name,
          etag: cached.etag,
          form: fromJson(FormSchemaSchema, cached.formJson, { ignoreUnknownFields: true }) as FormSchema,
          grid: fromJson(GridSchemaSchema, cached.gridJson, { ignoreUnknownFields: true }) as GridSchema,
        };
        staleCacheBanner = true;
      } else {
        handleRpcError(err);
      }
    }
  }

  $effect(() => {
    const item = navItem;
    if (!item) {
      loadedBuiltin = null;
      fallbackBanner = "";
      schemaBundle = null;
      return;
    }

    const signal = { cancelled: false };
    loadedBuiltin = null;
    fallbackBanner = "";
    schemaBundle = null;
    staleCacheBanner = false;
    viewMode = "grid";
    selectedRecord = null;
    editingRecord = null;

    untrack(async () => {
      loadingView = true;
      try {
        if (item.renderMode === RenderMode.BUILTIN) {
          const comp = await loadBuiltinComponent(item.componentKey);
          if (signal.cancelled) return;
          if (comp) {
            loadedBuiltin = comp;
            return;
          }
          fallbackBanner = translate(
            "ui.view.builtin_fallback",
            { key: item.componentKey || item.id },
            undefined,
            activeLocale,
          );
        }

        if (item.schemaName) {
          await loadSchemaForName(item.schemaName, signal);
        }
      } finally {
        if (!signal.cancelled) {
          loadingView = false;
        }
      }
    });

    return () => {
      signal.cancelled = true;
    };
  });

  function handleFormSubmit(payload: JsonObject) {
    if (editingRecord) {
      const idx = rows.indexOf(editingRecord);
      if (idx >= 0) {
        rows = rows.map((r, i) => (i === idx ? { ...r, ...payload } : r));
      }
      editingRecord = null;
    } else {
      rows = [{ id: crypto.randomUUID?.() ?? String(rows.length + 1), ...payload }, ...rows];
    }
    viewMode = "grid";
  }
</script>

<div class="flex flex-col gap-5">
  {#if shellStore.loading && !shellStore.manifest}
    <Skeleton variant="table" rows={5} />
  {:else if !navItem}
    <EmptyState
      icon="file-text"
      title={translate("ui.view.no_route", {}, undefined, activeLocale)}
      actionLabel={translate("ui.action.back_home", {}, undefined, activeLocale)}
      onaction={() => {
        window.location.href = "/";
      }}
    />
  {:else}
    <header class="flex flex-wrap items-center justify-between gap-4">
      <div>
        <div class="flex items-center gap-2 text-xs text-ygg-text-muted">
          <span>{navItem.module || "Workspace"}</span>
          <span aria-hidden="true">/</span>
          <span class="font-medium text-ygg-text">
            {translate(navItem.i18nKey, {}, navItem.label, activeLocale)}
          </span>
        </div>
        <h1 class="mt-1 text-2xl font-bold tracking-tight text-ygg-text">
          {translate(navItem.i18nKey, {}, navItem.label, activeLocale)}
        </h1>
      </div>

      {#if schemaBundle && !loadedBuiltin}
        <div class="flex items-center gap-2">
          <Button
            variant={viewMode === "grid" ? "primary" : "secondary"}
            size="sm"
            onclick={() => {
              viewMode = "grid";
            }}
          >
            Browse
          </Button>
          <Button
            variant={viewMode === "form" ? "primary" : "secondary"}
            size="sm"
            onclick={() => {
              editingRecord = null;
              viewMode = "form";
            }}
          >
            <Icon name="plus" size={14} />
            <span>Create</span>
          </Button>
        </div>
      {/if}
    </header>

    {#if fallbackBanner}
      <div
        role="status"
        class="flex items-center gap-2.5 rounded-lg border border-ygg-warning/40 bg-ygg-warning-bg px-4 py-3 text-xs font-medium text-ygg-warning"
      >
        <Icon name="alert-triangle" size={16} />
        <span>{fallbackBanner}</span>
      </div>
    {/if}

    {#if staleCacheBanner}
      <div
        role="status"
        class="flex items-center justify-between gap-3 rounded-lg border border-ygg-border bg-ygg-surface-muted px-4 py-2.5 text-xs text-ygg-text-muted"
      >
        <span>{translate("shell.sync.stale", {}, undefined, activeLocale)}</span>
        <Badge variant="warning" size="sm">Offline Cache</Badge>
      </div>
    {/if}

    {#if loadingView}
      <Skeleton variant="table" rows={5} />
    {:else if loadedBuiltin}
      {@const BuiltinComp = loadedBuiltin}
      <BuiltinComp {navItem} />
    {:else if schemaBundle}
      {#if viewMode === "form"}
        <Card title={schemaBundle.form.name} padding="md">
          <DynamicForm
            schema={schemaBundle.form}
            initialValues={editingRecord ?? {}}
            onsubmit={handleFormSubmit}
            oncancel={() => {
              editingRecord = null;
              viewMode = "grid";
            }}
          />
        </Card>
      {:else if viewMode === "detail" && selectedRecord}
        <DynamicDetail
          title={String(selectedRecord.title ?? selectedRecord.name ?? schemaBundle.form.name)}
          code={typeof selectedRecord.code === "string"
            ? selectedRecord.code
            : typeof selectedRecord.ticketNumber === "string"
              ? selectedRecord.ticketNumber
              : undefined}
          schema={schemaBundle.form}
          record={selectedRecord}
          grantedPermissions={shellStore.manifest?.grantedPermissions ?? []}
          onEdit={() => {
            editingRecord = selectedRecord;
            viewMode = "form";
          }}
        />
      {:else}
        <DynamicGrid
          schema={schemaBundle.grid}
          {rows}
          grantedPermissions={shellStore.manifest?.grantedPermissions ?? []}
          onOpenDetail={(row) => {
            selectedRecord = row;
            viewMode = "detail";
          }}
          onEdit={(row) => {
            editingRecord = row;
            viewMode = "form";
          }}
        />
      {/if}
    {:else}
      <EmptyState
        icon="file-text"
        title={translate("ui.empty.default_title", {}, undefined, activeLocale)}
        description={navItem.componentKey || navItem.schemaName || navItem.route}
      />
    {/if}
  {/if}
</div>
