# Spike 4 — Protobuf UI Options → ConnectRPC v2 + Svelte 5 `DynamicForm`

Validates Yggdrasil's schema-driven UI architecture end-to-end: `.proto` is the single source of truth for validation (`buf.validate`), UI metadata (`(ygg.ui.v1.field)`), and standardized errors (`ygg.err.v1.ErrorDetail`), driving a Go ConnectRPC v2 backend and a Svelte 5 + Tailwind v4 + Bits UI `DynamicForm` with zero hand-written per-field UI glue.

## Architecture

- **Protobuf Contracts (`proto/`)**:
  - `proto/ygg/ui/v1/options.proto`: `FieldUIOptions` (`label`, `i18n_key`, `widget`, `order`, `group`, `readonly`, `hidden`, `placeholder`, `required`) extending `google.protobuf.FieldOptions` at tag `50001`.
  - `proto/ygg/ui/v1/schema.proto`: `EnumOption`, `FieldSchema`, `FormSchema`.
  - `proto/ygg/err/v1/error.proto`: `FieldError` (`field`, `code`, `i18n_key`, `params`, `message`) and `ErrorDetail` (`code`, `i18n_key`, `params`, `field_errors`, `trace_id`, `retryable`).
  - `proto/demo/v1/ticket.proto`: `TicketPriority` enum, `Ticket` message covering `string` (`id` readonly+hidden, `title`, `description`), `enum` (`priority`), `bool` (`is_escalated`), `int32` (`estimated_hours`), `string` decimal (`estimated_cost`), and `google.protobuf.Timestamp` (`due_at`), annotated with `buf.validate` rules and `(ygg.ui.v1.field)` metadata across groups (`basic`, `classification`, `schedule`), plus `TicketService` (`GetTicketSchema`, `CreateTicket`).
- **Go Backend (`internal/`, `cmd/server/`)**:
  - `internal/uischema/reader.go`: Inspects `protoreflect.MessageDescriptor`, `uiv1.E_Field`, and `protovalidate.ResolveFieldRules(fd)` to emit `*uiv1.FormSchema` sorted by `(order, number)` (plus `ExportJSON` helper).
  - `internal/errcontract/mapper.go`: Maps `*protovalidate.ValidationError` to `connect.CodeInvalidArgument` + `ygg.err.v1.ErrorDetail` (`field_errors[]` with `"ticket."` prefix stripped to match `FieldSchema.name`, plus `trace_id`), and sanitizes unexpected internal errors to `connect.CodeInternal` without leaking raw error text.
  - `internal/ticket/service.go`: ConnectRPC v2 `TicketServiceHandler` using `protovalidate`, `proto.CloneOf` (preserves added `.proto` fields automatically), and structured JSON `log/slog` with `trace_id`, `tenant_id`, and `user_id` (no PII/secrets).
  - `cmd/server/main.go`: HTTP server on `:8080` (`connect.NewServer()`, `connecthttp.Mount`, `connectrpc.com/cors` allowing `http://localhost:5173`).
- **Svelte 5 Frontend (`web/`)**:
  - Svelte 5 Runes only (`$props`, `$state`, `$derived`, `$derived.by`, `$effect`, `untrack`), `{#snippet}` + `{#if ...}{:else if ...}` (zero `<svelte:component>`, zero Svelte 4 syntax).
  - Tailwind v4 + `--ygg-*` CSS variables in `src/styles/tokens.css` (`:root` + `[data-theme="dark"]`, zero hex/rgb literals in `.svelte` files).
  - Bits UI primitives (`Button`, `Checkbox`, `Label`, `Select`, `Switch`).
  - Generated ConnectRPC v2 client (`src/lib/rpc.ts`) using `fromJson(CreateTicketRequestSchema, ...)` and `ConnectError.from(err).findDetails(ErrorDetailSchema)` (zero raw `fetch()` calls).
  - Safe fallback text input when an unknown `widget` name is returned.

## Commands & Verification

### 1. Buf Lint & Codegen
```pwsh
cd spikes/04-proto-ui
buf dep update
buf lint
buf generate
```
- Verified exit code `0` with zero warnings or errors.

