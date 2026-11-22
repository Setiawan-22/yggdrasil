import { Code, ConnectError } from "@connectrpc/connect";
import { ErrorDetailSchema } from "$gen/ygg/err/v1/error_pb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  authClient,
  clearAuthTokens,
  CLIENT_VERSION,
  fetchSchemaBundle,
  handleRpcError,
  isSafeRedirectPath,
  parseConnectError,
  readCsrfToken,
  setAuthTokens,
  type ToastNotice,
} from "./rpc";
import { setActiveLocale } from "./locale/i18n";

describe("rpc.ts contract & error handling", () => {
  beforeEach(() => {
    clearAuthTokens();
    setActiveLocale("en-US");
    document.cookie = "ygg_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/";
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("adds credentials:include, X-Ygg-Client-Version, X-CSRF-Token, and Bearer token via ConnectRPC transport", async () => {
    document.cookie = "ygg_csrf=csrf-cookie-123; path=/";
    setAuthTokens("jwt-access-abc");

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({}), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    await authClient.me({});

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    const [, init] = fetchSpy.mock.calls[0];
    expect(init?.credentials).toBe("include");
    const headers = new Headers(init?.headers);
    expect(headers.get("X-Ygg-Client-Version")).toBe(CLIENT_VERSION);
    expect(headers.get("X-CSRF-Token")).toBe("csrf-cookie-123");
    expect(headers.get("Authorization")).toBe("Bearer jwt-access-abc");
  });

  it("reads CSRF token safely from memory or cookie", () => {
    document.cookie = "other=1; path=/";
    document.cookie = "ygg_csrf=cookie%2Dcsrf; path=/";
    document.cookie = "another=2; path=/";
    expect(readCsrfToken()).toBe("cookie-csrf");
    setAuthTokens("tok", "mem-csrf");
    expect(readCsrfToken()).toBe("mem-csrf");
  });

  it("validates safe redirect paths and blocks open redirects", () => {
    expect(isSafeRedirectPath("/view/tickets?status=open")).toBe("/view/tickets?status=open");
    expect(isSafeRedirectPath("/select-tenant")).toBe("/select-tenant");
    expect(isSafeRedirectPath("")).toBe("/");
    expect(isSafeRedirectPath("https://evil.example/phish")).toBe("/");
    expect(isSafeRedirectPath("//evil.example/phish")).toBe("/");
    expect(isSafeRedirectPath("/\\evil.example")).toBe("/");
    expect(isSafeRedirectPath("javascript:alert(1)")).toBe("/");
    expect(isSafeRedirectPath("/ok\r\nInjected: 1")).toBe("/");
  });

  it("fetches schema bundles with ETag 304 and protojson decoding", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          name: "helpdesk.v1.Ticket",
          etag: '"s-etag-1"',
          form: {
            name: "helpdesk.v1.Ticket",
            fields: [
              {
                name: "title",
                jsonName: "title",
                number: 1,
                protoType: "string",
                label: "Title",
                widget: "text",
                order: 1,
                group: "general",
                required: true,
              },
            ],
          },
          grid: {
            name: "helpdesk.v1.Ticket",
            columns: [
              {
                name: "title",
                jsonName: "title",
                protoType: "string",
                label: "Title",
                widget: "text",
                order: 1,
                width: 240,
                sortable: true,
                filterable: true,
              },
            ],
          },
        }),
        {
          status: 200,
          headers: { "Content-Type": "application/json", ETag: '"s-etag-1"' },
        },
      ),
    );

    const first = await fetchSchemaBundle("helpdesk.v1.Ticket", "tok-1");
    expect(first.notModified).toBe(false);
    if (!first.notModified) {
      expect(first.bundle.name).toBe("helpdesk.v1.Ticket");
      expect(first.bundle.etag).toBe('"s-etag-1"');
      expect(first.bundle.form.fields).toHaveLength(1);
      expect(first.bundle.grid.columns[0].sortable).toBe(true);
    }

    fetchSpy.mockResolvedValueOnce(new Response(null, { status: 304 }));
    const second = await fetchSchemaBundle("helpdesk.v1.Ticket", "tok-1", '"s-etag-1"');
    expect(second).toEqual({ notModified: true });
    const secondHeaders = new Headers(fetchSpy.mock.calls[1][1]?.headers);
    expect(secondHeaders.get("If-None-Match")).toBe('"s-etag-1"');
  });

  it("collects multiple FieldErrorInfo items per field (H-8 fix) and translates keys", () => {
    const cErr = new ConnectError("validation failed", Code.InvalidArgument, undefined, [
      {
        desc: ErrorDetailSchema,
        value: {
          code: "VALIDATION_FAILED",
          i18nKey: "err.validation.failed",
          params: { count: "2" },
          traceId: "trc-val-001",
          retryable: false,
          fieldErrors: [
            {
              field: "title",
              code: "string.min_len",
              i18nKey: "err.validation.min_len",
              params: { field: "title" },
              message: "too short",
            },
            {
              field: "title",
              code: "custom.pattern",
              i18nKey: "err.custom.title_format",
              params: {},
              message: "must start with uppercase",
            },
          ],
        },
      },
    ]);

    const parsed = parseConnectError(cErr);
    expect(parsed.code).toBe("VALIDATION_FAILED");
    expect(parsed.traceId).toBe("trc-val-001");
    expect(parsed.summary).toBe("Validation failed (2 errors).");
    expect(parsed.fieldErrors.title).toHaveLength(2);
    expect(parsed.fieldErrors.title[0].message).toBe("Field title is too short.");
    expect(parsed.fieldErrors.title[1].message).toBe("must start with uppercase");
  });

  it("handles UNAUTHENTICATED, PERMISSION_DENIED, VERSION_CONFLICT, SERVICE_UNAVAILABLE, and INTERNAL_ERROR", () => {
    const toasts: ToastNotice[] = [];
    const clearSession = vi.fn();
    const navigate = vi.fn();
    const onVersionConflict = vi.fn();
    const onRetry = vi.fn();

    // 1. UNAUTHENTICATED
    setAuthTokens("secret-jwt", "csrf");
    handleRpcError(
      new ConnectError("unauthenticated", Code.Unauthenticated, undefined, [
        {
          desc: ErrorDetailSchema,
          value: {
            code: "UNAUTHENTICATED",
            i18nKey: "err.iam.unauthenticated",
            params: {},
            fieldErrors: [],
            traceId: "trc-unauth",
            retryable: false,
          },
        },
      ]),
      { clearSession, navigate, currentPath: "/view/tickets?tab=open" },
    );
    expect(clearSession).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalledWith("/login?redirectTo=%2Fview%2Ftickets%3Ftab%3Dopen");

    // 2. PERMISSION_DENIED
    handleRpcError(
      new ConnectError("denied", Code.PermissionDenied, undefined, [
        {
          desc: ErrorDetailSchema,
          value: {
            code: "PERMISSION_DENIED",
            i18nKey: "err.iam.permission_denied",
            params: {},
            fieldErrors: [],
            traceId: "trc-perm-1",
            retryable: false,
          },
        },
      ]),
      { showToast: (t) => toasts.push(t) },
    );
    expect(toasts.at(-1)).toMatchObject({
      variant: "danger",
      traceId: "trc-perm-1",
    });

    // 3. VERSION_CONFLICT
    handleRpcError(
      new ConnectError("conflict", Code.FailedPrecondition, undefined, [
        {
          desc: ErrorDetailSchema,
          value: {
            code: "VERSION_CONFLICT",
            i18nKey: "err.concurrency.version_conflict",
            params: {},
            fieldErrors: [],
            traceId: "trc-ver-1",
            retryable: false,
          },
        },
      ]),
      { onVersionConflict },
    );
    expect(onVersionConflict).toHaveBeenCalledWith(
      expect.objectContaining({ code: "VERSION_CONFLICT", traceId: "trc-ver-1" }),
    );

    // 4. Retryable SERVICE_UNAVAILABLE
    handleRpcError(
      new ConnectError("unavailable", Code.Unavailable, undefined, [
        {
          desc: ErrorDetailSchema,
          value: {
            code: "SERVICE_UNAVAILABLE",
            i18nKey: "err.resiliency.unavailable",
            params: {},
            fieldErrors: [],
            traceId: "trc-unavail-1",
            retryable: true,
          },
        },
      ]),
      { showToast: (t) => toasts.push(t), onRetry },
    );
    expect(toasts.at(-1)).toMatchObject({
      variant: "warning",
      traceId: "trc-unavail-1",
      onRetry,
    });

    // 5. INTERNAL_ERROR
    handleRpcError(
      new ConnectError("boom", Code.Internal, undefined, [
        {
          desc: ErrorDetailSchema,
          value: {
            code: "INTERNAL_ERROR",
            i18nKey: "err.system.internal",
            params: {},
            fieldErrors: [],
            traceId: "trc-int-1",
            retryable: false,
          },
        },
      ]),
      { showToast: (t) => toasts.push(t) },
    );
    expect(toasts.at(-1)).toMatchObject({
      variant: "danger",
      title: "An internal error occurred.",
      traceId: "trc-int-1",
    });
  });
});
