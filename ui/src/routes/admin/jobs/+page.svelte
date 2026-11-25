<script lang="ts">
  import type { JobItem } from "$gen/ygg/admin/v1/admin_pb";
  import { Badge, Button, Card, Icon, Select } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { adminClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let loading = $state(false);
  let acting = $state(false);
  let jobs = $state<JobItem[]>([]);
  let stateCounts = $state<Record<string, bigint>>({});
  let stateFilter = $state("");

  const activeLocale = $derived(authStore.locale);

  async function loadJobs() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      const resp = await adminClient.listJobs({
        state: stateFilter,
        limit: 100,
      });
      jobs = resp.items ?? [];
      stateCounts = resp.stateCounts ?? {};
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void authStore.principal?.activeTenantId;
    void loadJobs();
  });

  async function handleRetry(id: bigint) {
    acting = true;
    try {
      await adminClient.retryJob({ jobId: id });
      await loadJobs();
      toastStore.success(translate("admin.jobs.retry", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }

  async function handleCancel(id: bigint) {
    acting = true;
    try {
      await adminClient.cancelJob({ jobId: id });
      await loadJobs();
      toastStore.success(translate("admin.jobs.cancel", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }

  function stateVariant(state: string): "success" | "warning" | "danger" | "primary" | "muted" {
    switch (state) {
      case "completed":
        return "success";
      case "running":
      case "available":
        return "primary";
      case "retryable":
      case "scheduled":
        return "warning";
      case "discarded":
      case "cancelled":
        return "danger";
      default:
        return "muted";
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">
        {translate("admin.jobs.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.jobs.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <div class="flex items-center gap-2">
      <div class="w-44">
        <Select
          bind:value={stateFilter}
          onValueChange={() => void loadJobs()}
          options={[
            { value: "", label: "All States" },
            { value: "available", label: "available" },
            { value: "scheduled", label: "scheduled" },
            { value: "retryable", label: "retryable" },
            { value: "running", label: "running" },
            { value: "completed", label: "completed" },
            { value: "cancelled", label: "cancelled" },
            { value: "discarded", label: "discarded" },
          ]}
        />
      </div>
      <Button variant="secondary" size="sm" onclick={loadJobs} {loading}>
        <Icon name="refresh" size={14} />
      </Button>
    </div>
  </div>

  {#if Object.keys(stateCounts).length > 0}
    <div class="grid gap-3 sm:grid-cols-4">
      {#each Object.entries(stateCounts) as [st, cnt] (st)}
        <Card class="p-3">
          <div class="flex items-center justify-between">
            <Badge variant={stateVariant(st)} size="sm">{st}</Badge>
            <span class="text-base font-bold text-ygg-text tabular-nums">{cnt.toString()}</span>
          </div>
        </Card>
      {/each}
    </div>
  {/if}

  <Card>
    <div class="overflow-x-auto">
      <table class="w-full border-collapse text-left text-xs">
        <thead>
          <tr class="border-b border-ygg-border text-ygg-text-muted">
            <th class="py-2 pr-3 font-medium">ID</th>
            <th class="py-2 pr-3 font-medium">Kind</th>
            <th class="py-2 pr-3 font-medium">Queue</th>
            <th class="py-2 pr-3 font-medium">State</th>
            <th class="py-2 pr-3 font-medium">Attempts</th>
            <th class="py-2 pr-3 font-medium">Last Error</th>
            <th class="py-2 text-right font-medium">Actions</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-ygg-border/70">
          {#each jobs as job (job.id)}
            <tr>
              <td class="py-2.5 pr-3 font-mono tabular-nums">{job.id.toString()}</td>
              <td class="py-2.5 pr-3 font-semibold text-ygg-text">{job.kind}</td>
              <td class="py-2.5 pr-3 font-mono text-ygg-text-muted">{job.queue}</td>
              <td class="py-2.5 pr-3">
                <Badge variant={stateVariant(job.state)} size="sm">{job.state}</Badge>
              </td>
              <td class="py-2.5 pr-3 tabular-nums">
                {job.attempt} / {job.maxAttempts}
              </td>
              <td class="py-2.5 pr-3 max-w-xs truncate text-ygg-danger">
                {job.lastError || "—"}
              </td>
              <td class="py-2.5 text-right">
                <div class="inline-flex gap-1.5">
                  {#if job.state === "retryable" || job.state === "discarded" || job.state === "cancelled" || job.state === "scheduled"}
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={acting}
                      onclick={() => void handleRetry(job.id)}
                    >
                      <Icon name="play" size={12} />
                      <span>{translate("admin.jobs.retry", {}, undefined, activeLocale)}</span>
                    </Button>
                  {/if}
                  {#if job.state === "available" || job.state === "pending" || job.state === "retryable" || job.state === "scheduled"}
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={acting}
                      onclick={() => void handleCancel(job.id)}
                    >
                      <Icon name="ban" size={12} class="text-ygg-danger" />
                    </Button>
                  {/if}
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </Card>
</div>