### 2. Go Vet & Tests
```pwsh
$env:PATH = "C:\Program Files\Go\bin;C:\Users\rahmat\go\bin;" + $env:PATH
cd spikes/04-proto-ui
go vet ./...
go test -count=1 -v ./...
```
- `go vet ./...`: exit `0`.
- `go test -count=1 -v ./...`: all 11 tests across `internal/errcontract` (2), `internal/ticket` (5), and `internal/uischema` (4, including synthetic `descriptorpb.FileDescriptorProto` edge cases) passed.
- *Environment caveat*: `go test -race` could not execute on this Windows host because `CGO_ENABLED=0` and no `gcc` C compiler is installed on `%PATH%`.

### 3. Frontend Type Check & Production Build
```pwsh
cd spikes/04-proto-ui/web
pnpm install
pnpm check
pnpm build
```
- `pnpm check` (`svelte-check`): `0 errors and 0 warnings`.
- `pnpm build` (`vite build`): succeeded cleanly.

### 4. Live Browser E2E (`playwright-core` + Headless Chrome)
```pwsh
cd spikes/04-proto-ui/web
pnpm e2e
```
`scripts/e2e-verify.mjs` launches the Go server (`:8080`) and Vite dev server (`:5173`), opens headless Chrome, and verifies:
1. `GetTicketSchema` renders all visible `Ticket` fields sorted by `order` inside `basic`, `classification`, and `schedule` groups; hidden field `id` is omitted (`count === 0`).
2. `--ygg-*` CSS tokens resolve and `[data-testid="theme-toggle"]` switches `data-theme="dark"`.
3. Submitting invalid data returns ConnectRPC `INVALID_ARGUMENT` with `ErrorDetail` (`trace_id` present) and renders `[data-error-for=...]` messages beneath `title`, `priority`, `estimated_hours`, `estimated_cost`, and `due_at`.
4. Submitting valid data returns HTTP 200 and renders the created ticket JSON with server-assigned `id` and `trace_id`, with zero unexpected console or page errors.

### 5. Single Source of Truth Contract (`.proto` + `buf generate` → Go + ConnectRPC TS)

Spike 4's workflow is strictly **`.proto` + `buf generate` → Go + ConnectRPC TS**:
- Adding a field to `proto/demo/v1/ticket.proto` and running `buf generate` updates both `gen/go/demo/v1/ticket.pb.go` (Go descriptor + `protovalidate` + `proto.CloneOf`) and `web/src/gen/demo/v1/ticket_pb.ts` (`TicketSchema` / `CreateTicketRequestSchema`). Zero manual edits to `.svelte`, `.ts`, or `.go` handler files are required.
- Conversely, skipping `buf generate` after a schema change leaves `web/src/gen/demo/v1/ticket_pb.ts` without the new field descriptor. In `web/src/lib/rpc.ts`, `buildCreateTicketRequest` checks incoming `ticketJson` keys against `TicketSchema.fields` (`name` and `jsonName`), emits an explicit `console.warn` instructing developers to run `buf generate` if any key is missing from the compiled descriptor, and uses `fromJson(CreateTicketRequestSchema, { ticket: ticketJson }, { ignoreUnknownFields: true })` so `.proto` + `buf generate` remains the Single Source of Truth.

### 6. Add-1-Field Schema Extension Proof
Verified by temporarily adding `string department = 9` with `(buf.validate.field).required = true` and `(ygg.ui.v1.field)` (`group: "basic"`, `order: 25`) to `proto/demo/v1/ticket.proto`:
1. Ran `buf lint && buf generate` with **zero edits** to any `.svelte`, `.ts`, or `.go` handler file.
2. Ran `EXPECT_EXTRA_FIELD=department pnpm e2e` (`scripts/e2e-verify.mjs` restarted Go + Vite).
3. Verified `department` automatically rendered in the `basic` group in headless Chrome, accepted `"platform-ops"`, submitted via ConnectRPC `fromJson`, and echoed back in the `CreateTicketResponse` (`status: PASS`, `extraFieldVerified: "department"`).
4. Reverted the temporary `department` field and re-ran `buf lint`, `buf generate`, `go vet ./...`, `go test -count=1 -v ./...`, `pnpm check`, `pnpm build`, and `pnpm e2e` on the clean codebase.
