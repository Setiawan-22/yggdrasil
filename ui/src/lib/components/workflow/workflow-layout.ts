import type { WorkflowDefinitionGraph, WorkflowStateNode, WorkflowTransitionEdge } from "$gen/ygg/workflow/v1/workflow_pb";

export interface PositionedStateNode {
  node: WorkflowStateNode;
  x: number;
  y: number;
  width: number;
  height: number;
  column: number;
  row: number;
}

export interface PositionedTransitionEdge {
  edge: WorkflowTransitionEdge;
  path: string;
  labelX: number;
  labelY: number;
  isBackEdge: boolean;
}

export interface WorkflowLayoutResult {
  width: number;
  height: number;
  nodes: PositionedStateNode[];
  edges: PositionedTransitionEdge[];
}

const NODE_WIDTH = 168;
const NODE_HEIGHT = 60;
const COL_GAP = 84;
const ROW_GAP = 42;
const PADDING_X = 28;
const PADDING_Y = 28;

/**
 * Computes a deterministic layered left-to-right layout for a code-first workflow graph
 * without overlapping nodes and with smooth SVG paths including back-edges.
 */
export function computeWorkflowLayout(graph: WorkflowDefinitionGraph | null | undefined): WorkflowLayoutResult {
  const states = graph?.states ?? [];
  const transitions = graph?.transitions ?? [];
  if (states.length === 0) {
    return { width: 420, height: 140, nodes: [], edges: [] };
  }

  const outEdges = new Map<string, string[]>();
  const inDegree = new Map<string, number>();
  for (const s of states) {
    outEdges.set(s.key, []);
    inDegree.set(s.key, 0);
  }
  for (const t of transitions) {
    const hasApprovalNode =
      Boolean(t.approvalState) &&
      outEdges.has(t.approvalState) &&
      t.approvalState !== t.fromState &&
      t.approvalState !== t.toState;
    if (hasApprovalNode) {
      outEdges.get(t.fromState)?.push(t.approvalState);
      inDegree.set(t.approvalState, (inDegree.get(t.approvalState) ?? 0) + 1);
      outEdges.get(t.approvalState)?.push(t.toState);
      inDegree.set(t.toState, (inDegree.get(t.toState) ?? 0) + 1);
      continue;
    }

    const list = outEdges.get(t.fromState);
    if (list && inDegree.has(t.toState) && t.fromState !== t.toState) {
      list.push(t.toState);
      inDegree.set(t.toState, (inDegree.get(t.toState) ?? 0) + 1);
    }
  }

  // BFS from explicit initial nodes (falling back to zero in-degree / first node).
  const columnByKey = new Map<string, number>();
  const queue: string[] = [];
  for (const s of states) {
    if (s.isInitial || (inDegree.get(s.key) ?? 0) === 0) {
      columnByKey.set(s.key, 0);
      queue.push(s.key);
    }
  }
  if (queue.length === 0) {
    columnByKey.set(states[0].key, 0);
    queue.push(states[0].key);
  }

  let head = 0;
  while (head < queue.length) {
    const curr = queue[head++];
    const col = columnByKey.get(curr) ?? 0;
    for (const next of outEdges.get(curr) ?? []) {
      if (!columnByKey.has(next)) {
        columnByKey.set(next, col + 1);
        queue.push(next);
      }
    }
  }

  let maxCol = 0;
  for (const v of columnByKey.values()) {
    if (v > maxCol) maxCol = v;
  }
  for (const s of states) {
    if (!columnByKey.has(s.key)) {
      maxCol += 1;
      columnByKey.set(s.key, maxCol);
    }
  }

  const columns = new Map<number, WorkflowStateNode[]>();
  for (const s of states) {
    const c = columnByKey.get(s.key) ?? 0;
    const bucket = columns.get(c) ?? [];
    bucket.push(s);
    columns.set(c, bucket);
  }

  const maxRows = Math.max(1, ...Array.from(columns.values()).map((b) => b.length));
  const totalHeight = Math.max(180, PADDING_Y * 2 + maxRows * NODE_HEIGHT + (maxRows - 1) * ROW_GAP);
  const totalWidth = Math.max(420, PADDING_X * 2 + (maxCol + 1) * NODE_WIDTH + maxCol * COL_GAP);

  const nodeMap = new Map<string, PositionedStateNode>();
  const nodes: PositionedStateNode[] = [];
  for (let col = 0; col <= maxCol; col++) {
    const bucket = columns.get(col) ?? [];
    const colSpanHeight = bucket.length * NODE_HEIGHT + Math.max(0, bucket.length - 1) * ROW_GAP;
    const startY = Math.round((totalHeight - colSpanHeight) / 2);
    const x = PADDING_X + col * (NODE_WIDTH + COL_GAP);

    bucket.forEach((node, row) => {
      const y = startY + row * (NODE_HEIGHT + ROW_GAP);
      const positioned: PositionedStateNode = {
        node,
        x,
        y,
        width: NODE_WIDTH,
        height: NODE_HEIGHT,
        column: col,
        row,
      };
      nodeMap.set(node.key, positioned);
      nodes.push(positioned);
    });
  }

  const edges: PositionedTransitionEdge[] = [];
  const pushEdge = (
    edge: WorkflowTransitionEdge,
    src: PositionedStateNode,
    dst: PositionedStateNode,
    arcSeed: number,
  ) => {
    const isBackEdge = dst.column < src.column || src.node.key === dst.node.key;
    if (!isBackEdge && src.column === dst.column) {
      // Vertical bend between stacked nodes in the same column
      const startX = src.x + src.width / 2;
      const startY = src.y < dst.y ? src.y + src.height : src.y;
      const endX = dst.x + dst.width / 2;
      const endY = src.y < dst.y ? dst.y : dst.y + dst.height;
      const midY = (startY + endY) / 2;
      edges.push({
        edge,
        path: `M ${startX} ${startY} L ${endX} ${endY}`,
        labelX: startX + 12,
        labelY: midY,
        isBackEdge: false,
      });
      return;
    }

    if (!isBackEdge) {
      const startX = src.x + src.width;
      const startY = src.y + src.height / 2;
      const endX = dst.x;
      const endY = dst.y + dst.height / 2;
      const dx = Math.max(32, Math.abs(endX - startX) * 0.45);
      edges.push({
        edge,
        path: `M ${startX} ${startY} C ${startX + dx} ${startY}, ${endX - dx} ${endY}, ${endX} ${endY}`,
        labelX: (startX + endX) / 2,
        labelY: (startY + endY) / 2 - 8,
        isBackEdge: false,
      });
      return;
    }

    const arcOffset = 28 + (arcSeed % 3) * 18;
    const startX = src.x + src.width / 2;
    const startY = src.y;
    const endX = dst.x + dst.width / 2;
    const endY = dst.y;
    const topY = Math.max(12, Math.min(startY, endY) - arcOffset);
    edges.push({
      edge,
      path: `M ${startX} ${startY} C ${startX} ${topY}, ${endX} ${topY}, ${endX} ${endY}`,
      labelX: (startX + endX) / 2,
      labelY: topY + 12,
      isBackEdge: true,
    });
  };

  transitions.forEach((edge, idx) => {
    const src = nodeMap.get(edge.fromState);
    const dst = nodeMap.get(edge.toState);
    if (!src || !dst) return;

    const approvalNode = edge.approvalState ? nodeMap.get(edge.approvalState) : undefined;
    if (approvalNode && approvalNode !== src && approvalNode !== dst) {
      pushEdge(edge, src, approvalNode, idx);
      pushEdge(
        { ...edge, fromState: approvalNode.node.key, label: "Approved" },
        approvalNode,
        dst,
        idx + 1,
      );
      const rejectNode = edge.rejectState ? nodeMap.get(edge.rejectState) : undefined;
      if (rejectNode && rejectNode !== approvalNode) {
        pushEdge(
          { ...edge, key: `${edge.key}_reject`, fromState: approvalNode.node.key, toState: rejectNode.node.key, label: "Rejected" },
          approvalNode,
          rejectNode,
          idx + 2,
        );
      }
      return;
    }

    pushEdge(edge, src, dst, idx);
  });

  return {
    width: totalWidth,
    height: totalHeight,
    nodes,
    edges,
  };
}
