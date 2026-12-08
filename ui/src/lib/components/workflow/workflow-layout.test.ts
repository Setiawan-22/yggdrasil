import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import {
  WorkflowDefinitionGraphSchema,
  WorkflowStateNodeSchema,
  WorkflowTransitionEdgeSchema,
} from "$gen/ygg/workflow/v1/workflow_pb";
import { computeWorkflowLayout } from "./workflow-layout";

describe("computeWorkflowLayout", () => {
  it("computes empty bounding box cleanly for null or empty graph", () => {
    const res = computeWorkflowLayout(null);
    expect(res.nodes).toEqual([]);
    expect(res.edges).toEqual([]);
    expect(res.width).toBeGreaterThan(0);
  });

  it("positions layered state nodes without overlap and marks back-edges", () => {
    const graph = create(WorkflowDefinitionGraphSchema, {
      workflowKey: "helpdesk.ticket.v1",
      entityType: "ticket",
      defVersion: 1,
      states: [
        create(WorkflowStateNodeSchema, { key: "open", label: "Open", isInitial: true, category: "open" }),
        create(WorkflowStateNodeSchema, { key: "in_progress", label: "In Progress", category: "active" }),
        create(WorkflowStateNodeSchema, { key: "resolved", label: "Resolved", isTerminal: true, category: "done" }),
      ],
      transitions: [
        create(WorkflowTransitionEdgeSchema, {
          key: "assign",
          label: "Assign",
          fromState: "open",
          toState: "in_progress",
        }),
        create(WorkflowTransitionEdgeSchema, {
          key: "resolve",
          label: "Resolve",
          fromState: "in_progress",
          toState: "resolved",
        }),
        create(WorkflowTransitionEdgeSchema, {
          key: "reopen",
          label: "Reopen",
          fromState: "resolved",
          toState: "open",
        }),
      ],
    });

    const layout = computeWorkflowLayout(graph);
    expect(layout.nodes).toHaveLength(3);
    expect(layout.edges).toHaveLength(3);

    const openNode = layout.nodes.find((n) => n.node.key === "open")!;
    const progNode = layout.nodes.find((n) => n.node.key === "in_progress")!;
    const resNode = layout.nodes.find((n) => n.node.key === "resolved")!;
    expect(openNode.column).toBe(0);
    expect(progNode.column).toBe(1);
    expect(resNode.column).toBe(2);
    expect(openNode.x).toBeLessThan(progNode.x);
    expect(progNode.x).toBeLessThan(resNode.x);

    const reopen = layout.edges.find((e) => e.edge.key === "reopen")!;
    expect(reopen.isBackEdge).toBe(true);
    expect(reopen.path.startsWith("M ")).toBe(true);
  });

  it("connects approvalState and rejectState nodes with edges", () => {
    const graph = create(WorkflowDefinitionGraphSchema, {
      workflowKey: "helpdesk.ticket",
      entityType: "helpdesk.ticket",
      defVersion: 1,
      states: [
        create(WorkflowStateNodeSchema, { key: "open", label: "Open", isInitial: true, category: "open" }),
        create(WorkflowStateNodeSchema, { key: "pending_approval", label: "Pending Approval", category: "approval" }),
        create(WorkflowStateNodeSchema, { key: "in_progress", label: "In Progress", category: "active" }),
      ],
      transitions: [
        create(WorkflowTransitionEdgeSchema, {
          key: "start_work",
          label: "Start Work",
          fromState: "open",
          toState: "in_progress",
          approvalState: "pending_approval",
          rejectState: "open",
        }),
      ],
    });

    const layout = computeWorkflowLayout(graph);
    const openNode = layout.nodes.find((n) => n.node.key === "open")!;
    const pendingNode = layout.nodes.find((n) => n.node.key === "pending_approval")!;
    const progNode = layout.nodes.find((n) => n.node.key === "in_progress")!;
    expect(openNode.column).toBe(0);
    expect(pendingNode.column).toBe(1);
    expect(progNode.column).toBe(2);

    expect(layout.edges.some((e) => e.edge.fromState === "open" && e.edge.toState === "in_progress")).toBe(true);
    expect(layout.edges.some((e) => e.edge.fromState === "pending_approval" && e.edge.toState === "in_progress")).toBe(true);
    expect(layout.edges.some((e) => e.edge.fromState === "pending_approval" && e.edge.toState === "open" && e.isBackEdge)).toBe(true);
  });
});
