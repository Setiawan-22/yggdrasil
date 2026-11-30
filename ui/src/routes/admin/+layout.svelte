<script lang="ts">
  import type { Snippet } from "svelte";
  import { page } from "$app/state";
  import { Badge, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";

  interface Props {
    children: Snippet;
  }

  let { children }: Props = $props();

  const tabs = [
    { href: "/admin/users", icon: "users", key: "admin.nav.users" },
    { href: "/admin/roles", icon: "shield", key: "admin.nav.roles" },
    { href: "/admin/workflows", icon: "git-branch", key: "admin.nav.workflows" },
    { href: "/admin/settings", icon: "settings", key: "admin.nav.settings" },
    { href: "/admin/audit", icon: "file-text", key: "admin.nav.audit" },
    { href: "/admin/jobs", icon: "activity", key: "admin.nav.jobs" },
  ] as const;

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
      <div>
        <h1 class="text-base font-semibold text-ygg-text">
          {translate("admin.title", {}, undefined, activeLocale)}
        </h1>
        <p class="text-xs text-ygg-text-muted">
          {translate("shell.access_protection", {}, undefined, activeLocale)}
        </p>
      </div>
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
    class="flex flex-wrap gap-1.5"
  >
    {#each tabs as tab (tab.href)}
      {@const active = page.url.pathname === tab.href || page.url.pathname.startsWith(`${tab.href}/`)}
      <a
        href={tab.href}
        aria-current={active ? "page" : undefined}
        class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition {active ? 'border-ygg-primary bg-ygg-primary-subtle text-ygg-primary' : 'border-ygg-border bg-ygg-surface text-ygg-text-muted hover:bg-ygg-surface-muted hover:text-ygg-text'}"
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
