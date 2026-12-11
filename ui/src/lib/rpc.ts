import { fromJson, type JsonObject } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient, type Interceptor } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { AdminService } from "$gen/ygg/admin/v1/admin_pb";
import { BackupService } from "$gen/ygg/backup/v1/backup_pb";
import { BulkIOService } from "$gen/ygg/bulkio/v1/bulkio_pb";
import { CollabService } from "$gen/ygg/collab/v1/collab_pb";
import { ConfigService } from "$gen/ygg/config/v1/config_pb";
import { CustomFieldService } from "$gen/ygg/customfield/v1/customfield_pb";
import { ErrorDetailSchema } from "$gen/ygg/err/v1/error_pb";
import { AuthService, IAMService } from "$gen/ygg/iam/v1/iam_pb";
import { ModuleRegistryService } from "$gen/ygg/modgrpc/v1/modgrpc_pb";
import { NotificationService } from "$gen/ygg/notify/v1/notify_pb";
import { PrivacyService } from "$gen/ygg/privacy/v1/privacy_pb";
import { ReportService } from "$gen/ygg/report/v1/report_pb";
import { ShellService } from "$gen/ygg/shell/v1/shell_pb";
import { TenantService } from "$gen/ygg/tenant/v1/tenant_pb";
import { FormSchemaSchema, GridSchemaSchema } from "$gen/ygg/ui/v1/schema_pb";
import { WebhookService } from "$gen/ygg/webhook/v1/webhook_pb";
import { WorkflowService } from "$gen/ygg/workflow/v1/workflow_pb";
import type { FieldErrorInfo, NormalizedRpcError, SchemaBundle } from "./contracts";
import { translate } from "./locale/i18n";

export const CLIENT_VERSION = "0.1.0";

const CSRF_COOKIE_NAME = "ygg_csrf";

let inMemoryAccessToken = "";
let inMemoryCsrfToken = "";

export interface ToastNotice {
  variant: "info" | "success" | "warning" | "danger";
  title: string;
  message?: string;
  traceId?: string;
  onRetry?: () => void | Promise<void>;
}

export interface HandleRpcErrorOptions {
  clearSession?: () => void;
  navigate?: (path: string) => void | Promise<void>;
  currentPath?: string;
  showToast?: (toast: ToastNotice) => void;
  onVersionConflict?: (err: NormalizedRpcError) => void;
  onRetry?: () => void | Promise<void>;
}

let defaultHandlers: HandleRpcErrorOptions = {};

export function configureRpcHandlers(handlers: HandleRpcErrorOptions): void {
  defaultHandlers = { ...handlers };
}

export function setAuthTokens(accessToken: string, csrfToken?: string): void {
  inMemoryAccessToken = accessToken;
  if (csrfToken !== undefined) {
    inMemoryCsrfToken = csrfToken;
  }
}

export function clearAuthTokens(): void {
  inMemoryAccessToken = "";
  inMemoryCsrfToken = "";
}

export function getAccessToken(): string {
  return inMemoryAccessToken;
}

/**
 * Reads CSRF token safely from in-memory login/refresh state or `document.cookie` (`ygg_csrf`).
 */
export function readCsrfToken(): string {
  if (inMemoryCsrfToken) {
    return inMemoryCsrfToken;
  }
  if (typeof document === "undefined" || typeof document.cookie !== "string") {
    return "";
  }
  const pairs = document.cookie.split(";");
  for (const rawPair of pairs) {
    const idx = rawPair.indexOf("=");
    if (idx <= 0) continue;
    const key = rawPair.slice(0, idx).trim();
    if (key === CSRF_COOKIE_NAME) {
      const rawVal = rawPair.slice(idx + 1).trim();
      try {
        return decodeURIComponent(rawVal);
      } catch {
        return rawVal;
      }
    }
  }
  return "";
}

function getApiBaseUrl(): string {
  const raw =
    (import.meta as { env?: Record<string, string | undefined> }).env?.VITE_API_BASE_URL ?? "/";
  const trimmed = raw.trim();
  if (!trimmed || trimmed === "/") return "/";
  return trimmed.replace(/\/+$/, "");
}

function buildApiUrl(path: string): string {
  const base = getApiBaseUrl();
  if (base === "/") return path;
  return `${base}${path}`;
}

