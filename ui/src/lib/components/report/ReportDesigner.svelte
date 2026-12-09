<script lang="ts">
  import { translate } from "$lib/locale/i18n";
  import Button from "$lib/components/ui/Button.svelte";
  import Select from "$lib/components/ui/Select.svelte";
  import Badge from "$lib/components/ui/Badge.svelte";
  import Icon from "$lib/components/ui/Icon.svelte";
  import YggBarcode, { type BarcodeFormat } from "$lib/components/barcode/YggBarcode.svelte";
  import {
    DEFAULT_VARIABLES,
    parseReportDefinition,
    resolvePaperDimensions,
    serializeReportDefinition,
    snapValueMM,
    type BlockType,
    type Orientation,
    type PaperSize,
    type ReportBlock,
    type ReportDefinition,
  } from "./report-schema";

  interface Props {
    definitionJson?: string;
    variables?: { key: string; label: string }[];
    readonly?: boolean;
    class?: string;
    onChange?: (json: string, def: ReportDefinition) => void;
    onSave?: (json: string, def: ReportDefinition) => void;
  }

  let {
    definitionJson = $bindable(""),
    variables = DEFAULT_VARIABLES,
    readonly = false,
    class: className = "",
    onChange,
    onSave,
  }: Props = $props();

  let def = $state<ReportDefinition>(parseReportDefinition(definitionJson));
  let selectedBlockId = $state<string>("");
  let lastSyncedJson = $state(definitionJson);
  let varQuery = $state("");
  let showVarSuggestions = $state(false);
  let dragging = $state<{
    blockId: string;
    startX: number;
    startY: number;
    origXMM: number;
    origYMM: number;
  } | null>(null);

  $effect(() => {
    if (definitionJson !== lastSyncedJson) {
      def = parseReportDefinition(definitionJson);
      lastSyncedJson = definitionJson;
      if (selectedBlockId && !def.blocks.some((b) => b.id === selectedBlockId)) {
        selectedBlockId = def.blocks[0]?.id ?? "";
      }
    }
  });

  const dims = $derived(
    resolvePaperDimensions(
      def.paper_size,
      def.orientation ?? "portrait",
      def.width_mm,
      def.height_mm,
    ),
  );
  const pxPerMM = $derived(def.paper_size === "Thermal80mm" ? 3.5 : 2.8);
  const paperWidthPx = $derived(Math.round(dims.widthMM * pxPerMM));
  const paperHeightPx = $derived(Math.round(dims.heightMM * pxPerMM));
  const showRuler = $derived(def.ruler?.show_ruler ?? true);
  const snapEnabled = $derived(def.ruler?.snap_to_grid ?? true);
  const gridMM = $derived(def.ruler?.grid_mm && def.ruler.grid_mm > 0 ? def.ruler.grid_mm : 5);

  const selectedBlock = $derived(
    def.blocks.find((b) => b.id === selectedBlockId) ?? null,
  );

  const filteredVariables = $derived(
    varQuery
      ? variables.filter(
          (v) =>
            v.key.toLowerCase().includes(varQuery.toLowerCase()) ||
            v.label.toLowerCase().includes(varQuery.toLowerCase()),
        )
      : variables,
  );

  const topTicks = $derived.by(() => {
    const list: { mm: number; major: boolean }[] = [];
    for (let mm = 0; mm <= dims.widthMM; mm += 5) {
      list.push({ mm, major: mm % 10 === 0 });
    }
    return list;
  });

  const leftTicks = $derived.by(() => {
    const list: { mm: number; major: boolean }[] = [];
    for (let mm = 0; mm <= dims.heightMM; mm += 5) {
      list.push({ mm, major: mm % 10 === 0 });
    }
    return list;
  });

  function commit(next: ReportDefinition) {
    def = next;
    const json = serializeReportDefinition(next);
    lastSyncedJson = json;
    definitionJson = json;
    onChange?.(json, next);
  }

  function updatePaperSize(nextSize: string) {
    const size = (nextSize as PaperSize) || "A4";
    const orient = size === "Thermal80mm" ? "portrait" : (def.orientation ?? "portrait");
    const nextDims = resolvePaperDimensions(size, orient, def.width_mm, def.height_mm);
    commit({
      ...def,
      paper_size: size,
      orientation: orient,
      width_mm: nextDims.widthMM,
      height_mm: nextDims.heightMM,
    });
  }

  function updateOrientation(nextOrient: string) {
    const orient = (nextOrient as Orientation) || "portrait";
    const nextDims = resolvePaperDimensions(def.paper_size, orient, def.width_mm, def.height_mm);
    commit({
      ...def,
      orientation: orient,
      width_mm: nextDims.widthMM,
      height_mm: nextDims.heightMM,
    });
  }

  function updateMargin(side: "top" | "right" | "bottom" | "left", raw: string) {
    const val = Math.max(0, Number(raw) || 0);
    commit({
      ...def,
      margins: {
        ...def.margins,
        [side]: val,
      },
    });
  }

  function updateRuler(patch: Partial<NonNullable<ReportDefinition["ruler"]>>) {
    commit({
      ...def,
      ruler: {
        show_ruler: def.ruler?.show_ruler ?? true,
        snap_to_grid: def.ruler?.snap_to_grid ?? true,
        grid_mm: def.ruler?.grid_mm ?? 5,
        guides: def.ruler?.guides ?? [],
        ...patch,
      },
    });
  }

  function nextBlockId(): string {
    return `blk_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
  }

  function addBlock(type: BlockType) {
    if (readonly) return;
    const x = snapValueMM(def.margins.left, gridMM, snapEnabled);
    const y = snapValueMM(def.margins.top + def.blocks.length * 14, gridMM, snapEnabled);
    const maxW = Math.max(20, dims.widthMM - def.margins.left - def.margins.right);

    const base: ReportBlock = {
      id: nextBlockId(),
      type,
      x_mm: x,
      y_mm: y,
      width_mm: type === "barcode" ? Math.min(35, maxW) : maxW,
      height_mm: type === "table" ? 40 : type === "barcode" ? 25 : type === "divider" ? 2 : 10,
    };

    if (type === "text") {
      base.content = "$tenant.name - $report.title";
      base.font_size_pt = 11;
      base.align = "left";
    } else if (type === "table") {
      base.data_source = "rows";
      base.columns = [
        { key: "number", label: "Number", width_mm: 40, align: "left" },
        { key: "title", label: "Description", width_mm: 80, align: "left" },
        { key: "total", label: "Amount", width_mm: 40, align: "right" },
      ];
    } else if (type === "barcode") {
      base.barcode_format = "qr";
      base.content = "$record.number";
    } else if (type === "divider") {
      base.stroke_width_mm = 0.4;
    }

    const next = { ...def, blocks: [...def.blocks, base] };
    selectedBlockId = base.id ?? "";
    commit(next);
  }

  function updateSelectedBlock(patch: Partial<ReportBlock>) {
    if (readonly || !selectedBlock) return;
    const nextBlocks = def.blocks.map((b) =>
      b.id === selectedBlock.id ? { ...b, ...patch } : b,
    );
    commit({ ...def, blocks: nextBlocks });
  }

  function removeBlock(id: string) {
    if (readonly) return;
    const nextBlocks = def.blocks.filter((b) => b.id !== id);
    if (selectedBlockId === id) {
      selectedBlockId = nextBlocks[0]?.id ?? "";
    }
    commit({ ...def, blocks: nextBlocks });
  }

  function insertVariable(varKey: string) {
    if (readonly || !selectedBlock) return;
    const current = selectedBlock.content ?? "";
    let updated = current;
    if (showVarSuggestions && current.includes("$")) {
      const idx = current.lastIndexOf("$");
      updated = `${current.slice(0, idx)}${varKey}`;
    } else {
      updated = current ? `${current} ${varKey}` : varKey;
    }
    showVarSuggestions = false;
    varQuery = "";
    updateSelectedBlock({ content: updated });
  }

  function handleContentInput(val: string) {
    updateSelectedBlock({ content: val });
    const lastDollar = val.lastIndexOf("$");
    if (lastDollar >= 0) {
      const fragment = val.slice(lastDollar);
      if (!/\s/.test(fragment)) {
        varQuery = fragment;
        showVarSuggestions = true;
        return;
      }
    }
    showVarSuggestions = false;
    varQuery = "";
  }

  function startDrag(e: PointerEvent, block: ReportBlock) {
    if (readonly || !block.id) return;
    e.stopPropagation();
    selectedBlockId = block.id;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    dragging = {
      blockId: block.id,
      startX: e.clientX,
      startY: e.clientY,
      origXMM: block.x_mm ?? 0,
      origYMM: block.y_mm ?? 0,
    };
  }

  function moveDrag(e: PointerEvent) {
    if (!dragging || readonly) return;
    const dxMM = (e.clientX - dragging.startX) / pxPerMM;
    const dyMM = (e.clientY - dragging.startY) / pxPerMM;
    const nx = Math.max(0, snapValueMM(dragging.origXMM + dxMM, gridMM, snapEnabled));
    const ny = Math.max(0, snapValueMM(dragging.origYMM + dyMM, gridMM, snapEnabled));
    const nextBlocks = def.blocks.map((b) =>
      b.id === dragging?.blockId ? { ...b, x_mm: nx, y_mm: ny } : b,
    );
    def = { ...def, blocks: nextBlocks };
  }

  function endDrag() {
    if (!dragging) return;
    dragging = null;
    commit(def);
  }
</script>

<div class="grid grid-cols-1 gap-4 lg:grid-cols-12 {className}">
  <!-- Left Pane: Page Settings, $Variables, Block Editor -->
  <aside class="flex flex-col gap-4 rounded-lg border border-ygg-border bg-ygg-surface p-4 lg:col-span-5">
    <div class="flex items-center justify-between gap-2 border-b border-ygg-border pb-3">
      <div class="flex items-center gap-2">
        <Icon name="settings" size={16} class="text-ygg-primary" />
        <h3 class="text-sm font-semibold text-ygg-text">{translate("report.designer.settings")}</h3>
      </div>
      {#if onSave && !readonly}
        <Button size="sm" onclick={() => onSave?.(serializeReportDefinition(def), def)}>
          {translate("report.designer.save")}
        </Button>
      {/if}
    </div>

    <div class="grid grid-cols-2 gap-3">
      <Select
        label={translate("report.designer.paper_size")}
        value={def.paper_size}
        disabled={readonly}
        options={[
          { value: "A4", label: translate("report.designer.paper_a4") },
          { value: "Letter", label: translate("report.designer.paper_letter") },
          { value: "Thermal80mm", label: translate("report.designer.paper_thermal80") },
        ]}
        onValueChange={updatePaperSize}
      />

      <Select
        label={translate("report.designer.orientation")}
        value={def.orientation ?? "portrait"}
        disabled={readonly || def.paper_size === "Thermal80mm"}
        options={[
          { value: "portrait", label: translate("report.designer.portrait") },
          { value: "landscape", label: translate("report.designer.landscape") },
        ]}
        onValueChange={updateOrientation}
      />
    </div>

    <div class="flex flex-col gap-1.5">
      <span class="text-xs font-medium text-ygg-text-muted">{translate("report.designer.margins_mm")}</span>
      <div class="grid grid-cols-4 gap-2">
        {#each (["top", "right", "bottom", "left"] as const) as side (side)}
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate(`report.designer.margin_${side}`)}</span>
            <input
              type="number"
              min="0"
              step="1"
              disabled={readonly}
              value={def.margins[side]}
              oninput={(e) => updateMargin(side, e.currentTarget.value)}
              class="h-8 rounded-md border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums focus:border-ygg-border-focus focus:outline-none"
            />
          </label>
        {/each}
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-4 rounded-md border border-ygg-border bg-ygg-surface-muted px-3 py-2">
      <label class="inline-flex items-center gap-2 text-xs text-ygg-text">
        <input
          type="checkbox"
          checked={showRuler}
          onchange={(e) => updateRuler({ show_ruler: e.currentTarget.checked })}
          class="accent-ygg-primary"
        />
        <span>{translate("report.designer.show_ruler")}</span>
      </label>

      <label class="inline-flex items-center gap-2 text-xs text-ygg-text">
        <input
          type="checkbox"
          checked={snapEnabled}
          onchange={(e) => updateRuler({ snap_to_grid: e.currentTarget.checked })}
          class="accent-ygg-primary"
        />
        <span>{translate("report.designer.snap_to_grid")}</span>
      </label>

      <label class="inline-flex items-center gap-1.5 text-xs text-ygg-text-muted">
        <span>{translate("report.designer.grid_mm")}</span>
        <input
          type="number"
          min="1"
          max="25"
          step="1"
          value={gridMM}
          oninput={(e) => updateRuler({ grid_mm: Math.max(1, Number(e.currentTarget.value) || 5) })}
          class="h-7 w-14 rounded border border-ygg-border bg-ygg-surface px-1.5 text-xs text-ygg-text tabular-nums"
        />
      </label>
    </div>

    <!-- $Variable Insert Palette -->
    <div class="flex flex-col gap-1.5">
      <div class="flex items-center justify-between">
        <span class="text-xs font-semibold text-ygg-text">{translate("report.designer.variables")}</span>
        <span class="text-[11px] text-ygg-text-muted">{translate("report.designer.variables_hint")}</span>
      </div>
      <div class="flex flex-wrap gap-1.5">
        {#each variables as v (v.key)}
          <button
            type="button"
            disabled={readonly || !selectedBlock}
            onclick={() => insertVariable(v.key)}
            title={v.label}
            class="rounded border border-ygg-border bg-ygg-surface-muted px-2 py-0.5 font-mono text-[11px] text-ygg-primary transition hover:bg-ygg-primary-subtle disabled:cursor-not-allowed disabled:opacity-50"
          >
            {v.key}
          </button>
        {/each}
      </div>
    </div>

    <!-- Layout Blocks Toolbar -->
    <div class="flex flex-col gap-2 border-t border-ygg-border pt-3">
      <div class="flex items-center justify-between">
        <span class="text-xs font-semibold text-ygg-text">{translate("report.designer.blocks")}</span>
        <Badge variant="muted" label={`${def.blocks.length}`} />
      </div>

      {#if !readonly}
        <div class="grid grid-cols-2 gap-1.5 sm:grid-cols-4">
          <Button size="sm" variant="secondary" onclick={() => addBlock("text")}>
            {translate("report.designer.add_text")}
          </Button>
          <Button size="sm" variant="secondary" onclick={() => addBlock("table")}>
            {translate("report.designer.add_table")}
          </Button>
          <Button size="sm" variant="secondary" onclick={() => addBlock("barcode")}>
            {translate("report.designer.add_barcode")}
          </Button>
          <Button size="sm" variant="secondary" onclick={() => addBlock("divider")}>
            {translate("report.designer.add_divider")}
          </Button>
        </div>
      {/if}

      {#if def.blocks.length === 0}
        <p class="rounded-md border border-dashed border-ygg-border p-3 text-center text-xs text-ygg-text-muted">
          {translate("report.designer.no_blocks")}
        </p>
      {:else}
        <ul class="flex max-h-36 flex-col gap-1 overflow-y-auto">
          {#each def.blocks as blk, idx (blk.id ?? idx)}
            <li class="flex items-center justify-between gap-2 rounded-md border px-2.5 py-1.5 text-xs transition {blk.id === selectedBlockId ? 'border-ygg-primary bg-ygg-primary-subtle' : 'border-ygg-border bg-ygg-surface hover:bg-ygg-surface-muted'}">
              <button
                type="button"
                onclick={() => (selectedBlockId = blk.id ?? "")}
                class="flex flex-1 items-center gap-2 text-left text-ygg-text"
              >
                <Badge variant="primary" label={blk.type} />
                <span class="truncate font-mono text-[11px] text-ygg-text-muted">
                  {blk.content || blk.data_source || `${blk.x_mm ?? 0},${blk.y_mm ?? 0}mm`}
                </span>
              </button>
              {#if !readonly && blk.id}
                <button
                  type="button"
                  aria-label={translate("ui.action.delete")}
                  onclick={() => removeBlock(blk.id ?? "")}
                  class="rounded p-1 text-ygg-text-muted hover:bg-ygg-danger-bg hover:text-ygg-danger"
                >
                  <Icon name="trash" size={14} />
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </div>

    <!-- Selected Block Inspector -->
    {#if selectedBlock}
      <div class="flex flex-col gap-3 rounded-md border border-ygg-border bg-ygg-surface-muted p-3">
        <div class="grid grid-cols-4 gap-2">
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate("report.designer.block_x")}</span>
            <input
              type="number"
              step="0.5"
              disabled={readonly}
              value={selectedBlock.x_mm ?? 0}
              oninput={(e) =>
                updateSelectedBlock({
                  x_mm: snapValueMM(Number(e.currentTarget.value) || 0, gridMM, snapEnabled),
                })}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums"
            />
          </label>
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate("report.designer.block_y")}</span>
            <input
              type="number"
              step="0.5"
              disabled={readonly}
              value={selectedBlock.y_mm ?? 0}
              oninput={(e) =>
                updateSelectedBlock({
                  y_mm: snapValueMM(Number(e.currentTarget.value) || 0, gridMM, snapEnabled),
                })}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums"
            />
          </label>
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate("report.designer.block_w")}</span>
            <input
              type="number"
              min="1"
              step="1"
              disabled={readonly}
              value={selectedBlock.width_mm ?? 40}
              oninput={(e) =>
                updateSelectedBlock({
                  width_mm: Math.max(1, snapValueMM(Number(e.currentTarget.value) || 1, gridMM, snapEnabled)),
                })}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums"
            />
          </label>
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate("report.designer.block_h")}</span>
            <input
              type="number"
              min="1"
              step="1"
              disabled={readonly}
              value={selectedBlock.height_mm ?? 10}
              oninput={(e) =>
                updateSelectedBlock({
                  height_mm: Math.max(1, snapValueMM(Number(e.currentTarget.value) || 1, gridMM, snapEnabled)),
                })}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums"
            />
          </label>
        </div>

        {#if selectedBlock.type === "text" || selectedBlock.type === "barcode"}
          <div class="relative flex flex-col gap-1">
            <label for="blk-content-input" class="text-[11px] font-medium text-ygg-text-muted">
              {translate("report.designer.block_content")}
            </label>
            <input
              id="blk-content-input"
              type="text"
              disabled={readonly}
              value={selectedBlock.content ?? ""}
              oninput={(e) => handleContentInput(e.currentTarget.value)}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text focus:border-ygg-border-focus focus:outline-none"
            />
            {#if showVarSuggestions && filteredVariables.length > 0}
              <div class="absolute top-full left-0 z-20 mt-1 max-h-36 w-full overflow-y-auto rounded-md border border-ygg-border bg-ygg-surface p-1 shadow-ygg-sm">
                {#each filteredVariables as v (v.key)}
                  <button
                    type="button"
                    onclick={() => insertVariable(v.key)}
                    class="flex w-full items-center justify-between rounded px-2 py-1 text-left text-xs hover:bg-ygg-surface-muted"
                  >
                    <span class="font-mono text-ygg-primary">{v.key}</span>
                    <span class="text-[11px] text-ygg-text-muted">{v.label}</span>
                  </button>
                {/each}
              </div>
            {/if}
          </div>
        {/if}

        {#if selectedBlock.type === "text"}
          <div class="grid grid-cols-2 gap-2">
            <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
              <span>{translate("report.designer.block_font_size")}</span>
              <input
                type="number"
                min="6"
                max="72"
                disabled={readonly}
                value={selectedBlock.font_size_pt ?? 11}
                oninput={(e) =>
                  updateSelectedBlock({ font_size_pt: Math.max(6, Number(e.currentTarget.value) || 11) })}
                class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text tabular-nums"
              />
            </label>
            <Select
              label={translate("report.designer.block_align")}
              value={selectedBlock.align ?? "left"}
              disabled={readonly}
              options={[
                { value: "left", label: "Left" },
                { value: "center", label: "Center" },
                { value: "right", label: "Right" },
              ]}
              onValueChange={(v) => updateSelectedBlock({ align: v })}
            />
          </div>
        {:else if selectedBlock.type === "barcode"}
          <Select
            label={translate("report.designer.block_barcode_format")}
            value={selectedBlock.barcode_format ?? "qr"}
            disabled={readonly}
            options={[
              { value: "qr", label: "QR Code" },
              { value: "code128", label: "Code 128" },
              { value: "ean13", label: "EAN-13" },
              { value: "ean8", label: "EAN-8" },
              { value: "code39", label: "Code 39" },
              { value: "datamatrix", label: "DataMatrix" },
            ]}
            onValueChange={(v) => updateSelectedBlock({ barcode_format: v })}
          />
        {:else if selectedBlock.type === "table"}
          <label class="flex flex-col gap-1 text-[11px] text-ygg-text-muted">
            <span>{translate("report.designer.block_data_source")}</span>
            <input
              type="text"
              disabled={readonly}
              value={selectedBlock.data_source ?? "rows"}
              oninput={(e) => updateSelectedBlock({ data_source: e.currentTarget.value })}
              class="h-8 rounded border border-ygg-border bg-ygg-surface px-2 text-xs text-ygg-text"
            />
          </label>
        {/if}
      </div>
    {/if}
  </aside>

  <!-- Right Pane: Live Paper Preview with Top & Left mm Rulers -->
  <section class="flex flex-col gap-3 rounded-lg border border-ygg-border bg-ygg-surface-muted p-4 lg:col-span-7">
    <div class="flex items-center justify-between gap-2">
      <div class="flex items-center gap-2">
        <Icon name="file-text" size={16} class="text-ygg-primary" />
        <h3 class="text-sm font-semibold text-ygg-text">{translate("report.designer.preview")}</h3>
      </div>
      <span class="font-mono text-xs text-ygg-text-muted tabular-nums">
        {dims.widthMM} x {dims.heightMM} mm ({def.paper_size})
      </span>
    </div>

    <div class="overflow-auto rounded-md border border-ygg-border bg-ygg-bg p-4">
      <div class="inline-block">
        {#if showRuler}
          <!-- Top mm Ruler -->
          <div class="flex">
            <div class="flex h-6 w-6 shrink-0 items-center justify-center border-r border-b border-ygg-border bg-ygg-surface text-[9px] font-mono text-ygg-text-muted">
              mm
            </div>
            <div
              class="relative h-6 border-b border-ygg-border bg-ygg-surface"
              style="width: {paperWidthPx}px;"
            >
              {#each topTicks as tick (tick.mm)}
                <div
                  class="absolute bottom-0 border-l border-ygg-border"
                  style="left: {tick.mm * pxPerMM}px; height: {tick.major ? 10 : 5}px;"
                >
                  {#if tick.major}
                    <span class="absolute -top-3.5 left-0.5 font-mono text-[9px] text-ygg-text-muted tabular-nums">
                      {tick.mm}
                    </span>
                  {/if}
                </div>
              {/each}
            </div>
          </div>
        {/if}

        <div class="flex">
          {#if showRuler}
            <!-- Left mm Ruler -->
            <div
              class="relative w-6 shrink-0 border-r border-ygg-border bg-ygg-surface"
              style="height: {paperHeightPx}px;"
            >
              {#each leftTicks as tick (tick.mm)}
                <div
                  class="absolute right-0 border-t border-ygg-border"
                  style="top: {tick.mm * pxPerMM}px; width: {tick.major ? 10 : 5}px;"
                >
                  {#if tick.major}
                    <span class="absolute top-0.5 left-0.5 font-mono text-[8px] leading-none text-ygg-text-muted tabular-nums">
                      {tick.mm}
                    </span>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}

          <!-- Paper Canvas -->
          <div
            role="region"
            aria-label={translate("report.designer.preview")}
            onpointermove={moveDrag}
            onpointerup={endDrag}
            onpointercancel={endDrag}
            class="relative overflow-hidden bg-ygg-surface shadow-ygg-sm"
            style="width: {paperWidthPx}px; height: {paperHeightPx}px; {snapEnabled ? `background-image: linear-gradient(to right, var(--ygg-border) 1px, transparent 1px), linear-gradient(to bottom, var(--ygg-border) 1px, transparent 1px); background-size: ${gridMM * pxPerMM}px ${gridMM * pxPerMM}px;` : ''}"
          >
            <!-- Margin Guide Box -->
            <div
              class="pointer-events-none absolute border border-dashed border-ygg-primary/40"
              style="
                top: {def.margins.top * pxPerMM}px;
                right: {def.margins.right * pxPerMM}px;
                bottom: {def.margins.bottom * pxPerMM}px;
                left: {def.margins.left * pxPerMM}px;
              "
            ></div>

            <!-- Custom Snap Guides -->
            {#each def.ruler?.guides ?? [] as guide, gi (`${guide.axis}-${guide.pos_mm}-${gi}`)}
              {#if guide.axis === "x"}
                <div
                  class="pointer-events-none absolute top-0 bottom-0 border-l border-dashed border-ygg-warning"
                  style="left: {guide.pos_mm * pxPerMM}px;"
                ></div>
              {:else}
                <div
                  class="pointer-events-none absolute right-0 left-0 border-t border-dashed border-ygg-warning"
                  style="top: {guide.pos_mm * pxPerMM}px;"
                ></div>
              {/if}
            {/each}

            <!-- Rendered Blocks -->
            {#each def.blocks as block, bi (block.id ?? bi)}
              {@const isSelected = block.id === selectedBlockId}
              <div
                role="button"
                tabindex="0"
                onpointerdown={(e) => startDrag(e, block)}
                onclick={() => (selectedBlockId = block.id ?? "")}
                onkeydown={(e) => {
                  if (e.key === "Enter" || e.key === " ") {
                    selectedBlockId = block.id ?? "";
                  }
                }}
                class="absolute cursor-move select-none rounded-sm border transition {isSelected ? 'z-10 border-ygg-primary ring-2 ring-ygg-primary/30' : 'border-ygg-border/70 hover:border-ygg-primary/60'}"
                style="
                  left: {(block.x_mm ?? 0) * pxPerMM}px;
                  top: {(block.y_mm ?? 0) * pxPerMM}px;
                  width: {(block.width_mm ?? 40) * pxPerMM}px;
                  height: {(block.height_mm ?? 10) * pxPerMM}px;
                "
              >
                {#if block.type === "text"}
                  <div
                    class="h-full w-full overflow-hidden px-1 text-ygg-text"
                    style="font-size: {Math.max(8, (block.font_size_pt ?? 11) * 0.9)}px; text-align: {block.align ?? 'left'};"
                  >
                    {block.content || "Text"}
                  </div>
                {:else if block.type === "divider"}
                  <div
                    class="w-full bg-ygg-text"
                    style="height: {Math.max(1, (block.stroke_width_mm ?? 0.4) * pxPerMM)}px;"
                  ></div>
                {:else if block.type === "table"}
                  <div class="flex h-full w-full flex-col overflow-hidden bg-ygg-surface text-[9px] text-ygg-text">
                    <div class="flex border-b border-ygg-border bg-ygg-surface-muted font-semibold">
                      {#each block.columns ?? [] as col (col.key)}
                        <div class="flex-1 truncate px-1 py-0.5">{col.label}</div>
                      {/each}
                    </div>
                    <div class="flex border-b border-ygg-border/50 text-ygg-text-muted">
                      {#each block.columns ?? [] as col (col.key)}
                        <div class="flex-1 truncate px-1 py-0.5 font-mono">${col.key}</div>
                      {/each}
                    </div>
                  </div>
                {:else if block.type === "barcode"}
                  <div class="flex h-full w-full items-center justify-center overflow-hidden bg-ygg-surface p-0.5">
                    {#if block.content && !block.content.includes("$")}
                      <YggBarcode
                        format={(block.barcode_format as BarcodeFormat) ?? "qr"}
                        content={block.content}
                        width={Math.round((block.width_mm ?? 30) * pxPerMM)}
                        height={Math.round((block.height_mm ?? 25) * pxPerMM)}
                        class="border-0 p-0"
                      />
                    {:else}
                      <span class="font-mono text-[10px] text-ygg-text-muted">
                        [{(block.barcode_format ?? "qr").toUpperCase()}: {block.content || "$value"}]
                      </span>
                    {/if}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        </div>
      </div>
    </div>
  </section>
</div>
