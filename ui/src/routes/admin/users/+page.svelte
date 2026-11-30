<script lang="ts">
  import { goto } from "$app/navigation";
  import type { MemberItem, OrgUnitItem, RoleItem } from "$gen/ygg/admin/v1/admin_pb";
  import { Badge, Button, Card, Dialog, Icon, Input, Select } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { adminClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let loading = $state(false);
  let saving = $state(false);
  let orgUnits = $state<OrgUnitItem[]>([]);
  let members = $state<MemberItem[]>([]);
  let rolesCatalog = $state<RoleItem[]>([]);

  let searchQuery = $state("");
  let branchFilter = $state("");

  // Add Branch Dialog
  let branchDialogOpen = $state(false);
  let branchParentId = $state("");
  let branchKind = $state<"company" | "branch" | "division" | "department">("branch");
  let branchCode = $state("");
  let branchName = $state("");

  // Create Member Dialog
  let createDialogOpen = $state(false);
  let newEmail = $state("");
  let newDisplayName = $state("");
  let newPassword = $state("");
  let newOrgUnitId = $state("");
  let newJobTitle = $state("");
  let newRoles = $state<string[]>(["operator"]);

  // Edit Member Dialog
  let editDialogOpen = $state(false);
  let editingMember = $state<MemberItem | null>(null);
  let editOrgUnitId = $state("");
  let editJobTitle = $state("");
  let editStatus = $state("active");
  let editRoles = $state<string[]>([]);

  // Reset Password Dialog
  let resetDialogOpen = $state(false);
  let resetTarget = $state<MemberItem | null>(null);
  let resetNewPassword = $state("");

  // Impersonate Modal ("Masuk sebagai User")
  let impDialogOpen = $state(false);
  let impTarget = $state<MemberItem | null>(null);
  let impReason = $state("");
  let impDuration = $state("15");

  const activeLocale = $derived(authStore.locale);
  const canImpersonate = $derived(
    !authStore.isImpersonating &&
      ((authStore.principal?.roles ?? []).some(
        (r) => r === "admin" || r === "tenant_admin" || r === "super_admin",
      ) ||
        (shellStore.manifest?.grantedPermissions ?? []).includes("core.iam.impersonate")),
  );

  const branchOptions = $derived([
    { value: "", label: "All Branches / Default" },
    ...orgUnits.map((ou) => ({ value: ou.id, label: `${ou.name} (${ou.code})` })),
  ]);

  async function loadData() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId || authStore.isImpersonating) {
      return;
    }
    loading = true;
    try {
      const [ouRes, memRes, roleRes] = await Promise.all([
        adminClient.listOrgUnits({}),
        adminClient.listMembers({
          search: searchQuery.trim(),
          orgUnitId: branchFilter,
          limit: 100,
        }),
        adminClient.listRoles({}).catch(() => ({ items: [] as RoleItem[] })),
      ]);
      orgUnits = ouRes.items ?? [];
      members = memRes.items ?? [];
      rolesCatalog = roleRes.items ?? [];
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void authStore.principal?.activeTenantId;
    void loadData();
  });

  async function submitOrgUnit(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await adminClient.createOrgUnit({
        parentId: branchParentId,
        kind: branchKind,
        code: branchCode.trim().toUpperCase(),
        name: branchName.trim(),
      });
      branchDialogOpen = false;
      branchCode = "";
      branchName = "";
      await loadData();
      toastStore.success(translate("admin.users.save_success", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function submitCreateMember(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await adminClient.createMember({
        email: newEmail.trim(),
        displayName: newDisplayName.trim(),
        password: newPassword,
        defaultOrgUnitId: newOrgUnitId,
        jobTitle: newJobTitle.trim(),
        roles: newRoles,
      });
      createDialogOpen = false;
      newEmail = "";
      newDisplayName = "";
      newPassword = "";
      newJobTitle = "";
      await loadData();
      toastStore.success(translate("admin.users.save_success", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  function openEditMember(m: MemberItem) {
    editingMember = m;
    editOrgUnitId = m.defaultOrgUnitId;
    editJobTitle = m.jobTitle;
    editStatus = m.status || "active";
    editRoles = [...(m.roles ?? [])];
    editDialogOpen = true;
  }

  function toggleRoleSelection(target: string[], code: string): string[] {
    if (target.includes(code)) {
      const filtered = target.filter((r) => r !== code);
      return filtered.length > 0 ? filtered : target;
    }
    return [...target, code];
  }

  async function submitEditMember(e: SubmitEvent) {
    e.preventDefault();
    if (!editingMember) return;
    saving = true;
    try {
      await adminClient.updateMember({
        membershipId: editingMember.membershipId,
        defaultOrgUnitId: editOrgUnitId,
        jobTitle: editJobTitle.trim(),
        roles: editRoles,
        status: editStatus,
        expectedVersion: editingMember.version,
      });
      editDialogOpen = false;
      await loadData();
      toastStore.success(translate("admin.users.save_success", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function submitResetPassword(e: SubmitEvent) {
    e.preventDefault();
    if (!resetTarget) return;
    saving = true;
    try {
      await adminClient.resetMemberPassword({
        membershipId: resetTarget.membershipId,
        newPassword: resetNewPassword,
      });
      resetDialogOpen = false;
      resetNewPassword = "";
      toastStore.success(translate("admin.users.save_success", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  function openImpersonation(m: MemberItem) {
    impTarget = m;
    impReason = "";
    impDuration = "15";
    impDialogOpen = true;
  }

  async function submitImpersonation(e: SubmitEvent) {
    e.preventDefault();
    if (!impTarget) return;
    saving = true;
    try {
      await authStore.startImpersonation(
        impTarget.userId,
        impReason.trim(),
        Number(impDuration) || 15,
      );
      const key = `${authStore.principal?.activeTenantId || "default"}:${authStore.principal?.activeOrgUnitId || "default"}`;
      await shellStore.loadManifest(key, true);
      impDialogOpen = false;
      toastStore.info(
        translate(
          "impersonation.started",
          { target: impTarget.displayName || impTarget.email },
          undefined,
          activeLocale,
        ),
      );
      await goto("/");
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
        {translate("admin.users.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.users.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      <Button
        variant="secondary"
        size="sm"
        disabled={authStore.isImpersonating}
        onclick={() => {
          branchDialogOpen = true;
        }}
      >
        <Icon name="plus" size={14} />
        <span>{translate("admin.users.add_branch", {}, undefined, activeLocale)}</span>
      </Button>
      <Button
        variant="primary"
        size="sm"
        disabled={authStore.isImpersonating}
        onclick={() => {
          createDialogOpen = true;
        }}
      >
        <Icon name="plus" size={14} />
        <span>{translate("admin.users.add_member", {}, undefined, activeLocale)}</span>
      </Button>
    </div>
  </div>

  <!-- Organization Branches Summary -->
  <Card>
    <div class="flex flex-wrap items-center justify-between gap-2 mb-3">
      <h3 class="text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
        Org Units ({orgUnits.length})
      </h3>
      <Button variant="ghost" size="sm" onclick={loadData} loading={loading}>
        <Icon name="refresh" size={13} />
        <span>{translate("ui.action.reload", {}, undefined, activeLocale)}</span>
      </Button>
    </div>
    <div class="flex flex-wrap gap-2">
      {#each orgUnits as ou (ou.id)}
        <button
          type="button"
          onclick={() => {
            branchFilter = branchFilter === ou.id ? "" : ou.id;
            void loadData();
          }}
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs transition {branchFilter === ou.id ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary' : 'border-ygg-border bg-ygg-surface-muted/60 text-ygg-text hover:bg-ygg-surface-muted'}"
        >
          <Badge variant="muted" size="sm">{ou.kind}</Badge>
          <span class="font-medium">{ou.name}</span>
          <span class="font-mono text-[11px] text-ygg-text-muted">{ou.code}</span>
        </button>
      {/each}
    </div>
  </Card>

  <!-- Filter & Members Table -->
  <Card>
    <form
      onsubmit={(e) => {
        e.preventDefault();
        void loadData();
      }}
      class="mb-4 flex flex-wrap items-end gap-3"
    >
      <div class="w-full sm:max-w-xs">
        <Input
          placeholder={translate("admin.users.search_placeholder", {}, undefined, activeLocale)}
          bind:value={searchQuery}
        />
      </div>
      <div class="w-full sm:w-56">
        <Select
          options={branchOptions}
          bind:value={branchFilter}
          onValueChange={() => void loadData()}
        />
      </div>
      <Button type="submit" variant="secondary" size="sm" {loading}>
        <Icon name="search" size={14} />
      </Button>
    </form>

    <div class="overflow-x-auto">
      <table class="w-full border-collapse text-left text-xs">
        <thead>
          <tr class="border-b border-ygg-border text-ygg-text-muted">
            <th class="py-2 pr-3 font-medium">
              {translate("admin.users.col_member", {}, undefined, activeLocale)}
            </th>
            <th class="py-2 pr-3 font-medium">
              {translate("admin.users.col_branch", {}, undefined, activeLocale)}
            </th>
            <th class="py-2 pr-3 font-medium">
              {translate("admin.users.col_roles", {}, undefined, activeLocale)}
            </th>
            <th class="py-2 pr-3 font-medium">
              {translate("admin.users.col_status", {}, undefined, activeLocale)}
            </th>
            <th class="py-2 text-right font-medium">
              {translate("admin.users.col_actions", {}, undefined, activeLocale)}
            </th>
          </tr>
        </thead>
        <tbody class="divide-y divide-ygg-border/70">
          {#each members as member (member.membershipId)}
            <tr class="hover:bg-ygg-surface-muted/40">
              <td class="py-2.5 pr-3">
                <p class="font-semibold text-ygg-text">{member.displayName}</p>
                <p class="text-[11px] text-ygg-text-muted">{member.email}</p>
              </td>
              <td class="py-2.5 pr-3">
                {#if member.orgUnitCode}
                  <span class="font-medium text-ygg-text">{member.orgUnitName}</span>
                  <span class="ml-1 font-mono text-[11px] text-ygg-text-muted">
                    ({member.orgUnitCode})
                  </span>
                {:else}
                  <span class="text-ygg-text-muted">—</span>
                {/if}
              </td>
              <td class="py-2.5 pr-3">
                <div class="flex flex-wrap gap-1">
                  {#each member.roles as r (r)}
                    <Badge variant="primary" size="sm">{r}</Badge>
                  {/each}
                </div>
              </td>
              <td class="py-2.5 pr-3">
                <Badge
                  variant={member.status === "active" ? "success" : "danger"}
                  size="sm"
                >
                  {member.status}
                </Badge>
              </td>
              <td class="py-2.5 text-right">
                <div class="inline-flex flex-wrap justify-end gap-1.5">
                  {#if canImpersonate && member.userId !== authStore.principal?.userId && member.status === "active"}
                    <Button
                      variant="secondary"
                      size="sm"
                      onclick={() => openImpersonation(member)}
                      data-testid="impersonate-user-{member.userId}"
                    >
                      <Icon name="user-check" size={13} />
                      <span>{translate("admin.users.impersonate", {}, undefined, activeLocale)}</span>
                    </Button>
                  {/if}
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={authStore.isImpersonating}
                    onclick={() => openEditMember(member)}
                  >
                    <Icon name="edit" size={13} />
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={authStore.isImpersonating}
                    onclick={() => {
                      resetTarget = member;
                      resetNewPassword = "";
                      resetDialogOpen = true;
                    }}
                    title={translate("admin.users.reset_password", {}, undefined, activeLocale)}
                  >
                    <Icon name="key" size={13} />
                  </Button>
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  </Card>
</div>

<!-- Add Branch / Org Unit Dialog -->
<Dialog
  bind:open={branchDialogOpen}
  title={translate("admin.users.add_branch", {}, undefined, activeLocale)}
>
  <form onsubmit={submitOrgUnit} class="flex flex-col gap-3">
    <Select
      label="Kind"
      bind:value={branchKind}
      options={[
        { value: "company", label: "Company" },
        { value: "branch", label: "Branch" },
        { value: "division", label: "Division" },
        { value: "department", label: "Department" },
      ]}
    />
    <Select label="Parent Unit (optional)" options={branchOptions} bind:value={branchParentId} />
    <Input label="Code" bind:value={branchCode} placeholder="JKT_SOUTH" required />
    <Input label="Name" bind:value={branchName} placeholder="Jakarta South Branch" required />
    <div class="mt-2 flex justify-end gap-2">
      <Button type="button" variant="secondary" onclick={() => (branchDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" variant="primary" loading={saving}>
        {translate("ui.action.save", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>

<!-- Create Member Dialog -->
<Dialog
  bind:open={createDialogOpen}
  title={translate("admin.users.add_member", {}, undefined, activeLocale)}
>
  <form onsubmit={submitCreateMember} class="flex flex-col gap-3">
    <Input label="Email" type="email" bind:value={newEmail} required />
    <Input label="Display Name" bind:value={newDisplayName} required />
    <Input label="Initial Password" type="password" bind:value={newPassword} required />
    <Select label="Default Branch" options={branchOptions} bind:value={newOrgUnitId} />
    <Input label="Job Title" bind:value={newJobTitle} />
    <div class="flex flex-col gap-1.5">
      <span class="text-xs font-medium text-ygg-text">
        {translate("admin.users.col_roles", {}, undefined, activeLocale)}
      </span>
      <div class="flex flex-wrap gap-2">
        {#each rolesCatalog.length > 0 ? rolesCatalog.map((r) => r.code) : ["operator", "tenant_admin", "support_agent"] as rc (rc)}
          <label class="inline-flex cursor-pointer items-center gap-1.5 rounded border border-ygg-border px-2 py-1 text-xs">
            <input
              type="checkbox"
              checked={newRoles.includes(rc)}
              onchange={() => {
                newRoles = toggleRoleSelection(newRoles, rc);
              }}
            />
            <span>{rc}</span>
          </label>
        {/each}
      </div>
    </div>
    <div class="mt-2 flex justify-end gap-2">
      <Button type="button" variant="secondary" onclick={() => (createDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" variant="primary" loading={saving}>
        {translate("ui.action.save", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>

<!-- Edit Member Dialog -->
<Dialog
  bind:open={editDialogOpen}
  title={editingMember?.displayName || translate("ui.action.edit", {}, undefined, activeLocale)}
>
  <form onsubmit={submitEditMember} class="flex flex-col gap-3">
    <Select label="Default Branch" options={branchOptions} bind:value={editOrgUnitId} />
    <Input label="Job Title" bind:value={editJobTitle} />
    <Select
      label="Status"
      bind:value={editStatus}
      options={[
        { value: "active", label: "Active" },
        { value: "invited", label: "Invited" },
        { value: "disabled", label: "Disabled" },
      ]}
    />
    <div class="flex flex-col gap-1.5">
      <span class="text-xs font-medium text-ygg-text">
        {translate("admin.users.col_roles", {}, undefined, activeLocale)}
      </span>
      <div class="flex flex-wrap gap-2">
        {#each rolesCatalog.length > 0 ? rolesCatalog.map((r) => r.code) : ["operator", "tenant_admin", "support_agent"] as rc (rc)}
          <label class="inline-flex cursor-pointer items-center gap-1.5 rounded border border-ygg-border px-2 py-1 text-xs">
            <input
              type="checkbox"
              checked={editRoles.includes(rc)}
              onchange={() => {
                editRoles = toggleRoleSelection(editRoles, rc);
              }}
            />
            <span>{rc}</span>
          </label>
        {/each}
      </div>
    </div>
    <div class="mt-2 flex justify-end gap-2">
      <Button type="button" variant="secondary" onclick={() => (editDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" variant="primary" loading={saving}>
        {translate("ui.action.save", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>

<!-- Reset Password Dialog -->
<Dialog
  bind:open={resetDialogOpen}
  title={translate("admin.users.reset_password", {}, undefined, activeLocale)}
  description={resetTarget?.email}
  size="sm"
>
  <form onsubmit={submitResetPassword} class="flex flex-col gap-3">
    <Input
      label={translate("auth.login.password", {}, undefined, activeLocale)}
      type="password"
      bind:value={resetNewPassword}
      required
    />
    <div class="mt-2 flex justify-end gap-2">
      <Button type="button" variant="secondary" onclick={() => (resetDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button type="submit" variant="primary" loading={saving}>
        {translate("ui.action.save", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>

<!-- Audited Impersonation Dialog ("Masuk sebagai User") -->
<Dialog
  bind:open={impDialogOpen}
  title={translate("impersonation.modal.title", {}, undefined, activeLocale)}
  description={translate("impersonation.modal.subtitle", {}, undefined, activeLocale)}
>
  <form onsubmit={submitImpersonation} class="flex flex-col gap-3">
    {#if impTarget}
      <div class="rounded-lg border border-ygg-border bg-ygg-surface-muted/60 px-3 py-2 text-xs">
        <p class="font-semibold text-ygg-text">{impTarget.displayName}</p>
        <p class="text-ygg-text-muted">{impTarget.email}</p>
      </div>
    {/if}
    <Input
      label={translate("impersonation.modal.reason", {}, undefined, activeLocale)}
      placeholder={translate("impersonation.modal.reason_placeholder", {}, undefined, activeLocale)}
      bind:value={impReason}
      required
    />
    <Select
      label={translate("impersonation.modal.duration", {}, undefined, activeLocale)}
      bind:value={impDuration}
      options={[
        { value: "5", label: translate("impersonation.modal.minutes", { mins: 5 }, undefined, activeLocale) },
        { value: "15", label: translate("impersonation.modal.minutes", { mins: 15 }, undefined, activeLocale) },
        { value: "30", label: translate("impersonation.modal.minutes", { mins: 30 }, undefined, activeLocale) },
      ]}
    />
    <div class="mt-2 flex justify-end gap-2">
      <Button type="button" variant="secondary" onclick={() => (impDialogOpen = false)}>
        {translate("ui.action.cancel", {}, undefined, activeLocale)}
      </Button>
      <Button
        type="submit"
        variant="primary"
        loading={saving}
        disabled={impReason.trim().length < 5}
      >
        {translate("impersonation.modal.confirm", {}, undefined, activeLocale)}
      </Button>
    </div>
  </form>
</Dialog>
