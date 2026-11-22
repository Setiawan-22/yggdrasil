export type ToastVariant = "info" | "success" | "warning" | "danger";

export interface ToastInput {
  variant: ToastVariant;
  title: string;
  message?: string;
  traceId?: string;
  durationMs?: number;
  onRetry?: () => void | Promise<void>;
}

export interface ToastItem extends ToastInput {
  id: string;
}

class ToastStore {
  items = $state<ToastItem[]>([]);
  private timers = new Map<string, ReturnType<typeof setTimeout>>();
  private seq = 0;

  show(input: ToastInput): string {
    this.seq += 1;
    const id = `ygg-toast-${this.seq}`;
    const item: ToastItem = { ...input, id };
    this.items = [...this.items, item];

    const duration =
      input.durationMs !== undefined
        ? input.durationMs
        : input.onRetry || input.variant === "danger"
          ? 9000
          : 5000;

    if (duration > 0) {
      const timer = setTimeout(() => {
        this.dismiss(id);
      }, duration);
      this.timers.set(id, timer);
    }

    return id;
  }

  success(title: string, message?: string, traceId?: string): string {
    return this.show({ variant: "success", title, message, traceId });
  }

  info(title: string, message?: string, traceId?: string): string {
    return this.show({ variant: "info", title, message, traceId });
  }

  warning(
    title: string,
    message?: string,
    traceId?: string,
    onRetry?: () => void | Promise<void>,
  ): string {
    return this.show({ variant: "warning", title, message, traceId, onRetry });
  }

  danger(
    title: string,
    message?: string,
    traceId?: string,
    onRetry?: () => void | Promise<void>,
  ): string {
    return this.show({ variant: "danger", title, message, traceId, onRetry });
  }

  dismiss(id: string): void {
    const timer = this.timers.get(id);
    if (timer !== undefined) {
      clearTimeout(timer);
      this.timers.delete(id);
    }
    this.items = this.items.filter((item) => item.id !== id);
  }

  clear(): void {
    for (const timer of this.timers.values()) {
      clearTimeout(timer);
    }
    this.timers.clear();
    this.items = [];
  }
}

export const toastStore = new ToastStore();