export const yggAuthInterceptor: Interceptor = (next) => async (req) => {
  req.header.set("X-Ygg-Client-Version", CLIENT_VERSION);
  const csrf = readCsrfToken();
  if (csrf && !req.header.has("X-CSRF-Token")) {
    req.header.set("X-CSRF-Token", csrf);
  }
  if (inMemoryAccessToken && !req.header.has("Authorization")) {
    req.header.set("Authorization", `Bearer ${inMemoryAccessToken}`);
  }
  return await next(req);
};

export const transport = createConnectTransport({
  baseUrl: getApiBaseUrl(),
  interceptors: [yggAuthInterceptor],
  fetch: (input, init) =>
    globalThis.fetch(input, {
      ...init,
      credentials: "include",
    }),
});

export const authClient = createClient(AuthService, transport);
export const iamClient = createClient(IAMService, transport);
export const shellClient = createClient(ShellService, transport);
export const configClient = createClient(ConfigService, transport);
export const workflowClient = createClient(WorkflowService, transport);
export const notifyClient = createClient(NotificationService, transport);
export const adminClient = createClient(AdminService, transport);
export const tenantClient = createClient(TenantService, transport);
export const webhookClient = createClient(WebhookService, transport);
export const customFieldClient = createClient(CustomFieldService, transport);
export const bulkioClient = createClient(BulkIOService, transport);
export const collabClient = createClient(CollabService, transport);
export const reportClient = createClient(ReportService, transport);
export const privacyClient = createClient(PrivacyService, transport);
export const backupClient = createClient(BackupService, transport);
export const modgrpcClient = createClient(ModuleRegistryService, transport);

/**
 * Validates that a redirect target is a safe relative application path (starts with `/`,
 * never `//`, `/\`, control characters, or explicit URI schemes).
 */
export function isSafeRedirectPath(path: string): string {
  if (typeof path !== "string") return "/";
  const trimmed = path.trim();
  if (!trimmed || !trimmed.startsWith("/")) return "/";
  if (trimmed.startsWith("//") || trimmed.startsWith("/\\")) return "/";
  if (/[\r\n\0\\]/.test(trimmed)) return "/";
  try {
    const parsed = new URL(trimmed, "https://ygg.local");
    if (parsed.origin !== "https://ygg.local") return "/";
    if (!parsed.pathname.startsWith("/") || parsed.pathname.startsWith("//")) return "/";
    return `${parsed.pathname}${parsed.search}${parsed.hash}`;
  } catch {
    return "/";
  }
}

export type SchemaFetchResult =
  | { notModified: true }
  | { notModified: false; bundle: SchemaBundle };

function httpStatusToConnectCode(status: number): Code {
  switch (status) {
    case 400:
      return Code.InvalidArgument;
    case 401:
      return Code.Unauthenticated;
    case 403:
      return Code.PermissionDenied;
    case 404:
      return Code.NotFound;
    case 409:
      return Code.AlreadyExists;
    case 412:
      return Code.FailedPrecondition;
    case 429:
      return Code.ResourceExhausted;
    case 503:
    case 504:
      return Code.Unavailable;
    default:
      return Code.Internal;
  }
}

/**
 * Fetches a UI schema bundle (`FormSchema` + `GridSchema`) from the kernel schema HTTP endpoint
 * with `credentials: "include"`, `If-None-Match` ETag support, and strict protojson decoding.
 */
