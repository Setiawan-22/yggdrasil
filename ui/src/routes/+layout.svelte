<script lang="ts">
  import "../app.css";
  import { untrack, type Snippet } from "svelte";
  import { DropdownMenu, Popover } from "bits-ui";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import type { BranchSummary } from "$gen/helpdesk/v1/ticket_pb";
  import type { NavItem } from "$gen/ygg/shell/v1/shell_pb";
  import NotificationBell from "$lib/components/notify/NotificationBell.svelte";
  import CommandPalette from "$lib/components/shell/CommandPalette.svelte";
  import type { CommandPaletteItem } from "$lib/components/shell/command-palette-utils";
  import ImpersonationBanner from "$lib/components/shell/ImpersonationBanner.svelte";
  import { Badge, BrandLogo, Button, Dialog, Icon, ToastViewport } from "$lib/components/ui";
  import { ticketClient } from "$lib/helpdesk/client";
  import { translate } from "$lib/locale/i18n";
  import { configureRpcHandlers, handleRpcError, isSafeRedirectPath } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { realtimeStore } from "$lib/stores/realtime.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";
  import { themeStore } from "$lib/stores/theme.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  interface Props {
    children: Snippet;
  }

  let { children }: Props = $props();

  let mobileNavOpen = $state(false);
  let switcherOpen = $state(false);
  let paletteOpen = $state(false);
  let lastLoadedManifestKey = $state("");
  let branches = $state<BranchSummary[]>([]);
  let branchLoadSeq = 0;

  const isAuthRoute = $derived(
    page.url.pathname === "/login" || page.url.pathname === "/select-tenant",
  );

  const initials = $derived.by(() => {
    const raw = authStore.principal?.displayName || authStore.principal?.email || "YG";
    const parts = raw.trim().split(/[\s@._-]+/).filter(Boolean);
    if (parts.length >= 2) {
      return `${parts[0][0]}${parts[1][0]}`.toUpperCase();
    }
    return raw.slice(0, 2).toUpperCase();
  });

  const primaryRole = $derived(authStore.principal?.roles?.[0] ?? "user");
  const activeLocale = $derived(authStore.locale);

  const ADMIN_NAV_LINKS = [
    { href: "/admin/users", icon: "users", key: "admin.nav.users", action: "core.admin.users.read" },
    { href: "/admin/roles", icon: "shield", key: "admin.nav.roles", action: "core.admin.roles.read" },
    { href: "/admin/workflows", icon: "git-branch", key: "admin.nav.workflows", action: "core.admin.workflows.manage" },
    { href: "/admin/settings", icon: "settings", key: "admin.nav.settings", action: "core.admin.config.manage" },
    { href: "/admin/audit", icon: "file-text", key: "admin.nav.audit", action: "core.admin.audit.read" },
    { href: "/admin/jobs", icon: "activity", key: "admin.nav.jobs", action: "core.admin.jobs.manage" },
    { href: "/admin/tenants", icon: "building", key: "admin.nav.tenants", action: "core.tenant.read" },
    { href: "/admin/webhooks", icon: "key", key: "admin.nav.webhooks", action: "core.webhook.read" },
    { href: "/admin/custom-fields", icon: "layers", key: "admin.nav.custom_fields", action: "core.customfield.read" },
    { href: "/admin/reports", icon: "printer", key: "admin.nav.reports", action: "core.report.read" },
    { href: "/admin/backups", icon: "database", key: "admin.nav.backups", action: "core.admin.backup.manage" },
    { href: "/admin/privacy", icon: "lock", key: "admin.nav.privacy", action: "core.privacy.read" },
  ] as const;

  const isAdminRole = $derived(
    (authStore.principal?.roles ?? []).some((r) =>
      r === "admin" || r === "tenant_admin" || r === "super_admin",
    ),
  );

  const visibleAdminLinks = $derived.by(() => {
    const manifestRoutes = new Set(
      (shellStore.manifest?.navigation ?? []).map((n) => n.route),
    );
    const granted = new Set(shellStore.manifest?.grantedPermissions ?? []);
    return ADMIN_NAV_LINKS.filter((link) => {
      if (shellStore.singleTenant && link.href === "/admin/tenants") return false;
      if (manifestRoutes.has(link.href)) return false;
      return isAdminRole || granted.has(link.action);
    });
  });

  const syncBadgeVariant = $derived.by(() => {
    switch (shellStore.syncState) {
      case "online":
        return "success" as const;
      case "syncing":
        return "primary" as const;
      case "offline":
        return "danger" as const;
      case "stale":
        return "warning" as const;
    }
  });

  const activeBranchLabel = $derived.by(() => {
    const at = shellStore.manifest?.activeTenant;
    if (at?.orgUnitName && at?.orgUnitCode) {
      return `${at.orgUnitName} (${at.orgUnitCode})`;
    }
    if (at?.orgUnitName) return at.orgUnitName;
    if (at?.tenantName) return at.tenantName;
    return translate("shell.select_tenant_branch", {}, undefined, activeLocale);
  });

  function resolveNavHref(item: NavItem): string {
    if (item.route && item.route.startsWith("/")) {
      return item.route;
    }
    const slug = (item.id || item.schemaName || "view").replace(/^\/+/, "");
    return `/view/${slug}`;
  }

  function isNavActive(item: NavItem): boolean {
    const href = resolveNavHref(item);
    return page.url.pathname === href || page.url.pathname.startsWith(`${href}/`);
  }

  function toggleLocale() {
    const next = activeLocale.startsWith("id") ? "en-US" : "id-ID";
    authStore.setLocale(next);
  }

  async function loadActiveBranches() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) {
      branches = [];
      return;
    }
    const seq = ++branchLoadSeq;
    try {
      const resp = await ticketClient.listBranches({});
      if (seq === branchLoadSeq) {
        branches = resp.branches;
      }
    } catch {
      if (seq === branchLoadSeq) {
        branches = [];
      }
    }
  }

  async function quickSwitchTenant(tenantId: string, orgUnitId: string) {
    switcherOpen = false;
    try {
      await authStore.switchTenantBranch(tenantId, orgUnitId);
      lastLoadedManifestKey = "";
      await shellStore.loadManifest(`${tenantId}:${orgUnitId || "default"}`, true);
      await loadActiveBranches();
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleSignOut() {
    lastLoadedManifestKey = "";
    branches = [];
    shellStore.clearManifest();
    await authStore.logout();
    await goto("/login");
  }

  $effect(() => {
    const cleanupTheme = themeStore.init();

    configureRpcHandlers({
      clearSession: () => {
        lastLoadedManifestKey = "";
        authStore.clearSession();
        shellStore.clearManifest();
      },
      navigate: (path) => goto(path),
      showToast: (notice) => {
        toastStore.show(notice);
      },
      onVersionConflict: (err) => {
        shellStore.setVersionConflict(err);
      },
    });

    const onUnhandledRejection = (event: PromiseRejectionEvent) => {
      event.preventDefault();
      handleRpcError(event.reason);
    };

    const onOnline = () => {
      if (authStore.isAuthenticated && authStore.principal?.activeTenantId) {
        const key = `${authStore.principal.activeTenantId}:${authStore.principal.activeOrgUnitId || "default"}`;
        void shellStore.loadManifest(key, true);
      }
    };

    const onOffline = () => {
      shellStore.syncState = "offline";
    };

    window.addEventListener("unhandledrejection", onUnhandledRejection);
    window.addEventListener("online", onOnline);
    window.addEventListener("offline", onOffline);

    return () => {
      cleanupTheme();
      window.removeEventListener("unhandledrejection", onUnhandledRejection);
      window.removeEventListener("online", onOnline);
      window.removeEventListener("offline", onOffline);
    };
  });

  $effect(() => {
    const currentPath = page.url.pathname;
    const currentSearch = page.url.search;
    const authOnly = currentPath === "/login" || currentPath === "/select-tenant";

    if (!authStore.initialized && !authStore.loading && !authOnly) {
      untrack(() => {
        void authStore.loadMe().catch(() => {
          // Handled via auth state below
        });
      });
      return;
    }

    if (!authStore.initialized) {
      return;
    }

    if (!authOnly && !authStore.isAuthenticated) {
      const redirectTo = isSafeRedirectPath(`${currentPath}${currentSearch}`);
      const target =
        redirectTo !== "/" ? `/login?redirectTo=${encodeURIComponent(redirectTo)}` : "/login";
      void goto(target);
      return;
    }

    if (
      authStore.isAuthenticated &&
      !authStore.principal?.activeTenantId &&
      currentPath !== "/select-tenant"
    ) {
      void goto("/select-tenant");
      return;
    }

    if (!authOnly && authStore.isAuthenticated && authStore.principal?.activeTenantId) {
      realtimeStore.connect();
      const key = `${authStore.principal.activeTenantId}:${authStore.principal.activeOrgUnitId || "default"}`;
      if (lastLoadedManifestKey !== key) {
        lastLoadedManifestKey = key;
        untrack(() => {
          void shellStore.loadManifest(key);
          void loadActiveBranches();
        });
      }
    } else if (!authStore.isAuthenticated) {
      realtimeStore.disconnect();
      branches = [];
    }
  });
</script>

{#snippet renderNavItems(items: NavItem[], depth: number)}
  <ul class="flex flex-col gap-1" class:pl-3={depth > 0 && !shellStore.sidebarCollapsed}>
    {#each items as item (item.id)}
      {@const href = resolveNavHref(item)}
      {@const active = isNavActive(item)}
      <li>
        <a
          {href}
          onclick={() => {
            mobileNavOpen = false;
          }}
          title={shellStore.sidebarCollapsed
            ? translate(item.i18nKey, {}, item.label, activeLocale)
            : undefined}
          aria-current={active ? "page" : undefined}
          class="flex min-h-[36px] items-center gap-2.5 rounded-md border px-2.5 py-1.5 text-sm font-medium transition {active ? 'border-ygg-primary/25 bg-ygg-primary-subtle text-ygg-primary' : 'border-transparent text-ygg-text hover:bg-ygg-surface-muted'} {shellStore.sidebarCollapsed ? 'justify-center px-0' : ''}"
        >
          <Icon
            name={item.icon || "file-text"}
            size={16}
            class={active ? "text-ygg-primary" : "text-ygg-text-muted"}
          />
          {#if !shellStore.sidebarCollapsed}
            <span class="truncate">{translate(item.i18nKey, {}, item.label, activeLocale)}</span>
          {/if}
        </a>

        {#if item.children.length > 0 && !shellStore.sidebarCollapsed}
          <div class="mt-1">
            {@render renderNavItems(item.children, depth + 1)}
          </div>
        {/if}
      </li>
    {/each}
  </ul>
{/snippet}

{#if isAuthRoute}
  {@render children()}
{:else}
  <div class="flex min-h-screen flex-col bg-ygg-bg text-ygg-text">
    <ImpersonationBanner />
    <!-- Global Topbar (60px height matching Ui.figcraft) -->
    <header
      class="ygg-no-print sticky top-0 z-30 flex min-h-[60px] h-[60px] items-center justify-between gap-3 border-b border-ygg-border bg-ygg-surface px-4"
    >
      <div class="flex min-w-0 items-center gap-3">
        <button
          type="button"
          onclick={() => {
            mobileNavOpen = !mobileNavOpen;
          }}
          aria-label={translate("shell.navigation", {}, undefined, activeLocale)}
          class="inline-flex h-8 w-8 cursor-pointer items-center justify-center rounded-md border border-ygg-border text-ygg-text md:hidden hover:bg-ygg-surface-muted"
        >
          <Icon name="menu" size={16} />
        </button>

        <a href="/" class="flex min-w-0 items-center gap-2.5">
          <BrandLogo variant="mark" size={28} />
          <span class="flex min-w-0 flex-col">
            <span class="truncate text-sm font-semibold leading-4 text-ygg-text">
              {shellStore.manifest?.activeTenant?.tenantName ||
                shellStore.manifest?.appName ||
                "Yggdrasil Engine"}
            </span>
            <span class="truncate text-[11px] leading-3.5 text-ygg-text-muted">
              {translate("shell.powered_by", {}, undefined, activeLocale)}
            </span>
          </span>
        </a>

        <span class="hidden text-ygg-text-muted sm:inline" aria-hidden="true">/</span>

        <!-- Tenant & Branch Switcher Popover -->
        <Popover.Root
          bind:open={switcherOpen}
          onOpenChange={(open) => {
            if (open) {
              void loadActiveBranches();
            }
          }}
        >
          <Popover.Trigger
            data-testid="workspace-switcher-trigger"
            aria-label={translate("shell.switch_tenant", {}, undefined, activeLocale)}
            class="hidden h-8 max-w-60 cursor-pointer items-center gap-2 rounded-md border border-ygg-border bg-ygg-surface px-2.5 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted sm:inline-flex"
          >
            <span class="h-2 w-2 shrink-0 rounded-full bg-ygg-success" aria-hidden="true"></span>
            <span class="truncate">{activeBranchLabel}</span>
            <Icon name="chevron-down" size={13} class="text-ygg-text-muted" />
          </Popover.Trigger>

          <Popover.Portal>
            <Popover.Content
              sideOffset={6}
              align="start"
              class="z-50 w-72 rounded-lg border border-ygg-border bg-ygg-surface p-2 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
            >
              {#if branches.length > 0}
                <div class="px-2 py-1.5 text-[11px] font-semibold tracking-wider text-ygg-text-muted uppercase">
                  Branches
                </div>
                <div class="mb-1 flex max-h-40 flex-col gap-1 overflow-y-auto py-1">
                  {#each branches as b (b.id)}
                    {@const isCurrentBranch = b.id === authStore.principal?.activeOrgUnitId}
                    <button
                      type="button"
                      data-testid={`switch-branch-${b.code}`}
                      onclick={() =>
                        quickSwitchTenant(authStore.principal?.activeTenantId ?? "", b.id)}
                      class="flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-left text-xs transition {isCurrentBranch ? 'bg-ygg-primary-subtle font-semibold text-ygg-primary' : 'text-ygg-text hover:bg-ygg-surface-muted'}"
                    >
                      <span class="min-w-0">
                        <span class="block truncate">{b.name}</span>
                        <span class="block truncate font-mono text-[11px] text-ygg-text-muted">
                          {b.code}
                        </span>
                      </span>
                      {#if isCurrentBranch}
                        <Icon name="check" size={14} class="text-ygg-primary" />
                      {/if}
                    </button>
                  {/each}
                </div>
                {#if !shellStore.singleTenant}
                  <div class="my-1 h-px bg-ygg-border"></div>
                {/if}
              {/if}
              {#if !shellStore.singleTenant}
                <div class="px-2 py-1.5 text-[11px] font-semibold tracking-wider text-ygg-text-muted uppercase">
                  {translate("shell.select_tenant_branch", {}, undefined, activeLocale)}
                </div>
                <div class="flex max-h-64 flex-col gap-1 overflow-y-auto py-1">
                  {#each authStore.memberships as m (m.membershipId)}
                    {@const isCurrent = m.tenantId === authStore.principal?.activeTenantId}
                    <button
                      type="button"
                      data-testid={`switch-tenant-${m.tenantSlug}`}
                      onclick={() => quickSwitchTenant(m.tenantId, m.defaultOrgUnitId)}
                      class="flex w-full cursor-pointer items-center justify-between gap-2 rounded-md px-2.5 py-2 text-left text-xs transition {isCurrent ? 'bg-ygg-primary-subtle font-semibold text-ygg-primary' : 'text-ygg-text hover:bg-ygg-surface-muted'}"
                    >
                      <span class="min-w-0">
                        <span class="block truncate">{m.tenantName}</span>
                        <span class="block truncate text-[11px] text-ygg-text-muted">{m.tenantSlug}</span>
                      </span>
                      {#if isCurrent}
                        <Icon name="check" size={14} class="text-ygg-primary" />
                      {/if}
                    </button>
                  {/each}
                </div>
                <div class="mt-1 border-t border-ygg-border pt-1.5">
                  <a
                    href="/select-tenant"
                    onclick={() => {
                      switcherOpen = false;
                    }}
                    class="flex items-center justify-between rounded-md px-2.5 py-1.5 text-xs font-medium text-ygg-primary hover:bg-ygg-primary-subtle"
                  >
                    <span>{translate("shell.user.switch_workspace", {}, undefined, activeLocale)}</span>
                    <Icon name="chevron-right" size={13} />
                  </a>
                </div>
              {/if}
            </Popover.Content>
          </Popover.Portal>
        </Popover.Root>
      </div>

      <!-- Topbar Right Controls -->
      <div class="flex items-center gap-2">
        <button
          type="button"
          onclick={() => {
            paletteOpen = true;
            if (branches.length === 0) void loadActiveBranches();
          }}
          aria-label={translate("shell.palette.title", {}, undefined, activeLocale)}
          class="hidden h-8 cursor-pointer items-center gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted/60 px-2.5 text-xs text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text md:inline-flex"
        >
          <Icon name="search" size={13} />
          <span>{translate("shell.palette.button", {}, undefined, activeLocale)}</span>
          <kbd class="rounded border border-ygg-border bg-ygg-surface px-1 py-0.5 font-mono text-[10px]">
            Ctrl+K
          </kbd>
        </button>

        <Badge variant={syncBadgeVariant} size="sm" class="hidden sm:inline-flex">
          <span
            class="h-1.5 w-1.5 rounded-full bg-current"
            aria-hidden="true"
          ></span>
          <span>{translate(`shell.sync.${shellStore.syncState}`, {}, undefined, activeLocale)}</span>
        </Badge>

        <NotificationBell />

        <Button
          variant="ghost"
          size="sm"
          onclick={toggleLocale}
          aria-label={translate("shell.locale.switch", {}, undefined, activeLocale)}
          title={translate("shell.locale.switch", {}, undefined, activeLocale)}
          class="font-mono text-xs uppercase"
        >
          <Icon name="globe" size={14} />
          <span>{activeLocale.startsWith("id") ? "id" : "en"}</span>
        </Button>

        <Button
          variant="ghost"
          size="icon"
          onclick={() => themeStore.toggle()}
          aria-label={translate("shell.theme.toggle", {}, undefined, activeLocale)}
          aria-pressed={themeStore.resolved === "dark"}
          title={translate(
            themeStore.resolved === "dark" ? "shell.theme.dark" : "shell.theme.light",
            {},
            undefined,
            activeLocale,
          )}
        >
          <Icon name={themeStore.resolved === "dark" ? "sun" : "moon"} size={16} />
        </Button>

        <DropdownMenu.Root>
          <DropdownMenu.Trigger
            class="inline-flex h-[34px] cursor-pointer items-center gap-2 rounded-md border border-ygg-border bg-ygg-surface px-2 text-xs font-medium text-ygg-text transition hover:bg-ygg-surface-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
          >
            <span
              class="flex h-6 w-6 items-center justify-center rounded-full bg-ygg-primary-subtle text-[11px] font-semibold text-ygg-primary"
            >
              {initials}
            </span>
            <span class="hidden max-w-28 truncate md:inline">
              {authStore.principal?.displayName || authStore.principal?.email || "User"}
            </span>
            <Badge variant="muted" size="sm" class="hidden lg:inline-flex">
              {primaryRole}
            </Badge>
            <Icon name="chevron-down" size={13} class="text-ygg-text-muted" />
          </DropdownMenu.Trigger>

          <DropdownMenu.Portal>
            <DropdownMenu.Content
              sideOffset={6}
              align="end"
              class="z-50 min-w-52 rounded-md border border-ygg-border bg-ygg-surface p-1 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
            >
              {#if authStore.principal?.email}
                <div class="border-b border-ygg-border px-2.5 py-2">
                  <p class="truncate text-xs font-semibold text-ygg-text">
                    {authStore.principal.displayName || authStore.principal.email}
                  </p>
                  <p class="truncate text-[11px] text-ygg-text-muted">{authStore.principal.email}</p>
                </div>
              {/if}
              {#if !shellStore.singleTenant}
                <DropdownMenu.Item
                  onSelect={() => goto("/select-tenant")}
                  class="mt-1 flex cursor-pointer items-center gap-2 rounded px-2.5 py-2 text-xs text-ygg-text outline-none data-[highlighted]:bg-ygg-surface-muted"
                >
                  <Icon name="building" size={14} />
                  <span>{translate("shell.user.switch_workspace", {}, undefined, activeLocale)}</span>
                </DropdownMenu.Item>
                <DropdownMenu.Separator class="my-1 h-px bg-ygg-border" />
              {/if}
              <DropdownMenu.Item
                onSelect={handleSignOut}
                class="flex cursor-pointer items-center gap-2 rounded px-2.5 py-2 text-xs text-ygg-danger outline-none data-[highlighted]:bg-ygg-danger-bg"
              >
                <Icon name="log-out" size={14} />
                <span>{translate("shell.user.sign_out", {}, undefined, activeLocale)}</span>
              </DropdownMenu.Item>
            </DropdownMenu.Content>
          </DropdownMenu.Portal>
        </DropdownMenu.Root>
      </div>
    </header>

    <!-- Shell Body: Collapsible Sidebar + Content Viewport -->
    <div class="flex flex-1 min-h-0">
      <aside
        aria-label={translate("shell.navigation", {}, undefined, activeLocale)}
        class="ygg-no-print {mobileNavOpen ? 'fixed inset-y-[60px] left-0 z-40 flex' : 'hidden md:flex'} flex-col justify-between border-r border-ygg-border bg-ygg-surface transition-[width] duration-150 {shellStore.sidebarCollapsed ? 'w-[64px]' : 'w-[240px]'}"
      >
        <div class="flex flex-col gap-3 p-3 overflow-y-auto">
          <div class="flex items-center {shellStore.sidebarCollapsed ? 'justify-center' : 'justify-between'}">
            {#if !shellStore.sidebarCollapsed}
              <span class="px-2 text-[11px] font-semibold tracking-wider text-ygg-text-muted uppercase">
                {translate("shell.navigation", {}, undefined, activeLocale)}
              </span>
            {/if}
            <button
              type="button"
              onclick={() => shellStore.toggleSidebar()}
              aria-label={translate(
                shellStore.sidebarCollapsed ? "shell.expand_sidebar" : "shell.collapse_sidebar",
                {},
                undefined,
                activeLocale,
              )}
              class="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-ygg-border bg-ygg-surface text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text"
            >
              <Icon
                name={shellStore.sidebarCollapsed ? "chevron-right" : "chevron-left"}
                size={14}
              />
            </button>
          </div>

          <nav aria-label={translate("shell.navigation", {}, undefined, activeLocale)}>
            {@render renderNavItems(shellStore.manifest?.navigation ?? [], 0)}
          </nav>

          {#if visibleAdminLinks.length > 0}
            <div class="mt-2 border-t border-ygg-border pt-3">
              {#if !shellStore.sidebarCollapsed}
                <p class="mb-1.5 px-2 text-[11px] font-semibold tracking-wider text-ygg-text-muted uppercase">
                  {translate("shell.admin_section", {}, undefined, activeLocale)}
                </p>
              {/if}
              <ul class="flex flex-col gap-1">
                {#each visibleAdminLinks as item (item.href)}
                  {@const active = page.url.pathname === item.href || page.url.pathname.startsWith(`${item.href}/`)}
                  <li>
                    <a
                      href={item.href}
                      onclick={() => {
                        mobileNavOpen = false;
                      }}
                      title={translate(item.key, {}, undefined, activeLocale)}
                      aria-current={active ? "page" : undefined}
                      class="flex min-h-[36px] items-center gap-2.5 rounded-md border px-2.5 py-1.5 text-sm font-medium transition {active ? 'border-ygg-primary/25 bg-ygg-primary-subtle text-ygg-primary' : 'border-transparent text-ygg-text hover:bg-ygg-surface-muted'} {shellStore.sidebarCollapsed ? 'justify-center px-0' : ''}"
                    >
                      <Icon
                        name={item.icon}
                        size={16}
                        class={active ? "text-ygg-primary" : "text-ygg-text-muted"}
                      />
                      {#if !shellStore.sidebarCollapsed}
                        <span class="truncate">{translate(item.key, {}, undefined, activeLocale)}</span>
                      {/if}
                    </a>
                  </li>
                {/each}
              </ul>
            </div>
          {/if}
        </div>

        <div class="border-t border-ygg-border p-3">
          <div
            class="flex items-center gap-2 rounded-md px-2 py-1.5 text-xs text-ygg-text-muted {shellStore.sidebarCollapsed ? 'justify-center' : ''}"
          >
            <Icon name="shield" size={14} class="text-ygg-primary" />
            {#if !shellStore.sidebarCollapsed}
              <span class="truncate">{translate("shell.access_protection", {}, undefined, activeLocale)}</span>
            {/if}
          </div>
        </div>
      </aside>

      <div class="flex min-w-0 flex-1 flex-col">
        {#if shellStore.manifest?.forceUpdate}
          <div
            role="alert"
            class="ygg-no-print flex items-center justify-between gap-4 border-b border-ygg-warning/40 bg-ygg-warning-bg px-6 py-2.5 text-xs text-ygg-warning"
          >
            <span class="font-medium">
              {translate(
                "shell.force_update.description",
                { minVersion: shellStore.manifest.minClientVersion },
                undefined,
                activeLocale,
              )}
            </span>
            <Button variant="secondary" size="sm" onclick={() => window.location.reload()}>
              {translate("ui.action.reload", {}, undefined, activeLocale)}
            </Button>
          </div>
        {/if}

        <main class="w-full flex-1 p-6">
          {@render children()}
        </main>

        <footer
          class="ygg-no-print flex flex-wrap items-center justify-between gap-2 border-t border-ygg-border/70 px-6 py-2.5 text-[11px] text-ygg-text-muted tabular-nums"
        >
          <span>{translate("shell.powered_by", {}, undefined, activeLocale)}</span>
          <span class="flex items-center gap-2">
            <span
              class="inline-block h-1.5 w-1.5 rounded-full {shellStore.syncState === 'online' ? 'bg-ygg-success' : shellStore.syncState === 'offline' ? 'bg-ygg-danger' : 'bg-ygg-warning'}"
              aria-hidden="true"
            ></span>
            <span>
              {translate(`shell.sync.${shellStore.syncState}`, {}, undefined, activeLocale)} ·
              {activeLocale} · {authStore.principal?.timezone || "UTC"} ·
              v{shellStore.manifest?.serverVersion || "0.1.0-alpha"}
            </span>
          </span>
        </footer>
      </div>
    </div>
  </div>

  <!-- Global VERSION_CONFLICT Reload Dialog -->
  <Dialog
    open={shellStore.versionConflict !== null}
    onOpenChange={(open) => {
      if (!open) shellStore.setVersionConflict(null);
    }}
    title={translate("shell.version_conflict.title", {}, undefined, activeLocale)}
    description={translate("shell.version_conflict.description", {}, undefined, activeLocale)}
    size="sm"
  >
    {#if shellStore.versionConflict?.traceId}
      <p class="rounded border border-ygg-border bg-ygg-surface-muted px-3 py-2 font-mono text-xs text-ygg-text-muted tabular-nums">
        trace_id: {shellStore.versionConflict.traceId}
      </p>
    {/if}

    {#snippet footer()}
      <Button
        variant="ghost"
        onclick={() => shellStore.setVersionConflict(null)}
      >
        {translate("shell.version_conflict.dismiss", {}, undefined, activeLocale)}
      </Button>
      <Button
        variant="primary"
        onclick={() => {
          shellStore.setVersionConflict(null);
          window.location.reload();
        }}
      >
        <Icon name="refresh" size={14} />
        <span>{translate("shell.version_conflict.reload", {}, undefined, activeLocale)}</span>
      </Button>
    {/snippet}
  </Dialog>
{/if}

<ToastViewport />

<CommandPalette
  bind:open={paletteOpen}
  items={[
    ...(shellStore.manifest?.navigation ?? []).map((item) => ({
      id: `nav-${item.id}`,
      label: item.i18nKey ? translate(item.i18nKey, {}, item.label, activeLocale) : item.label,
      group: translate("shell.nav_section", {}, undefined, activeLocale),
      subtitle: resolveNavHref(item),
      icon: item.icon || "file-text",
      keywords: [item.module, item.schemaName, item.route].filter(Boolean),
      run: () => void goto(resolveNavHref(item)),
    })),
    ...visibleAdminLinks.map((link) => ({
      id: `admin-${link.href}`,
      label: translate(link.key, {}, undefined, activeLocale),
      group: translate("shell.admin_section", {}, undefined, activeLocale),
      subtitle: link.href,
      icon: link.icon,
      keywords: ["admin", link.href],
      run: () => void goto(link.href),
    })),
    ...branches.map((b) => ({
      id: `branch-${b.id}`,
      label: `${b.name} (${b.code})`,
      group: "Branches",
      subtitle: b.code,
      icon: "git-branch",
      keywords: ["branch", "cabang", b.name, b.code],
      run: () => quickSwitchTenant(authStore.principal?.activeTenantId ?? "", b.id),
    })),
    {
      id: "action-toggle-theme",
      label: translate("shell.theme.toggle", {}, undefined, activeLocale),
      group: "Actions",
      icon: themeStore.resolved === "dark" ? "sun" : "moon",
      keywords: ["theme", "tema", "dark", "light"],
      run: () => themeStore.toggle(),
    },
    ...(shellStore.singleTenant
      ? []
      : [
          {
            id: "action-switch-workspace",
            label: translate("shell.user.switch_workspace", {}, undefined, activeLocale),
            group: "Actions",
            icon: "building",
            keywords: ["tenant", "workspace", "pindah"],
            run: () => void goto("/select-tenant"),
          },
        ]),
    {
      id: "action-sign-out",
      label: translate("shell.user.sign_out", {}, undefined, activeLocale),
      group: "Actions",
      icon: "log-out",
      keywords: ["logout", "keluar", "sign out"],
      run: () => void handleSignOut(),
    },
  ] satisfies CommandPaletteItem[]}
/>
