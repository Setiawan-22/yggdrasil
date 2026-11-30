<script lang="ts">
  import { create } from "@bufbuild/protobuf";
  import {
    ApprovalStepSchema,
    type ApprovalPolicy,
    type ApprovalTask,
    type WorkflowDefinitionGraph,
  } from "$gen/ygg/workflow/v1/workflow_pb";
  import { Badge, Button, Card, Icon, Input, Select } from "$lib/components/ui";
  import WorkflowDiagram from "$lib/components/workflow/WorkflowDiagram.svelte";
  import { translate } from "$lib/locale/i18n";
  import { handleRpcError, workflowClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  let loading = $state(false);
  let saving = $state(false);

  let workflowKey = $state("helpdesk.ticket.v1");
  let graph = $state<WorkflowDefinitionGraph | null>(null);
  let policies = $state<ApprovalPolicy[]>([]);
  let pendingTasks = $state<ApprovalTask[]>([]);

  // Live approval policy editor
  let policyId = $state("");
  let policyTransitionKey = $state("");
  let policyName = $state("");
  let policyConditionJson = $state("{}");
  let policyRole = $state("tenant_admin");
  let policyVersion = $state<bigint>(0n);
  let policyActive = $state(true);

  const activeLocale = $derived(authStore.locale);

  const transitionOptions = $derived(
    (graph?.transitions ?? []).map((t) => ({
      value: t.key,
      label: `${t.label || t.key} (${t.fromState} -> ${t.toState})`,
    })),
  );

  async function loadWorkflowData() {
    if (!authStore.isAuthenticated || !authStore.principal?.activeTenantId) return;
    loading = true;
    try {
      const [graphRes, polRes, pendRes] = await Promise.all([
        workflowClient.getDefinitionGraph({ workflowKey: workflowKey.trim() }),
        workflowClient.listApprovalPolicies({ workflowKey: workflowKey.trim() }),
        workflowClient.listPendingApprovals({ workflowKey: workflowKey.trim() }),
      ]);
      graph = graphRes.graph ?? null;
      policies = polRes.items ?? [];
      pendingTasks = pendRes.items ?? [];
      if (!policyTransitionKey && graph?.transitions.length) {
        policyTransitionKey = graph.transitions[0].key;
      }
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void authStore.principal?.activeTenantId;
    void loadWorkflowData();
  });

  function loadPolicyIntoForm(p: ApprovalPolicy) {
    policyId = p.id;
    policyTransitionKey = p.transitionKey;
    policyName = p.name;
    policyConditionJson = p.conditionJson || "{}";
    policyRole = p.steps[0]?.requiredRole || "tenant_admin";
    policyVersion = p.version;
    policyActive = p.isActive;
  }

  async function submitPolicy(e: SubmitEvent) {
    e.preventDefault();
    saving = true;
    try {
      await workflowClient.upsertApprovalPolicy({
        id: policyId,
        workflowKey: workflowKey.trim(),
        transitionKey: policyTransitionKey,
        name: policyName.trim(),
        conditionJson: policyConditionJson.trim() || "{}",
        steps: [
          create(ApprovalStepSchema, {
            stepOrder: 1,
            requiredRole: policyRole.trim(),
            label: "Approval Step 1",
          }),
        ],
        isActive: policyActive,
        expectedVersion: policyVersion,
      });
      policyId = "";
      policyVersion = 0n;
      policyName = "";
      await loadWorkflowData();
      toastStore.success(translate("ui.action.save", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function decideTask(task: ApprovalTask, approve: boolean) {
    saving = true;
    try {
      await workflowClient.decideApproval({
        taskId: task.id,
        approve,
        expectedVersion: task.version,
      });
      await loadWorkflowData();
      toastStore.success(translate("ui.action.save", {}, undefined, activeLocale));
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-end justify-between gap-3">
    <div>
      <h2 class="text-sm font-semibold text-ygg-text">
        {translate("admin.workflows.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.workflows.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    <form
      onsubmit={(e) => {
        e.preventDefault();
        void loadWorkflowData();
      }}
      class="flex items-end gap-2"
    >
      <Input label="Workflow Key" bind:value={workflowKey} />
      <Button type="submit" variant="secondary" size="sm" {loading}>
        <Icon name="refresh" size={14} />
      </Button>
    </form>
  </div>

  <WorkflowDiagram {graph} approvalTasks={pendingTasks} locale={activeLocale} />

  <div class="grid gap-5 lg:grid-cols-12">
    <Card class="lg:col-span-6">
      <h3 class="mb-3 text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
        {translate("admin.workflows.policies_title", {}, undefined, activeLocale)}
      </h3>

      <form onsubmit={submitPolicy} class="mb-4 flex flex-col gap-3">
        <Input label="Policy Name" bind:value={policyName} placeholder="High Priority Review" required />
        <Select label="Transition" options={transitionOptions} bind:value={policyTransitionKey} />
        <Input label="Approver Role" bind:value={policyRole} required />
        <Input label="Condition (JSON)" bind:value={policyConditionJson} />
        <div class="flex items-center justify-between">
          <label class="inline-flex cursor-pointer items-center gap-2 text-xs text-ygg-text">
            <input type="checkbox" bind:checked={policyActive} />
            <span>Active</span>
          </label>
          <Button type="submit" variant="primary" size="sm" loading={saving}>
            {translate("ui.action.save", {}, undefined, activeLocale)}
          </Button>
        </div>
      </form>

      <div class="flex flex-col gap-2 border-t border-ygg-border pt-3">
        {#each policies as pol (pol.id)}
          <button
            type="button"
            onclick={() => loadPolicyIntoForm(pol)}
            class="flex cursor-pointer items-center justify-between rounded-lg border border-ygg-border px-3 py-2 text-left text-xs hover:bg-ygg-surface-muted/50"
          >
            <div>
              <p class="font-semibold text-ygg-text">{pol.name}</p>
              <p class="font-mono text-[11px] text-ygg-text-muted">
                {pol.transitionKey} · {pol.steps.map((s) => s.requiredRole).join(" -> ")}
              </p>
            </div>
            <Badge variant={pol.isActive ? "success" : "muted"} size="sm">
              {pol.isActive ? "Active" : "Inactive"}
            </Badge>
          </button>
        {/each}
      </div>
    </Card>

    <Card class="lg:col-span-6">
      <h3 class="mb-3 text-xs font-semibold uppercase tracking-wide text-ygg-text-muted">
        {translate("admin.workflows.pending_title", {}, undefined, activeLocale)} ({pendingTasks.length})
      </h3>
      {#if pendingTasks.length === 0}
        <p class="py-8 text-center text-xs text-ygg-text-muted">
          {translate("workflow.diagram.no_approvals", {}, undefined, activeLocale)}
        </p>
      {:else}
        <div class="flex flex-col gap-2">
          {#each pendingTasks as task (task.id)}
            <div class="flex items-center justify-between gap-3 rounded-lg border border-ygg-border p-3 text-xs">
              <div class="min-w-0">
                <p class="font-semibold text-ygg-text">
                  {task.entityType} · {task.currentState}
                </p>
                <p class="text-[11px] text-ygg-text-muted">
                  Step {task.stepOrder} · Role: {task.requiredRole}
                </p>
              </div>
              <div class="flex items-center gap-1.5">
                <Button
                  variant="primary"
                  size="sm"
                  disabled={saving}
                  onclick={() => void decideTask(task, true)}
                >
                  {translate("admin.workflows.approve", {}, undefined, activeLocale)}
                </Button>
                <Button
                  variant="danger"
                  size="sm"
                  disabled={saving}
                  onclick={() => void decideTask(task, false)}
                >
                  {translate("admin.workflows.reject", {}, undefined, activeLocale)}
                </Button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </Card>
  </div>
</div>