export async function fetchSchemaBundle(
  schemaName: string,
  accessToken?: string,
  etag?: string,
): Promise<SchemaFetchResult> {
  const headers = new Headers();
  headers.set("Accept", "application/json");
  headers.set("X-Ygg-Client-Version", CLIENT_VERSION);

  const token = accessToken ?? inMemoryAccessToken;
  if (token) {
    headers.set("Authorization", `Bearer ${token}`);
  }
  if (etag) {
    headers.set("If-None-Match", etag);
  }

  const res = await globalThis.fetch(buildApiUrl(`/api/ui/schemas/${encodeURIComponent(schemaName)}`), {
    method: "GET",
    headers,
    credentials: "include",
  });

  if (res.status === 304) {
    return { notModified: true };
  }

  if (!res.ok) {
    let payload: Record<string, unknown> = {};
    try {
      payload = (await res.json()) as Record<string, unknown>;
    } catch {
      payload = {};
    }
    const connectCode = httpStatusToConnectCode(res.status);
    const codeStr = typeof payload.code === "string" ? payload.code : defaultErrorCode(connectCode);
    const i18nKey =
      typeof payload.i18n_key === "string"
        ? payload.i18n_key
        : typeof payload.i18nKey === "string"
          ? payload.i18nKey
          : defaultI18nKey(connectCode);
    const traceId =
      typeof payload.trace_id === "string"
        ? payload.trace_id
        : typeof payload.traceId === "string"
          ? payload.traceId
          : res.headers.get("X-Trace-ID") ?? "";
    throw new ConnectError(
      codeStr,
      connectCode,
      res.headers,
      [
        {
          desc: ErrorDetailSchema,
          value: {
            code: codeStr,
            i18nKey,
            params: {},
            fieldErrors: [],
            traceId,
            retryable: connectCode === Code.Unavailable || connectCode === Code.ResourceExhausted,
          },
        },
      ],
    );
  }

  const body = (await res.json()) as {
    name?: string;
    etag?: string;
    form?: JsonObject;
    grid?: JsonObject;
  };

  const resolvedEtag = res.headers.get("ETag") || body.etag || "";
  const form = fromJson(FormSchemaSchema, body.form ?? {}, { ignoreUnknownFields: true });
  const grid = fromJson(GridSchemaSchema, body.grid ?? {}, { ignoreUnknownFields: true });

  return {
    notModified: false,
    bundle: {
      name: body.name || schemaName,
      etag: resolvedEtag,
      form,
      grid,
    },
  };
}

function defaultErrorCode(connectCode: Code): string {
  switch (connectCode) {
    case Code.InvalidArgument:
      return "VALIDATION_FAILED";
    case Code.Unauthenticated:
      return "UNAUTHENTICATED";
    case Code.PermissionDenied:
      return "PERMISSION_DENIED";
    case Code.NotFound:
      return "NOT_FOUND";
    case Code.AlreadyExists:
      return "ALREADY_EXISTS";
    case Code.FailedPrecondition:
      return "FAILED_PRECONDITION";
    case Code.ResourceExhausted:
      return "RATE_LIMITED";
    case Code.Unavailable:
      return "SERVICE_UNAVAILABLE";
    case Code.Internal:
      return "INTERNAL_ERROR";
    default:
      return Code[connectCode]?.toUpperCase() ?? "UNKNOWN";
  }
}

function defaultI18nKey(connectCode: Code): string {
  switch (connectCode) {
    case Code.InvalidArgument:
      return "err.validation.failed";
    case Code.Unauthenticated:
      return "err.iam.unauthenticated";
    case Code.PermissionDenied:
      return "err.iam.permission_denied";
    case Code.NotFound:
      return "err.resource.not_found";
    case Code.AlreadyExists:
      return "err.resource.already_exists";
    case Code.ResourceExhausted:
      return "err.resiliency.rate_limited";
    case Code.Unavailable:
      return "err.resiliency.unavailable";
    default:
      return "err.system.internal";
  }
}

/**
 * Parses any thrown ConnectError or unexpected error into a `NormalizedRpcError`,
 * preserving multi-error arrays per field (`Record<string, FieldErrorInfo[]>`, H-8)
 * and translating i18n keys cleanly.
 */
