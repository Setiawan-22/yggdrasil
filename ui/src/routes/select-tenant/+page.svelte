<script lang="ts">
  import { untrack } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { Badge, Button, Card, EmptyState, Icon, Input, Skeleton } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, isSafeRedirectPath } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";

  let selectedTenantId = $state("");
  let orgUnitId = $state("");
  let submitting = $state(false);

  const activeLocale = $derived(authStore.locale);

  $effect(() => {
    if (!authStore.initialized && !authStore.loading) {
      untrack(() => {
        void authStore.loadMe().catch(() => {});
      });
      return;
    }
    if (authStore.initialized && !authStore.isAuthenticated) {
      void goto("/login");
      return;
    }
    if (!selectedTenantId && authStore.memberships.length > 0) {
      const current = authStore.memberships.find(
        (m) => m.tenantId === authStore.principal?.activeTenantId,
      );
      const pick = current ?? authStore.memberships[0];
      selectedTenantId = pick.tenantId;
      orgUnitId = authStore.principal?.activeOrgUnitId || pick.defaultOrgUnitId || "";
    }
  });

  function selectMembership(tenantId: string, defaultOrgUnitId: string) {
    selectedTenantId = tenantId;
    orgUnitId = defaultOrgUnitId;
  }

  async function handleContinue() {
    if (!selectedTenantId || submitting) return;
    submitting = true;
    try {
      await authStore.switchTenantBranch(selectedTenantId, orgUnitId.trim());
      await shellStore.loadManifest(`${selectedTenantId}:${orgUnitId.trim() || "default"}`, true);
      const dest = isSafeRedirectPath(page.url.searchParams.get("redirectTo") ?? "/");
      await goto(dest);
    } catch (err) {
      handleRpcError(err);
    } finally {
      submitting = false;
    }
  }

  async function handleSignOut() {
    shellStore.clearManifest();
    await authStore.logout();
    await goto("/login");
  }
</script>

<div class="flex min-h-screen flex-col bg-ygg-bg text-ygg-text">
  <header class="flex h-16 items-center justify-between border-b border-ygg-border bg-ygg-surface px-6">
    <div class="flex items-center gap-2.5">
      <span class="flex h-7 w-7 items-center justify-center rounded-md bg-ygg-primary-subtle text-ygg-primary">
        <Icon name="yggdrasil" size={16} />
      </span>
      <span class="text-sm font-semibold text-ygg-text">Yggdrasil Engine</span>
      <span class="text-ygg-text-muted" aria-hidden="true">·</span>
      <span class="text-xs text-ygg-text-muted">
        {translate("shell.workspace_selection", {}, undefined, activeLocale)}
      </span>
    </div>

    <div class="flex items-center gap-3">
      {#if authStore.principal?.email}
        <Badge variant="muted" size="md">{authStore.principal.email}</Badge>
      {/if}
      <Button variant="ghost" size="sm" onclick={handleSignOut}>
        <Icon name="log-out" size={14} />
        <span>{translate("shell.user.sign_out", {}, undefined, activeLocale)}</span>
      </Button>
    </div>
  </header>

  <main class="flex flex-1 flex-col items-center justify-center px-4 py-8">
    <Card
      class="w-full max-w-[700px]"
      padding="lg"
      title={translate("shell.select_tenant_branch", {}, undefined, activeLocale)}
      subtitle={translate("shell.select_tenant_subtitle", {}, undefined, activeLocale)}
    >
      {#if !authStore.initialized || authStore.loading}
        <Skeleton variant="card" rows={3} />
      {:else if authStore.memberships.length === 0}
        <EmptyState
          icon="building"
          title={translate("auth.select_tenant.no_memberships", {}, undefined, activeLocale)}
        />
      {:else}
        <div class="flex flex-col gap-3">
          {#each authStore.memberships as m (m.membershipId)}
            {@const selected = m.tenantId === selectedTenantId}
            {@const inactive = m.status !== "active"}
            <button
              type="button"
              disabled={inactive}
              onclick={() => selectMembership(m.tenantId, m.defaultOrgUnitId)}
              class="flex w-full cursor-pointer items-center justify-between gap-4 rounded-lg border p-4 text-left transition disabled:cursor-not-allowed disabled:opacity-50 {selected ? 'border-ygg-primary bg-ygg-primary-subtle/50' : 'border-ygg-border bg-ygg-surface hover:bg-ygg-surface-muted'}"
            >
              <div class="min-w-0">
                <div class="flex items-center gap-2">
                  <span class="truncate text-sm font-semibold text-ygg-text">{m.tenantName}</span>
                  <Badge variant={m.status === "active" ? "success" : "muted"} size="sm">
                    {m.status}
                  </Badge>
                </div>
                <p class="mt-0.5 font-mono text-xs text-ygg-text-muted">{m.tenantSlug}</p>
                {#if m.roles.length > 0}
                  <div class="mt-2 flex flex-wrap gap-1.5">
                    {#each m.roles as role (role)}
                      <Badge variant="primary" size="sm">{role}</Badge>
                    {/each}
                  </div>
                {/if}
              </div>

              <span
                class="flex h-5 w-5 shrink-0 items-center justify-center rounded-full border {selected ? 'border-ygg-primary bg-ygg-primary text-ygg-primary-fg' : 'border-ygg-border bg-ygg-surface'}"
              >
                {#if selected}
                  <Icon name="check" size={12} />
                {/if}
              </span>
            </button>
          {/each}

          <div class="mt-2">
            <Input
              name="org_unit_id"
              label={translate("auth.select_tenant.org_unit_optional", {}, undefined, activeLocale)}
              placeholder="UUID"
              bind:value={orgUnitId}
            />
          </div>
        </div>
      {/if}

      {#snippet footer()}
        <div class="flex w-full items-center justify-end gap-2">
          <Button
            variant="primary"
            disabled={!selectedTenantId || authStore.memberships.length === 0}
            loading={submitting}
            onclick={handleContinue}
          >
            <span>{translate("auth.select_tenant.continue", {}, undefined, activeLocale)}</span>
            <Icon name="chevron-right" size={14} />
          </Button>
        </div>
      {/snippet}
    </Card>
  </main>

  <footer class="pb-4 text-center text-xs text-ygg-text-muted tabular-nums">v0.1.0-alpha</footer>
</div>
