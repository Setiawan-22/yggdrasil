<script lang="ts" generics="T extends Record<string, unknown> = Record<string, unknown>">
  import { untrack } from "svelte";
  import {
    ColumnPinning,
    ColumnSizing,
    ColumnVisibility,
    createTable,
    getCoreRowModel,
    type ColumnDef,
    type ColumnPinningState,
    type ColumnSizingInfoState,
    type ColumnSizingState,
    type VisibilityState,
  } from "@tanstack/table-core";
  import {
    elementScroll,
    observeElementOffset,
    Virtualizer,
    type VirtualItem,
  } from "@tanstack/virtual-core";
  import { ContextMenu, DropdownMenu } from "bits-ui";
  import { Badge } from "$lib/components/ui";
  import type { GridColumnSchema, GridSchema } from "$gen/ygg/ui/v1/schema_pb";
  import {
    FilterOperator,
    SortDirection,
    type PageInfo,
    type QueryRequest,
  } from "$gen/ygg/query/v1/query_pb";
  import type { GridRowAction } from "$lib/contracts";
  import { translate } from "$lib/locale/i18n";
  import { realtimeStore } from "$lib/stores/realtime.svelte";
  import {
    buildPermittedRowMenuItems,
    buildQueryRequest,
    DEFAULT_PAGE_SIZE,
    exportRowsToCsv,
    FILTER_OPERATOR_OPTIONS,
    formatGridCellValue,
    getColumnLabel,
    getSortedGridColumns,
    isNumericColumn,
    resolveGridCellPresentation,
    resolveInitialColumnVisibility,
    resolveRowValue,
    safeObserveElementRect,
    toggleSortClause,
    type GridFilterInput,
    type GridSortInput,
    type ResolvedRowMenuItem,
  } from "./grid-utils";

  interface Props {
    schema: GridSchema;
    rows: T[];
    pageInfo?: PageInfo;
    loading?: boolean;
    grantedPermissions?: string[];
    rowActions?: GridRowAction<T>[];
    autoRefreshRealtime?: boolean;
    realtimeTopics?: string[];
    getRowId?: (row: T) => string;
    getRowCode?: (row: T) => string;
    onQueryChange?: (req: QueryRequest) => Promise<void> | void;
    onOpenDetail?: (row: T) => void;
    onEdit?: (row: T) => void;
    onDelete?: (row: T) => void;
    onPrintRow?: (row: T) => void;
  }

  let {
    schema,
    rows,
    pageInfo,
    loading = false,
    grantedPermissions = [],
    rowActions = [],
    autoRefreshRealtime = true,
    realtimeTopics = [
      "entity.changed",
      "workflow.updated",
      "workflow.transitioned",
      "workflow.approval.requested",
      "workflow.approval.step_approved",
      "workflow.approval.approved",
      "workflow.approval.rejected",
    ],
    getRowId,
    getRowCode,
    onQueryChange,
    onOpenDetail,
    onEdit,
    onDelete,
    onPrintRow,
  }: Props = $props();

  const gridUid = $props.id();

  const sortedColumns = $derived(getSortedGridColumns(schema));
  const filterableColumns = $derived(sortedColumns.filter((c) => c.filterable && !c.hidden));

  let columnVisibility = $state<VisibilityState>({});
  let columnPinning = $state<ColumnPinningState>({ left: [], right: [] });
  let columnSizing = $state<ColumnSizingState>({});
  let columnSizingInfo = $state<ColumnSizingInfoState>({
    startOffset: null,
    startSize: null,
    deltaOffset: null,
    deltaPercentage: null,
    isResizingColumn: false,
    columnSizingStart: [],
  });

  let searchInput = $state("");
  let filterDrafts = $state<Record<string, { operator: FilterOperator; value: string }>>({});
  let activeFilters = $state<GridFilterInput[]>([]);
  let activeSorts = $state<GridSortInput[]>([]);
  let pageSize = $state<number>(DEFAULT_PAGE_SIZE);
  let multiSortMode = $state(false);
  let showFilterBar = $state(false);
  let showColumnPanel = $state(false);

  let copiedFeedback = $state<string | null>(null);
  let copyTimer: ReturnType<typeof setTimeout> | null = null;
  let searchTimer: ReturnType<typeof setTimeout> | null = null;
  let filterTimer: ReturnType<typeof setTimeout> | null = null;

  let scrollContainerEl = $state<HTMLDivElement | null>(null);
  let virtualVersion = $state(0);

  $effect(() => {
    const cols = sortedColumns;
    untrack(() => {
      columnVisibility = resolveInitialColumnVisibility(cols);
      const nextDrafts: Record<string, { operator: FilterOperator; value: string }> = {};
      for (const col of cols) {
        if (col.filterable && !col.hidden) {
          nextDrafts[col.name] = filterDrafts[col.name] ?? {
            operator:
              col.protoType === "string" ? FilterOperator.CONTAINS : FilterOperator.EQ,
            value: "",
          };
        }
      }
      filterDrafts = nextDrafts;
    });
  });

  $effect(() => {
    return () => {
      if (copyTimer) clearTimeout(copyTimer);
      if (searchTimer) clearTimeout(searchTimer);
      if (filterTimer) clearTimeout(filterTimer);
    };
  });

  function resolveDefaultRowId(row: T, index: number): string {
    if (getRowId) {
      const id = getRowId(row);
      if (id) return id;
    }
    const rawId = row.id ?? row.uuid ?? row.code;
    return rawId != null && String(rawId) !== "" ? String(rawId) : `row-${index}`;
  }

  function resolveCopyText(row: T, fallbackId: string): string {
    if (getRowCode) {
      const code = getRowCode(row);
      if (code) return code;
    }
    if (typeof row.code === "string" && row.code) return row.code;
    if (typeof row.ticketNumber === "string" && row.ticketNumber) return row.ticketNumber;
    if (typeof row.ticket_number === "string" && row.ticket_number) return row.ticket_number;
    return fallbackId;
  }

  const columnDefs = $derived<ColumnDef<T, unknown>[]>(
    sortedColumns.map((col) => ({
      id: col.name,
      accessorFn: (row: T) => resolveRowValue(row, col),
      header: () => getColumnLabel(col),
      size: col.width > 0 ? col.width : 160,
      minSize: 80,
      maxSize: 640,
      enableHiding: true,
      enablePinning: true,
      enableResizing: true,
      meta: col,
    })),
  );

  // Register TanStack Table features explicitly so bundler tree-shaking retains them cleanly.
  const table = createTable<T>({
    _features: [ColumnVisibility, ColumnPinning, ColumnSizing],
    data: [],
    columns: [],
    state: {},
    onStateChange: () => {},
    renderFallbackValue: null,
    getCoreRowModel: getCoreRowModel(),
    enableColumnResizing: true,
    columnResizeMode: "onChange",
    getRowId: (row, idx) => resolveDefaultRowId(row, idx),
    onColumnVisibilityChange: (updater) => {
      columnVisibility = typeof updater === "function" ? updater(columnVisibility) : updater;
    },
    onColumnPinningChange: (updater) => {
      columnPinning = typeof updater === "function" ? updater(columnPinning) : updater;
    },
    onColumnSizingChange: (updater) => {
      columnSizing = typeof updater === "function" ? updater(columnSizing) : updater;
    },
    onColumnSizingInfoChange: (updater) => {
      columnSizingInfo = typeof updater === "function" ? updater(columnSizingInfo) : updater;
    },
  });

  const tableView = $derived.by(() => {
    table.setOptions((prev) => ({
      ...prev,
      data: rows,
      columns: columnDefs,
      state: {
        ...table.initialState,
        columnVisibility,
        columnPinning,
        columnSizing,
        columnSizingInfo,
      },
    }));

    const leftHeaders = table.getLeftHeaderGroups()[0]?.headers ?? [];
    const centerHeaders = table.getCenterHeaderGroups()[0]?.headers ?? [];
    const rightHeaders = table.getRightHeaderGroups()[0]?.headers ?? [];

    return {
      headers: [...leftHeaders, ...centerHeaders, ...rightHeaders],
      rows: table.getRowModel().rows,
      allLeafColumns: table.getAllLeafColumns(),
      visibleLeafColumns: table.getVisibleLeafColumns(),
      totalSize: table.getTotalSize(),
    };
  });

  const visibleSchemaColumns = $derived<GridColumnSchema[]>(
    tableView.visibleLeafColumns
      .map((col) => sortedColumns.find((s) => s.name === col.id))
      .filter((col): col is GridColumnSchema => col !== undefined),
  );

  const virtualizer = new Virtualizer<HTMLDivElement, HTMLTableRowElement>({
    count: 0,
    getScrollElement: () => scrollContainerEl,
    estimateSize: () => 44,
    overscan: 8,
    initialRect: { width: 800, height: 480 },
    scrollToFn: elementScroll,
    observeElementRect: safeObserveElementRect,
    observeElementOffset,
    onChange: () => {
      untrack(() => {
        virtualVersion += 1;
      });
    },
  });

  $effect(() => {
    const count = tableView.rows.length;
    const scrollEl = scrollContainerEl;
    virtualizer.setOptions({
      ...virtualizer.options,
      count,
      getScrollElement: () => scrollEl,
    });
    virtualizer.measure();
    if (!scrollEl) {
      return;
    }
    const unmount = virtualizer._didMount();
    virtualizer._willUpdate();
    return () => {
      unmount();
    };
  });

  const virtualRowsState = $derived.by(() => {
    void virtualVersion;
    const count = tableView.rows.length;
    if (count === 0) {
      return { items: [] as VirtualItem[], paddingTop: 0, paddingBottom: 0, fallbackSlice: false };
    }
    const items = virtualizer.getVirtualItems();
    if (items.length === 0) {
      return { items: [] as VirtualItem[], paddingTop: 0, paddingBottom: 0, fallbackSlice: true };
    }
    const totalSize = virtualizer.getTotalSize();
    const paddingTop = items[0]?.start ?? 0;
    const paddingBottom = Math.max(0, totalSize - (items[items.length - 1]?.end ?? 0));
    return { items, paddingTop, paddingBottom, fallbackSlice: false };
  });

  async function emitQuery(cursor = "") {
    if (!onQueryChange) {
      return;
    }
    const req = buildQueryRequest({
      filters: activeFilters,
      sorts: activeSorts,
      cursor,
      pageSize,
      search: searchInput,
    });
    await onQueryChange(req);
  }

  $effect(() => {
    if (!autoRefreshRealtime || !onQueryChange || realtimeTopics.length === 0) {
      return;
    }
    let timer: ReturnType<typeof setTimeout> | null = null;
    const scheduleReload = () => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => {
        timer = null;
        void emitQuery("");
      }, 300);
    };
    const unsubs = realtimeTopics.map((topic) =>
      realtimeStore.subscribe(topic, scheduleReload),
    );
    return () => {
      if (timer) clearTimeout(timer);
      for (const unsub of unsubs) {
        unsub();
      }
    };
  });

  function handleSearchChange(nextValue: string) {
    searchInput = nextValue;
    if (searchTimer) clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      void emitQuery("");
    }, 250);
  }

  function handleSearchKeydown(event: KeyboardEvent) {
    if (event.key === "Enter") {
      event.preventDefault();
      if (searchTimer) clearTimeout(searchTimer);
      void emitQuery("");
    }
  }

  function applyFilters() {
    if (filterTimer) {
      clearTimeout(filterTimer);
      filterTimer = null;
    }
    const next: GridFilterInput[] = [];
    for (const col of filterableColumns) {
      const draft = filterDrafts[col.name];
      if (!draft) continue;
      if (
        draft.operator === FilterOperator.IS_NULL ||
        draft.operator === FilterOperator.IS_NOT_NULL ||
        draft.value.trim() !== ""
      ) {
        next.push({
          field: col.name,
          operator: draft.operator,
          value: draft.value,
        });
      }
    }
    activeFilters = next;
    void emitQuery("");
  }

  function scheduleFilterApply() {
    if (filterTimer) clearTimeout(filterTimer);
    filterTimer = setTimeout(() => {
      filterTimer = null;
      applyFilters();
    }, 250);
  }

  function clearFilters() {
    if (filterTimer) {
      clearTimeout(filterTimer);
      filterTimer = null;
    }
    const cleared: Record<string, { operator: FilterOperator; value: string }> = {};
    for (const col of filterableColumns) {
      cleared[col.name] = {
        operator: filterDrafts[col.name]?.operator ?? FilterOperator.EQ,
        value: "",
      };
    }
    filterDrafts = cleared;
    activeFilters = [];
    void emitQuery("");
  }

  function handleHeaderSort(col: GridColumnSchema, event: MouseEvent) {
    if (!col.sortable) {
      return;
    }
    const isMulti = multiSortMode || event.shiftKey;
    activeSorts = toggleSortClause(activeSorts, col.name, isMulti);
    void emitQuery("");
  }

  function sortMetaFor(field: string): { direction: SortDirection; index: number } | undefined {
    const idx = activeSorts.findIndex((s) => s.field === field);
    if (idx < 0) return undefined;
    return { direction: activeSorts[idx].direction, index: idx + 1 };
  }

  function triggerCsvDownload(csvText: string, filename: string) {
    if (typeof document === "undefined") {
      return;
    }
    const blob = new Blob([csvText], { type: "text/csv;charset=utf-8;" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = filename;
    document.body.appendChild(link);
    link.click();
    link.remove();
    URL.revokeObjectURL(url);
  }

  function handleExportCsv() {
    const cols = visibleSchemaColumns.length > 0 ? visibleSchemaColumns : sortedColumns;
    const csv = exportRowsToCsv(rows, cols);
    const base = (schema.name || "export").replace(/[^a-zA-Z0-9_-]+/g, "_");
    triggerCsvDownload(csv, `${base}.csv`);
  }

  function handleExportSingleRow(row: T) {
    const cols = visibleSchemaColumns.length > 0 ? visibleSchemaColumns : sortedColumns;
    const csv = exportRowsToCsv([row], cols);
    const id = resolveDefaultRowId(row, 0).replace(/[^a-zA-Z0-9_-]+/g, "_");
    triggerCsvDownload(csv, `${id}.csv`);
  }

  function handlePrintAll() {
    if (typeof window !== "undefined" && typeof window.print === "function") {
      window.print();
    }
  }

  function handlePrintSingleRow(row: T) {
    if (onPrintRow) {
      onPrintRow(row);
      return;
    }
    handlePrintAll();
  }

  async function handleCopyRow(row: T, fallbackId: string) {
    const text = resolveCopyText(row, fallbackId);
    try {
      if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
      }
    } catch {
      // Clipboard write may be denied in non-secure contexts; keep inline visual confirmation.
    }
    copiedFeedback = text;
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      copiedFeedback = null;
    }, 2000);
  }

  function getRowMenuItems(row: T, fallbackId: string): ResolvedRowMenuItem<T>[] {
    return buildPermittedRowMenuItems({
      schemaName: schema.name,
      grantedPermissions,
      rowActions,
      hasOpenDetail: Boolean(onOpenDetail),
      hasEdit: Boolean(onEdit),
      hasDelete: Boolean(onDelete),
      hasCopyableValue: Boolean(resolveCopyText(row, fallbackId)),
      onOpenDetail,
      onEdit,
      onCopy: (r) => handleCopyRow(r, fallbackId),
      onPrint: handlePrintSingleRow,
      onExportRow: handleExportSingleRow,
      onDelete,
    });
  }

  function getStickyColumnStyle(colId: string, zHeader: boolean): string {
    const col = table.getColumn(colId);
    if (!col) return "";
    const pinned = col.getIsPinned();
    const widthStyle = `width: ${col.getSize()}px; min-width: ${col.columnDef.minSize ?? 80}px;`;
    if (pinned === "left") {
      return `${widthStyle} position: sticky; left: ${col.getStart("left")}px; z-index: ${zHeader ? 30 : 10};`;
    }
    if (pinned === "right") {
      return `${widthStyle} position: sticky; right: ${col.getAfter("right")}px; z-index: ${zHeader ? 30 : 10};`;
    }
    return widthStyle;
  }

  const hasAnyRowActionPossibility = $derived(
    rows.length > 0 && getRowMenuItems(rows[0], "0").length > 0,
  );
  const renderedColumnCount = $derived(
    tableView.headers.length + (hasAnyRowActionPossibility ? 1 : 0),
  );
  const displayRowEntries = $derived.by(() => {
    if (virtualRowsState.fallbackSlice) {
      return tableView.rows.slice(0, 50).map((row, idx) => ({
        row,
        idx,
        key: row.id,
      }));
    }
    return virtualRowsState.items
      .map((vItem) => {
        const row = tableView.rows[vItem.index];
        return row ? { row, idx: vItem.index, key: String(vItem.key) } : null;
      })
      .filter(
        (entry): entry is { row: (typeof tableView.rows)[number]; idx: number; key: string } =>
          entry !== null,
      );
  });
