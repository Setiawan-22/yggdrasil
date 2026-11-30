export interface RealtimeEvent<T = Record<string, unknown>> {
  id: string;
  type: string;
  tenantId?: string;
  data: T;
  receivedAt: number;
}

type RealtimeListener = (event: RealtimeEvent) => void;

const DEFAULT_SSE_ENDPOINT = "/api/v1/realtime/events";
const REGISTERED_TOPICS = [
  "connected",
  "heartbeat",
  "notification.created",
  "entity.changed",
  "workflow.updated",
  "workflow.transitioned",
  "workflow.approval.requested",
  "workflow.approval.step_approved",
  "workflow.approval.approved",
  "workflow.approval.rejected",
  "config.updated",
];

function parsePayload(raw: string): Record<string, unknown> {
  if (!raw) return {};
  try {
    const parsed = JSON.parse(raw);
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>;
    }
  } catch {
    // Non-JSON payload preserved as message field.
  }
  return { raw };
}

class RealtimeStore {
  status = $state<"disconnected" | "connecting" | "connected">("disconnected");
  lastEventAt = $state<number | null>(null);
  lastError = $state("");

  private source: EventSource | null = null;
  private listeners = new Map<string, Set<RealtimeListener>>();

  connect(endpoint = DEFAULT_SSE_ENDPOINT): void {
    if (typeof window === "undefined" || typeof EventSource === "undefined") {
      return;
    }
    if (this.source) {
      return;
    }

    this.status = "connecting";
    this.lastError = "";

    const es = new EventSource(endpoint, { withCredentials: true });
    this.source = es;

    es.onopen = () => {
      this.status = "connected";
      this.lastError = "";
    };

    es.onerror = () => {
      if (this.source === es) {
        this.status = es.readyState === EventSource.CLOSED ? "disconnected" : "connecting";
      }
    };

    const dispatch = (eventType: string, ev: MessageEvent<string>) => {
      const data = parsePayload(ev.data);
      const item: RealtimeEvent = {
        id: ev.lastEventId || "",
        type: eventType,
        tenantId: typeof data.tenant_id === "string" ? data.tenant_id : undefined,
        data,
        receivedAt: Date.now(),
      };
      this.lastEventAt = item.receivedAt;
      this.emit(eventType, item);
      this.emit("*", item);
    };

    es.onmessage = (ev) => {
      const payload = parsePayload(ev.data);
      const resolvedType =
        typeof payload.topic === "string" && payload.topic ? payload.topic : "message";
      dispatch(resolvedType, ev);
    };

    for (const topic of REGISTERED_TOPICS) {
      es.addEventListener(topic, (ev) => {
        dispatch(topic, ev as MessageEvent<string>);
      });
    }
  }

  disconnect(): void {
    if (this.source) {
      this.source.close();
      this.source = null;
    }
    this.status = "disconnected";
  }

  subscribe(topic: string, listener: RealtimeListener): () => void {
    const key = topic.trim() || "*";
    let set = this.listeners.get(key);
    if (!set) {
      set = new Set();
      this.listeners.set(key, set);
    }
    set.add(listener);
    return () => {
      const target = this.listeners.get(key);
      if (!target) return;
      target.delete(listener);
      if (target.size === 0) {
        this.listeners.delete(key);
      }
    };
  }

  private emit(topic: string, event: RealtimeEvent): void {
    const set = this.listeners.get(topic);
    if (!set) return;
    for (const fn of set) {
      fn(event);
    }
  }
}

export const realtimeStore = new RealtimeStore();
