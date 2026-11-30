<script lang="ts">
  import type { AuditLogItem } from "$gen/ygg/admin/v1/admin_pb";
  import type { SessionSummary } from "$gen/ygg/iam/v1/iam_pb";
  import { Badge, Button, Card, Icon, Input, Select } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { adminClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let activeTab = $state<"logs" | "sessions">("logs");
  let loading = $state(false);
  let logs = $state<AuditLogItem[]>([]);
  let sessions = $state<SessionSummary[]>([]);

  let tableFilter = $state("");
  let actionFilter = $state("");
  let traceFilter = $state("");
  let impersonatedOnly = $state(false);

  const activeLocale = $derived(authStore.locale);

  async function loadLogs() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      const resp = await adminClient.listAuditLogs({
        tableName: tableFilter.trim(),
        action: actionFilter,
        traceId: traceFilter.trim(),
        impersonatedOnly,
        limit: 50,
      });
      logs = resp.items ?? [];
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  async function loadSessions() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      sessions = await authStore.listSessions(true, 100);
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void authStore.principal?.activeTenantId;
    if (activeTab === "logs") {
      void loadLogs();
    } else {
      void loadSessions();
    }
  });

  async function handleRevoke(sessionId: string) {
    try {
      await authStore.revokeSession(sessionId);
      await loadSessions();
      toastStore.success(translate("admin.audit.revoke_session", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    }
  }

  function formatTs(ts?: { seconds: bigint }): string {
    if (!ts) return "—";
    return new Date(Number(ts.seconds) * 1000).toLocaleString(activeLocale || "en-US");
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">
        {translate("admin.audit.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.audit.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <div class="flex items-center gap-2">
      <Button
        variant={activeTab === "logs" ? "primary" : "secondary"}
        size="sm"
        onclick={() => (activeTab = "logs")}
      >
        {translate("admin.audit.tab_logs", {}, undefined, activeLocale)}
      </Button>
      <Button
        variant={activeTab === "sessions" ? "primary" : "secondary"}
        size="sm"
        onclick={() => (activeTab = "sessions")}
      >
        {translate("admin.audit.tab_sessions", {}, undefined, activeLocale)}
      </Button>
    </div>
  </div>

  {#if activeTab === "logs"}
    <Card>
      <form
        onsubmit={(e) => {
          e.preventDefault();
          void loadLogs();
        }}
        class="mb-4 flex flex-wrap items-end gap-3"
      >
        <Input label="Table" bind:value={tableFilter} placeholder="sessions, roles, tickets" />
        <Select
          label="Action"
          bind:value={actionFilter}
          options={[
            { value: "", label: "All Actions" },
            { value: "INSERT", label: "INSERT" },
            { value: "UPDATE", label: "UPDATE" },
            { value: "DELETE", label: "DELETE" },
          ]}
        />
        <Input label="Trace ID" bind:value={traceFilter} placeholder="trace-..." />
        <label class="inline-flex h-[38px] cursor-pointer items-center gap-2 rounded-md border border-ygg-border px-3 text-xs text-ygg-text">
          <input type="checkbox" bind:checked={impersonatedOnly} />
          <span>{translate("admin.audit.impersonated_only", {}, undefined, activeLocale)}</span>
        </label>
        <Button type="submit" variant="secondary" size="sm" {loading}>
          <Icon name="search" size={14} />
        </Button>
      </form>

      <div class="flex flex-col gap-2">
        {#each logs as log (log.id)}
          <details class="rounded-lg border border-ygg-border p-3 text-xs">
            <summary class="flex cursor-pointer flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-2">
                <Badge
                  variant={log.action === "DELETE" ? "danger" : log.action === "UPDATE" ? "warning" : "success"}
                  size="sm"
                >
                  {log.action}
                </Badge>
                <span class="font-mono font-semibold text-ygg-text">
                  {log.schemaName}.{log.tableName}
                </span>
                {#if log.actorUserId}
                  <Badge variant="warning" size="sm">
                    Impersonated by {log.actorEmail || log.actorUserId}
                  </Badge>
                {/if}
              </div>
              <span class="text-[11px] text-ygg-text-muted tabular-nums">
                {log.userEmail || log.principalType} · {formatTs(log.createdAt)}
              </span>
            </summary>

            <div class="mt-3 grid gap-2 border-t border-ygg-border pt-2 sm:grid-cols-2">
              <div>
                <p class="mb-1 text-[11px] font-semibold text-ygg-text-muted">Old Data</p>
                <pre class="overflow-x-auto rounded bg-ygg-surface-muted p-2 text-[11px]">{log.oldDataJson || "null"}</pre>
              </div>
              <div>
                <p class="mb-1 text-[11px] font-semibold text-ygg-text-muted">New Data</p>
                <pre class="overflow-x-auto rounded bg-ygg-surface-muted p-2 text-[11px]">{log.newDataJson || "null"}</pre>
              </div>
            </div>
          </details>
        {/each}
      </div>
    </Card>
  {:else}
    <Card>
      <div class="mb-3 flex items-center justify-between">
        <h3 class="text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
          {translate("admin.audit.tab_sessions", {}, undefined, activeLocale)} ({sessions.length})
        </h3>
        <Button variant="ghost" size="sm" onclick={loadSessions} {loading}>
          <Icon name="refresh" size={14} />
        </Button>
      </div>

      <div class="flex flex-col gap-2">
        {#each sessions as sess (sess.sessionId)}
          <div class="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-ygg-border p-3 text-xs">
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-semibold text-ygg-text">
                  {sess.userDisplayName || sess.userEmail}
                </span>
                {#if sess.isCurrent}
                  <Badge variant="primary" size="sm">Current</Badge>
                {/if}
                {#if sess.impersonatedByUserId}
                  <Badge variant="warning" size="sm">
                    Impersonated by {sess.impersonatedByEmail || sess.impersonatedByUserId}
                  </Badge>
                {/if}
              </div>
              <p class="mt-0.5 text-[11px] text-ygg-text-muted">
                {sess.userEmail} · IP: {sess.ipAddress || "—"} · Last seen: {formatTs(sess.lastSeenAt)}
              </p>
              {#if sess.impersonationReason}
                <p class="mt-0.5 text-[11px] text-ygg-warning">
                  {sess.impersonationReason}
                </p>
              {/if}
            </div>

            <Button
              variant="danger"
              size="sm"
              disabled={authStore.isImpersonating && !sess.isCurrent}
              onclick={() => void handleRevoke(sess.sessionId)}
            >
              {translate("admin.audit.revoke_session", {}, undefined, activeLocale)}
            </Button>
          </div>
        {/each}
      </div>
    </Card>
  {/if}
</div>