</script>

{#snippet renderMenuItems(
  row: T,
  items: ResolvedRowMenuItem<T>[],
  MenuItem: typeof ContextMenu.Item | typeof DropdownMenu.Item,
  MenuSeparator: typeof ContextMenu.Separator | typeof DropdownMenu.Separator,
)}
  {#each items as item (item.id)}
    {#if item.separatorBefore}
      <MenuSeparator class="my-1 h-px bg-ygg-border" />
    {/if}
    <MenuItem
      onSelect={() => {
        void item.onSelect(row);
      }}
      class="flex cursor-pointer items-center justify-between rounded px-2.5 py-1.5 text-sm outline-none data-[highlighted]:bg-ygg-surface-muted {item.danger
        ? 'text-ygg-danger data-[highlighted]:bg-ygg-danger-bg'
        : 'text-ygg-text'}"
    >
      <span>{item.label}</span>
    </MenuItem>
  {/each}
{/snippet}

<section class="flex flex-col gap-3" data-grid-schema={schema.name}>
  <!-- Toolbar -->
  <div class="ygg-no-print flex flex-wrap items-center justify-between gap-2 rounded-lg border border-ygg-border bg-ygg-surface p-3 shadow-xs">
    <div class="flex min-w-0 flex-1 flex-wrap items-center gap-2">
      <label for={`${gridUid}-search`} class="visually-hidden">
        {translate("ui.grid.search_label", undefined, "Search records")}
      </label>
      <input
        id={`${gridUid}-search`}
        type="search"
        value={searchInput}
        oninput={(e) => handleSearchChange(e.currentTarget.value)}
        onkeydown={handleSearchKeydown}
        placeholder={translate("ui.grid.search_placeholder", undefined, "Search...")}
        class="w-full min-w-[160px] max-w-[220px] rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
      />

      {#if filterableColumns.length > 0}
        <button
          type="button"
          aria-expanded={showFilterBar ? "true" : "false"}
          onclick={() => (showFilterBar = !showFilterBar)}
          class="inline-flex shrink-0 cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-md border px-3 py-1.5 text-xs font-medium transition {showFilterBar || activeFilters.length > 0
            ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary'
            : 'border-ygg-border bg-ygg-surface text-ygg-text hover:bg-ygg-surface-muted'}"
        >
          <span>{translate("ui.grid.filters", undefined, "Filters")}</span>
          {#if activeFilters.length > 0}
            <span class="tabular-nums rounded-full bg-ygg-primary px-1.5 py-0.5 text-[10px] font-semibold text-ygg-primary-fg">
              {activeFilters.length}
            </span>
          {/if}
        </button>
      {/if}

      <button
        type="button"
        aria-pressed={multiSortMode ? "true" : "false"}
        onclick={() => (multiSortMode = !multiSortMode)}
        class="inline-flex shrink-0 cursor-pointer items-center gap-1 whitespace-nowrap rounded-md border px-2.5 py-1.5 text-xs font-medium transition {multiSortMode
          ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary'
          : 'border-ygg-border bg-ygg-surface text-ygg-text-muted hover:text-ygg-text'}"
        title={translate("ui.grid.multi_sort_hint", undefined, "Toggle multi-column sort (or Shift+Click headers)")}
      >
        <span>{translate("ui.grid.multi_sort", undefined, "Multi-Sort")}</span>
        {#if activeSorts.length > 0}
          <span class="tabular-nums text-[11px] font-semibold">({activeSorts.length})</span>
        {/if}
      </button>

      {#if copiedFeedback}
        <span
          role="status"
          aria-live="polite"
          class="rounded-md border border-ygg-success bg-ygg-success-bg px-2.5 py-1 text-xs font-medium text-ygg-success"
        >
          {translate("ui.action.copied", undefined, "Copied")}: <span class="tabular-nums">{copiedFeedback}</span>
        </span>
      {/if}
    </div>

    <div class="relative flex flex-wrap items-center gap-2">
      <button
        type="button"
        aria-expanded={showColumnPanel ? "true" : "false"}
        onclick={() => (showColumnPanel = !showColumnPanel)}
        class="inline-flex cursor-pointer items-center rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted"
      >
        {translate("ui.grid.columns", undefined, "Columns")}
      </button>

      <button
        type="button"
        onclick={handleExportCsv}
        class="inline-flex cursor-pointer items-center rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted"
      >
        {translate("ui.action.export_csv", undefined, "Export CSV")}
      </button>

      <button
        type="button"
        onclick={handlePrintAll}
        class="inline-flex cursor-pointer items-center rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted"
      >
        {translate("ui.action.print", undefined, "Print")}
      </button>

      {#if showColumnPanel}
        <div
          role="dialog"
          aria-label={translate("ui.grid.column_settings", undefined, "Column visibility and pinning")}
          class="absolute right-0 top-full z-40 mt-2 w-72 rounded-lg border border-ygg-border bg-ygg-surface p-3 shadow-lg"
        >
          <div class="mb-2 flex items-center justify-between">
            <span class="text-xs font-semibold text-ygg-text">
              {translate("ui.grid.column_settings", undefined, "Column Settings")}
            </span>
            <button
              type="button"
              onclick={() => (showColumnPanel = false)}
              class="cursor-pointer text-xs text-ygg-text-muted hover:text-ygg-text"
            >
              {translate("ui.action.close", undefined, "Close")}
            </button>
          </div>
          <ul class="flex max-h-64 flex-col gap-1.5 overflow-y-auto">
            {#each tableView.allLeafColumns as col (col.id)}
              {@const pinned = col.getIsPinned()}
              <li class="flex items-center justify-between gap-2 rounded px-1.5 py-1 text-xs hover:bg-ygg-surface-muted">
                <label class="flex flex-1 cursor-pointer items-center gap-2 text-ygg-text">
                  <input
                    type="checkbox"
                    checked={col.getIsVisible()}
                    onchange={() => col.toggleVisibility()}
                    class="rounded border-ygg-border"
                  />
                  <span class="truncate">
                    {typeof col.columnDef.header === "function" ? col.id : String(col.columnDef.header ?? col.id)}
                  </span>
                </label>
                <div class="flex items-center gap-1">
                  <button
                    type="button"
                    aria-label={`Pin ${col.id} left`}
                    onclick={() => col.pin(pinned === "left" ? false : "left")}
                    class="cursor-pointer rounded border px-1.5 py-0.5 text-[10px] {pinned === 'left'
                      ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary'
                      : 'border-ygg-border text-ygg-text-muted'}"
                  >
                    L
                  </button>
                  <button
                    type="button"
                    aria-label={`Pin ${col.id} right`}
                    onclick={() => col.pin(pinned === "right" ? false : "right")}
                    class="cursor-pointer rounded border px-1.5 py-0.5 text-[10px] {pinned === 'right'
                      ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary'
                      : 'border-ygg-border text-ygg-text-muted'}"
                  >
                    R
                  </button>
                </div>
              </li>
            {/each}
          </ul>
        </div>
      {/if}
    </div>
  </div>

  <!-- Column Filter Bar -->
  {#if showFilterBar && filterableColumns.length > 0}
    <div class="ygg-no-print rounded-lg border border-ygg-border bg-ygg-surface p-3 shadow-xs">
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
        {#each filterableColumns as col (col.name)}
          {@const draft = filterDrafts[col.name] ?? { operator: FilterOperator.EQ, value: "" }}
          {@const opMeta = FILTER_OPERATOR_OPTIONS.find((o) => o.operator === draft.operator)}
          <div class="flex flex-col gap-1">
            <label for={`${gridUid}-filter-${col.name}`} class="text-xs font-medium text-ygg-text">
              {getColumnLabel(col)}
            </label>
            <div class="flex items-center gap-1.5">
              <select
                aria-label={`${getColumnLabel(col)} operator`}
                value={String(draft.operator)}
                onchange={(e) => {
                  filterDrafts[col.name] = {
                    ...draft,
                    operator: Number(e.currentTarget.value) as FilterOperator,
                  };
                  applyFilters();
                }}
                class="rounded-md border border-ygg-border bg-ygg-surface px-2 py-1 text-xs text-ygg-text focus:border-ygg-border-focus focus:outline-none"
              >
                {#each FILTER_OPERATOR_OPTIONS as opt (opt.operator)}
                  <option value={String(opt.operator)}>{opt.label}</option>
                {/each}
              </select>
              {#if opMeta?.needsValue ?? true}
                <input
                  id={`${gridUid}-filter-${col.name}`}
                  type="text"
                  value={draft.value}
                  oninput={(e) => {
                    filterDrafts[col.name] = { ...draft, value: e.currentTarget.value };
                    scheduleFilterApply();
                  }}
                  onkeydown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      applyFilters();
                    }
                  }}
                  placeholder={opMeta?.multiValue ? "a, b, c" : translate("ui.grid.filter_value", undefined, "Value")}
                  class="min-w-0 flex-1 rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1 text-xs text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none"
                />
              {/if}
            </div>
          </div>
        {/each}
      </div>
      <div class="mt-3 flex items-center justify-end gap-2">
        <button
          type="button"
          onclick={clearFilters}
          class="cursor-pointer rounded-md border border-ygg-border bg-ygg-surface px-3 py-1 text-xs font-medium text-ygg-text hover:bg-ygg-surface-muted"
        >
          {translate("ui.grid.clear_filters", undefined, "Clear")}
        </button>
        <button
          type="button"
          onclick={applyFilters}
          class="cursor-pointer rounded-md bg-ygg-primary px-3 py-1 text-xs font-semibold text-ygg-primary-fg hover:opacity-90"
        >
          {translate("ui.grid.apply_filters", undefined, "Apply Filters")}
        </button>
      </div>
    </div>
  {/if}

  <!-- Scrollable Table Container (tabindex="0" enables keyboard scrolling per WCAG scrollable region guidance) -->
  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <div
    bind:this={scrollContainerEl}
    tabindex="0"
    role="region"
    aria-label={schema.name || translate("ui.grid.table_region", undefined, "Data table")}
    class="@container relative max-h-[600px] overflow-auto rounded-lg border border-ygg-border bg-ygg-surface shadow-xs focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
  >
    <table class="w-full border-collapse text-left text-sm" style="min-width: {tableView.totalSize}px;">
      <thead class="sticky top-0 z-20 border-b border-ygg-border bg-ygg-surface-muted text-xs font-semibold text-ygg-text-muted">
        <tr>
          {#each tableView.headers as header (header.id)}
            {@const schemaCol = sortedColumns.find((c) => c.name === header.column.id)}
            {@const sortInfo = sortMetaFor(header.column.id)}
            {@const colLabel = schemaCol ? getColumnLabel(schemaCol) : header.column.id}
            <th
              scope="col"
              aria-sort={sortInfo
                ? sortInfo.direction === SortDirection.ASC
                  ? "ascending"
                  : "descending"
                : undefined}
              style={getStickyColumnStyle(header.column.id, true)}
              class="relative select-none border-b border-ygg-border bg-ygg-surface-muted px-3 py-2.5 align-middle font-semibold text-ygg-text-muted {schemaCol && isNumericColumn(schemaCol) ? 'text-right' : 'text-left'}"
            >
              <div class="flex items-center justify-between gap-1.5">
                {#if schemaCol?.sortable}
                  <button
                    type="button"
                    onclick={(e) => handleHeaderSort(schemaCol, e)}
                    class="flex flex-1 cursor-pointer items-center gap-1 text-left font-semibold text-ygg-text hover:text-ygg-primary focus:outline-none"
                  >
                    <span class="truncate">{colLabel}</span>
                    {#if sortInfo}
                      <span class="tabular-nums text-[11px] text-ygg-primary" aria-hidden="true">
                        {sortInfo.direction === SortDirection.ASC ? "▲" : "▼"}{activeSorts.length > 1 ? sortInfo.index : ""}
                      </span>
                    {/if}
                  </button>
                {:else}
                  <span class="truncate">{colLabel}</span>
                {/if}
              </div>

              {#if header.column.getCanResize()}
                <button
                  type="button"
                  aria-label={translate("ui.grid.resize_column", { column: colLabel }, `Resize ${colLabel}`)}
                  onmousedown={(e) => {
                    e.stopPropagation();
                    header.getResizeHandler()(e);
                  }}
                  ontouchstart={(e) => {
                    e.stopPropagation();
                    header.getResizeHandler()(e);
                  }}
                  ondblclick={(e) => {
                    e.stopPropagation();
                    header.column.resetSize();
                  }}
                  class="ygg-no-print absolute right-0 top-0 h-full w-1.5 cursor-col-resize select-none touch-none transition hover:bg-ygg-primary {header.column.getIsResizing() ? 'bg-ygg-primary' : 'bg-transparent'}"
                ></button>
              {/if}
            </th>
          {/each}

          {#if hasAnyRowActionPossibility}
            <th
              scope="col"
              class="ygg-no-print sticky right-0 z-30 w-12 border-b border-ygg-border bg-ygg-surface-muted px-2 py-2.5 text-center text-xs font-semibold text-ygg-text-muted"
            >
              <span class="visually-hidden">{translate("ui.grid.actions", undefined, "Actions")}</span>
            </th>
          {/if}
        </tr>
      </thead>

      <tbody class="divide-y divide-ygg-border bg-ygg-surface text-ygg-text">
        {#if loading && tableView.rows.length === 0}
          <tr>
            <td colspan={Math.max(1, renderedColumnCount)} class="px-4 py-8 text-center text-sm text-ygg-text-muted">
              {translate("ui.grid.loading", undefined, "Loading records...")}
            </td>
          </tr>
        {:else if tableView.rows.length === 0}
          <tr>
            <td colspan={Math.max(1, renderedColumnCount)} class="px-4 py-8 text-center text-sm text-ygg-text-muted">
              {translate("ui.empty.default_title", undefined, "No data available")}
            </td>
          </tr>
        {:else}
          {#if !virtualRowsState.fallbackSlice && virtualRowsState.paddingTop > 0}
            <tr aria-hidden="true">
              <td colspan={Math.max(1, renderedColumnCount)} style="height: {virtualRowsState.paddingTop}px; padding: 0; border: 0;"></td>
            </tr>
          {/if}

          {#each displayRowEntries as entry (entry.key)}
            {@const row = entry.row}
            {@const rowMenuItems = getRowMenuItems(row.original, row.id)}
            {@const visibleCells = [
              ...row.getLeftVisibleCells(),
              ...row.getCenterVisibleCells(),
              ...row.getRightVisibleCells(),
            ]}
            <ContextMenu.Root>
              <ContextMenu.Trigger>
                {#snippet child({ props })}
                  <tr
                    {...props}
                    data-row-index={entry.idx}
                    data-row-id={row.id}
                    class="transition-colors hover:bg-ygg-surface-muted/60"
                  >
                    {#each visibleCells as cell (cell.id)}
                      {@const schemaCol = sortedColumns.find((c) => c.name === cell.column.id)}
                      {@const numeric = schemaCol ? isNumericColumn(schemaCol) : false}
                      {@const rawVal = cell.getValue()}
                      {@const formatted = schemaCol ? formatGridCellValue(rawVal, schemaCol) : String(rawVal ?? "—")}
                      {@const pres = schemaCol ? resolveGridCellPresentation(rawVal, schemaCol, formatted) : { kind: "text" as const, text: formatted }}
                      <td
                        style={getStickyColumnStyle(cell.column.id, false)}
                        class="border-b border-ygg-border bg-ygg-surface px-3 py-2.5 align-middle {numeric ? 'tabular-nums text-right' : 'text-left'}"
                      >
                        {#if pres.kind === "badge"}
                          <Badge variant={pres.badgeVariant ?? "default"} label={pres.text} />
                        {:else if pres.kind === "code"}
                          <span class="block truncate font-mono text-xs font-medium text-ygg-text">
                            {pres.text}
                          </span>
                        {:else}
                          <span class="block truncate">
                            {pres.text}
                          </span>
                        {/if}
                      </td>
                    {/each}
                    {#if hasAnyRowActionPossibility}
                      <td class="ygg-no-print sticky right-0 z-10 border-b border-ygg-border bg-ygg-surface px-2 py-1.5 text-center">
                        {#if rowMenuItems.length > 0}
                          <DropdownMenu.Root>
                            <DropdownMenu.Trigger
                              type="button"
                              aria-label={translate("ui.grid.row_actions", undefined, "Row actions")}
                              class="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded border border-transparent text-ygg-text-muted transition hover:border-ygg-border hover:bg-ygg-surface-muted hover:text-ygg-text focus:outline-none focus:ring-2 focus:ring-ygg-border-focus"
                            >
                              <span aria-hidden="true">⋮</span>
                            </DropdownMenu.Trigger>
                            <DropdownMenu.Portal>
                              <DropdownMenu.Content
                                sideOffset={4}
                                align="end"
                                class="z-50 min-w-44 rounded-md border border-ygg-border bg-ygg-surface p-1 shadow-lg"
                              >
                                {@render renderMenuItems(row.original, rowMenuItems, DropdownMenu.Item, DropdownMenu.Separator)}
                              </DropdownMenu.Content>
                            </DropdownMenu.Portal>
                          </DropdownMenu.Root>
                        {/if}
                      </td>
                    {/if}
                  </tr>
                {/snippet}
              </ContextMenu.Trigger>
              {#if rowMenuItems.length > 0}
                <ContextMenu.Portal>
                  <ContextMenu.Content class="z-50 min-w-44 rounded-md border border-ygg-border bg-ygg-surface p-1 shadow-lg">
                    {@render renderMenuItems(row.original, rowMenuItems, ContextMenu.Item, ContextMenu.Separator)}
                  </ContextMenu.Content>
                </ContextMenu.Portal>
              {/if}
            </ContextMenu.Root>
          {/each}

          {#if !virtualRowsState.fallbackSlice && virtualRowsState.paddingBottom > 0}
            <tr aria-hidden="true">
              <td colspan={Math.max(1, renderedColumnCount)} style="height: {virtualRowsState.paddingBottom}px; padding: 0; border: 0;"></td>
            </tr>
          {/if}
        {/if}
      </tbody>
    </table>
  </div>

  <!-- Pagination Footer -->
  <div class="ygg-no-print flex flex-wrap items-center justify-between gap-2 rounded-lg border border-ygg-border bg-ygg-surface px-3 py-2 text-xs text-ygg-text-muted shadow-xs">
    <div class="flex items-center gap-3">
      <span class="tabular-nums">
        {translate("ui.grid.showing_count", { count: rows.length }, `Showing ${rows.length} row(s)`)}
        {#if pageInfo && pageInfo.totalCount > 0n}
          / {pageInfo.totalCount.toString()}
        {/if}
      </span>

      <label class="flex items-center gap-1.5">
        <span>{translate("ui.grid.page_size", undefined, "Page size")}</span>
        <select
          value={String(pageSize)}
          onchange={(e) => {
            pageSize = Number(e.currentTarget.value) || DEFAULT_PAGE_SIZE;
            void emitQuery("");
          }}
          class="tabular-nums rounded border border-ygg-border bg-ygg-surface px-2 py-1 text-xs text-ygg-text focus:border-ygg-border-focus focus:outline-none"
        >
          <option value="25">25</option>
          <option value="50">50</option>
          <option value="100">100</option>
          <option value="200">200</option>
        </select>
      </label>
    </div>

    <div class="flex items-center gap-2">
      <button
        type="button"
        disabled={loading}
        onclick={() => void emitQuery("")}
        class="cursor-pointer rounded-md border border-ygg-border bg-ygg-surface px-3 py-1 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted disabled:cursor-not-allowed disabled:opacity-50"
      >
        {translate("ui.grid.reset", undefined, "Reset")}
      </button>
      <button
        type="button"
        disabled={loading || !pageInfo?.hasNextPage || !pageInfo?.nextCursor}
        onclick={() => {
          if (pageInfo?.nextCursor) {
            void emitQuery(pageInfo.nextCursor);
          }
        }}
        class="cursor-pointer rounded-md bg-ygg-primary px-3 py-1 text-xs font-semibold text-ygg-primary-fg transition hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-50"
      >
        {translate("ui.grid.load_next", undefined, "Load Next")}
      </button>
    </div>
  </div>
</section>
