<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NotificationItem } from "$gen/ygg/notify/v1/notify_pb";
  import { Badge, Button, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, notifyClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { realtimeStore } from "$lib/stores/realtime.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let open = $state(false);
  let loading = $state(false);
  let items = $state<NotificationItem[]>([]);
  let unreadCount = $state(0);

  async function refreshNotifications() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) {
      items = [];
      unreadCount = 0;
      return;
    }
    loading = true;
    try {
      const resp = await notifyClient.listNotifications({
        pageSize: 20,
      });
      items = resp.items ?? [];
      unreadCount = Number(resp.unreadCount ?? 0n);
    } catch {
      // Quietly degrade notification badge when offline or switching workspaces.
    } finally {
      loading = false;
    }
  }

  async function handleMarkAsRead(item: NotificationItem) {
    if (item.readAt) return;
    try {
      const resp = await notifyClient.markAsRead({ notificationId: item.id });
      const updated = resp.item;
      if (updated) {
        items = items.map((entry) => (entry.id === updated.id ? updated : entry));
      }
      unreadCount = Math.max(0, unreadCount - 1);
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleMarkAllRead() {
    if (unreadCount <= 0) return;
    try {
      await notifyClient.markAllAsRead({});
      unreadCount = 0;
      await refreshNotifications();
    } catch (err) {
      handleRpcError(err);
    }
  }

  function formatTimestamp(ts?: { seconds: bigint }): string {
    if (!ts) return "";
    const date = new Date(Number(ts.seconds) * 1000);
    return date.toLocaleString(authStore.locale || "en-US", {
      hour: "2-digit",
      minute: "2-digit",
      month: "short",
      day: "numeric",
    });
  }

  $effect(() => {
    const auth = authStore.isAuthenticated;
    const tid = authStore.principal?.activeTenantId ?? "";
    if (!auth || !tid) {
      items = [];
      unreadCount = 0;
      return;
    }

    void refreshNotifications();

    const unsub = realtimeStore.subscribe("notification.created", (ev) => {
      unreadCount = unreadCount + 1;
      const nested =
        ev.data.payload && typeof ev.data.payload === "object" && !Array.isArray(ev.data.payload)
          ? (ev.data.payload as Record<string, unknown>)
          : ev.data;
      const title =
        typeof nested.title === "string" && nested.title
          ? nested.title
          : typeof ev.data.title === "string" && ev.data.title
            ? ev.data.title
            : translate("notify.new_toast", {}, undefined, authStore.locale);
      const body =
        typeof nested.body === "string"
          ? nested.body
          : typeof ev.data.body === "string"
            ? ev.data.body
            : undefined;
      toastStore.info(title, body);
      void refreshNotifications();
    });

    return () => {
      unsub();
    };
  });
</script>

<Popover.Root
  bind:open
  onOpenChange={(nextOpen) => {
    if (nextOpen) {
      void refreshNotifications();
    }
  }}
>
  <Popover.Trigger
    aria-label={translate("notify.title", {}, undefined, authStore.locale)}
    class="relative inline-flex h-[34px] w-[34px] cursor-pointer items-center justify-center rounded-md border border-transparent text-ygg-text transition hover:bg-ygg-surface-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
  >
    <Icon name="bell" size={16} />
    {#if unreadCount > 0}
      <span
        data-testid="notification-unread-badge"
        class="absolute -top-1 -right-1 inline-flex min-w-4 h-4 items-center justify-center rounded-full bg-ygg-danger px-1 text-[10px] font-bold text-ygg-danger-fg tabular-nums"
      >
        {unreadCount > 99 ? "99+" : unreadCount}
      </span>
    {/if}
  </Popover.Trigger>

  <Popover.Portal>
    <Popover.Content
      sideOffset={8}
      align="end"
      class="z-50 w-80 max-w-[calc(100vw-2rem)] rounded-lg border border-ygg-border bg-ygg-surface p-2 text-ygg-text [box-shadow:var(--ygg-shadow-modal)]"
    >
      <div class="flex items-center justify-between gap-2 border-b border-ygg-border px-2 pb-2">
        <div class="flex items-center gap-2">
          <span class="text-xs font-semibold text-ygg-text">
            {translate("notify.title", {}, undefined, authStore.locale)}
          </span>
          {#if unreadCount > 0}
            <Badge variant="primary" size="sm">
              {translate(
                "notify.unread_badge",
                { count: unreadCount },
                undefined,
                authStore.locale,
              )}
            </Badge>
          {/if}
        </div>
        {#if unreadCount > 0}
          <Button variant="ghost" size="sm" onclick={handleMarkAllRead}>
            {translate("notify.mark_all_read", {}, undefined, authStore.locale)}
          </Button>
        {/if}
      </div>

      <div class="mt-2 max-h-80 overflow-y-auto">
        {#if loading && items.length === 0}
          <p class="px-3 py-6 text-center text-xs text-ygg-text-muted">...</p>
        {:else if items.length === 0}
          <p class="px-3 py-6 text-center text-xs text-ygg-text-muted">
            {translate("notify.empty", {}, undefined, authStore.locale)}
          </p>
        {:else}
          <ul class="flex flex-col gap-1">
            {#each items as item (item.id)}
              <li>
                <button
                  type="button"
                  onclick={() => void handleMarkAsRead(item)}
                  class="flex w-full cursor-pointer flex-col gap-1 rounded-md border px-2.5 py-2 text-left transition {item.readAt ? 'border-transparent bg-ygg-surface hover:bg-ygg-surface-muted' : 'border-ygg-primary/25 bg-ygg-primary-subtle/50 hover:bg-ygg-primary-subtle'}"
                >
                  <div class="flex items-start justify-between gap-2">
                    <span class="text-xs font-semibold text-ygg-text">{item.title}</span>
                    {#if !item.readAt}
                      <span class="mt-1 h-2 w-2 shrink-0 rounded-full bg-ygg-primary" aria-hidden="true"></span>
                    {/if}
                  </div>
                  <p class="line-clamp-2 text-[11px] text-ygg-text-muted">{item.body}</p>
                  <span class="text-[10px] text-ygg-text-muted tabular-nums">
                    {formatTimestamp(item.createdAt)}
                  </span>
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>
