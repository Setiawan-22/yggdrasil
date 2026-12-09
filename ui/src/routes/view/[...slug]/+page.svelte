<script lang="ts">
  import type { Component } from "svelte";
  import { untrack } from "svelte";
  import { fromJson, toJson, type JsonObject } from "@bufbuild/protobuf";
  import { page } from "$app/state";
  import type { BranchSummary, TicketAttachment, TicketComment } from "$gen/helpdesk/v1/ticket_pb";
  import { FilterOperator, type PageInfo, type QueryRequest } from "$gen/ygg/query/v1/query_pb";
  import { RenderMode, type NavItem } from "$gen/ygg/shell/v1/shell_pb";
  import type {
    ApprovalTask,
    WorkflowDefinitionGraph,
    WorkflowInstance,
  } from "$gen/ygg/workflow/v1/workflow_pb";
  import {
    FormSchemaSchema,
    GridSchemaSchema,
    type FormSchema,
    type GridSchema,
  } from "$gen/ygg/ui/v1/schema_pb";
  import { DynamicDetail, DynamicForm, DynamicGrid } from "$lib/components/dynamic";
  import { buildQueryRequest, DEFAULT_PAGE_SIZE } from "$lib/components/dynamic/grid-utils";
  import WorkflowDiagram from "$lib/components/workflow/WorkflowDiagram.svelte";
  import {
    Badge,
    Button,
    Card,
    CollaborationPanel,
    Dialog,
    EmptyState,
    FileDropzone,
    Icon,
    Skeleton,
    YggBarcode,
  } from "$lib/components/ui";
  import { getCachedSchema, putCachedSchema } from "$lib/cache/offline-store";
  import { loadBuiltinComponent } from "$lib/component-registry";
  import type { FieldErrorInfo, SchemaBundle } from "$lib/contracts";
  import {
    buildCreateTicketRequest,
    buildUpdateTicketRequest,
    fileToUint8Array,
    ticketClient,
    ticketRecordToFormInitial,
    ticketStatusDetailVariant,
    ticketStatusLabel,
    ticketToRecord,
    timestampToIso,
  } from "$lib/helpdesk/client";
  import { translate } from "$lib/locale/i18n";
  import { bulkioClient, fetchSchemaBundle, handleRpcError, parseConnectError, workflowClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { realtimeStore } from "$lib/stores/realtime.svelte";
  import { shellStore } from "$lib/stores/shell.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  function findMatchingNavItem(items: NavItem[], pathname: string, slug: string): NavItem | null {
    const cleanSlug = slug.replace(/^\/+/, "");
    for (const item of items) {
      const route = item.route.replace(/\/+$/, "");
      if (
        (route && route === pathname.replace(/\/+$/, "")) ||
        item.id === cleanSlug ||
        item.schemaName === cleanSlug
      ) {
        return item;
      }
      if (item.children.length > 0) {
        const childMatch = findMatchingNavItem(item.children, pathname, slug);
        if (childMatch) return childMatch;
      }
    }
    return null;
  }

  function resetQueryCursor(req: QueryRequest): QueryRequest {
    return buildQueryRequest({
      filters: req.filters.map((f) => ({
        field: f.field,
        operator: f.operator,
        value: f.value,
        values: [...f.values],
      })),
      sorts: req.sorts.map((s) => ({
        field: s.field,
        direction: s.direction,
      })),
      cursor: "",
      pageSize: req.pageSize || DEFAULT_PAGE_SIZE,
      search: req.search,
    });
  }

  function formatBytes(size: bigint | number): string {
    const bytes = typeof size === "bigint" ? Number(size) : size;
    if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  }

  function formatDisplayDate(rawIso: string): string {
    if (!rawIso) return "—";
    const parsed = new Date(rawIso);
    if (Number.isNaN(parsed.getTime())) return rawIso;
    try {
      return new Intl.DateTimeFormat(activeLocale || "en-US", {
        dateStyle: "medium",
        timeStyle: "short",
      }).format(parsed);
    } catch {
      return rawIso;
    }
  }

  const slug = $derived(page.params.slug ?? "");
  const activeLocale = $derived(authStore.locale);
  const activeTenantId = $derived(authStore.principal?.activeTenantId ?? "");
  const activeOrgUnitId = $derived(authStore.principal?.activeOrgUnitId ?? "");
  const navItem = $derived(
    findMatchingNavItem(shellStore.manifest?.navigation ?? [], page.url.pathname, slug),
  );
  const navViewKey = $derived(
    navItem
      ? `${navItem.id}|${navItem.renderMode}|${navItem.componentKey}|${navItem.schemaName}`
      : "",
  );

  let loadingView = $state(false);
  let loadedBuiltin = $state<Component<any> | null>(null);
  let fallbackBanner = $state("");
  let schemaBundle = $state<SchemaBundle | null>(null);
  let staleCacheBanner = $state(false);

  let viewMode = $state<"grid" | "form" | "detail">("grid");
  let rows = $state<Record<string, unknown>[]>([]);
  let selectedRecord = $state<Record<string, unknown> | null>(null);
  let editingRecord = $state<Record<string, unknown> | null>(null);

  let lastQuery = $state<QueryRequest>(buildQueryRequest({ pageSize: DEFAULT_PAGE_SIZE }));
  let pageInfo = $state<PageInfo | undefined>(undefined);
  let gridLoading = $state(false);
  let formFieldErrors = $state<Record<string, FieldErrorInfo[]>>({});
  let formSubmitting = $state(false);

  let selectedTicketComments = $state<TicketComment[]>([]);
  let selectedTicketAttachments = $state<TicketAttachment[]>([]);
  let detailLoading = $state(false);
  let commentBody = $state("");
  let commentSubmitting = $state(false);
  let attachmentUploading = $state(false);
  let printRecord = $state<Record<string, unknown> | null>(null);

  let ticketFetchSeq = 0;
  let detailFetchSeq = 0;
  let branchCatalog = $state<BranchSummary[]>([]);
  let branchCatalogTenantId = "";

  let workflowGraph = $state<WorkflowDefinitionGraph | null>(null);
  let workflowInstance = $state<WorkflowInstance | null>(null);
  let workflowTasks = $state<ApprovalTask[]>([]);
  let workflowLoading = $state(false);
  let approvalComment = $state("");
  let approvalSubmitting = $state(false);
  let transitionSubmitting = $state(false);
  let exportingBulk = $state(false);

  const isHelpdeskTicket = $derived(schemaBundle?.name === "helpdesk.v1.Ticket");
  const canCreateTicket = $derived(
    !isHelpdeskTicket || shellStore.hasPermission("helpdesk.ticket.create"),
  );
  const canCommentTicket = $derived(
    !isHelpdeskTicket || shellStore.hasPermission("helpdesk.ticket.comment"),
  );
  const canAttachTicket = $derived(
    !isHelpdeskTicket || shellStore.hasPermission("helpdesk.ticket.attach"),
  );
  const currentTicketState = $derived(
    workflowInstance?.currentState || String(selectedRecord?.status ?? "open"),
  );
  const activePendingTask = $derived.by((): ApprovalTask | null => {
    const pending = [...workflowTasks]
      .filter((t) => t.decision === "pending")
      .sort((a, b) => a.stepOrder - b.stepOrder);
    return pending[0] ?? null;
  });
  const canDecideActiveTask = $derived.by((): boolean => {
    if (!activePendingTask || !authStore.principal) return false;
    if (
      activePendingTask.assigneeMembershipId &&
      activePendingTask.assigneeMembershipId === authStore.principal.membershipId
    ) {
      return true;
    }
    const roles = authStore.principal.roles ?? [];
    return roles.includes("super_admin") || roles.includes(activePendingTask.requiredRole);
  });
  const availableTransitions = $derived.by(() => {
    if (!workflowGraph || !currentTicketState) return [];
    return workflowGraph.transitions.filter((t) => t.fromState === currentTicketState);
  });

  const formInitialValues = $derived.by((): Record<string, unknown> => {
    if (!isHelpdeskTicket) {
      return editingRecord ?? {};
    }
    if (editingRecord) {
      return ticketRecordToFormInitial(editingRecord);
    }
    return {
      status: "TICKET_STATUS_OPEN",
      priority: 3,
      estimated_cost: "0.00",
      currency_code: "IDR",
    };
  });

  async function loadSchemaForName(schemaName: string, signal: { cancelled: boolean }) {
    const cached = await getCachedSchema(schemaName);
    if (signal.cancelled) return;

    try {
      const res = await fetchSchemaBundle(schemaName, authStore.accessToken, cached?.etag);
      if (signal.cancelled) return;

      if (res.notModified && cached) {
        schemaBundle = {
          name: cached.name,
          etag: cached.etag,
          form: fromJson(FormSchemaSchema, cached.formJson, { ignoreUnknownFields: true }) as FormSchema,
          grid: fromJson(GridSchemaSchema, cached.gridJson, { ignoreUnknownFields: true }) as GridSchema,
        };
        staleCacheBanner = false;
        return;
      }

      if (!res.notModified) {
        schemaBundle = res.bundle;
        staleCacheBanner = false;
        await putCachedSchema({
          name: res.bundle.name,
          etag: res.bundle.etag,
          formJson: toJson(FormSchemaSchema, res.bundle.form) as JsonObject,
          gridJson: toJson(GridSchemaSchema, res.bundle.grid) as JsonObject,
          updatedAt: new Date().toISOString(),
        });
      }
    } catch (err) {
      if (signal.cancelled) return;
      if (cached) {
        schemaBundle = {
          name: cached.name,
          etag: cached.etag,
          form: fromJson(FormSchemaSchema, cached.formJson, { ignoreUnknownFields: true }) as FormSchema,
          grid: fromJson(GridSchemaSchema, cached.gridJson, { ignoreUnknownFields: true }) as GridSchema,
        };
        staleCacheBanner = true;
      } else {
        handleRpcError(err);
      }
    }
  }

  async function fetchHelpdeskTickets(req: QueryRequest) {
    const seq = ++ticketFetchSeq;
    gridLoading = true;
    try {
      let queryToSend = req;
      if (activeOrgUnitId && activeTenantId) {
        if (branchCatalogTenantId !== activeTenantId || branchCatalog.length === 0) {
          try {
            const brResp = await ticketClient.listBranches({});
            if (seq !== ticketFetchSeq) return;
            branchCatalog = brResp.branches;
            branchCatalogTenantId = activeTenantId;
          } catch {
            // Fall back to base query if branch metadata fails to load.
          }
        }
        const activeBranch = branchCatalog.find((b) => b.id === activeOrgUnitId);
        const alreadyFilteredByBranch = req.filters.some((f) => f.field === "org_unit_id");
        if (activeBranch && activeBranch.kind !== "company" && !alreadyFilteredByBranch) {
          queryToSend = buildQueryRequest({
            filters: [
              ...req.filters.map((f) => ({
                field: f.field,
                operator: f.operator,
                value: f.value,
                values: [...f.values],
              })),
              { field: "org_unit_id", operator: FilterOperator.EQ, value: activeOrgUnitId },
            ],
            sorts: req.sorts.map((s) => ({
              field: s.field,
              direction: s.direction,
            })),
            cursor: req.cursor,
            pageSize: req.pageSize || DEFAULT_PAGE_SIZE,
            search: req.search,
          });
        }
      }
      const resp = await ticketClient.listTickets({ query: queryToSend });
      if (seq !== ticketFetchSeq) return;
      rows = resp.tickets.map(ticketToRecord);
      pageInfo = resp.pageInfo;
    } catch (err) {
      if (seq !== ticketFetchSeq) return;
      handleRpcError(err, {
        onRetry: () => {
          void fetchHelpdeskTickets(req);
        },
      });
    } finally {
      if (seq === ticketFetchSeq) {
        gridLoading = false;
      }
    }
  }

  async function loadWorkflowDetail(ticketId: string, seq: number) {
    workflowLoading = true;
    try {
      const [graphRes, progRes] = await Promise.all([
        workflowClient.getDefinitionGraph({ workflowKey: "helpdesk.ticket" }),
        workflowClient
          .getInstanceProgress({ entityType: "helpdesk.ticket", entityId: ticketId })
          .catch((err) => {
            const norm = parseConnectError(err);
            if (norm.code === "NOT_FOUND") {
              return null;
            }
            throw err;
          }),
      ]);
      if (seq !== detailFetchSeq) return;
      workflowGraph = progRes?.graph ?? graphRes.graph ?? null;
      workflowInstance = progRes?.instance ?? null;
      workflowTasks = progRes?.tasks ?? [];
    } catch {
      if (seq !== detailFetchSeq) return;
      workflowInstance = null;
      workflowTasks = [];
    } finally {
      if (seq === detailFetchSeq) {
        workflowLoading = false;
      }
    }
  }

  async function loadTicketDetail(ticketId: string) {
    const seq = ++detailFetchSeq;
    detailLoading = true;
    try {
      const resp = await ticketClient.getTicket({ id: ticketId });
      if (seq !== detailFetchSeq) return;
      if (resp.ticket) {
        selectedRecord = ticketToRecord(resp.ticket);
      }
      selectedTicketComments = resp.comments;
      selectedTicketAttachments = resp.attachments;
      await loadWorkflowDetail(ticketId, seq);
    } catch (err) {
      if (seq !== detailFetchSeq) return;
      handleRpcError(err, {
        onRetry: () => {
          void loadTicketDetail(ticketId);
        },
      });
    } finally {
      if (seq === detailFetchSeq) {
        detailLoading = false;
      }
    }
  }

  $effect(() => {
    const viewKey = navViewKey;
    const item = untrack(() => navItem);
    if (!viewKey || !item) {
      loadedBuiltin = null;
      fallbackBanner = "";
      schemaBundle = null;
      rows = [];
      pageInfo = undefined;
      return;
    }

    const signal = { cancelled: false };
    loadedBuiltin = null;
    fallbackBanner = "";
    schemaBundle = null;
    staleCacheBanner = false;
    viewMode = "grid";
    rows = [];
    pageInfo = undefined;
    selectedRecord = null;
    editingRecord = null;
    formFieldErrors = {};
    selectedTicketComments = [];
    selectedTicketAttachments = [];
    workflowGraph = null;
    workflowInstance = null;
    workflowTasks = [];
    approvalComment = "";
    commentBody = "";
    printRecord = null;
    lastQuery = buildQueryRequest({ pageSize: DEFAULT_PAGE_SIZE });

    untrack(async () => {
      loadingView = true;
      try {
        if (item.renderMode === RenderMode.BUILTIN) {
          const comp = await loadBuiltinComponent(item.componentKey);
          if (signal.cancelled) return;
          if (comp) {
            loadedBuiltin = comp;
            return;
          }
          fallbackBanner = translate(
            "ui.view.builtin_fallback",
            { key: item.componentKey || item.id },
            undefined,
            activeLocale,
          );
        }

        if (item.schemaName) {
          await loadSchemaForName(item.schemaName, signal);
        }
      } finally {
        if (!signal.cancelled) {
          loadingView = false;
        }
      }
    });

    return () => {
      signal.cancelled = true;
    };
  });

  $effect(() => {
    const isTickets = isHelpdeskTicket;
    const tenantId = activeTenantId;
    const orgUnitId = activeOrgUnitId;
    if (!isTickets || !tenantId) {
      return;
    }
    void orgUnitId;

    untrack(() => {
      const nextReq = resetQueryCursor(lastQuery);
      lastQuery = nextReq;
      viewMode = "grid";
      selectedRecord = null;
      editingRecord = null;
      formFieldErrors = {};
      selectedTicketComments = [];
      selectedTicketAttachments = [];
      workflowGraph = null;
      workflowInstance = null;
      workflowTasks = [];
      approvalComment = "";
      printRecord = null;
      void fetchHelpdeskTickets(nextReq);
    });
  });

  async function handleQueryChange(req: QueryRequest) {
    lastQuery = req;
    await fetchHelpdeskTickets(req);
  }

  function handleStartCreate() {
    editingRecord = null;
    formFieldErrors = {};
    viewMode = "form";
  }

  function handleStartEdit(row: Record<string, unknown>) {
    editingRecord = row;
    formFieldErrors = {};
    viewMode = "form";
  }

  async function handleOpenDetail(row: Record<string, unknown>) {
    selectedRecord = row;
    selectedTicketComments = [];
    selectedTicketAttachments = [];
    workflowGraph = null;
    workflowInstance = null;
    workflowTasks = [];
    approvalComment = "";
    commentBody = "";
    viewMode = "detail";
    if (!isHelpdeskTicket) {
      return;
    }
    const id = String(row.id ?? "");
    if (!id) {
      return;
    }
    await loadTicketDetail(id);
  }

  function handlePrintRow(row: Record<string, unknown>) {
    printRecord = row;
  }

  async function handleDeleteRow(row: Record<string, unknown>) {
    if (!isHelpdeskTicket) return;
    const id = String(row.id ?? "");
    if (!id) return;
    try {
      await ticketClient.deleteTicket({ id });
      toastStore.success(
        "Ticket deleted",
        String(row.ticketNo ?? row.ticket_no ?? id),
      );
      if (selectedRecord && String(selectedRecord.id ?? "") === id) {
        selectedRecord = null;
        selectedTicketComments = [];
        selectedTicketAttachments = [];
        viewMode = "grid";
      }
      const nextReq = resetQueryCursor(lastQuery);
      lastQuery = nextReq;
      await fetchHelpdeskTickets(nextReq);
    } catch (err) {
      handleRpcError(err);
    }
  }

  async function handleFormSubmit(payload: JsonObject) {
    if (!isHelpdeskTicket) {
      if (editingRecord) {
        const idx = rows.indexOf(editingRecord);
        if (idx >= 0) {
          rows = rows.map((r, i) => (i === idx ? { ...r, ...payload } : r));
        }
        editingRecord = null;
      } else {
        rows = [{ id: crypto.randomUUID?.() ?? String(rows.length + 1), ...payload }, ...rows];
      }
      viewMode = "grid";
      return;
    }

    formSubmitting = true;
    formFieldErrors = {};
    try {
      if (editingRecord) {
        const id = String(editingRecord.id ?? "");
        const version = (editingRecord.version ?? 1) as number | bigint | string;
        const req = buildUpdateTicketRequest(id, version, payload);
        const res = await ticketClient.updateTicket(req);
        toastStore.success(
          "Ticket updated",
          res.ticket ? `${res.ticket.ticketNo} saved.` : undefined,
        );
        if (selectedRecord && String(selectedRecord.id ?? "") === id && res.ticket) {
          selectedRecord = ticketToRecord(res.ticket);
        }
        editingRecord = null;
        await fetchHelpdeskTickets(lastQuery);
      } else {
        const req = buildCreateTicketRequest(payload, activeOrgUnitId || undefined);
        const res = await ticketClient.createTicket(req);
        toastStore.success(
          "Ticket created",
          res.ticket ? `${res.ticket.ticketNo} created.` : undefined,
        );
        const nextReq = resetQueryCursor(lastQuery);
        lastQuery = nextReq;
        await fetchHelpdeskTickets(nextReq);
      }
      viewMode = "grid";
    } catch (err) {
      const norm = parseConnectError(err);
      const hasFieldErrors = Object.keys(norm.fieldErrors).length > 0;
      if (hasFieldErrors) {
        formFieldErrors = norm.fieldErrors;
      }
      if (norm.code !== "VALIDATION_FAILED" || !hasFieldErrors) {
        handleRpcError(err, {
          onRetry: () => {
            void handleFormSubmit(payload);
          },
        });
      } else if (schemaBundle) {
        const visibleKeys = new Set<string>();
        for (const f of schemaBundle.form.fields) {
          if (!f.hidden) {
            visibleKeys.add(f.name);
            if (f.jsonName) visibleKeys.add(f.jsonName);
          }
        }
        const hasUnmatched = Object.keys(norm.fieldErrors).some((k) => !visibleKeys.has(k));
        if (hasUnmatched) {
          toastStore.danger(norm.summary, undefined, norm.traceId);
        }
      }
    } finally {
      formSubmitting = false;
    }
  }

  async function handleAddComment(event: SubmitEvent) {
    event.preventDefault();
    if (!isHelpdeskTicket || !selectedRecord || commentSubmitting) return;
    const ticketId = String(selectedRecord.id ?? "");
    const body = commentBody.trim();
    if (!ticketId || !body) return;

    commentSubmitting = true;
    try {
      await ticketClient.addComment({ ticketId, body });
      commentBody = "";
      toastStore.success("Comment added");
      await loadTicketDetail(ticketId);
    } catch (err) {
      handleRpcError(err);
    } finally {
      commentSubmitting = false;
    }
  }

  async function handleUploadAttachments(files: File[]) {
    if (!isHelpdeskTicket || !selectedRecord || files.length === 0 || attachmentUploading) return;
    const ticketId = String(selectedRecord.id ?? "");
    if (!ticketId) return;

    attachmentUploading = true;
    try {
      for (const file of files) {
        const content = await fileToUint8Array(file);
        await ticketClient.uploadAttachment({
          ticketId,
          filename: file.name,
          mimeType: file.type || "application/octet-stream",
          content,
        });
      }
      toastStore.success(
        files.length === 1 ? "Attachment uploaded" : `${files.length} attachments uploaded`,
      );
      await loadTicketDetail(ticketId);
      await fetchHelpdeskTickets(lastQuery);
    } catch (err) {
      handleRpcError(err);
    } finally {
      attachmentUploading = false;
    }
  }

  async function handleDecideApproval(approve: boolean) {
    if (!isHelpdeskTicket || !selectedRecord || !activePendingTask || approvalSubmitting) return;
    const ticketId = String(selectedRecord.id ?? "");
    if (!ticketId) return;

    approvalSubmitting = true;
    try {
      await workflowClient.decideApproval({
        taskId: activePendingTask.id,
        approve,
        comment: approvalComment.trim(),
        expectedVersion: activePendingTask.version,
      });
      approvalComment = "";
      toastStore.success(
        approve ? "Persetujuan berhasil dikirim" : "Tiket ditolak dan dikembalikan ke Open",
      );
      await loadTicketDetail(ticketId);
      await fetchHelpdeskTickets(lastQuery);
    } catch (err) {
      handleRpcError(err);
    } finally {
      approvalSubmitting = false;
    }
  }

  async function handleTransition(transitionKey: string) {
    if (!isHelpdeskTicket || !selectedRecord || transitionSubmitting) return;
    const ticketId = String(selectedRecord.id ?? "");
    if (!ticketId) return;

    transitionSubmitting = true;
    try {
      const priorityNum = Number(selectedRecord.priority ?? 3);
      const priorityLabels: Record<number, string> = {
        1: "URGENT",
        2: "HIGH",
        3: "MEDIUM",
        4: "LOW",
      };
      const payloadJson = JSON.stringify({
        priority: priorityLabels[priorityNum] ?? "MEDIUM",
        priority_num: priorityNum,
        estimated_cost: String(selectedRecord.estimated_cost ?? selectedRecord.estimatedCost ?? "0.00"),
        title: String(selectedRecord.title ?? ""),
        ticket_no: String(selectedRecord.ticket_no ?? selectedRecord.ticketNo ?? ""),
      });

      await workflowClient.transitionEntity({
        workflowKey: "helpdesk.ticket",
        entityType: "helpdesk.ticket",
        entityId: ticketId,
        orgUnitId: String(selectedRecord.org_unit_id ?? selectedRecord.orgUnitId ?? ""),
        transitionKey,
        payloadJson,
        expectedVersion: workflowInstance?.version ?? 0n,
      });
      toastStore.success("Status workflow diperbarui");
      await loadTicketDetail(ticketId);
      await fetchHelpdeskTickets(lastQuery);
    } catch (err) {
      handleRpcError(err);
    } finally {
      transitionSubmitting = false;
    }
  }

  $effect(() => {
    if (!isHelpdeskTicket || viewMode !== "detail" || !selectedRecord?.id) {
      return;
    }
    const openTicketId = String(selectedRecord.id);
    const topics = [
      "entity.changed",
      "workflow.transitioned",
      "workflow.approval.requested",
      "workflow.approval.step_approved",
      "workflow.approval.approved",
      "workflow.approval.rejected",
    ];
    const unsubs = topics.map((topic) =>
      realtimeStore.subscribe(topic, (ev) => {
        const nested =
          ev.data.payload && typeof ev.data.payload === "object" && !Array.isArray(ev.data.payload)
            ? (ev.data.payload as Record<string, unknown>)
            : ev.data;
        const targetId = String(nested.entity_id ?? ev.data.entity_id ?? "");
        if (!targetId || targetId === openTicketId) {
          void loadTicketDetail(openTicketId);
        }
      }),
    );
    return () => {
      for (const unsub of unsubs) {
        unsub();
      }
    };
  });

  function resolveTicketCode(record: Record<string, unknown> | null): string | undefined {
    if (!record) return undefined;
    if (typeof record.ticketNo === "string" && record.ticketNo) return record.ticketNo;
    if (typeof record.ticket_no === "string" && record.ticket_no) return record.ticket_no;
    if (typeof record.code === "string" && record.code) return record.code;
    if (typeof record.ticketNumber === "string" && record.ticketNumber) return record.ticketNumber;
    return undefined;
  }

  async function handleBulkExportTickets() {
    if (exportingBulk) return;
    exportingBulk = true;
    try {
      const res = await bulkioClient.startExport({
        entityType: "helpdesk.ticket",
        format: "csv",
        filterJson: "{}",
      });
      toastStore.success(`Export queued (${res.job?.status ?? "queued"})`);
    } catch (err) {
      handleRpcError(err);
    } finally {
      exportingBulk = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  {#if shellStore.loading && !shellStore.manifest}
    <Skeleton variant="table" rows={5} />
  {:else if !navItem}
    <EmptyState
      icon="file-text"
      title={translate("ui.view.no_route", {}, undefined, activeLocale)}
      actionLabel={translate("ui.action.back_home", {}, undefined, activeLocale)}
      onaction={() => {
        window.location.href = "/";
      }}
    />
  {:else}
    <header class="ygg-no-print flex flex-wrap items-center justify-between gap-4">
      <div>
        <div class="flex items-center gap-2 text-xs text-ygg-text-muted">
          <span>{navItem.module || "Workspace"}</span>
          <span aria-hidden="true">/</span>
          <span class="font-medium text-ygg-text">
            {translate(navItem.i18nKey, {}, navItem.label, activeLocale)}
          </span>
        </div>
        <h1 class="mt-1 text-2xl font-bold tracking-tight text-ygg-text">
          {translate(navItem.i18nKey, {}, navItem.label, activeLocale)}
        </h1>
      </div>

      {#if schemaBundle && !loadedBuiltin}
        <div class="flex items-center gap-2">
          <Button
            variant={viewMode === "grid" ? "primary" : "secondary"}
            size="sm"
            onclick={() => {
              formFieldErrors = {};
              viewMode = "grid";
            }}
          >
            Browse
          </Button>
          {#if canCreateTicket}
            <Button
              variant={viewMode === "form" ? "primary" : "secondary"}
              size="sm"
              onclick={handleStartCreate}
            >
              <Icon name="plus" size={14} />
              <span>Create</span>
            </Button>
          {/if}
          {#if isHelpdeskTicket && viewMode === "grid"}
            <Button
              variant="secondary"
              size="sm"
              loading={exportingBulk}
              onclick={() => void handleBulkExportTickets()}
            >
              <Icon name="download" size={14} />
              <span>{translate("ui.action.export_csv", {}, undefined, activeLocale)}</span>
            </Button>
          {/if}
        </div>
      {/if}
    </header>

    {#if fallbackBanner}
      <div
        role="status"
        data-testid="builtin-fallback-banner"
        class="ygg-no-print flex items-center gap-2.5 rounded-lg border border-ygg-warning/40 bg-ygg-warning-bg px-4 py-3 text-xs font-medium text-ygg-warning"
      >
        <Icon name="alert-triangle" size={16} />
        <span>{fallbackBanner}</span>
      </div>
    {/if}

    {#if staleCacheBanner}
      <div
        role="status"
        class="ygg-no-print flex items-center justify-between gap-3 rounded-lg border border-ygg-border bg-ygg-surface-muted px-4 py-2.5 text-xs text-ygg-text-muted"
      >
        <span>{translate("shell.sync.stale", {}, undefined, activeLocale)}</span>
        <Badge variant="warning" size="sm">Offline Cache</Badge>
      </div>
    {/if}

    {#if loadingView}
      <Skeleton variant="table" rows={5} />
    {:else if loadedBuiltin}
      {@const BuiltinComp = loadedBuiltin}
      <BuiltinComp {navItem} />
    {:else if schemaBundle}
      {#if viewMode === "form"}
        <Card title={schemaBundle.form.name} padding="md">
          <DynamicForm
            schema={schemaBundle.form}
            initialValues={formInitialValues}
            fieldErrors={formFieldErrors}
            submitting={formSubmitting}
            onsubmit={handleFormSubmit}
            oncancel={() => {
              editingRecord = null;
              formFieldErrors = {};
              viewMode = "grid";
            }}
          />
        </Card>
      {:else if viewMode === "detail" && selectedRecord}
        <div class="flex flex-col gap-5">
          <div class="ygg-no-print flex items-center justify-between">
            <Button
              variant="ghost"
              size="sm"
              onclick={() => {
                viewMode = "grid";
              }}
            >
              <Icon name="chevron-left" size={14} />
              <span>Back to list</span>
            </Button>
          </div>

          <div class="flex flex-wrap items-start justify-between gap-4">
            <div class="min-w-0 flex-1">
              <DynamicDetail
                title={String(selectedRecord.title ?? selectedRecord.name ?? schemaBundle.form.name)}
                code={resolveTicketCode(selectedRecord)}
                status={isHelpdeskTicket
                  ? {
                      label: ticketStatusLabel(String(selectedRecord.status ?? "")),
                      variant: ticketStatusDetailVariant(String(selectedRecord.status ?? "")),
                    }
                  : undefined}
                schema={schemaBundle.form}
                record={selectedRecord}
                grantedPermissions={shellStore.manifest?.grantedPermissions ?? []}
                onEdit={() => handleStartEdit(selectedRecord!)}
                onDelete={isHelpdeskTicket ? () => void handleDeleteRow(selectedRecord!) : undefined}
                onPrint={isHelpdeskTicket ? () => handlePrintRow(selectedRecord!) : undefined}
              />
            </div>
            {#if isHelpdeskTicket}
              {@const ticketCode = resolveTicketCode(selectedRecord) || String(selectedRecord.id ?? "")}
              {#if ticketCode}
                <div class="shrink-0" data-testid="ticket-qr-badge">
                  <YggBarcode format="qr" content={ticketCode} width={88} height={88} />
                </div>
              {/if}
            {/if}
          </div>

          {#if isHelpdeskTicket}
            <div data-testid="ticket-workflow-panel" class="flex flex-col gap-4">
              {#if workflowLoading && !workflowGraph}
                <Skeleton variant="text" rows={3} />
              {:else if workflowGraph}
                <WorkflowDiagram
                  graph={workflowGraph}
                  currentState={currentTicketState}
                  approvalTasks={workflowTasks}
                  locale={activeLocale}
                />
              {/if}

              {#if activePendingTask && canDecideActiveTask}
                <div
                  data-testid="ticket-approval-actions"
                  class="ygg-no-print flex flex-col gap-3 rounded-xl border border-ygg-warning/40 bg-ygg-warning-bg/30 p-4"
                >
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex items-center gap-2">
                      <Badge variant="warning" size="sm">
                        Step {activePendingTask.stepOrder}
                      </Badge>
                      <span class="text-sm font-semibold text-ygg-text">
                        Persetujuan Diperlukan ({activePendingTask.requiredRole})
                      </span>
                    </div>
                  </div>
                  <div class="flex flex-col gap-2">
                    <label for="approval-comment-input" class="text-xs font-medium text-ygg-text">
                      Catatan Persetujuan / Penolakan
                    </label>
                    <input
                      id="approval-comment-input"
                      data-testid="approval-comment-input"
                      type="text"
                      bind:value={approvalComment}
                      disabled={approvalSubmitting}
                      placeholder="Tambahkan alasan atau catatan keputusan..."
                      class="w-full rounded-md border border-ygg-border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus disabled:cursor-not-allowed disabled:opacity-60"
                    />
                  </div>
                  <div class="flex flex-wrap items-center gap-2">
                    <Button
                      variant="primary"
                      size="sm"
                      loading={approvalSubmitting}
                      data-testid="approve-ticket-btn"
                      onclick={() => void handleDecideApproval(true)}
                    >
                      <Icon name="check" size={14} />
                      <span>Setujui</span>
                    </Button>
                    <Button
                      variant="danger"
                      size="sm"
                      disabled={approvalSubmitting}
                      data-testid="reject-ticket-btn"
                      onclick={() => void handleDecideApproval(false)}
                    >
                      <Icon name="x" size={14} />
                      <span>Tolak</span>
                    </Button>
                  </div>
                </div>
              {/if}

              {#if availableTransitions.length > 0 && currentTicketState !== "pending_approval"}
                <div
                  data-testid="ticket-workflow-transitions"
                  class="ygg-no-print flex flex-wrap items-center gap-2 rounded-lg border border-ygg-border bg-ygg-surface p-3"
                >
                  <span class="mr-2 text-xs font-medium text-ygg-text-muted">Transisi Status:</span>
                  {#each availableTransitions as tr (tr.key)}
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={transitionSubmitting}
                      data-testid={`workflow-transition-${tr.key}`}
                      onclick={() => void handleTransition(tr.key)}
                    >
                      {tr.label || tr.key}
                    </Button>
                  {/each}
                </div>
              {/if}
            </div>

            <div class="grid grid-cols-1 gap-5 lg:grid-cols-2">
              <div data-testid="ticket-comments">
                <Card title="Comments" subtitle={`${selectedTicketComments.length} comment(s)`}>
                  {#if detailLoading && selectedTicketComments.length === 0}
                    <Skeleton variant="text" rows={3} />
                  {:else if selectedTicketComments.length === 0}
                    <p class="text-sm text-ygg-text-muted">No comments yet.</p>
                  {:else}
                    <ul class="flex flex-col gap-3">
                      {#each selectedTicketComments as comment (comment.id)}
                        <li class="rounded-md border border-ygg-border bg-ygg-surface-muted/50 p-3">
                          <div class="flex items-center justify-between gap-2 text-xs text-ygg-text-muted">
                            <span class="font-semibold text-ygg-text">
                              {comment.authorName || "Member"}
                            </span>
                            <span class="tabular-nums">
                              {formatDisplayDate(timestampToIso(comment.createdAt))}
                            </span>
                          </div>
                          <p class="mt-1.5 whitespace-pre-wrap text-sm text-ygg-text">
                            {comment.body}
                          </p>
                        </li>
                      {/each}
                    </ul>
                  {/if}

                  {#if canCommentTicket}
                    <form onsubmit={handleAddComment} class="mt-4 flex flex-col gap-2.5 border-t border-ygg-border pt-4">
                      <label for="ticket-comment-input" class="text-xs font-medium text-ygg-text">
                        New Comment
                      </label>
                      <textarea
                        id="ticket-comment-input"
                        rows={3}
                        bind:value={commentBody}
                        disabled={commentSubmitting}
                        placeholder="Add troubleshooting notes or status update..."
                        class="w-full rounded-md border border-ygg-border bg-ygg-surface px-3 py-2 text-sm text-ygg-text placeholder:text-ygg-text-muted focus:border-ygg-border-focus focus:outline-none focus:ring-2 focus:ring-ygg-border-focus disabled:cursor-not-allowed disabled:opacity-60"
                      ></textarea>
                      <div class="flex justify-end">
                        <Button
                          type="submit"
                          variant="primary"
                          size="sm"
                          loading={commentSubmitting}
                          disabled={!commentBody.trim()}
                        >
                          Add Comment
                        </Button>
                      </div>
                    </form>
                  {/if}
                </Card>
              </div>

              <div data-testid="ticket-attachments">
                <Card title="Attachments" subtitle={`${selectedTicketAttachments.length} file(s)`}>
                  {#if detailLoading && selectedTicketAttachments.length === 0}
                    <Skeleton variant="text" rows={3} />
                  {:else if selectedTicketAttachments.length === 0}
                    <p class="text-sm text-ygg-text-muted">No attachments uploaded.</p>
                  {:else}
                    <ul class="flex flex-col gap-2.5">
                      {#each selectedTicketAttachments as att (att.id)}
                        <li class="flex items-center justify-between gap-3 rounded-md border border-ygg-border bg-ygg-surface-muted/50 px-3 py-2.5">
                          <div class="min-w-0">
                            <p class="truncate text-sm font-medium text-ygg-text">{att.filename}</p>
                            <p class="mt-0.5 text-xs text-ygg-text-muted tabular-nums">
                              {att.mimeType || "application/octet-stream"} · {formatBytes(att.sizeBytes)}
                              {#if att.sha256}
                                · <span class="font-mono">{att.sha256.slice(0, 12)}</span>
                              {/if}
                            </p>
                          </div>
                          <Badge variant="muted" size="sm">Stored</Badge>
                        </li>
                      {/each}
                    </ul>
                  {/if}

                  {#if canAttachTicket}
                    <div class="mt-4 border-t border-ygg-border pt-4">
                      <FileDropzone
                        label="Upload attachment"
                        hint="Any file up to 5 MB"
                        maxSizeBytes={5 * 1024 * 1024}
                        disabled={attachmentUploading}
                        onFiles={handleUploadAttachments}
                      />
                    </div>
                  {/if}
                </Card>
              </div>
            </div>

            <div class="mt-2" data-testid="ticket-collab-panel">
              <CollaborationPanel
                entityType="helpdesk.ticket"
                entityId={String(selectedRecord.id ?? "")}
              />
            </div>
          {/if}
        </div>
      {:else}
        <DynamicGrid
          schema={schemaBundle.grid}
          {rows}
          pageInfo={isHelpdeskTicket ? pageInfo : undefined}
          loading={isHelpdeskTicket ? gridLoading : false}
          grantedPermissions={shellStore.manifest?.grantedPermissions ?? []}
          getRowId={(r) => String(r.id ?? "")}
          getRowCode={(r) => String(r.ticketNo ?? r.ticket_no ?? "")}
          onQueryChange={isHelpdeskTicket ? handleQueryChange : undefined}
          onOpenDetail={handleOpenDetail}
          onEdit={handleStartEdit}
          onDelete={isHelpdeskTicket ? handleDeleteRow : undefined}
          onPrintRow={isHelpdeskTicket ? handlePrintRow : undefined}
        />
      {/if}
    {:else}
      <EmptyState
        icon="file-text"
        title={translate("ui.empty.default_title", {}, undefined, activeLocale)}
        description={navItem.componentKey || navItem.schemaName || navItem.route}
      />
    {/if}
  {/if}
</div>

<Dialog
  open={printRecord !== null}
  onOpenChange={(open) => {
    if (!open) printRecord = null;
  }}
  title={printRecord
    ? `Ticket ${String(printRecord.ticketNo ?? printRecord.ticket_no ?? "")}`
    : "Ticket Print Preview"}
  description="Printable helpdesk ticket summary"
  size="lg"
>
  {#if printRecord}
    <div data-testid="ticket-print-view" class="flex flex-col gap-4">
      <div class="flex flex-wrap items-center justify-between gap-2 border-b border-ygg-border pb-3">
        <div>
          <p class="font-mono text-xs font-semibold text-ygg-text-muted tabular-nums">
            {String(printRecord.ticketNo ?? printRecord.ticket_no ?? "—")}
          </p>
          <h2 class="mt-0.5 text-lg font-bold text-ygg-text">
            {String(printRecord.title ?? "—")}
          </h2>
        </div>
        <Badge variant={ticketStatusDetailVariant(String(printRecord.status ?? ""))} size="md">
          {ticketStatusLabel(String(printRecord.status ?? ""))}
        </Badge>
      </div>

      <dl class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div>
          <dt class="text-xs font-medium text-ygg-text-muted">Priority</dt>
          <dd class="mt-0.5 text-sm font-medium text-ygg-text tabular-nums">
            {String(printRecord.priority ?? "—")}
          </dd>
        </div>
        <div>
          <dt class="text-xs font-medium text-ygg-text-muted">Branch</dt>
          <dd class="mt-0.5 text-sm font-medium text-ygg-text">
            {String(printRecord.orgUnitName ?? printRecord.org_unit_name ?? "—")}
          </dd>
        </div>
        <div>
          <dt class="text-xs font-medium text-ygg-text-muted">Estimated Cost</dt>
          <dd class="mt-0.5 text-sm font-medium text-ygg-text tabular-nums">
            {String(printRecord.currencyCode ?? printRecord.currency_code ?? "IDR")}
            {String(printRecord.estimatedCost ?? printRecord.estimated_cost ?? "0.00")}
          </dd>
        </div>
        <div>
          <dt class="text-xs font-medium text-ygg-text-muted">Created At</dt>
          <dd class="mt-0.5 text-sm font-medium text-ygg-text tabular-nums">
            {formatDisplayDate(String(printRecord.createdAt ?? printRecord.created_at ?? ""))}
          </dd>
        </div>
      </dl>

      <div class="rounded-md border border-ygg-border bg-ygg-surface-muted/40 p-3">
        <p class="text-xs font-medium text-ygg-text-muted">Description</p>
        <p class="mt-1 whitespace-pre-wrap text-sm text-ygg-text">
          {String(printRecord.description || "No description provided.")}
        </p>
      </div>
    </div>
  {/if}

  {#snippet footer()}
    <div class="ygg-no-print flex items-center justify-end gap-2">
      <Button
        variant="secondary"
        onclick={() => {
          printRecord = null;
        }}
      >
        Close
      </Button>
      <Button
        variant="primary"
        onclick={() => {
          if (typeof window !== "undefined" && typeof window.print === "function") {
            window.print();
          }
        }}
      >
        <Icon name="printer" size={14} />
        <span>Print Document</span>
      </Button>
    </div>
  {/snippet}
</Dialog>
