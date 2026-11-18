<script lang="ts">
  import type { JsonObject } from "@bufbuild/protobuf";
  import { Button } from "bits-ui";
  import type { FormSchema } from "./gen/ygg/ui/v1/schema_pb";
  import DynamicForm from "./lib/components/DynamicForm.svelte";
  import {
    buildCreateTicketRequest,
    parseConnectError,
    serializeTicket,
    ticketClient,
    type NormalizedRpcError,
  } from "./lib/rpc";

  let schema = $state<FormSchema | null>(null);
  let loadError = $state<string | null>(null);
  let submitting = $state(false);
  let rpcError = $state<NormalizedRpcError | null>(null);
  let createdResult = $state<{ ticket: unknown; traceId: string } | null>(null);
  let darkMode = $state(false);

  $effect(() => {
    document.documentElement.dataset.theme = darkMode ? "dark" : "light";
  });

  $effect(() => {
    let cancelled = false;
    loadError = null;

    ticketClient
      .getTicketSchema({})
      .then((res) => {
        if (!cancelled) {
          schema = res.schema ?? null;
        }
      })
      .catch((err) => {
        if (!cancelled) {
          loadError = parseConnectError(err).summary || "Failed to load schema";
        }
      });

    return () => {
      cancelled = true;
    };
  });

  async function handleCreateTicket(payload: JsonObject) {
    submitting = true;
    rpcError = null;
    createdResult = null;

    try {
      const req = buildCreateTicketRequest(payload);
      const res = await ticketClient.createTicket(req);
      createdResult = {
        ticket: res.ticket ? serializeTicket(res.ticket) : null,
        traceId: res.traceId,
      };
    } catch (err) {
      rpcError = parseConnectError(err);
    } finally {
      submitting = false;
    }
  }
</script>

<main class="mx-auto flex min-h-screen max-w-2xl flex-col gap-6 px-4 py-8">
  <header class="flex items-start justify-between gap-4 border-b border-border pb-4">
    <div>
      <h1 class="text-xl font-bold text-fg">Yggdrasil Spike 4 — Protobuf UI</h1>
      <p class="mt-1 text-sm text-fg-muted">
        Descriptor-driven Svelte 5 DynamicForm over ConnectRPC v2 + protovalidate
      </p>
    </div>

    <Button.Root
      type="button"
      data-testid="theme-toggle"
      onclick={() => {
        darkMode = !darkMode;
      }}
      class="cursor-pointer rounded-md border border-border bg-surface px-3 py-1.5 text-xs font-medium text-fg hover:bg-surface-muted"
    >
      {darkMode ? "Light Theme" : "Dark Theme"}
    </Button.Root>
  </header>

  {#if loadError}
    <div role="alert" class="rounded-md border border-danger bg-danger-bg p-4 text-sm text-danger">
      {loadError}
    </div>
  {:else if !schema}
    <div class="rounded-md border border-border bg-surface p-6 text-sm text-fg-muted">
      Loading form schema from ConnectRPC...
    </div>
  {:else}
    {#if rpcError}
      <div
        role="alert"
        data-testid="rpc-error-banner"
        class="rounded-md border border-danger bg-danger-bg p-4 text-sm text-danger"
      >
        <div class="font-semibold">{rpcError.code}: {rpcError.summary}</div>
        <div class="mt-1 text-xs">
          i18n: <code>{rpcError.i18nKey}</code>
          {#if rpcError.traceId}
            · trace_id: <code data-testid="error-trace-id">{rpcError.traceId}</code>
          {/if}
        </div>
      </div>
    {/if}

    {#if createdResult}
      <section
        data-testid="create-success"
        class="rounded-md border border-success bg-success-bg p-4 text-sm text-success"
      >
        <div class="font-semibold">Ticket Created (trace_id: {createdResult.traceId})</div>
        <pre class="mt-2 overflow-x-auto text-xs text-fg">{JSON.stringify(createdResult.ticket, null, 2)}</pre>
      </section>
    {/if}

    <DynamicForm
      {schema}
      fieldErrors={rpcError?.fieldErrors ?? {}}
      {submitting}
      onsubmit={handleCreateTicket}
    />
  {/if}
</main>
