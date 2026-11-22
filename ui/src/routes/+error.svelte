<script lang="ts">
  import { page } from "$app/state";
  import { Button, Card, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { authStore } from "$lib/stores/auth.svelte";

  const activeLocale = $derived(authStore.locale);
</script>

<div class="flex min-h-[60vh] items-center justify-center p-6">
  <Card class="w-full max-w-md text-center" padding="lg">
    <div class="mx-auto mb-4 flex h-12 w-12 items-center justify-center rounded-full bg-ygg-danger-bg text-ygg-danger">
      <Icon name="alert-circle" size={24} />
    </div>
    <p class="font-mono text-xs font-semibold text-ygg-text-muted tabular-nums">
      HTTP {page.status}
    </p>
    <h1 class="mt-1 text-xl font-semibold text-ygg-text">
      {translate("err.system.internal", {}, undefined, activeLocale)}
    </h1>
    <p class="mt-2 text-sm text-ygg-text-muted">
      {page.error?.message || translate("err.resource.not_found", {}, undefined, activeLocale)}
    </p>

    <div class="mt-6 flex items-center justify-center gap-3">
      <Button variant="secondary" href="/">
        {translate("ui.action.back_home", {}, undefined, activeLocale)}
      </Button>
      <Button variant="primary" onclick={() => window.location.reload()}>
        <Icon name="refresh" size={14} />
        <span>{translate("ui.action.reload", {}, undefined, activeLocale)}</span>
      </Button>
    </div>
  </Card>
</div>
