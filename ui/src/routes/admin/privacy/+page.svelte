<script lang="ts">
  import type { ErasureRequest, RetentionPolicy } from "$gen/ygg/privacy/v1/privacy_pb";
  import { Badge, Button, Card, EmptyState, Icon, Skeleton } from "$lib/components/ui";
  import { handleRpcError, privacyClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const isImpersonating = $derived(authStore.isImpersonating);

  let loading = $state(true);
  let savingPolicy = $state(false);
  let submittingErasure = $state(false);
  let approvingId = $state("");

  let policies = $state<RetentionPolicy[]>([]);
  let requests = $state<ErasureRequest[]>([]);

  let entityType = $state("helpdesk.ticket");
  let retentionDays = $state(365);
  let action = $state("crypto_shred");
  let isActive = $state(true);

  let subjectType = $state("customer");
  let subjectId = $state("");
  let reason = $state("");

  async function loadAll(): Promise<void> {
    loading = true;
    try {
      const [pRes, eRes] = await Promise.all([
        privacyClient.listRetentionPolicies({}),
        privacyClient.listErasureRequests({ limit: 50 }),
      ]);
      policies = pRes.items;
      requests = eRes.items;
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadAll();
  });

  async function handleSavePolicy(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (isImpersonating || savingPolicy) return;
    savingPolicy = true;
    try {
      await privacyClient.upsertRetentionPolicy({
        entityType: entityType.trim(),
        retentionDays: Number(retentionDays) || 365,
        action,
        isActive,
      });
      toastStore.success("Retention policy saved", entityType);
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      savingPolicy = false;
    }
  }

  async function handleRequestErasure(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (isImpersonating || submittingErasure) return;
    submittingErasure = true;
    try {
      await privacyClient.requestErasure({
        subjectType: subjectType.trim(),
        subjectId: subjectId.trim(),
        reason: reason.trim(),
      });
      toastStore.success("Erasure request created");
      subjectId = "";
      reason = "";
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      submittingErasure = false;
    }
  }

  async function handleApprove(id: string): Promise<void> {
    if (isImpersonating || approvingId) return;
    approvingId = id;
    try {
      await privacyClient.approveErasure({ id });
      toastStore.success("Erasure approved & queued");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      approvingId = "";
    }
  }

  function statusVariant(status: string): "success" | "warning" | "danger" | "muted" {
    switch (status) {
      case "completed":
        return "success";
      case "approved":
      case "processing":
      case "pending":
        return "warning";
      case "rejected":
        return "danger";
      default:
        return "muted";
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">Privacy &amp; UU PDP Compliance</h2>
      <p class="text-xs text-ygg-text-muted">
        Configure data retention policies and execute cryptographic erasure (crypto-shredding) requests.
      </p>
    </div>
    <Button variant="secondary" size="sm" onclick={() => void loadAll()}>
      <Icon name="refresh-cw" size={14} />
      <span>Refresh</span>
    </Button>
  </div>

  {#if loading}
    <Skeleton variant="table" rows={4} />
  {:else}
    <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
      <Card title="Data Retention Policies" padding="md">
        <form class="flex flex-col gap-3" onsubmit={(e) => void handleSavePolicy(e)}>
          <div class="grid grid-cols-1 gap-2 sm:grid-cols-3">
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Entity Type</span>
              <input
                type="text"
                bind:value={entityType}
                required
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 font-mono text-sm text-ygg-text"
              />
            </label>
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Days</span>
              <input
                type="number"
                min={1}
                max={36500}
                bind:value={retentionDays}
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 text-sm text-ygg-text"
              />
            </label>
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Action</span>
              <select
                bind:value={action}
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 text-sm text-ygg-text"
              >
                <option value="crypto_shred">crypto_shred</option>
                <option value="anonymize">anonymize</option>
                <option value="soft_delete">soft_delete</option>
                <option value="purge">purge</option>
              </select>
            </label>
          </div>
          <div class="flex items-center justify-between gap-3">
            <label class="flex items-center gap-2 text-xs text-ygg-text">
              <input type="checkbox" bind:checked={isActive} />
              <span>Active</span>
            </label>
            <Button type="submit" variant="primary" size="sm" disabled={isImpersonating} loading={savingPolicy}>
              Save Policy
            </Button>
          </div>
        </form>

        <div class="mt-4 border-t border-ygg-border pt-3">
          {#if policies.length === 0}
            <EmptyState title="No retention policies" description="Add a retention rule above." />
          {:else}
            <div class="flex flex-col gap-2">
              {#each policies as p (p.id)}
                <div class="flex items-center justify-between rounded-md border border-ygg-border bg-ygg-surface-muted px-3 py-2 text-xs">
                  <div>
                    <span class="font-mono font-medium text-ygg-text">{p.entityType}</span>
                    <span class="ml-2 text-ygg-text-muted">{p.retentionDays}d · {p.action}</span>
                  </div>
                  <Badge variant={p.isActive ? "success" : "muted"} size="sm">
                    {p.isActive ? "active" : "inactive"}
                  </Badge>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      </Card>

      <Card title="UU PDP Erasure Requests" padding="md">
        <form class="flex flex-col gap-3" onsubmit={(e) => void handleRequestErasure(e)}>
          <div class="grid grid-cols-1 gap-2 sm:grid-cols-2">
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Subject Type</span>
              <input
                type="text"
                bind:value={subjectType}
                required
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 font-mono text-sm text-ygg-text"
              />
            </label>
            <label class="flex flex-col gap-1 text-xs">
              <span class="font-medium text-ygg-text">Subject UUID</span>
              <input
                type="text"
                bind:value={subjectId}
                required
                placeholder="01930000-..."
                class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 font-mono text-sm text-ygg-text"
              />
            </label>
          </div>
          <label class="flex flex-col gap-1 text-xs">
            <span class="font-medium text-ygg-text">Reason</span>
            <input
              type="text"
              bind:value={reason}
              placeholder="UU PDP Article 8 deletion request"
              class="rounded-md border border-ygg-border bg-ygg-surface px-2.5 py-1.5 text-sm text-ygg-text"
            />
          </label>
          <div class="flex justify-end">
            <Button type="submit" variant="primary" size="sm" disabled={isImpersonating} loading={submittingErasure}>
              Submit Erasure Request
            </Button>
          </div>
        </form>

        <div class="mt-4 border-t border-ygg-border pt-3">
          {#if requests.length === 0}
            <EmptyState title="No erasure requests" description="Submitted requests appear here for approval." />
          {:else}
            <div class="flex flex-col gap-2">
              {#each requests as req (req.id)}
                <div class="flex items-center justify-between gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted px-3 py-2 text-xs">
                  <div class="min-w-0">
                    <div class="font-mono font-medium text-ygg-text">
                      {req.subjectType} · {req.subjectId.slice(0, 8)}...
                    </div>
                    <div class="text-ygg-text-muted">{req.reason || "-"}</div>
                  </div>
                  <div class="flex items-center gap-2">
                    <Badge variant={statusVariant(req.status)} size="sm">{req.status}</Badge>
                    {#if req.status === "pending"}
                      <Button
                        variant="danger"
                        size="sm"
                        disabled={isImpersonating}
                        loading={approvingId === req.id}
                        onclick={() => void handleApprove(req.id)}
                      >
                        Approve &amp; Shred
                      </Button>
                    {/if}
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      </Card>
    </div>
  {/if}
</div>
