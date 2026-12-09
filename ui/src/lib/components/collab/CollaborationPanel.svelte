<script lang="ts">
  import type { Timestamp } from "@bufbuild/protobuf/wkt";
  import type {
    EntityActivity,
    EntityAttachment,
    EntityComment,
  } from "$gen/ygg/collab/v1/collab_pb";
  import { collabClient, handleRpcError } from "$lib/rpc";
  import { realtimeStore } from "$lib/stores/realtime.svelte";
  import { translate } from "$lib/locale/i18n";
  import Badge from "$lib/components/ui/Badge.svelte";
  import Button from "$lib/components/ui/Button.svelte";
  import EmptyState from "$lib/components/ui/EmptyState.svelte";
  import FileDropzone from "$lib/components/ui/FileDropzone.svelte";
  import Icon from "$lib/components/ui/Icon.svelte";
  import Skeleton from "$lib/components/ui/Skeleton.svelte";

  type CollabTab = "comments" | "activity" | "attachments";

  interface Props {
    entityType: string;
    entityId: string;
    includeInternal?: boolean;
    readonly?: boolean;
    onUploadFile?: (file: File) => Promise<string | null>;
    class?: string;
  }

  let {
    entityType,
    entityId,
    includeInternal = true,
    readonly = false,
    onUploadFile,
    class: className = "",
  }: Props = $props();

  let activeTab = $state<CollabTab>("comments");
  let loading = $state(false);
  let submitting = $state(false);
  let uploading = $state(false);
  let errorMsg = $state("");

  let comments = $state<EntityComment[]>([]);
  let activities = $state<EntityActivity[]>([]);
  let attachments = $state<EntityAttachment[]>([]);

  let commentBody = $state("");
  let isInternal = $state(false);
  let replyToId = $state("");

  const topLevelComments = $derived(
    comments.filter((c) => !c.parentCommentId),
  );

  function repliesFor(parentId: string): EntityComment[] {
    return comments.filter((c) => c.parentCommentId === parentId);
  }

  function formatTs(ts?: Timestamp): string {
    if (!ts) return "";
    const ms = Number(ts.seconds) * 1000 + Math.floor(ts.nanos / 1_000_000);
    if (!Number.isFinite(ms) || ms <= 0) return "";
    return new Intl.DateTimeFormat(undefined, {
      dateStyle: "short",
      timeStyle: "short",
    }).format(new Date(ms));
  }

  function formatBytes(bytes: bigint): string {
    const n = Number(bytes);
    if (!Number.isFinite(n) || n <= 0) return "0 B";
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
    return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  }

  async function loadAll(): Promise<void> {
    if (!entityType || !entityId) return;
    loading = true;
    errorMsg = "";
    try {
      const [cRes, aRes, fRes] = await Promise.all([
        collabClient.listComments({
          entityType,
          entityId,
          includeInternal,
          limit: 50,
        }),
        collabClient.listActivities({
          entityType,
          entityId,
          limit: 50,
        }),
        collabClient.listAttachments({
          entityType,
          entityId,
        }),
      ]);
      comments = cRes.items;
      activities = aRes.items;
      attachments = fRes.items;
    } catch (err) {
      const norm = handleRpcError(err);
      errorMsg = norm.summary;
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    const et = entityType;
    const eid = entityId;
    if (!et || !eid) return;

    void loadAll();

    const unsub = realtimeStore.subscribe("*", (ev) => {
      if (!ev.type.startsWith("collab.") && ev.type !== "entity.changed") {
        return;
      }
      const evEntityId = typeof ev.data.entity_id === "string" ? ev.data.entity_id : "";
      if (!evEntityId || evEntityId === eid) {
        void loadAll();
      }
    });

    return () => {
      unsub();
    };
  });

  async function handlePostComment(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    const trimmed = commentBody.trim();
    if (!trimmed || submitting || readonly) return;
    submitting = true;
    errorMsg = "";
    try {
      await collabClient.addComment({
        entityType,
        entityId,
        parentCommentId: replyToId || undefined,
        body: trimmed,
        isInternal,
      });
      commentBody = "";
      replyToId = "";
      await loadAll();
    } catch (err) {
      const norm = handleRpcError(err);
      errorMsg = norm.summary;
    } finally {
      submitting = false;
    }
  }

  async function handleDeleteComment(id: string): Promise<void> {
    if (readonly) return;
    try {
      await collabClient.deleteComment({ id });
      await loadAll();
    } catch (err) {
      const norm = handleRpcError(err);
      errorMsg = norm.summary;
    }
  }

  async function handleFilesSelected(files: File[]): Promise<void> {
    if (readonly || !onUploadFile || files.length === 0) return;
    uploading = true;
    errorMsg = "";
    try {
      for (const file of files) {
        const fileId = await onUploadFile(file);
        if (fileId) {
          await collabClient.attachFile({
            entityType,
            entityId,
            fileId,
          });
        }
      }
      await loadAll();
    } catch (err) {
      const norm = handleRpcError(err);
      errorMsg = norm.summary;
    } finally {
      uploading = false;
    }
  }

  async function handleDetach(id: string): Promise<void> {
    if (readonly) return;
    try {
      await collabClient.detachFile({ id });
      await loadAll();
    } catch (err) {
      const norm = handleRpcError(err);
      errorMsg = norm.summary;
    }
  }
