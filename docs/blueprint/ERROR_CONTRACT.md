# Yggdrasil Engine — Error Contract & Handling Specification

Dokumen ini melengkapi **ADR-017** di `ARCHITECTURE.md` dan `ENGINEERING_RULES.md` §2.3 sebagai spesifikasi tunggal penanganan error ujung-ke-ujung (PostgreSQL → Go Kernel → ConnectRPC → UI Kit Svelte 5).

---

## 1. Struktur Payload Error (`ygg.err.v1.ErrorDetail`)
Seluruh error ConnectRPC yang dikembalikan ke client wajib menyertakan `google.rpc.Status` / Connect `ErrorDetail` bertipe `ygg.err.v1.ErrorDetail`:

| Field | Tipe | Deskripsi |
|---|---|---|
| `code` | `string` | Kode error stabil berformat `SCREAMING_SNAKE_CASE` (mis. `VALIDATION_FAILED`, `VERSION_CONFLICT`) |
| `i18n_key` | `string` | Kunci terjemahan ICU MessageFormat (mis. `err.iam.permission_denied`) |
| `params` | `map<string, string>` | Parameter interpolasi untuk `i18n_key` (tanpa PII/secret) |
| `field_errors` | `repeated FieldErrorInfo` | Daftar error per-field: `field` (path request-agnostik), `code`, `i18n_key`, `params` |
| `trace_id` | `string` | Trace ID OpenTelemetry (`1..64` ASCII aman) untuk korelasi log `slog` |
| `retryable` | `bool` | `true` jika aman di-retry otomatis/manual oleh client (dengan idempotency key) |

> [!CAUTION]
> Dilarang mengembalikan pesan error SQL mentah, nama tabel/policy RLS, stack trace, atau detail internal ke `message`, `params`, maupun `field_errors`. Seluruh detail internal hanya dicatat ke `slog.ErrorContext` bersama `trace_id`.

---

## 2. Katalog Kode Error Baku & Mapping ConnectRPC

| Connect Code | `ErrorDetail.code` | `i18n_key` Default | `retryable` | Sumber Umum |
|---|---|---|---|---|
| `InvalidArgument` | `VALIDATION_FAILED` | `err.validation.failed` | `false` | `protovalidate`, validasi domain, JSON/Decimal coercion |
| `Unauthenticated` | `UNAUTHENTICATED` | `err.iam.unauthenticated` | `false` | Session/JWT tidak ada, kedaluwarsa, atau dicabut |
| `PermissionDenied` | `PERMISSION_DENIED` | `err.iam.permission_denied` | `false` | Cedar `forbid` / default-deny, atau RLS `42501` |
| `NotFound` | `NOT_FOUND` | `err.resource.not_found` | `false` | Entitas tidak ada, ter-soft-delete, atau di luar tenant |
| `AlreadyExists` | `ALREADY_EXISTS` | `err.resource.already_exists` | `false` | Duplikat unique key (`23505`) |
| `FailedPrecondition` | `VERSION_CONFLICT` | `err.concurrency.version_conflict` | `false` | Optimistic locking (`version` tidak cocok) |
| `FailedPrecondition` | `REFERENCE_IN_USE` | `err.integrity.reference_in_use` | `false` | `ReferenceRegistry` memblokir hard delete (`#28`) |
| `FailedPrecondition` | `INVALID_STATE_TRANSITION` | `err.workflow.invalid_transition` | `false` | Transisi state machine tidak sah |
| `ResourceExhausted` | `RATE_LIMITED` / `QUOTA_EXCEEDED` | `err.resiliency.rate_limited` | `true` | Rate limiter / kuota tenant |
| `Unavailable` | `SERVICE_UNAVAILABLE` | `err.resiliency.unavailable` | `true` | Circuit breaker open / DB sementara tak terjangkau |
| `Internal` | `INTERNAL_ERROR` | `err.system.internal` | `false` | Bug tak terduga, panic recovery, `25P02` aborted tx |

---

## 3. Mapping Otomatis Error PostgreSQL (`pgconn.PgError`) di `kernel/errcontract`
Interceptor / mapper di `kernel/errcontract` memetakan `pgx.ErrNoRows` dan `*pgconn.PgError` secara seragam:
- `pgx.ErrNoRows` → `NotFound` (`NOT_FOUND`)
- `23505` (`unique_violation`) → `AlreadyExists` (`ALREADY_EXISTS`), memetakan constraint yang terdaftar ke `field_errors[]` tanpa membocorkan nama schema/index internal.
- `23503` (`foreign_key_violation`) → `FailedPrecondition` (`REFERENCE_IN_USE` / `INVALID_REFERENCE`)
- `42501` (`insufficient_privilege` / RLS violation) → `PermissionDenied` (`PERMISSION_DENIED`)
- `40001` (`serialization_failure`) & `40P01` (`deadlock_detected`) → `Aborted` / `Unavailable` dengan `retryable = true`
- `25P02` (`in_failed_sql_transaction`) → pastikan `TxManager` selalu rollback, lalu kembalikan `Internal` (`INTERNAL_ERROR`, `retryable = false`) + log `slog`.

---

## 4. Aturan Implementasi Go (`kernel/errcontract`)
1. **Generik & Request-Agnostik:** Resolusi path `field_errors[]` dari `protovalidate.ValidationError` tidak boleh men-hardcode nama field wrapper (perbaikan `H-7` Spike 4). Gunakan aturan konvensi field top-level/nested yang generik.
2. **Immutable `WithDetail`:** Di ConnectRPC v2, selalu lakukan assignment ulang `cErr = cErr.WithDetail(detail)` (atau buat via helper `errcontract.ToConnectError(ctx, err)`). Jika `NewErrorDetail` gagal, catat ke `slog` (jangan diabaikan diam-diam).
3. **Interceptor Wajib:** Pasang ConnectRPC server interceptor untuk `panic` recovery + `errcontract.ToConnectError` secara global pada semua service.

---

## 5. Aturan Penanganan Error di UI Kit (`ui/`)
1. **Client Interceptor (`rpc.ts`):** Parse `ErrorDetail`, kumpulkan `field_errors[]` sebagai **array per field** (`Record<string, FieldErrorInfo[]>` — perbaikan `H-8` Spike 4), dan terjemahkan `i18n_key` dengan fallback pesan aman.
2. **Pemetaan Tampilan per Jenis Error:**
   - `VALIDATION_FAILED` → sorot border merah & tampilkan seluruh `field_errors[]` tepat di bawah masing-masing input di `DynamicForm`.
   - `UNAUTHENTICATED` → bersihkan state sesi lokal dan arahkan ke `/login` (simpan `redirectTo`).
   - `PERMISSION_DENIED` → tampilkan Toast/Alert error + tampilkan `trace_id` yang bisa disalin.
   - `VERSION_CONFLICT` → tampilkan banner/dialog konfirmasi *"Data telah diperbarui pengguna lain — Muat ulang data terbaru"*.
   - `retryable == true` / `Unavailable` → tampilkan Toast dengan tombol **Coba Lagi** + kode `trace_id`.
   - `INTERNAL_ERROR` → tampilkan pesan generik ramah pengguna + `trace_id` untuk lapor ke admin.
3. **Frontend Error Boundary:** Sediakan `+error.svelte` di App Shell SvelteKit + global `unhandledrejection` handler agar UI tidak pernah layar putih.
