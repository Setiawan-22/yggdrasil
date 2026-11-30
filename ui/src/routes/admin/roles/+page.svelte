<script lang="ts">
  import type {
    MemberItem,
    OrgUnitItem,
    PermissionItem,
    RoleItem,
    TestAccessResponse,
  } from "$gen/ygg/admin/v1/admin_pb";
  import { Badge, Button, Card, Icon, Input, Select } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { adminClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let loading = $state(false);
  let saving = $state(false);
  let testing = $state(false);

  let roles = $state<RoleItem[]>([]);
  let permissions = $state<PermissionItem[]>([]);
  let members = $state<MemberItem[]>([]);
  let orgUnits = $state<OrgUnitItem[]>([]);

  // Role editor state
  let roleCode = $state("");
  let roleName = $state("");
  let roleDescription = $state("");
  let roleScope = $state<"own_branch" | "all_branches">("own_branch");
  let selectedPermissions = $state<string[]>([]);

  // Test Access simulator ("Uji Hak Akses") state
  let testUserId = $state("");
  let testPermission = $state("");
  let testOrgUnitId = $state("");
  let testResult = $state<TestAccessResponse | null>(null);

  const activeLocale = $derived(authStore.locale);

  const groupedPermissions = $derived.by(() => {
    const groups = new Map<string, PermissionItem[]>();
    for (const item of permissions) {
      const list = groups.get(item.module) ?? [];
      list.push(item);
      groups.set(item.module, list);
    }
    return Array.from(groups.entries());
  });

  async function loadAll() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      const [rolesRes, permRes, memRes, ouRes] = await Promise.all([
        adminClient.listRoles({}),
        adminClient.listPermissions({}),
        adminClient.listMembers({ limit: 100 }),
        adminClient.listOrgUnits({}),
      ]);
      roles = rolesRes.items ?? [];
      permissions = permRes.items ?? [];
      members = memRes.items ?? [];
      orgUnits = ouRes.items ?? [];

      if (!testUserId && members.length > 0) {
        testUserId = members[0].userId;
      }
      if (!testPermission && permissions.length > 0) {
        testPermission = permissions[0].code;
      }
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

  function loadRoleIntoEditor(r: RoleItem) {
    roleCode = r.code;
    roleName = r.name;
    roleDescription = r.description;
    roleScope = r.branchScope === "all_branches" ? "all_branches" : "own_branch";
    selectedPermissions = [...(r.permissionCodes ?? [])];
  }

  function resetRoleEditor() {
    roleCode = "";
    roleName = "";
    roleDescription = "";
    roleScope = "own_branch";
    selectedPermissions = [];
  }

  function togglePerm(code: string) {
    if (selectedPermissions.includes(code)) {
      selectedPermissions = selectedPermissions.filter((c) => c !== code);
    } else {
      selectedPermissions = [...selectedPermissions, code];
    }
  }

  async function handleSaveRole(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await adminClient.upsertRole({
        code: roleCode.trim().toLowerCase(),
        name: roleName.trim(),
        description: roleDescription.trim(),
        permissionCodes: selectedPermissions,
        branchScope: roleScope,
      });
      await loadAll();
      toastStore.success(translate("admin.roles.save_success", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function handleRunTest(e: SubmitEvent) {
    e.preventDefault();
    if (!testUserId || !testPermission) return;
    testing = true;
    try {
      testResult = await adminClient.testAccess({
        targetUserId: testUserId,
        permissionCode: testPermission,
        resourceOrgUnitId: testOrgUnitId,
      });
    } catch (err) {
      handleRpcError(err);
    } finally {
      testing = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">
        {translate("admin.roles.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.roles.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <div class="flex items-center gap-2">
      <Button variant="secondary" size="sm" onclick={loadAll} {loading}>
        <Icon name="refresh" size={14} />
      </Button>
      <Button variant="primary" size="sm" onclick={resetRoleEditor}>
        <Icon name="plus" size={14} />
        <span>{translate("admin.roles.create_role", {}, undefined, activeLocale)}</span>
      </Button>
    </div>
  </div>

  <div class="grid gap-5 lg:grid-cols-12">
    <!-- Existing Roles List -->
    <Card class="lg:col-span-5">
      <h3 class="mb-3 text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
        {translate("admin.nav.roles", {}, undefined, activeLocale)} ({roles.length})
      </h3>
      <div class="flex flex-col gap-2">
        {#each roles as r (r.id)}
          <button
            type="button"
            onclick={() => loadRoleIntoEditor(r)}
            class="flex cursor-pointer flex-col gap-1.5 rounded-lg border p-3 text-left transition {roleCode === r.code ? 'border-ygg-primary bg-ygg-primary-subtle/50' : 'border-ygg-border bg-ygg-surface hover:bg-ygg-surface-muted/60'}"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="text-xs font-semibold text-ygg-text">{r.name}</span>
              <div class="flex items-center gap-1">
                {#if r.isSystem}
                  <Badge variant="muted" size="sm">System</Badge>
                {/if}
                <Badge
                  variant={r.branchScope === "all_branches" ? "primary" : "warning"}
                  size="sm"
                >
                  {translate(
                    r.branchScope === "all_branches"
                      ? "admin.roles.scope_all"
                      : "admin.roles.scope_own",
                    {},
                    undefined,
                    activeLocale,
                  )}
                </Badge>
              </div>
            </div>
            <p class="font-mono text-[11px] text-ygg-text-muted">{r.code}</p>
            <p class="text-[11px] text-ygg-text-muted">
              {r.permissionCodes.length} permissions
            </p>
          </button>
        {/each}
      </div>
    </Card>

    <!-- Role & Permission Matrix Editor -->
    <Card class="lg:col-span-7">
      <form onsubmit={handleSaveRole} class="flex flex-col gap-4">
        <div class="grid gap-3 sm:grid-cols-2">
          <Input
            label="Role Code"
            bind:value={roleCode}
            placeholder="branch_auditor"
            required
          />
          <Input label="Display Name" bind:value={roleName} placeholder="Branch Auditor" required />
        </div>

        <Input label="Description" bind:value={roleDescription} />

        <Select
          label={translate("admin.roles.scope_label", {}, undefined, activeLocale)}
          bind:value={roleScope}
          options={[
            {
              value: "own_branch",
              label: translate("admin.roles.scope_own", {}, undefined, activeLocale),
            },
            {
              value: "all_branches",
              label: translate("admin.roles.scope_all", {}, undefined, activeLocale),
            },
          ]}
        />

        <div class="flex flex-col gap-3">
          <span class="text-xs font-semibold text-ygg-text">Permissions</span>
          {#each groupedPermissions as [mod, perms] (mod)}
            <div class="rounded-lg border border-ygg-border p-3">
              <p class="mb-2 text-[11px] font-semibold uppercase tracking-wide text-ygg-text-muted">
                {mod}
              </p>
              <div class="grid gap-2 sm:grid-cols-2">
                {#each perms as perm (perm.code)}
                  <label class="flex cursor-pointer items-start gap-2 rounded p-1 text-xs hover:bg-ygg-surface-muted/60">
                    <input
                      type="checkbox"
                      class="mt-0.5"
                      checked={selectedPermissions.includes(perm.code)}
                      onchange={() => togglePerm(perm.code)}
                    />
                    <span class="min-w-0">
                      <span class="block font-mono text-[11px] font-medium text-ygg-text">
                        {perm.code}
                      </span>
                      <span class="block text-[11px] text-ygg-text-muted">
                        {perm.description}
                      </span>
                    </span>
                  </label>
                {/each}
              </div>
            </div>
          {/each}
        </div>

        <div class="flex justify-end gap-2">
          <Button
            type="submit"
            variant="primary"
            loading={saving}
            disabled={authStore.isImpersonating}
          >
            {translate("ui.action.save", {}, undefined, activeLocale)}
          </Button>
        </div>
      </form>
    </Card>
  </div>

  <!-- Test Access ("Uji Hak Akses") Diagnostic Card -->
  <Card>
    <div class="mb-3">
      <h3 class="text-sm font-semibold text-ygg-text">
        {translate("admin.roles.test_title", {}, undefined, activeLocale)}
      </h3>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.roles.test_subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <form onsubmit={handleRunTest} class="grid gap-3 sm:grid-cols-4 sm:items-end">
      <Select
        label={translate("admin.users.col_member", {}, undefined, activeLocale)}
        bind:value={testUserId}
        options={members.map((m) => ({ value: m.userId, label: `${m.displayName} (${m.email})` }))}
      />
      <Select
        label="Permission"
        bind:value={testPermission}
        options={permissions.map((p) => ({ value: p.code, label: p.code }))}
      />
      <Select
        label={translate("admin.users.col_branch", {}, undefined, activeLocale)}
        bind:value={testOrgUnitId}
        options={[
          { value: "", label: "Tenant Root" },
          ...orgUnits.map((ou) => ({ value: ou.id, label: `${ou.name} (${ou.code})` })),
        ]}
      />
      <Button type="submit" variant="primary" loading={testing}>
        <Icon name="check-circle" size={14} />
        <span>{translate("admin.roles.test_run", {}, undefined, activeLocale)}</span>
      </Button>
    </form>

    {#if testResult}
      <div
        class="mt-4 flex flex-wrap items-center justify-between gap-3 rounded-lg border px-4 py-3 text-xs {testResult.allowed ? 'border-ygg-success/40 bg-ygg-success-bg text-ygg-success' : 'border-ygg-danger/40 bg-ygg-danger-bg text-ygg-danger'}"
      >
        <div>
          <p class="font-semibold">
            {translate(testResult.reasonI18nKey, {}, testResult.reasonI18nKey, activeLocale)}
          </p>
          <p class="mt-0.5 opacity-90">
            Scope: {testResult.effectiveBranchScope || "own_branch"}
            {#if testResult.matchedRoles.length > 0}
              · Roles: {testResult.matchedRoles.join(", ")}
            {/if}
          </p>
        </div>
        <Badge variant={testResult.allowed ? "success" : "danger"} size="sm">
          {testResult.allowed ? "ALLOW" : "DENY"}
        </Badge>
      </div>
    {/if}
  </Card>
</div>
