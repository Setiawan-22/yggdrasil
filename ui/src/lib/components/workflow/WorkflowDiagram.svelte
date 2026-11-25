<script lang="ts">
  import type { ApprovalTask, WorkflowDefinitionGraph } from "$gen/ygg/workflow/v1/workflow_pb";
  import { Badge, Icon } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { computeWorkflowLayout } from "./workflow-layout";

  interface Props {
    graph?: WorkflowDefinitionGraph | null;
    currentState?: string;
    approvalTasks?: ApprovalTask[];
    locale?: string;
  }

  let {
    graph = null,
    currentState = "",
    approvalTasks = [],
    locale,
  }: Props = $props();

  const layout = $derived(computeWorkflowLayout(graph));
  const sortedTasks = $derived(
    [...approvalTasks].sort((a, b) => a.stepOrder - b.stepOrder),
  );

  function nodeToneClasses(key: string, isInitial: boolean, isTerminal: boolean): {
    fill: string;
    stroke: string;
    badge: "primary" | "success" | "warning" | "muted";
  } {
    if (currentState && key === currentState) {
      return {
        fill: "var(--ygg-primary-subtle)",
        stroke: "var(--ygg-primary)",
        badge: "primary",
      };
    }
    if (isTerminal) {
      return {
        fill: "var(--ygg-success-bg)",
        stroke: "var(--ygg-success)",
        badge: "success",
      };
    }
    if (isInitial) {
      return {
        fill: "var(--ygg-warning-bg)",
        stroke: "var(--ygg-warning)",
        badge: "warning",
      };
    }
    return {
      fill: "var(--ygg-surface-raised)",
      stroke: "var(--ygg-border)",
      badge: "muted",
    };
  }

  function decisionVariant(decision: string): "success" | "danger" | "warning" | "muted" {
    switch (decision) {
      case "approved":
        return "success";
      case "rejected":
        return "danger";
      case "pending":
        return "warning";
      default:
        return "muted";
    }
  }
</script>

<div class="flex flex-col gap-4 rounded-xl border border-ygg-border bg-ygg-surface p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex items-center gap-2">
      <Icon name="git-branch" size={16} class="text-ygg-primary" />
      <h3 class="text-sm font-semibold text-ygg-text">
        {graph?.workflowKey || translate("workflow.diagram.title", {}, undefined, locale)}
      </h3>
      {#if graph?.defVersion}
        <Badge variant="muted" size="sm">v{graph.defVersion}</Badge>
      {/if}
    </div>
    <div class="flex items-center gap-2">
      {#if currentState}
        <Badge variant="primary" size="sm">
          {translate("workflow.diagram.current_state", {}, undefined, locale)}: {currentState}
        </Badge>
      {/if}
      <Badge variant="muted" size="sm">
        <Icon name="lock" size={11} />
        <span>{translate("workflow.diagram.readonly", {}, undefined, locale)}</span>
      </Badge>
    </div>
  </div>

  {#if !graph || layout.nodes.length === 0}
    <div
      class="flex min-h-36 items-center justify-center rounded-lg border border-dashed border-ygg-border bg-ygg-surface-muted/50 px-4 py-8 text-xs text-ygg-text-muted"
    >
      {translate("workflow.diagram.empty", {}, undefined, locale)}
    </div>
  {:else}
    <div class="overflow-x-auto rounded-lg border border-ygg-border bg-ygg-bg/50 p-2">
      <svg
        viewBox="0 0 {layout.width} {layout.height}"
        class="h-auto w-full min-w-[420px]"
        role="img"
        aria-label={graph.workflowKey || translate("workflow.diagram.title", {}, undefined, locale)}
      >
        <defs>
          <marker
            id="ygg-wf-arrow"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="var(--ygg-text-muted)" />
          </marker>
          <marker
            id="ygg-wf-arrow-active"
            viewBox="0 0 10 10"
            refX="9"
            refY="5"
            markerWidth="6"
            markerHeight="6"
            orient="auto-start-reverse"
          >
            <path d="M 0 1 L 10 5 L 0 9 z" fill="var(--ygg-primary)" />
          </marker>
        </defs>

        {#each layout.edges as item (item.edge.key + item.edge.fromState + item.edge.toState)}
          {@const fromCurrent = Boolean(currentState && item.edge.fromState === currentState)}
          <g>
            <path
              d={item.path}
              fill="none"
              stroke={fromCurrent ? "var(--ygg-primary)" : "var(--ygg-border-strong)"}
              stroke-width={fromCurrent ? 2 : 1.5}
              stroke-dasharray={item.edge.hasActiveApprovalPolicy ? "5 3" : undefined}
              marker-end={fromCurrent ? "url(#ygg-wf-arrow-active)" : "url(#ygg-wf-arrow)"}
            />
            <rect
              x={item.labelX - 36}
              y={item.labelY - 10}
              width="72"
              height="18"
              rx="4"
              fill="var(--ygg-surface)"
              stroke="var(--ygg-border)"
              stroke-width="1"
            />
            <text
              x={item.labelX}
              y={item.labelY + 2}
              text-anchor="middle"
              font-size="10"
              font-weight="600"
              fill={fromCurrent ? "var(--ygg-primary)" : "var(--ygg-text-muted)"}
            >
              {item.edge.label || item.edge.key}
            </text>
          </g>
        {/each}

        {#each layout.nodes as item (item.node.key)}
          {@const tone = nodeToneClasses(item.node.key, item.node.isInitial, item.node.isTerminal)}
          {@const isActive = Boolean(currentState && item.node.key === currentState)}
          <g transform="translate({item.x}, {item.y})">
            <rect
              width={item.width}
              height={item.height}
              rx="10"
              fill={tone.fill}
              stroke={tone.stroke}
              stroke-width={isActive ? 2.5 : 1.5}
            />
            <text
              x={item.width / 2}
              y="26"
              text-anchor="middle"
              font-size="12"
              font-weight="600"
              fill="var(--ygg-text)"
            >
              {item.node.label || item.node.key}
            </text>
            <text
              x={item.width / 2}
              y="44"
              text-anchor="middle"
              font-size="10"
              fill="var(--ygg-text-muted)"
            >
              {item.node.key}
            </text>
          </g>
        {/each}
      </svg>
    </div>
  {/if}

  {#if sortedTasks.length > 0}
    <div class="flex flex-col gap-2 border-t border-ygg-border pt-3">
      <p class="text-xs font-semibold text-ygg-text">
        {translate("workflow.diagram.approvals", {}, undefined, locale)}
      </p>
      <div class="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
        {#each sortedTasks as task (task.id)}
          <div class="flex items-start justify-between gap-2 rounded-lg border border-ygg-border bg-ygg-surface-muted/50 px-3 py-2">
            <div class="min-w-0">
              <p class="truncate text-xs font-medium text-ygg-text">
                {translate(
                  "workflow.approval.step",
                  { step: task.stepOrder, role: task.requiredRole },
                  undefined,
                  locale,
                )}
              </p>
              {#if task.comment}
                <p class="mt-0.5 truncate text-[11px] text-ygg-text-muted">{task.comment}</p>
              {/if}
            </div>
            <Badge variant={decisionVariant(task.decision)} size="sm">
              {task.decision}
            </Badge>
          </div>
        {/each}
      </div>
    </div>
  {/if}
</div>
