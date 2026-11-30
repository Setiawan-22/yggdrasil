<script lang="ts">
  import type { DynamicConfigEntry, SecretMetadata } from "$gen/ygg/config/v1/config_pb";
  import type { OrgUnitItem } from "$gen/ygg/admin/v1/admin_pb";
  import { Badge, Button, Card, Icon, Input, Select } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { adminClient, configClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let activeTab = $state<"configs" | "vault">("configs");
  let loading = $state(false);
  let saving = $state(false);

  let configs = $state<DynamicConfigEntry[]>([]);
  let secrets = $state<SecretMetadata[]>([]);
  let orgUnits = $state<OrgUnitItem[]>([]);

  // Config / Feature Flag form
  let cfgOrgUnitId = $state("");
  let cfgKey = $state("");
  let cfgType = $state<"bool" | "int" | "string" | "json">("string");
  let cfgValue = $state("");
  let cfgFlag = $state(false);
  let cfgDesc = $state("");

  // Vault Secret form (write-only plaintext)
  let secretKey = $state("");
  let secretPlaintext = $state("");
  let secretDesc = $state("");

  const activeLocale = $derived(authStore.locale);

  async function loadAll() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      const [cfgRes, secRes, ouRes] = await Promise.all([
        configClient.listConfigs({}),
        configClient.listSecrets({}),
        adminClient.listOrgUnits({}).catch(() => ({ items: [] as OrgUnitItem[] })),
      ]);
      configs = cfgRes.items ?? [];
      secrets = secRes.items ?? [];
      orgUnits = ouRes.items ?? [];
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void authStore.principal?.activeTenantId;
    void loadAll();
  });

  function loadConfigIntoForm(entry: DynamicConfigEntry) {
    cfgOrgUnitId = entry.orgUnitId;
    cfgKey = entry.configKey;
    cfgType =
      entry.valueType === "bool" ||
      entry.valueType === "int" ||
      entry.valueType === "json"
        ? entry.valueType
        : "string";
    cfgValue = entry.valueJson;
    cfgFlag = entry.isFeatureFlag;
    cfgDesc = entry.description;
  }

  async function submitConfig(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await configClient.upsertConfig({
        orgUnitId: cfgOrgUnitId,
        configKey: cfgKey.trim().toLowerCase(),
        valueType: cfgType,
        valueJson: cfgValue.trim(),
        isFeatureFlag: cfgFlag,
        description: cfgDesc.trim(),
      });
      await loadAll();
      toastStore.success(translate("ui.action.save", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function removeConfig(entry: DynamicConfigEntry) {
    saving = true;
    try {
      await configClient.deleteConfig({
        orgUnitId: entry.orgUnitId,
        configKey: entry.configKey,
        globalScope: !entry.tenantId,
      });
      await loadAll();
      toastStore.success(translate("ui.action.delete", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function submitSecret(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await configClient.putSecret({
        secretKey: secretKey.trim().toLowerCase(),
        plaintext: secretPlaintext,
        description: secretDesc.trim(),
      });
      secretPlaintext = "";
      secretKey = "";
      secretDesc = "";
      await loadAll();
      toastStore.success(translate("ui.action.save", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function removeSecret(key: string) {
    saving = true;
    try {
      await configClient.deleteSecret({ secretKey: key });
      await loadAll();
      toastStore.success(translate("ui.action.delete", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">
        {translate("admin.settings.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.settings.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <div class="flex items-center gap-2">
      <Button
        variant={activeTab === "configs" ? "primary" : "secondary"}
        size="sm"
        onclick={() => (activeTab = "configs")}
      >
        {translate("admin.settings.tab_configs", {}, undefined, activeLocale)}
      </Button>
      <Button
        variant={activeTab === "vault" ? "primary" : "secondary"}
        size="sm"
        onclick={() => (activeTab = "vault")}
      >
        {translate("admin.settings.tab_vault", {}, undefined, activeLocale)}
      </Button>
    </div>
  </div>

  {#if activeTab === "configs"}
    <div class="grid gap-5 lg:grid-cols-12">
      <Card class="lg:col-span-5">
        <form onsubmit={submitConfig} class="flex flex-col gap-3">
          <Select
            label="Scope (Tenant or Branch)"
            bind:value={cfgOrgUnitId}
            options={[
              { value: "", label: "Tenant Default" },
              ...orgUnits.map((ou) => ({ value: ou.id, label: `${ou.name} (${ou.code})` })),
            ]}
          />
          <Input label="Config Key" bind:value={cfgKey} placeholder="pos.receipt.footer" required />
          <Select
            label="Value Type"
            bind:value={cfgType}
            options={[
              { value: "bool", label: "Boolean" },
              { value: "int", label: "Integer" },
              { value: "string", label: "String" },
              { value: "json", label: "JSON" },
            ]}
          />
          <Input label="Value (JSON literal)" bind:value={cfgValue} placeholder="true or &quot;text&quot;" required />
          <Input label="Description" bind:value={cfgDesc} />
          <label class="inline-flex cursor-pointer items-center gap-2 text-xs text-ygg-text">
            <input type="checkbox" bind:checked={cfgFlag} />
            <span>Feature Flag</span>
          </label>
          <div class="flex justify-end">
            <Button type="submit" variant="primary" loading={saving}>
              {translate("ui.action.save", {}, undefined, activeLocale)}
            </Button>
          </div>
        </form>
      </Card>

      <Card class="lg:col-span-7">
        <div class="mb-3 flex items-center justify-between">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
            Entries ({configs.length})
          </h3>
          <Button variant="ghost" size="sm" onclick={loadAll} {loading}>
            <Icon name="refresh" size={14} />
          </Button>
        </div>
        <div class="flex flex-col gap-2">
          {#each configs as entry (entry.id)}
            <div class="flex items-center justify-between gap-3 rounded-lg border border-ygg-border p-3 text-xs">
              <button
                type="button"
                onclick={() => loadConfigIntoForm(entry)}
                class="min-w-0 flex-1 cursor-pointer text-left"
              >
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="font-mono font-semibold text-ygg-text">{entry.configKey}</span>
                  <Badge variant="muted" size="sm">{entry.valueType}</Badge>
                  {#if entry.isFeatureFlag}
                    <Badge variant="primary" size="sm">Flag</Badge>
                  {/if}
                  {#if entry.orgUnitId}
                    <Badge variant="warning" size="sm">Branch</Badge>
                  {/if}
                </div>
                <p class="mt-1 truncate font-mono text-[11px] text-ygg-text-muted">
                  {entry.valueJson}
                </p>
              </button>
              {#if entry.tenantId}
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={saving}
                  onclick={() => void removeConfig(entry)}
                >
                  <Icon name="trash" size={13} class="text-ygg-danger" />
                </Button>
              {/if}
            </div>
          {/each}
        </div>
      </Card>
    </div>
  {:else}
    <div class="grid gap-5 lg:grid-cols-12">
      <Card class="lg:col-span-5">
        <div class="mb-3 rounded-lg border border-ygg-warning/40 bg-ygg-warning-bg px-3 py-2 text-xs text-ygg-warning">
          {translate("admin.settings.vault_notice", {}, undefined, activeLocale)}
        </div>
        <form onsubmit={submitSecret} class="flex flex-col gap-3">
          <Input label="Secret Key" bind:value={secretKey} placeholder="smtp.api_key" required />
          <Input label="Secret Value (write-only)" type="password" bind:value={secretPlaintext} required />
          <Input label="Description" bind:value={secretDesc} />
          <div class="flex justify-end">
            <Button type="submit" variant="primary" loading={saving}>
              {translate("ui.action.save", {}, undefined, activeLocale)}
            </Button>
          </div>
        </form>
      </Card>

      <Card class="lg:col-span-7">
        <div class="mb-3 flex items-center justify-between">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
            Secrets ({secrets.length})
          </h3>
          <Button variant="ghost" size="sm" onclick={loadAll} {loading}>
            <Icon name="refresh" size={14} />
          </Button>
        </div>
        <div class="flex flex-col gap-2">
          {#each secrets as sec (sec.id)}
            <div class="flex items-center justify-between gap-3 rounded-lg border border-ygg-border p-3 text-xs">
              <div class="min-w-0">
                <div class="flex items-center gap-2">
                  <Icon name="key" size={13} class="text-ygg-primary" />
                  <span class="font-mono font-semibold text-ygg-text">{sec.secretKey}</span>
                  <Badge variant="muted" size="sm">KEK v{sec.kekVersion}</Badge>
                </div>
                <p class="mt-1 font-mono text-[11px] text-ygg-text-muted">
                  {sec.maskedPreview || "********"}
                </p>
              </div>
              <Button
                variant="ghost"
                size="sm"
                disabled={saving}
                onclick={() => void removeSecret(sec.secretKey)}
              >
                <Icon name="trash" size={13} class="text-ygg-danger" />
              </Button>
            </div>
          {/each}
        </div>
      </Card>
    </div>
  {/if}
</div>
