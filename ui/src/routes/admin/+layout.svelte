<script lang="ts">
  import type { Snippet } from "svelte";
  import { page } from "$app/state";
  import { Badge, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";

  interface Props {
    children: Snippet;
  }

  let { children }: Props = $props();

  const allTabs = [
    { href: "/admin/users", icon: "users", key: "admin.nav.users" },
    { href: "/admin/roles", icon: "shield", key: "admin.nav.roles" },
    { href: "/admin/workflows", icon: "git-branch", key: "admin.nav.workflows" },
    { href: "/admin/settings", icon: "settings", key: "admin.nav.settings" },
    { href: "/admin/audit", icon: "file-text", key: "admin.nav.audit" },
    { href: "/admin/jobs", icon: "activity", key: "admin.nav.jobs" },
    { href: "/admin/tenants", icon: "building", key: "admin.nav.tenants" },
    { href: "/admin/webhooks", icon: "key", key: "admin.nav.webhooks" },
    { href: "/admin/custom-fields", icon: "layers", key: "admin.nav.custom_fields" },
    { href: "/admin/reports", icon: "printer", key: "admin.nav.reports" },
    { href: "/admin/backups", icon: "database", key: "admin.nav.backups" },
    { href: "/admin/privacy", icon: "lock", key: "admin.nav.privacy" },
  ] as const;

  const tabs = $derived(
    shellStore.singleTenant ? allTabs.filter((t) => t.href !== "/admin/tenants") : allTabs,
  );

  const activeLocale = $derived(authStore.locale);
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3 border-b border-ygg-border pb-3">
    <div class="flex items-center gap-2.5">
      <div
        class="flex h-8 w-8 items-center justify-center rounded-lg bg-ygg-primary-subtle text-ygg-primary"
      >
        <Icon name="shield" size={17} />
      </div>
      <h1 class="text-base font-semibold text-ygg-text">
        {translate("admin.title", {}, undefined, activeLocale)}
      </h1>
    </div>

    {#if authStore.isImpersonating}
      <Badge variant="warning" size="sm">
        {translate(
          "err.iam.impersonation_forbidden_action",
          {},
          undefined,
          activeLocale,
        )}
      </Badge>
    {/if}
  </div>

  <nav
    aria-label={translate("admin.title", {}, undefined, activeLocale)}
    class="flex flex-wrap gap-1 border-b border-ygg-border"
  >
    {#each tabs as tab (tab.href)}
      {@const active = page.url.pathname === tab.href || page.url.pathname.startsWith(`${tab.href}/`)}
      <a
        href={tab.href}
        aria-current={active ? "page" : undefined}
        class="inline-flex items-center gap-1.5 border-b-2 px-3 py-2 text-xs font-medium transition {active ? 'border-ygg-primary text-ygg-primary' : 'border-transparent text-ygg-text-muted hover:text-ygg-text'}"
      >
        <Icon name={tab.icon} size={14} />
        <span>{translate(tab.key, {}, undefined, activeLocale)}</span>
      </a>
    {/each}
  </nav>

  <div>
    {@render children()}
  </div>
</div>
