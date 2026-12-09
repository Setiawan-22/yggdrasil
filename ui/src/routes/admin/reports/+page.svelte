<script lang="ts">
  import type { ReportDefinition as ProtoReportDefinition, ReportRun } from "$gen/ygg/report/v1/report_pb";
  import {
    Badge,
    Button,
    Card,
    Input,
    ReportDesigner,
    Select,
    Skeleton,
    createDefaultDefinition,
    serializeReportDefinition,
  } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, reportClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const activeLocale = $derived(authStore.locale);

  let loading = $state(false);
  let definitions = $state<ProtoReportDefinition[]>([]);
  let runs = $state<ReportRun[]>([]);

  let selectedId = $state("");
  let reportKey = $state("helpdesk.ticket_summary");
  let reportName = $state("Helpdesk Ticket Summary");
  let entityType = $state("helpdesk.ticket");
  let definitionJson = $state(serializeReportDefinition(createDefaultDefinition()));
  let outputFormat = $state("pdf");
  let saving = $state(false);
  let running = $state(false);

  async function loadAll(): Promise<void> {
    loading = true;
    try {
      const [defRes, runRes] = await Promise.all([
        reportClient.listReportDefinitions({ limit: 50 }),
        reportClient.listReportRuns({ limit: 50 }),
      ]);
      definitions = defRes.items;
      runs = runRes.items;
      if (!selectedId && defRes.items.length > 0) {
        selectDefinition(defRes.items[0]);
      }
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadAll();
  });

  function selectDefinition(def: ProtoReportDefinition) {
    selectedId = def.id;
    reportKey = def.reportKey;
    reportName = def.name;
    entityType = def.entityType;
    definitionJson = def.definitionJson || serializeReportDefinition(createDefaultDefinition());
  }

  function startNewTemplate() {
    selectedId = "";
    reportKey = "";
    reportName = "";
    entityType = "helpdesk.ticket";
    definitionJson = serializeReportDefinition(createDefaultDefinition());
  }

  async function handleSaveDefinition(nextJson?: string): Promise<void> {
    if (!reportKey.trim() || !reportName.trim() || !entityType.trim()) {
      toastStore.warning("Report key, name, and entity type are required.");
      return;
    }
    saving = true;
    try {
      const res = await reportClient.upsertReportDefinition({
        reportKey: reportKey.trim(),
        name: reportName.trim(),
        entityType: entityType.trim(),
        definitionJson: nextJson ?? definitionJson,
        isActive: true,
      });
      if (res.definition) {
        selectDefinition(res.definition);
      }
      toastStore.success("Report definition saved");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function handleDeleteDefinition(id: string): Promise<void> {
    try {
      await reportClient.deleteReportDefinition({ id });
      toastStore.success("Report definition deleted");
      if (selectedId === id) {
        startNewTemplate();
      }
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleRunReport(): Promise<void> {
    if (!reportKey.trim()) return;
    running = true;
    try {
      const res = await reportClient.runReport({
        reportDefinitionId: selectedId || undefined,
        reportKey: selectedId ? undefined : reportKey.trim(),
        outputFormat,
        queryParamsJson: "{}",
        async: false,
      });
      if (res.inlineContent && res.inlineContent.length > 0 && typeof window !== "undefined") {
        const blob = new Blob([new Uint8Array(res.inlineContent)], {
          type: res.contentType || "application/octet-stream",
        });
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = res.filename || `report.${outputFormat}`;
        a.click();
        URL.revokeObjectURL(url);
      }
      toastStore.success("Report executed");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      running = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-lg font-semibold text-ygg-text">
        {translate("admin.reports.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.reports.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      <Button size="sm" variant="secondary" onclick={startNewTemplate}>
        {translate("admin.reports.new_template", {}, undefined, activeLocale)}
      </Button>
      <Select
        value={outputFormat}
        options={[
          { value: "pdf", label: "PDF" },
          { value: "xlsx", label: "XLSX" },
          { value: "csv", label: "CSV" },
        ]}
        onValueChange={(v) => (outputFormat = v)}
        class="w-28"
      />
      <Button size="sm" loading={running} disabled={!reportKey.trim()} onclick={() => void handleRunReport()}>
        {translate("admin.reports.run_now", {}, undefined, activeLocale)}
      </Button>
    </div>
  </div>

  <!-- Template Metadata & Saved Templates -->
  <Card title="Templates" subtitle={`${definitions.length} template(s)`}>
    {#if loading && definitions.length === 0}
      <Skeleton variant="text" rows={3} />
    {:else if definitions.length > 0}
      <div class="mb-4 flex flex-wrap gap-2">
        {#each definitions as def (def.id)}
          <div class="inline-flex items-center gap-1 rounded-md border px-2.5 py-1 text-xs {def.id === selectedId ? 'border-ygg-primary bg-ygg-primary-subtle' : 'border-ygg-border bg-ygg-surface'}">
            <button type="button" onclick={() => selectDefinition(def)} class="font-medium text-ygg-text">
              {def.name} <span class="font-mono text-[11px] text-ygg-text-muted">({def.reportKey})</span>
            </button>
            <button
              type="button"
              onclick={() => void handleDeleteDefinition(def.id)}
              class="ml-1 text-ygg-danger hover:underline"
              aria-label={translate("ui.action.delete", {}, undefined, activeLocale)}
            >
              ×
            </button>
          </div>
        {/each}
      </div>
    {/if}

    <div class="grid grid-cols-1 gap-3 sm:grid-cols-4">
      <Input label="Report Key" bind:value={reportKey} placeholder="helpdesk.ticket_summary" />
      <Input label="Name" bind:value={reportName} placeholder="Ticket Summary" />
      <Input label="Entity Type" bind:value={entityType} placeholder="helpdesk.ticket" />
      <div class="flex items-end">
        <Button size="sm" loading={saving} onclick={() => void handleSaveDefinition()} class="w-full">
          {translate("report.designer.save", {}, undefined, activeLocale)}
        </Button>
      </div>
    </div>
  </Card>

  <!-- 2-Pane WYSIWYG Report Designer -->
  <ReportDesigner
    bind:definitionJson
    onSave={(json) => void handleSaveDefinition(json)}
  />

  <!-- Report Runs History -->
  <Card title="Report Runs" subtitle={`${runs.length} run(s)`}>
    {#if runs.length === 0}
      <p class="text-xs text-ygg-text-muted">No report runs recorded yet.</p>
    {:else}
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-ygg-border text-ygg-text-muted">
              <th class="py-2 pr-3 font-medium">Run ID</th>
              <th class="py-2 pr-3 font-medium">Format</th>
              <th class="py-2 pr-3 font-medium">Status</th>
              <th class="py-2 font-medium">Error</th>
            </tr>
          </thead>
          <tbody>
            {#each runs as run (run.id)}
              <tr class="border-b border-ygg-border/60">
                <td class="py-2 pr-3 font-mono text-ygg-text-muted">{run.id.slice(0, 8)}...</td>
                <td class="py-2 pr-3 uppercase text-ygg-text">{run.outputFormat}</td>
                <td class="py-2 pr-3">
                  <Badge
                    variant={run.status === "completed" ? "success" : run.status === "failed" ? "danger" : "warning"}
                    label={run.status}
                  />
                </td>
                <td class="py-2 text-ygg-danger">{run.errorMessage || "—"}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Card>
</div>
