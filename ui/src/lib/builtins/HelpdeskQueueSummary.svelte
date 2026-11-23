<script lang="ts">
  import { untrack } from "svelte";
  import type { GetQueueSummaryResponse } from "$gen/helpdesk/v1/ticket_pb";
  import type { NavItem } from "$gen/ygg/shell/v1/shell_pb";
  import { Badge, Button, Card, EmptyState, Icon, Skeleton, Table } from "$lib/components/ui";
  import { ticketClient } from "$lib/helpdesk/client";
  import { handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";

  interface Props {
    navItem?: NavItem;
  }

  let { navItem }: Props = $props();

  let summary = $state<GetQueueSummaryResponse | null>(null);
  let loading = $state(false);
  let loadError = $state("");
  let requestSeq = 0;

  async function loadSummary() {
    const seq = ++requestSeq;
    loading = true;
    loadError = "";
    try {
      const resp = await ticketClient.getQueueSummary({});
      if (seq !== requestSeq) return;
      summary = resp;
    } catch (err) {
      if (seq !== requestSeq) return;
      const norm = handleRpcError(err, {
        onRetry: () => {
          void loadSummary();
        },
      });
      loadError = norm.summary;
    } finally {
      if (seq === requestSeq) {
        loading = false;
      }
    }
  }

  $effect(() => {
    const tenantId = authStore.principal?.activeTenantId ?? "";
    const orgUnitId = authStore.principal?.activeOrgUnitId ?? "";
    if (!tenantId) {
      summary = null;
      return;
    }
    void orgUnitId;
    untrack(() => {
      void loadSummary();
    });
  });

  const completedCount = $derived(
    summary ? summary.resolvedCount + summary.closedCount : 0n,
  );
</script>

<section
  data-testid="helpdesk-queue-summary"
  aria-label={navItem?.label || "Helpdesk Queue Summary"}
  class="flex flex-col gap-5"
>
  <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-ygg-border bg-ygg-surface px-4 py-3 [box-shadow:var(--ygg-shadow-sm)]">
    <div class="flex items-center gap-2.5">
      <span class="flex h-8 w-8 items-center justify-center rounded-md bg-ygg-primary-subtle text-ygg-primary">
        <Icon name="ticket" size={16} />
      </span>
      <div>
        <p class="text-sm font-semibold text-ygg-text">
          {navItem?.label || "Queue Summary"}
        </p>
        <p class="text-xs text-ygg-text-muted">
          Live ticket volume across active branch scope
        </p>
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      <Button
        variant="secondary"
        size="sm"
        disabled={loading}
        onclick={() => {
          void loadSummary();
        }}
      >
        <Icon name="refresh" size={14} />
        <span>Refresh</span>
      </Button>
      <Button variant="primary" size="sm" href="/view/helpdesk-tickets">
        <Icon name="ticket" size={14} />
        <span>Open Ticket Queue</span>
      </Button>
    </div>
  </div>

  {#if loading && !summary}
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
      {#each [0, 1, 2, 3] as idx (idx)}
        <Skeleton variant="card" rows={2} />
      {/each}
    </div>
    <Skeleton variant="table" rows={4} />
  {:else if loadError && !summary}
    <EmptyState
      icon="alert-circle"
      title="Unable to load queue summary"
      description={loadError}
      actionLabel="Retry"
      onaction={() => {
        void loadSummary();
      }}
    />
  {:else if summary}
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <Card padding="md">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-ygg-text-muted">Total Tickets</span>
          <Badge variant="default" size="sm">All</Badge>
        </div>
        <p class="mt-2 text-3xl font-bold text-ygg-text tabular-nums">
          {summary.totalCount.toString()}
        </p>
      </Card>

      <Card padding="md">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-ygg-text-muted">Open</span>
          <Badge variant="warning" size="sm">Open</Badge>
        </div>
        <p class="mt-2 text-3xl font-bold text-ygg-text tabular-nums">
          {summary.openCount.toString()}
        </p>
      </Card>

      <Card padding="md">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-ygg-text-muted">In Progress</span>
          <Badge variant="primary" size="sm">Active</Badge>
        </div>
        <p class="mt-2 text-3xl font-bold text-ygg-text tabular-nums">
          {summary.inProgressCount.toString()}
        </p>
      </Card>

      <Card padding="md">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-ygg-text-muted">Resolved / Closed</span>
          <Badge variant="success" size="sm">Done</Badge>
        </div>
        <p class="mt-2 text-3xl font-bold text-ygg-text tabular-nums">
          {completedCount.toString()}
        </p>
        <p class="mt-1 text-xs text-ygg-text-muted tabular-nums">
          {summary.resolvedCount.toString()} resolved · {summary.closedCount.toString()} closed
        </p>
      </Card>
    </div>

    <Card title="Queue Breakdown by Branch" padding="none">
      {#if summary.branches.length === 0}
        <div class="p-6">
          <EmptyState
            icon="building"
            title="No branch stats available"
            description="Tickets will appear here grouped by branch once created."
          />
        </div>
      {:else}
        <Table ariaLabel="Branch queue breakdown" class="border-0 rounded-none shadow-none">
          {#snippet head()}
            <tr>
              <th scope="col" class="px-4 py-3 text-left">Branch</th>
              <th scope="col" class="px-4 py-3 text-left">Code</th>
              <th scope="col" class="px-4 py-3 text-right">Open</th>
              <th scope="col" class="px-4 py-3 text-right">In Progress</th>
              <th scope="col" class="px-4 py-3 text-right">Resolved</th>
              <th scope="col" class="px-4 py-3 text-right">Closed</th>
              <th scope="col" class="px-4 py-3 text-right">Total</th>
            </tr>
          {/snippet}

          {#each summary.branches as branch (branch.orgUnitId)}
            <tr class="transition-colors hover:bg-ygg-surface-muted/50">
              <td class="px-4 py-3 font-medium text-ygg-text">{branch.orgUnitName}</td>
              <td class="px-4 py-3">
                <Badge variant="muted" size="sm" class="font-mono">{branch.orgUnitCode}</Badge>
              </td>
              <td class="px-4 py-3 text-right text-ygg-text tabular-nums">
                {branch.openCount.toString()}
              </td>
              <td class="px-4 py-3 text-right text-ygg-text tabular-nums">
                {branch.inProgressCount.toString()}
              </td>
              <td class="px-4 py-3 text-right text-ygg-text tabular-nums">
                {branch.resolvedCount.toString()}
              </td>
              <td class="px-4 py-3 text-right text-ygg-text tabular-nums">
                {branch.closedCount.toString()}
              </td>
              <td class="px-4 py-3 text-right font-semibold text-ygg-text tabular-nums">
                {branch.totalCount.toString()}
              </td>
            </tr>
          {/each}
        </Table>
      {/if}
    </Card>
  {:else}
    <EmptyState
      icon="inbox"
      title="No queue summary loaded"
      actionLabel="Load Summary"
      onaction={() => {
        void loadSummary();
      }}
    />
  {/if}
</section>
