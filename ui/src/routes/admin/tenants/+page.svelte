<script lang="ts">
  import type {
    QuotaRule,
    TenantInfo,
    UsageMetricSummary,
  } from "$gen/ygg/tenant/v1/tenant_pb";
  import { Badge, Button, Card, Dialog, Input, Select, Skeleton } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, tenantClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const activeLocale = $derived(authStore.locale);
  const activeTenantId = $derived(authStore.principal?.activeTenantId ?? "");

  let loading = $state(false);
  let periodKey = $state(currentMonthKey());
  let quotas = $state<QuotaRule[]>([]);
  let metrics = $state<UsageMetricSummary[]>([]);

  let quotaMetric = $state("api_requests");
  let quotaSoft = $state("100000");
  let quotaHard = $state("250000");
  let quotaPeriod = $state("monthly");
  let savingQuota = $state(false);

  let provisionOpen = $state(false);
  let provSlug = $state("");
  let provName = $state("");
  let provOrgCode = $state("HQ");
  let provOrgName = $state("Headquarters");
  let provAdminEmail = $state("");
  let provAdminName = $state("");
  let provAdminPassword = $state("");
  let provisioning = $state(false);
  let provisionedTenant = $state<TenantInfo | null>(null);

  let lifecycleTenantId = $state("");
  let suspendReason = $state("");
  let purgeSlug = $state("");
  let acting = $state(false);

  function currentMonthKey(): string {
    const now = new Date();
    const y = now.getUTCFullYear();
    const m = String(now.getUTCMonth() + 1).padStart(2, "0");
    return `${y}-${m}`;
  }

  $effect(() => {
    if (activeTenantId && !lifecycleTenantId) {
      lifecycleTenantId = activeTenantId;
    }
  });

  async function loadUsage(): Promise<void> {
    loading = true;
    try {
      const res = await tenantClient.getUsageSummary({ periodKey });
      quotas = res.quotas;
      metrics = res.metrics;
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadUsage();
  });

  async function handleSaveQuota(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    savingQuota = true;
    try {
      await tenantClient.upsertTenantQuota({
        metricKey: quotaMetric,
        softLimit: BigInt(Math.max(0, Number(quotaSoft) || 0)),
        hardLimit: BigInt(Math.max(0, Number(quotaHard) || 0)),
        period: quotaPeriod,
      });
      toastStore.success(translate("admin.quotas.save", {}, undefined, activeLocale));
      await loadUsage();
    } catch (err) {
      handleRpcError(err);
    } finally {
      savingQuota = false;
    }
  }

  async function handleProvision(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    provisioning = true;
    try {
      const res = await tenantClient.provisionTenant({
        slug: provSlug.trim(),
        name: provName.trim(),
        rootOrgUnitCode: provOrgCode.trim(),
        rootOrgUnitName: provOrgName.trim(),
        adminEmail: provAdminEmail.trim(),
        adminDisplayName: provAdminName.trim(),
        adminPassword: provAdminPassword,
      });
      provisionedTenant = res.tenant ?? null;
      if (res.tenant?.id) {
        lifecycleTenantId = res.tenant.id;
      }
      provisionOpen = false;
      provPasswordReset();
      toastStore.success(`Provisioned ${res.tenant?.slug ?? "tenant"}`);
    } catch (err) {
      handleRpcError(err);
    } finally {
      provisioning = false;
    }
  }

  function provPasswordReset() {
    provSlug = "";
    provName = "";
    provAdminEmail = "";
    provAdminName = "";
    provAdminPassword = "";
  }

  async function handleSuspend(): Promise<void> {
    if (!lifecycleTenantId.trim()) return;
    acting = true;
    try {
      const res = await tenantClient.suspendTenant({
        tenantId: lifecycleTenantId.trim(),
        reason: suspendReason.trim() || "Administrative suspension",
      });
      provisionedTenant = res.tenant ?? null;
      toastStore.success("Tenant suspended");
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }

  async function handleResume(): Promise<void> {
    if (!lifecycleTenantId.trim()) return;
    acting = true;
    try {
      const res = await tenantClient.resumeTenant({
        tenantId: lifecycleTenantId.trim(),
      });
      provisionedTenant = res.tenant ?? null;
      toastStore.success("Tenant resumed");
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }

  async function handleExportArchive(): Promise<void> {
    if (!lifecycleTenantId.trim()) return;
    acting = true;
    try {
      const res = await tenantClient.exportTenantArchive({
        tenantId: lifecycleTenantId.trim(),
      });
      toastStore.success(`Export job #${res.jobId.toString()} (${res.status})`);
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }

  async function handlePurge(): Promise<void> {
    if (!lifecycleTenantId.trim() || !purgeSlug.trim()) return;
    acting = true;
    try {
      const res = await tenantClient.purgeTenant({
        tenantId: lifecycleTenantId.trim(),
        confirmationSlug: purgeSlug.trim(),
        delayHours: 720,
      });
      provisionedTenant = res.tenant ?? null;
      toastStore.warning("Tenant purge scheduled");
    } catch (err) {
      handleRpcError(err);
    } finally {
      acting = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-lg font-semibold text-ygg-text">
        {translate("admin.tenants.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.tenants.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>
    <div class="flex items-center gap-2">
      <Button size="sm" onclick={() => (provisionOpen = true)}>
        {translate("admin.tenants.provision", {}, undefined, activeLocale)}
      </Button>
    </div>
  </div>

  <!-- Usage & Quotas -->
  <Card
    title={translate("admin.tenants.quotas_title", {}, undefined, activeLocale)}
    subtitle={`Period: ${periodKey}`}
  >
    <div class="mb-4 flex flex-wrap items-end gap-3">
      <Input label={translate("admin.quotas.period", {}, undefined, activeLocale)} bind:value={periodKey} class="w-36" />
      <Button size="sm" variant="secondary" onclick={() => void loadUsage()}>
        {translate("ui.action.reload", {}, undefined, activeLocale)}
      </Button>
    </div>

    {#if loading && metrics.length === 0}
      <Skeleton variant="table" rows={4} />
    {:else}
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-ygg-border text-ygg-text-muted">
              <th class="py-2 pr-3 font-medium">{translate("admin.quotas.metric", {}, undefined, activeLocale)}</th>
              <th class="py-2 pr-3 font-medium">{translate("admin.quotas.period", {}, undefined, activeLocale)}</th>
              <th class="py-2 pr-3 font-medium">{translate("admin.quotas.current", {}, undefined, activeLocale)}</th>
              <th class="py-2 pr-3 font-medium">{translate("admin.quotas.soft_limit", {}, undefined, activeLocale)}</th>
              <th class="py-2 pr-3 font-medium">{translate("admin.quotas.hard_limit", {}, undefined, activeLocale)}</th>
              <th class="py-2 font-medium">Status</th>
            </tr>
          </thead>
          <tbody>
            {#each metrics as m (`${m.metricKey}-${m.periodKey}`)}
              <tr class="border-b border-ygg-border/60">
                <td class="py-2 pr-3 font-mono text-ygg-text">{m.metricKey}</td>
                <td class="py-2 pr-3 text-ygg-text-muted">{m.periodKey}</td>
                <td class="py-2 pr-3 font-medium text-ygg-text tabular-nums">{m.currentValue.toString()}</td>
                <td class="py-2 pr-3 text-ygg-text-muted tabular-nums">{m.softLimit.toString()}</td>
                <td class="py-2 pr-3 text-ygg-text-muted tabular-nums">{m.hardLimit.toString()}</td>
                <td class="py-2">
                  {#if m.hardLimitExceeded}
                    <Badge variant="danger" label="Hard Limit" />
                  {:else if m.softLimitExceeded}
                    <Badge variant="warning" label="Soft Limit" />
                  {:else}
                    <Badge variant="success" label="OK" />
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}

    <form onsubmit={handleSaveQuota} class="mt-4 grid grid-cols-1 gap-3 border-t border-ygg-border pt-4 sm:grid-cols-5">
      <Select
        label={translate("admin.quotas.metric", {}, undefined, activeLocale)}
        bind:value={quotaMetric}
        options={[
          { value: "api_requests", label: "api_requests" },
          { value: "storage_bytes", label: "storage_bytes" },
          { value: "active_users", label: "active_users" },
          { value: "jobs_enqueued", label: "jobs_enqueued" },
          { value: "webhook_deliveries", label: "webhook_deliveries" },
        ]}
      />
      <Input label={translate("admin.quotas.soft_limit", {}, undefined, activeLocale)} type="number" bind:value={quotaSoft} />
      <Input label={translate("admin.quotas.hard_limit", {}, undefined, activeLocale)} type="number" bind:value={quotaHard} />
      <Select
        label={translate("admin.quotas.period", {}, undefined, activeLocale)}
        bind:value={quotaPeriod}
        options={[
          { value: "monthly", label: "monthly" },
          { value: "total", label: "total" },
        ]}
      />
      <div class="flex items-end">
        <Button type="submit" size="sm" loading={savingQuota} class="w-full">
          {translate("admin.quotas.save", {}, undefined, activeLocale)}
        </Button>
      </div>
    </form>
  </Card>

  <!-- Lifecycle Actions -->
  <Card title="Tenant Lifecycle" subtitle="Suspend, resume, export redacted archive, or schedule purge">
    <div class="grid grid-cols-1 gap-3 sm:grid-cols-3">
      <Input label="Target Tenant ID" bind:value={lifecycleTenantId} />
      <Input label="Suspension Reason" bind:value={suspendReason} placeholder="Policy / billing hold" />
      <Input label="Purge Confirmation Slug" bind:value={purgeSlug} placeholder="tenant-slug" />
    </div>

    {#if provisionedTenant}
      <div class="mt-3 flex flex-wrap items-center gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted px-3 py-2 text-xs">
        <span class="font-semibold text-ygg-text">{provisionedTenant.name}</span>
        <span class="font-mono text-ygg-text-muted">({provisionedTenant.slug})</span>
        <Badge variant={provisionedTenant.status === "active" ? "success" : "warning"} label={provisionedTenant.status} />
      </div>
    {/if}

    <div class="mt-4 flex flex-wrap gap-2">
      <Button size="sm" variant="secondary" disabled={acting} onclick={() => void handleSuspend()}>
        {translate("admin.tenants.suspend", {}, undefined, activeLocale)}
      </Button>
      <Button size="sm" variant="secondary" disabled={acting} onclick={() => void handleResume()}>
        {translate("admin.tenants.resume", {}, undefined, activeLocale)}
      </Button>
      <Button size="sm" variant="secondary" disabled={acting} onclick={() => void handleExportArchive()}>
        {translate("admin.tenants.export_archive", {}, undefined, activeLocale)}
      </Button>
      <Button size="sm" variant="danger" disabled={acting || !purgeSlug.trim()} onclick={() => void handlePurge()}>
        {translate("admin.tenants.purge", {}, undefined, activeLocale)}
      </Button>
    </div>
  </Card>
</div>

<Dialog
  open={provisionOpen}
  onOpenChange={(o) => (provisionOpen = o)}
  title={translate("admin.tenants.provision", {}, undefined, activeLocale)}
>
  <form onsubmit={handleProvision} class="flex flex-col gap-3">
    <Input label="Tenant Slug" bind:value={provSlug} required placeholder="acme-corp" />
    <Input label="Organization Name" bind:value={provName} required placeholder="Acme Corp" />
    <div class="grid grid-cols-2 gap-3">
      <Input label="Root Branch Code" bind:value={provOrgCode} required />
      <Input label="Root Branch Name" bind:value={provOrgName} required />
    </div>
    <Input label="Admin Email" type="email" bind:value={provAdminEmail} required />
    <Input label="Admin Display Name" bind:value={provAdminName} required />
    <Input label="Admin Password" type="password" bind:value={provAdminPassword} required />
    <div class="mt-2 flex justify-end gap-2">
      <Button variant="secondary" onclick={() => (provisionOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" loading={provisioning}>
        {translate("admin.tenants.provision", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>
