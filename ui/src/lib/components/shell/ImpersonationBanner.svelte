<script lang="ts">
  import { Button, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let exiting = $state(false);
  let nowSeconds = $state(Math.floor(Date.now() / 1000));

  $effect(() => {
    if (!authStore.isImpersonating) {
      return;
    }
    nowSeconds = Math.floor(Date.now() / 1000);
    const id = setInterval(() => {
      nowSeconds = Math.floor(Date.now() / 1000);
    }, 1000);
    return () => clearInterval(id);
  });

  const remainingFormatted = $derived.by(() => {
    const exp = authStore.principal?.impersonationExpiresAt;
    if (!exp) return "--:--";
    const diff = Math.max(0, Number(exp.seconds) - nowSeconds);
    const mins = Math.floor(diff / 60);
    const secs = diff % 60;
    return `${String(mins).padStart(2, "0")}:${String(secs).padStart(2, "0")}`;
  });

  async function handleExit() {
    exiting = true;
    try {
      await authStore.stopImpersonation();
      const key = `${authStore.principal?.activeTenantId || "default"}:${authStore.principal?.activeOrgUnitId || "default"}`;
      await shellStore.loadManifest(key, true);
      toastStore.success(
        translate("impersonation.stopped", {}, undefined, authStore.locale),
      );
    } catch (err) {
      handleRpcError(err);
    } finally {
      exiting = false;
    }
  }
</script>

{#if authStore.isImpersonating && authStore.principal}
  <div
    role="status"
    data-testid="impersonation-banner"
    class="ygg-no-print flex flex-wrap items-center justify-between gap-3 border-b border-ygg-warning/40 bg-ygg-warning-bg px-4 py-2 text-xs text-ygg-warning"
  >
    <div class="flex flex-wrap items-center gap-2.5">
      <Icon name="alert-triangle" size={15} class="shrink-0" />
      <span class="font-semibold">
        {translate(
          "impersonation.banner.title",
          {
            target:
              authStore.principal.displayName || authStore.principal.email || authStore.principal.userId,
          },
          undefined,
          authStore.locale,
        )}
      </span>
      {#if authStore.principal.impersonatedByEmail}
        <span class="opacity-90">
          · {translate(
            "impersonation.banner.by",
            { actor: authStore.principal.impersonatedByEmail },
            undefined,
            authStore.locale,
          )}
        </span>
      {/if}
      {#if authStore.principal.impersonationReason}
        <span class="hidden opacity-90 md:inline">
          · {translate(
            "impersonation.banner.reason",
            { reason: authStore.principal.impersonationReason },
            undefined,
            authStore.locale,
          )}
        </span>
      {/if}
    </div>

    <div class="flex items-center gap-3">
      <span class="inline-flex items-center gap-1 font-mono font-semibold tabular-nums">
        <Icon name="clock" size={13} />
        <span>
          {translate(
            "impersonation.banner.remaining",
            { time: remainingFormatted },
            undefined,
            authStore.locale,
          )}
        </span>
      </span>
      <Button
        variant="secondary"
        size="sm"
        loading={exiting}
        onclick={handleExit}
        data-testid="exit-impersonation-button"
      >
        {translate("impersonation.banner.exit", {}, undefined, authStore.locale)}
      </Button>
    </div>
  </div>
{/if}