</script>

<section class="flex flex-col gap-3 rounded-lg border border-ygg-border bg-ygg-surface p-4 {className}">
  <header class="flex flex-wrap items-center justify-between gap-2 border-b border-ygg-border pb-3">
    <div class="flex items-center gap-2">
      <Icon name="activity" size={16} class="text-ygg-primary" />
      <h3 class="text-sm font-semibold text-ygg-text">{translate("collab.title")}</h3>
      {#if realtimeStore.status === "connected"}
        <Badge variant="success" label={translate("collab.live_connected")} />
      {/if}
    </div>

    <div class="flex items-center gap-1 rounded-md border border-ygg-border bg-ygg-surface-muted p-0.5">
      <button
        type="button"
        onclick={() => (activeTab = "comments")}
        class="rounded px-2.5 py-1 text-xs font-medium transition {activeTab === 'comments' ? 'bg-ygg-surface text-ygg-text shadow-ygg-sm' : 'text-ygg-text-muted hover:text-ygg-text'}"
      >
        {translate("collab.tab.comments")} ({comments.length})
      </button>
      <button
        type="button"
        onclick={() => (activeTab = "activity")}
        class="rounded px-2.5 py-1 text-xs font-medium transition {activeTab === 'activity' ? 'bg-ygg-surface text-ygg-text shadow-ygg-sm' : 'text-ygg-text-muted hover:text-ygg-text'}"
      >
        {translate("collab.tab.activity")} ({activities.length})
      </button>
      <button
        type="button"
        onclick={() => (activeTab = "attachments")}
        class="rounded px-2.5 py-1 text-xs font-medium transition {activeTab === 'attachments' ? 'bg-ygg-surface text-ygg-text shadow-ygg-sm' : 'text-ygg-text-muted hover:text-ygg-text'}"
      >
        {translate("collab.tab.attachments")} ({attachments.length})
      </button>
    </div>
  </header>

  {#if errorMsg}
    <div
      role="alert"
      class="rounded-md border border-ygg-danger/30 bg-ygg-danger-bg px-3 py-2 text-xs font-medium text-ygg-danger"
    >
      {errorMsg}
    </div>
  {/if}

  {#if loading && comments.length === 0 && activities.length === 0 && attachments.length === 0}
    <div class="flex flex-col gap-2">
      <Skeleton class="h-14 w-full rounded-md" />
      <Skeleton class="h-14 w-full rounded-md" />
    </div>
  {:else if activeTab === "comments"}
    {#if !readonly}
      <form onsubmit={handlePostComment} class="flex flex-col gap-2 rounded-md border border-ygg-border bg-ygg-surface-muted p-3">
        {#if replyToId}
          <div class="flex items-center justify-between text-xs text-ygg-text-muted">
            <span>{translate("collab.comment.reply")}</span>
            <button
              type="button"
              onclick={() => (replyToId = "")}
              class="text-ygg-danger hover:underline"
            >
              {translate("ui.action.cancel")}
            </button>
          </div>
        {/if}
        <textarea
          rows="3"
          bind:value={commentBody}
          placeholder={translate("collab.comment.placeholder")}
          class="w-full rounded-md border border-ygg-border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none"
        ></textarea>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <label class="inline-flex items-center gap-2 text-xs text-ygg-text-muted">
            <input type="checkbox" bind:checked={isInternal} class="accent-ygg-primary" />
            <span>{translate("collab.comment.internal")}</span>
          </label>
          <Button type="submit" size="sm" loading={submitting} disabled={!commentBody.trim()}>
            {translate("collab.comment.post")}
          </Button>
        </div>
      </form>
    {/if}

    {#if topLevelComments.length === 0}
      <EmptyState title={translate("collab.comment.empty")} />
    {:else}
      <ul class="flex flex-col gap-2.5">
        {#each topLevelComments as c (c.id)}
          {@const replies = repliesFor(c.id)}
          <li class="rounded-md border border-ygg-border bg-ygg-surface p-3">
            <div class="flex items-start justify-between gap-2">
              <div class="flex items-center gap-2 text-xs text-ygg-text-muted">
                <span class="font-medium text-ygg-text">{c.authorMembershipId.slice(0, 8)}</span>
                <span>{formatTs(c.createdAt)}</span>
                {#if c.isInternal}
                  <Badge variant="warning" label={translate("collab.comment.internal")} />
                {/if}
              </div>
              {#if !readonly}
                <div class="flex items-center gap-2">
                  <button
                    type="button"
                    onclick={() => (replyToId = c.id)}
                    class="text-xs text-ygg-primary hover:underline"
                  >
                    {translate("collab.comment.reply")}
                  </button>
                  <button
                    type="button"
                    onclick={() => handleDeleteComment(c.id)}
                    class="text-xs text-ygg-danger hover:underline"
                  >
                    {translate("collab.comment.delete")}
                  </button>
                </div>
              {/if}
            </div>
            <p class="mt-1.5 whitespace-pre-wrap text-sm text-ygg-text">{c.body}</p>

            {#if replies.length > 0}
              <ul class="mt-2.5 flex flex-col gap-2 border-l-2 border-ygg-border pl-3">
                {#each replies as r (r.id)}
                  <li class="rounded bg-ygg-surface-muted p-2">
                    <div class="flex items-center justify-between gap-2 text-xs text-ygg-text-muted">
                      <span>{r.authorMembershipId.slice(0, 8)} · {formatTs(r.createdAt)}</span>
                      {#if !readonly}
                        <button
                          type="button"
                          onclick={() => handleDeleteComment(r.id)}
                          class="text-xs text-ygg-danger hover:underline"
                        >
                          {translate("collab.comment.delete")}
                        </button>
                      {/if}
                    </div>
                    <p class="mt-1 whitespace-pre-wrap text-xs text-ygg-text">{r.body}</p>
                  </li>
                {/each}
              </ul>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  {:else if activeTab === "activity"}
    {#if activities.length === 0}
      <EmptyState title={translate("collab.activity.empty")} />
    {:else}
      <ul class="flex flex-col gap-2">
        {#each activities as act (act.id)}
          <li class="flex items-start justify-between gap-3 rounded-md border border-ygg-border bg-ygg-surface-muted px-3 py-2 text-xs">
            <div class="flex items-center gap-2">
              <Badge variant="primary" label={act.activityType} />
              <span class="text-ygg-text">{act.summary}</span>
            </div>
            <span class="shrink-0 text-ygg-text-muted tabular-nums">{formatTs(act.createdAt)}</span>
          </li>
        {/each}
      </ul>
    {/if}
  {:else if activeTab === "attachments"}
    {#if !readonly && onUploadFile}
      <FileDropzone
        multiple={true}
        disabled={uploading}
        label={translate("collab.attachments.upload")}
        onFiles={handleFilesSelected}
      />
    {/if}

    {#if attachments.length === 0}
      <EmptyState title={translate("collab.attachments.empty")} />
    {:else}
      <ul class="flex flex-col gap-2">
        {#each attachments as att (att.id)}
          <li class="flex items-center justify-between gap-3 rounded-md border border-ygg-border bg-ygg-surface px-3 py-2 text-xs">
            <div class="flex min-w-0 items-center gap-2">
              <Icon name="file-text" size={16} class="text-ygg-primary" />
              <div class="min-w-0">
                <p class="truncate font-medium text-ygg-text">{att.filename}</p>
                <p class="text-[11px] text-ygg-text-muted">
                  {att.mimeType} · {formatBytes(att.sizeBytes)} · {formatTs(att.createdAt)}
                </p>
              </div>
              {#if att.scanStatus === "quarantined"}
                <Badge variant="danger" label={translate("collab.attachments.quarantined")} />
              {/if}
            </div>
            {#if !readonly}
              <Button size="sm" variant="ghost" onclick={() => handleDetach(att.id)}>
                {translate("collab.attachments.detach")}
              </Button>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  {/if}
</section>
