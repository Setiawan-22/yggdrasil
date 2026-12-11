<script lang="ts">
  import type { BackupRun, BackupSchedule } from "$gen/ygg/backup/v1/backup_pb";
  import { Badge, Button, Card, EmptyState, Icon, Skeleton } from "$lib/components/ui";
  import { backupClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const isImpersonating = $derived(authStore.isImpersonating);

  let loading = $state(true);
  let savingSchedule = $state(false);
  let triggering = $state(false);
  let restoringId = $state("");
  let confirmRestoreRun = $state<BackupRun | null>(null);
  let confirmText = $state("");

  let schedules = $state<BackupSchedule[]>([]);
  let runs = $state<BackupRun[]>([]);

  let schedName = $state("nightly-core");
  let schedCron = $state("0 2 * * *");
  let schedRetention = $state(7);
  let schedPrefix = $state("backups/postgres");
  let schedActive = $state(true);

  async function loadAll(): Promise<void> {
    loading = true;
    try {
      const [sRes, rRes] = await Promise.all([
        backupClient.listBackupSchedules({}),
        backupClient.listBackupRuns({ limit: 50 }),
      ]);
      schedules = sRes.items;
      runs = rRes.items;
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadAll();
  });

  async function handleSaveSchedule(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (isImpersonating || savingSchedule) return;
    savingSchedule = true;
    try {
      await backupClient.upsertBackupSchedule({
        name: schedName.trim(),
        cronExpr: schedCron.trim(),
        retentionCount: Number(schedRetention) || 7,
        storagePrefix: schedPrefix.trim() || "backups/postgres",
        isActive: schedActive,
      });
      toastStore.success("Backup schedule saved", schedName);
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      savingSchedule = false;
    }
  }

  async function handleTriggerNow(scheduleId = ""): Promise<void> {
    if (isImpersonating || triggering) return;
    triggering = true;
    try {
      const res = await backupClient.triggerBackup({ scheduleId });
      toastStore.success("Backup queued", res.run?.id ?? "");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      triggering = false;
    }
  }

  async function handleExecuteRestore(): Promise<void> {
    if (!confirmRestoreRun || isImpersonating || restoringId) return;
    if (confirmText.trim().toUpperCase() !== "RESTORE") {
      toastStore.warning("Confirmation required", "Type RESTORE to confirm database restore.");
      return;
    }
    restoringId = confirmRestoreRun.id;
    try {
      const res = await backupClient.restoreBackup({
        runId: confirmRestoreRun.id,
        expectedSha256: confirmRestoreRun.sha256Checksum,
        confirm: true,
      });
      toastStore.success("Database restored", `SHA-256 verified: ${res.verifiedSha256.slice(0, 12)}...`);
      confirmRestoreRun = null;
      confirmText = "";
    } catch (err) {
      handleRpcError(err);
    } finally {
      restoringId = "";
    }
  }

  function statusVariant(status: string): "success" | "warning" | "danger" | "muted" {
    switch (status) {
      case "completed":
        return "success";
      case "running":
      case "queued":
        return "warning";
      case "failed":
        return "danger";
      default:
        return "muted";
    }
  }

  function formatBytes(n: bigint): string {
    const num = Number(n);
    if (!Number.isFinite(num) || num <= 0) return "0 B";
    if (num < 1024) return `${num} B`;
    if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
    return `${(num / (1024 * 1024)).toFixed(2)} MB`;
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">Backup &amp; Restore Scheduler</h2>
      <p class="text-xs text-ygg-text-muted">
        Manage automated PostgreSQL dump schedules, SHA-256 verified archives, and confirmed restores.
      </p>
    </div>
    <div class="flex items-center gap-2">
      <Button variant="secondary" size="sm" onclick={() => void loadAll()}>
        <Icon name="refresh-cw" size={14} />
        <span>Refresh</span>
      </Button>
      <Button
        variant="primary"
        size="sm"
        disabled={isImpersonating || triggering}
        loading={triggering}
        onclick={() => void handleTriggerNow("")}
      >
        <Icon name="database" size={14} />
        <span>Trigger Backup Now</span>
      </Button>
    </div>
  </div>

  {#if loading}
    <Skeleton variant="table" rows={4} />
  {:else}
    <div class="grid grid-cols-1 gap-5 lg:grid-cols-3">
      <Card title="Backup Schedule" padding="md">
        <form class="flex flex-col gap-3" onsubmit={(e) => void handleSaveSchedule(e)}>
          <label class="flex flex-col gap-1 text-xs">
            <span class="font-medium text-ygg-text">Schedule Name</span>
            <input
              type="text"
              bind:value={schedName}
              required
              class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 text-sm text-ygg-text"
            />
          </label>
          <label class="flex flex-col gap-1 text-xs">
            <span class="font-medium text-ygg-text">Cron Expression</span>
            <input
              type="text"
              bind:value={schedCron}
              required
              class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 font-mono text-sm text-ygg-text"
            />
          </label>
          <div class="grid grid-cols-2 gap-2">
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Retention Count</span>
              <input
                type="number"
                min={1}
                max={365}
                bind:value={schedRetention}
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 text-sm text-ygg-text"
              />
            </label>
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Storage Prefix</span>
              <input
                type="text"
                bind:value={schedPrefix}
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 font-mono text-sm text-ygg-text"
              />
            </label>
          </div>
          <label class="flex items-center gap-2 text-xs text-ygg-text">
            <input type="checkbox" bind:checked={schedActive} />
            <span>Schedule active</span>
          </label>
          <Button type="submit" variant="primary" size="sm" disabled={isImpersonating} loading={savingSchedule}>
            Save Schedule
          </Button>
        </form>

        {#if schedules.length > 0}
          <div class="mt-4 flex flex-col gap-2 border-t border-ygg-border pt-3">
            {#each schedules as sched (sched.id)}
              <div class="flex items-center justify-between gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted px-2.5 py-2 text-xs">
                <div class="min-w-0">
                  <div class="font-medium text-ygg-text">{sched.name}</div>
                  <div class="font-mono text-[11px] text-ygg-text-muted">
                    {sched.cronExpr} · keep {sched.retentionCount}
                  </div>
                </div>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={isImpersonating || triggering}
                  onclick={() => void handleTriggerNow(sched.id)}
                >
                  Run
                </Button>
              </div>
            {/each}
          </div>
        {/if}
      </Card>

      <div class="lg:col-span-2">
        <Card title="Backup Archives &amp; Runs" padding="md">
          {#if runs.length === 0}
            <EmptyState
              title="No backup runs yet"
              description="Trigger a manual backup or configure a schedule to create SHA-256 verified archives."
            />
          {:else}
            <div class="overflow-x-auto">
              <table class="w-full border-collapse text-left text-xs">
                <thead>
                  <tr class="border-b border-ygg-border text-ygg-text-muted">
                    <th class="py-2 pr-3 font-medium">Trigger</th>
                    <th class="py-2 pr-3 font-medium">Status</th>
                    <th class="py-2 pr-3 font-medium">Archive</th>
                    <th class="py-2 pr-3 font-medium">Size</th>
                    <th class="py-2 pr-3 font-medium">SHA-256</th>
                    <th class="py-2 text-right font-medium">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {#each runs as run (run.id)}
                    <tr class="border-b border-ygg-border/60">
                      <td class="py-2 pr-3 text-ygg-text">{run.triggerKind}</td>
                      <td class="py-2 pr-3">
                        <Badge variant={statusVariant(run.status)} size="sm">{run.status}</Badge>
                      </td>
                      <td class="py-2 pr-3 font-mono text-[11px] text-ygg-text-muted">
                        {run.objectKey || "-"}
                      </td>
                      <td class="py-2 pr-3 tabular-nums text-ygg-text">{formatBytes(run.sizeBytes)}</td>
                      <td class="py-2 pr-3 font-mono text-[11px] text-ygg-text-muted">
                        {run.sha256Checksum ? `${run.sha256Checksum.slice(0, 12)}...` : "-"}
                      </td>
                      <td class="py-2 text-right">
                        {#if run.status === "completed"}
                          <Button
                            variant="secondary"
                            size="sm"
                            disabled={isImpersonating}
                            onclick={() => {
                              confirmRestoreRun = run;
                              confirmText = "";
                            }}
                          >
                            Restore
                          </Button>
                        {/if}
                      </td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {/if}
        </Card>
      </div>
    </div>
  {/if}

  {#if confirmRestoreRun}
    <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
      <div class="w-full max-w-md rounded-lg border border-ygg-border bg-ygg-surface p-5 shadow-lg">
        <h3 class="text-sm font-semibold text-ygg-danger">Confirm Database Restore</h3>
        <p class="mt-1 text-xs text-ygg-text-muted">
          Restoring <span class="font-mono text-ygg-text">{confirmRestoreRun.objectKey}</span> will overwrite active data after verifying SHA-256. Type <span class="font-mono font-semibold text-ygg-text">RESTORE</span> to proceed.
        </p>
        <input
          type="text"
          bind:value={confirmText}
          placeholder="RESTORE"
          class="mt-3 w-full rounded-md border border-ygg-border bg-ygg-surface px-3 py-1.5 font-mono text-sm text-ygg-text"
        />
        <div class="mt-4 flex justify-end gap-2">
          <Button variant="ghost" size="sm" onclick={() => { confirmRestoreRun = null; }}>
            Cancel
          </Button>
          <Button
            variant="danger"
            size="sm"
            loading={restoringId !== ""}
            onclick={() => void handleExecuteRestore()}
          >
            Confirm Restore
          </Button>
        </div>
      </div>
    </div>
  {/if}
</div>