export function parseConnectError(err: unknown): NormalizedRpcError {
  const connectErr = ConnectError.from(err);
  const [detail] = connectErr.findDetails(ErrorDetailSchema);
  const fieldErrors: Record<string, FieldErrorInfo[]> = {};

  if (detail) {
    for (const fe of detail.fieldErrors) {
      const fieldKey = fe.field || "_";
      const params = { ...fe.params };
      const message = translate(fe.i18nKey, params, fe.message || fe.i18nKey || fe.code);
      const item: FieldErrorInfo = {
        field: fe.field,
        code: fe.code,
        i18nKey: fe.i18nKey,
        params,
        message,
      };
      if (!fieldErrors[fieldKey]) {
        fieldErrors[fieldKey] = [item];
      } else {
        fieldErrors[fieldKey].push(item);
      }
    }

    const code = detail.code || defaultErrorCode(connectErr.code);
    const msgI18n = detail.i18nKey || defaultI18nKey(connectErr.code);
    const params = { ...detail.params };
    const traceId = detail.traceId || connectErr.metadata.get("x-trace-id") || "";
    const summary = translate(msgI18n, params, connectErr.rawMessage || msgI18n || code);

    return {
      code,
      i18nKey: msgI18n,
      traceId,
      params,
      fieldErrors,
      retryable: detail.retryable,
      summary,
      connectCode: connectErr.code,
    };
  }

  const code = defaultErrorCode(connectErr.code);
  const msgI18n = defaultI18nKey(connectErr.code);
  const traceId = connectErr.metadata.get("x-trace-id") ?? "";
  const retryable =
    connectErr.code === Code.Unavailable || connectErr.code === Code.ResourceExhausted;
  const summary = translate(msgI18n, {}, connectErr.rawMessage || msgI18n);

  return {
    code,
    i18nKey: msgI18n,
    traceId,
    params: {},
    fieldErrors,
    retryable,
    summary,
    connectCode: connectErr.code,
  };
}

/**
 * Dispatches standardized UI error handling per `ERROR_CONTRACT.md` §5:
 * UNAUTHENTICATED -> clear session + `/login?redirectTo=...`,
 * PERMISSION_DENIED -> danger toast + traceId,
 * VERSION_CONFLICT -> reload dialog state,
 * retryable / SERVICE_UNAVAILABLE -> warning toast with Retry action + traceId,
 * INTERNAL_ERROR -> friendly message + traceId.
 */
export function handleRpcError(err: unknown, opts: HandleRpcErrorOptions = {}): NormalizedRpcError {
  const norm = parseConnectError(err);
  const clearSession = opts.clearSession ?? defaultHandlers.clearSession;
  const navigate = opts.navigate ?? defaultHandlers.navigate;
  const showToast = opts.showToast ?? defaultHandlers.showToast;
  const onVersionConflict = opts.onVersionConflict ?? defaultHandlers.onVersionConflict;
  const onRetry = opts.onRetry ?? defaultHandlers.onRetry;

  if (norm.code === "UNAUTHENTICATED" || norm.connectCode === Code.Unauthenticated) {
    clearAuthTokens();
    clearSession?.();
    const rawCurrent =
      opts.currentPath ??
      (typeof window !== "undefined" ? `${window.location.pathname}${window.location.search}` : "/");
    const safeRedirect = isSafeRedirectPath(rawCurrent);
    const target =
      safeRedirect && !safeRedirect.startsWith("/login")
        ? `/login?redirectTo=${encodeURIComponent(safeRedirect)}`
        : "/login";
    void navigate?.(target);
    return norm;
  }

  if (norm.code === "PERMISSION_DENIED" || norm.connectCode === Code.PermissionDenied) {
    showToast?.({
      variant: "danger",
      title: translate("err.iam.permission_denied"),
      message: norm.summary !== translate("err.iam.permission_denied") ? norm.summary : undefined,
      traceId: norm.traceId,
    });
    return norm;
  }

  if (norm.code === "VERSION_CONFLICT") {
    onVersionConflict?.(norm);
    return norm;
  }

  if (
    norm.retryable ||
    norm.code === "SERVICE_UNAVAILABLE" ||
    norm.connectCode === Code.Unavailable
  ) {
    showToast?.({
      variant: "warning",
      title: norm.summary,
      traceId: norm.traceId,
      onRetry,
    });
    return norm;
  }

  if (norm.code === "INTERNAL_ERROR" || norm.connectCode === Code.Internal) {
    showToast?.({
      variant: "danger",
      title: translate("err.system.internal"),
      message: norm.summary !== translate("err.system.internal") ? norm.summary : undefined,
      traceId: norm.traceId,
    });
    return norm;
  }

  if (norm.code === "VALIDATION_FAILED" && Object.keys(norm.fieldErrors).length > 0) {
    return norm;
  }

  showToast?.({
    variant: "danger",
    title: norm.summary,
    traceId: norm.traceId,
  });
  return norm;
}
