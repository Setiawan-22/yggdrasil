<script lang="ts">
  import type { APIKeyInfo, ServiceAccountInfo } from "$gen/ygg/iam/v1/iam_pb";
  import type { WebhookDelivery, WebhookEndpoint } from "$gen/ygg/webhook/v1/webhook_pb";
  import { Badge, Button, Card, Dialog, Input, Select, Skeleton } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, iamClient, webhookClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const activeLocale = $derived(authStore.locale);

  let loading = $state(false);
  let endpoints = $state<WebhookEndpoint[]>([]);
  let deliveries = $state<WebhookDelivery[]>([]);
  let serviceAccounts = $state<ServiceAccountInfo[]>([]);
  let apiKeys = $state<APIKeyInfo[]>([]);

  let endpointDialogOpen = $state(false);
  let epName = $state("");
  let epUrl = $state("https://example.com/webhooks/yggdrasil");
  let epTopics = $state("helpdesk.ticket.created, helpdesk.ticket.transitioned");
  let epTimeout = $state("5000");
  let epRetries = $state("5");
  let savingEp = $state(false);
  let lastSigningSecret = $state("");

  let saName = $state("");
  let saRoles = $state("admin");
  let creatingSA = $state(false);

  let selectedSAId = $state("");
  let keyName = $state("");
  let keyScopes = $state("core.report.read, helpdesk.ticket.list");
  let keyDays = $state("90");
  let creatingKey = $state(false);
  let createdPlaintextKey = $state("");

  async function loadAll(): Promise<void> {
    loading = true;
    try {
      const [epRes, delRes, saRes, keyRes] = await Promise.all([
        webhookClient.listWebhookEndpoints({}),
        webhookClient.listWebhookDeliveries({ limit: 50 }),
        iamClient.listServiceAccounts({}),
        iamClient.listAPIKeys({}),
      ]);
      endpoints = epRes.items;
      deliveries = delRes.items;
      serviceAccounts = saRes.items;
      apiKeys = keyRes.items;
      if (!selectedSAId && saRes.items.length > 0) {
        selectedSAId = saRes.items[0].id;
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

  async function handleSaveEndpoint(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    savingEp = true;
    try {
      const topics = epTopics
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      const res = await webhookClient.upsertWebhookEndpoint({
        name: epName.trim(),
        targetUrl: epUrl.trim(),
        eventTopics: topics,
        isActive: true,
        timeoutMs: Number(epTimeout) || 5000,
        maxRetries: Number(epRetries) || 5,
        expectedVersion: 0n,
        rotateSecret: false,
      });
      if (res.signingSecret) {
        lastSigningSecret = res.signingSecret;
      }
      endpointDialogOpen = false;
      epName = "";
      toastStore.success("Webhook endpoint saved");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      savingEp = false;
    }
  }

  async function handleRotateSecret(ep: WebhookEndpoint): Promise<void> {
    try {
      const res = await webhookClient.upsertWebhookEndpoint({
        id: ep.id,
        name: ep.name,
        targetUrl: ep.targetUrl,
        eventTopics: ep.eventTopics,
        isActive: ep.isActive,
        timeoutMs: ep.timeoutMs,
        maxRetries: ep.maxRetries,
        expectedVersion: ep.version,
        rotateSecret: true,
      });
      if (res.signingSecret) {
        lastSigningSecret = res.signingSecret;
      }
      toastStore.success("Signing secret rotated");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleDeleteEndpoint(id: string): Promise<void> {
    try {
      await webhookClient.deleteWebhookEndpoint({ id });
      toastStore.success("Webhook endpoint deleted");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleReplayDelivery(deliveryId: string): Promise<void> {
    try {
      await webhookClient.replayWebhookDelivery({ deliveryId });
      toastStore.success("Delivery re-enqueued");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleCreateSA(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (!saName.trim()) return;
    creatingSA = true;
    try {
      const res = await iamClient.createServiceAccount({
        name: saName.trim(),
        description: "Created from Admin Console",
        roles: saRoles
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
      });
      saName = "";
      if (res.serviceAccount?.id) {
        selectedSAId = res.serviceAccount.id;
      }
      toastStore.success("Service account created");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      creatingSA = false;
    }
  }

  async function handleCreateAPIKey(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (!selectedSAId || !keyName.trim()) return;
    creatingKey = true;
    try {
      const res = await iamClient.createAPIKey({
        serviceAccountId: selectedSAId,
        name: keyName.trim(),
        scopes: keyScopes
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        expiresInDays: Number(keyDays) || 90,
      });
      createdPlaintextKey = res.plaintextKey;
      keyName = "";
      toastStore.success("API key generated");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    } finally {
      creatingKey = false;
    }
  }

  async function handleRevokeAPIKey(apiKeyId: string): Promise<void> {
    try {
      await iamClient.revokeAPIKey({ apiKeyId });
      toastStore.success("API key revoked");
      await loadAll();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function copySecret(text: string): Promise<void> {
    if (!text || typeof navigator === "undefined" || !navigator.clipboard) return;
    await navigator.clipboard.writeText(text);
    toastStore.success(translate("ui.action.copied", {}, undefined, activeLocale));
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-lg font-semibold text-ygg-text">
        {translate("admin.webhooks.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.webhooks.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>
    <Button size="sm" onclick={() => (endpointDialogOpen = true)}>
      {translate("admin.webhooks.add_endpoint", {}, undefined, activeLocale)}
    </Button>
  </div>

  {#if lastSigningSecret}
    <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-ygg-warning/40 bg-ygg-warning-bg px-4 py-3 text-xs">
      <div>
        <p class="font-semibold text-ygg-warning">{translate("admin.apikeys.secret_notice", {}, undefined, activeLocale)}</p>
        <code class="font-mono text-ygg-text">{lastSigningSecret}</code>
      </div>
      <Button size="sm" variant="secondary" onclick={() => void copySecret(lastSigningSecret)}>
        {translate("ui.action.copy", {}, undefined, activeLocale)}
      </Button>
    </div>
  {/if}

  <!-- Outbound Webhook Endpoints -->
  <Card title="Outbound Webhook Endpoints" subtitle={`${endpoints.length} endpoint(s)`}>
    {#if loading && endpoints.length === 0}
      <Skeleton variant="table" rows={3} />
    {:else if endpoints.length === 0}
      <p class="text-xs text-ygg-text-muted">No webhook endpoints configured.</p>
    {:else}
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-ygg-border text-ygg-text-muted">
              <th class="py-2 pr-3 font-medium">Name</th>
              <th class="py-2 pr-3 font-medium">Target URL</th>
              <th class="py-2 pr-3 font-medium">Topics</th>
              <th class="py-2 pr-3 font-medium">Status</th>
              <th class="py-2 font-medium">Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each endpoints as ep (ep.id)}
              <tr class="border-b border-ygg-border/60">
                <td class="py-2 pr-3 font-medium text-ygg-text">{ep.name}</td>
                <td class="py-2 pr-3 font-mono text-ygg-text-muted">{ep.targetUrl}</td>
                <td class="py-2 pr-3 text-ygg-text-muted">{ep.eventTopics.join(", ")}</td>
                <td class="py-2 pr-3">
                  <Badge variant={ep.isActive ? "success" : "muted"} label={ep.isActive ? "Active" : "Inactive"} />
                </td>
                <td class="py-2">
                  <div class="flex items-center gap-2">
                    <Button size="sm" variant="ghost" onclick={() => void handleRotateSecret(ep)}>
                      {translate("admin.webhooks.rotate_secret", {}, undefined, activeLocale)}
                    </Button>
                    <Button size="sm" variant="ghost" onclick={() => void handleDeleteEndpoint(ep.id)}>
                      {translate("ui.action.delete", {}, undefined, activeLocale)}
                    </Button>
                  </div>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Card>

  <!-- Webhook Delivery Logs -->
  <Card title={translate("admin.webhooks.deliveries", {}, undefined, activeLocale)} subtitle={`${deliveries.length} recent`}>
    {#if deliveries.length === 0}
      <p class="text-xs text-ygg-text-muted">No deliveries recorded yet.</p>
    {:else}
      <div class="overflow-x-auto">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-ygg-border text-ygg-text-muted">
              <th class="py-2 pr-3 font-medium">Topic</th>
              <th class="py-2 pr-3 font-medium">Status</th>
              <th class="py-2 pr-3 font-medium">Attempts</th>
              <th class="py-2 pr-3 font-medium">HTTP</th>
              <th class="py-2 pr-3 font-medium">Error</th>
              <th class="py-2 font-medium">Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each deliveries as del (del.id)}
              <tr class="border-b border-ygg-border/60">
                <td class="py-2 pr-3 font-mono text-ygg-text">{del.eventTopic}</td>
                <td class="py-2 pr-3">
                  <Badge
                    variant={del.status === "delivered" ? "success" : del.status === "dead_letter" ? "danger" : "warning"}
                    label={del.status}
                  />
                </td>
                <td class="py-2 pr-3 tabular-nums text-ygg-text">{del.attemptCount}</td>
                <td class="py-2 pr-3 tabular-nums text-ygg-text-muted">{del.lastHttpStatus || "—"}</td>
                <td class="max-w-xs truncate py-2 pr-3 text-ygg-danger">{del.lastError || "—"}</td>
                <td class="py-2">
                  <Button size="sm" variant="ghost" onclick={() => void handleReplayDelivery(del.id)}>
                    {translate("admin.webhooks.replay", {}, undefined, activeLocale)}
                  </Button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Card>

  <!-- Service Accounts & API Keys -->
  <Card title={translate("admin.apikeys.title", {}, undefined, activeLocale)}>
    {#if createdPlaintextKey}
      <div class="mb-4 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-ygg-warning/40 bg-ygg-warning-bg px-4 py-3 text-xs">
        <div>
          <p class="font-semibold text-ygg-warning">{translate("admin.apikeys.secret_notice", {}, undefined, activeLocale)}</p>
          <code class="font-mono text-ygg-text">{createdPlaintextKey}</code>
        </div>
        <Button size="sm" variant="secondary" onclick={() => void copySecret(createdPlaintextKey)}>
          {translate("ui.action.copy", {}, undefined, activeLocale)}
        </Button>
      </div>
    {/if}

    <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
      <form onsubmit={handleCreateSA} class="flex flex-col gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted p-3">
        <span class="text-xs font-semibold text-ygg-text">New Service Account</span>
        <Input label="Name" bind:value={saName} required placeholder="erp-sync-bot" />
        <Input label="Roles (comma-separated)" bind:value={saRoles} />
        <Button type="submit" size="sm" loading={creatingSA}>Create Service Account</Button>
      </form>

      <form onsubmit={handleCreateAPIKey} class="flex flex-col gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted p-3">
        <span class="text-xs font-semibold text-ygg-text">
          {translate("admin.apikeys.create_key", {}, undefined, activeLocale)}
        </span>
        <Select
          label="Service Account"
          bind:value={selectedSAId}
          options={serviceAccounts.map((sa) => ({ value: sa.id, label: sa.name }))}
        />
        <Input label="Key Name" bind:value={keyName} required placeholder="nightly-export" />
        <div class="grid grid-cols-2 gap-2">
          <Input label="Scopes" bind:value={keyScopes} />
          <Input label="Expires (days)" type="number" bind:value={keyDays} />
        </div>
        <Button type="submit" size="sm" loading={creatingKey} disabled={!selectedSAId}>
          {translate("admin.apikeys.create_key", {}, undefined, activeLocale)}
        </Button>
      </form>
    </div>

    {#if apiKeys.length > 0}
      <div class="mt-4 overflow-x-auto">
        <table class="w-full border-collapse text-left text-xs">
          <thead>
            <tr class="border-b border-ygg-border text-ygg-text-muted">
              <th class="py-2 pr-3 font-medium">Name</th>
              <th class="py-2 pr-3 font-medium">Service Account</th>
              <th class="py-2 pr-3 font-medium">Prefix</th>
              <th class="py-2 pr-3 font-medium">Scopes</th>
              <th class="py-2 pr-3 font-medium">Status</th>
              <th class="py-2 font-medium">Actions</th>
            </tr>
          </thead>
          <tbody>
            {#each apiKeys as k (k.id)}
              <tr class="border-b border-ygg-border/60">
                <td class="py-2 pr-3 font-medium text-ygg-text">{k.name}</td>
                <td class="py-2 pr-3 text-ygg-text-muted">{k.serviceAccountName}</td>
                <td class="py-2 pr-3 font-mono text-ygg-text-muted">{k.keyPrefix}...</td>
                <td class="py-2 pr-3 text-ygg-text-muted">{k.scopes.join(", ")}</td>
                <td class="py-2 pr-3">
                  <Badge variant={k.revokedAt ? "danger" : "success"} label={k.revokedAt ? "Revoked" : "Active"} />
                </td>
                <td class="py-2">
                  {#if !k.revokedAt}
                    <Button size="sm" variant="ghost" onclick={() => void handleRevokeAPIKey(k.id)}>
                      {translate("admin.apikeys.revoke", {}, undefined, activeLocale)}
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

<Dialog
  open={endpointDialogOpen}
  onOpenChange={(o) => (endpointDialogOpen = o)}
  title={translate("admin.webhooks.add_endpoint", {}, undefined, activeLocale)}
>
  <form onsubmit={handleSaveEndpoint} class="flex flex-col gap-3">
    <Input label="Endpoint Name" bind:value={epName} required placeholder="Billing Sync" />
    <Input label="Target URL" bind:value={epUrl} required placeholder="https://..." />
    <Input label="Event Topics (comma-separated)" bind:value={epTopics} required />
    <div class="grid grid-cols-2 gap-3">
      <Input label="Timeout (ms)" type="number" bind:value={epTimeout} />
      <Input label="Max Retries" type="number" bind:value={epRetries} />
    </div>
    <div class="mt-2 flex justify-end gap-2">
      <Button variant="secondary" onclick={() => (endpointDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" loading={savingEp}>
        {translate("ui.action.save", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>
