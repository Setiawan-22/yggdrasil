<script lang="ts">
  import type { NavItem } from "$gen/ygg/shell/v1/shell_pb";
  import { Badge, Card, EmptyState, Icon, Skeleton } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";

  const activeLocale = $derived(authStore.locale);

  function resolveHref(item: NavItem): string {
    if (item.route && item.route.startsWith("/")) return item.route;
    return `/view/${(item.id || item.schemaName || "view").replace(/^\/+/, "")}`;
  }
</script>

<div class="flex flex-col gap-6">
  <header class="flex flex-wrap items-center justify-between gap-4">
    <div>
      <p class="text-xs font-medium tracking-wider text-ygg-text-muted uppercase">
        {shellStore.manifest?.activeTenant?.tenantName || "Yggdrasil Engine"}
      </p>
      <h1 class="mt-1 text-2xl font-bold tracking-tight text-ygg-text">
        {shellStore.manifest?.appName || "Workspace"}
      </h1>
    </div>
    {#if authStore.principal}
      <div class="flex flex-wrap items-center gap-2">
        {#each authStore.principal.roles as role (role)}
          <Badge variant="primary" size="md">{role}</Badge>
        {/each}
      </div>
    {/if}
  </header>

  {#if shellStore.loading && !shellStore.manifest}
    <Skeleton variant="table" rows={4} />
  {:else if (shellStore.manifest?.navigation.length ?? 0) === 0}
    <EmptyState
      icon="layout-dashboard"
      title={translate("ui.empty.default_title", {}, undefined, activeLocale)}
      description={translate("shell.powered_by", {}, undefined, activeLocale)}
    />
  {:else}
    <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
      {#each shellStore.manifest?.navigation ?? [] as item (item.id)}
        <a
          href={resolveHref(item)}
          class="group block rounded-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
        >
          <Card class="h-full transition group-hover:border-ygg-primary/50" padding="md">
            <div class="flex items-start justify-between gap-3">
              <div class="flex h-9 w-9 items-center justify-center rounded-md bg-ygg-primary-subtle text-ygg-primary">
                <Icon name={item.icon || "file-text"} size={18} />
              </div>
              {#if item.module}
                <Badge variant="muted" size="sm">{item.module}</Badge>
              {/if}
            </div>
            <h2 class="mt-3 text-base font-semibold text-ygg-text group-hover:text-ygg-primary">
              {translate(item.i18nKey, {}, item.label, activeLocale)}
            </h2>
            {#if item.schemaName}
              <p class="mt-1 truncate font-mono text-xs text-ygg-text-muted">{item.schemaName}</p>
            {/if}
          </Card>
        </a>
      {/each}
    </div>
  {/if}
</div>
