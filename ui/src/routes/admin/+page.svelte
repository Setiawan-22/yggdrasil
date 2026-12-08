<script lang="ts">
  import { Card, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";

  const sections = [
    { href: "/admin/users", icon: "users", titleKey: "admin.nav.users", descKey: "admin.users.subtitle" },
    { href: "/admin/roles", icon: "shield", titleKey: "admin.nav.roles", descKey: "admin.roles.subtitle" },
    { href: "/admin/workflows", icon: "git-branch", titleKey: "admin.nav.workflows", descKey: "admin.workflows.subtitle" },
    { href: "/admin/settings", icon: "settings", titleKey: "admin.nav.settings", descKey: "admin.settings.subtitle" },
    { href: "/admin/audit", icon: "file-text", titleKey: "admin.nav.audit", descKey: "admin.audit.subtitle" },
    { href: "/admin/jobs", icon: "activity", titleKey: "admin.nav.jobs", descKey: "admin.jobs.subtitle" },
  ] as const;
</script>

<div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
  {#each sections as sec (sec.href)}
    <a href={sec.href} class="block">
      <Card class="h-full transition-colors hover:border-ygg-primary/40 hover:bg-ygg-surface-muted/40">
        <div class="flex items-start gap-3">
          <div class="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg bg-ygg-primary-subtle text-ygg-primary">
            <Icon name={sec.icon} size={18} />
          </div>
          <div class="min-w-0">
            <h2 class="text-sm font-semibold text-ygg-text">
              {translate(sec.titleKey, {}, undefined, authStore.locale)}
            </h2>
            <p class="mt-1 text-xs text-ygg-text-muted">
              {translate(sec.descKey, {}, undefined, authStore.locale)}
            </p>
          </div>
        </div>
      </Card>
    </a>
  {/each}
</div>
