export type SupportedLocale = "en-US" | "id-ID";

const LOCALE_STORAGE_KEY = "ygg-locale";
const DEFAULT_LOCALE: SupportedLocale = "en-US";

const DEFAULT_MESSAGES: Record<string, Record<string, string>> = {
  "en-US": {
    // Error contract & Go kernel keys (matching kernel/locale/i18n.go + kernel/*)
    "err.validation.failed":
      "Validation failed ({count, plural, one {# error} other {# errors}}).",
    "err.validation.required": "Field {field} is required.",
    "err.validation.min_len": "Field {field} is too short.",
    "err.validation.max_len": "Field {field} is too long.",
    "err.validation.string.min_len": "Field {field} is too short.",
    "err.validation.string.max_len": "Field {field} is too long.",
    "err.validation.string.email": "Field {field} must be a valid email address.",
    "err.validation.string.pattern": "Field {field} does not match the required format.",
    "err.validation.string.uuid": "Field {field} must be a valid UUID.",
    "err.validation.invalid_decimal": "Field {field} must be a valid decimal number.",
    "err.validation.division_by_zero": "Division by zero is not allowed.",
    "err.validation.precision_exceeded":
      "Amount exceeds minor unit precision ({scale}) for {currency}.",
    "err.validation.out_of_range": "Value is out of supported range.",
    "err.validation.unsupported_currency": "Currency {currency} is not supported.",
    "err.validation.invalid_timestamp": "Invalid timestamp format.",
    "err.validation.invalid_timezone": "Invalid IANA timezone.",
    "err.validation.invalid_trace_id": "Invalid trace identifier.",
    "err.validation.invalid_version": "Invalid version number.",
    "err.validation.min_items": "Too few items provided.",
    "err.validation.max_items": "Too many items provided.",
    "err.validation.min_value": "Value is below the minimum allowed.",
    "err.validation.tenant_mismatch": "Tenant context mismatch.",

    "err.iam.unauthenticated": "Authentication is required.",
    "err.iam.permission_denied": "You do not have permission to perform this action.",
    "err.iam.invalid_credentials": "Invalid email or password.",
    "err.iam.account_inactive": "Your account is inactive.",
    "err.iam.tenant_access_denied": "You do not have access to this tenant.",
    "err.iam.tenant_suspended": "This tenant is currently suspended.",
    "err.iam.invalid_refresh_token": "Session refresh token is invalid or expired.",
    "err.iam.token_expired": "Authentication token has expired.",
    "err.iam.csrf_invalid": "Security token validation failed. Please refresh and try again.",
    "err.iam.org_unit_not_found": "Organization unit was not found.",

    "err.resource.not_found": "The requested resource was not found.",
    "err.resource.already_exists": "The resource already exists.",
    "err.tenant.not_found": "Tenant was not found.",
    "err.file.not_found": "The requested file was not found.",
    "err.concurrency.version_conflict":
      "Data has been updated by another user. Reload the latest version.",
    "err.integrity.reference_in_use":
      "{target_entity} cannot be deleted because it is referenced by {count, plural, one {# other record} other {# other records}}.",
    "err.workflow.invalid_transition": "The requested state transition is not allowed.",
    "err.resiliency.rate_limited": "Too many requests. Please try again later.",
    "err.resiliency.unavailable": "Service is temporarily unavailable. Please try again.",
    "err.system.internal": "An internal error occurred.",
    "err.storage.invalid_object_key": "Invalid storage object key.",

    "err.user.email_exists": "An account with this email already exists.",
    "err.tenant.slug_exists": "This tenant slug is already in use.",
    "err.org_unit.code_exists": "This organization unit code already exists.",
    "err.group.code_exists": "This group code already exists.",
    "err.membership.already_exists": "User is already a member of this tenant.",
    "err.role.code_exists": "This role code already exists.",
    "err.cedar_policy.policy_id_exists": "This policy ID already exists.",
    "err.service_account.name_exists": "This service account name already exists.",
    "err.outbox.duplicate_idempotency_key": "Duplicate idempotency key.",
    "err.file.object_key_exists": "This file object key already exists.",
    "err.ticket.duplicate_number": "Duplicate ticket number.",

    "err.query.duplicate_sort_field": "Duplicate sort field specified.",
    "err.query.invalid_cursor": "Invalid pagination cursor.",
    "err.query.invalid_filter_field": "Filter field is not allowed.",
    "err.query.invalid_filter_value": "Invalid filter value.",
    "err.query.invalid_operator": "Invalid filter operator.",
    "err.query.invalid_sort_direction": "Invalid sort direction.",
    "err.query.invalid_sort_field": "Sort field is not allowed.",
    "err.query.search_not_supported": "Search is not supported on this resource.",
    "err.query.unsupported_operator": "Unsupported filter operator.",

    // App Shell & UI Kit labels
    "shell.powered_by": "Powered by Yggdrasil",
    "shell.workspace_selection": "Workspace Selection",
    "shell.select_tenant_branch": "Select Organization & Branch",
    "shell.select_tenant_subtitle": "Choose an organization and branch to continue",
    "shell.switch_tenant": "Switch organization / branch",
    "shell.collapse_sidebar": "Collapse sidebar",
    "shell.expand_sidebar": "Expand sidebar",
    "shell.navigation": "Navigation",
    "shell.sync.online": "Synced",
    "shell.sync.syncing": "Syncing",
    "shell.sync.offline": "Offline",
    "shell.sync.stale": "Cached",
    "shell.theme.toggle": "Toggle color theme",
    "shell.theme.light": "Light theme",
    "shell.theme.dark": "Dark theme",
    "shell.locale.switch": "Switch language",
    "shell.user.sign_out": "Sign out",
    "shell.user.switch_workspace": "Switch workspace",
    "shell.version_conflict.title": "Version Conflict",
    "shell.version_conflict.description":
      "Data has been updated by another user. Reload the latest version to continue.",
    "shell.version_conflict.reload": "Reload latest",
    "shell.version_conflict.dismiss": "Dismiss",
    "shell.force_update.title": "Client Update Required",
    "shell.force_update.description":
      "A newer version of Yggdrasil is required ({minVersion}). Please reload your browser.",

    "auth.login.title": "Sign in to Yggdrasil Engine",
    "auth.login.subtitle": "Enter your credentials to access your workspace",
    "auth.login.email": "Email",
    "auth.login.email_placeholder": "you@company.com",
    "auth.login.password": "Password",
    "auth.login.password_show": "Show password",
    "auth.login.password_hide": "Hide password",
    "auth.login.tenant_slug": "Organization slug (optional)",
    "auth.login.tenant_slug_placeholder": "e.g. nusantara-retail",
    "auth.login.submit": "Sign In",
    "auth.login.submitting": "Signing in...",
    "auth.login.security_note": "Protected by encrypted session",
    "auth.select_tenant.no_memberships": "No active organization memberships were found for your account.",
    "auth.select_tenant.continue": "Open workspace",
    "auth.select_tenant.org_unit_optional": "Branch / Org Unit ID (optional)",

    "ui.action.save": "Save",
    "ui.action.cancel": "Cancel",
    "ui.action.close": "Close",
    "ui.action.retry": "Retry",
    "ui.action.dismiss": "Dismiss",
    "ui.action.copy": "Copy",
    "ui.action.copied": "Copied",
    "ui.action.reload": "Reload",
    "ui.action.back_home": "Back to Home",
    "ui.action.open_detail": "Open Detail",
    "ui.action.edit": "Edit",
    "ui.action.delete": "Delete",
    "ui.action.print": "Print",
    "ui.action.export_csv": "Export CSV",
    "ui.readonly": "READONLY",
    "ui.empty.default_title": "No data available",
    "ui.dropzone.prompt": "Drag & drop files here, or browse",
    "ui.view.builtin_fallback":
      'Built-in component "{key}" is not registered in this client bundle. Showing schema fallback.',
    "ui.view.no_route": "No matching view found for this route.",
    "ui.autocomplete.placeholder": "Search by code or name...",
    "ui.autocomplete.clear": "Clear selection",
    "ui.autocomplete.searching": "Searching...",
    "ui.autocomplete.empty": "No matching items found.",
    "ui.autocomplete.create_action": 'Add new item "{query}"',
    "ui.autocomplete.create_title": "Item Does Not Exist",
    "ui.autocomplete.create_message": '"{query}" does not exist yet. Do you want to add it as a new item?',
    "ui.autocomplete.create_confirm": "Yes, Add New Item",
    "ui.form.draft_found": "Unsaved local draft found ({time}). Restore it?",
    "ui.form.draft_restore": "Restore Draft",
    "ui.form.draft_discard": "Discard",
    "shell.palette.title": "Command Palette",
    "shell.palette.button": "Search or jump...",
    "shell.palette.placeholder": "Type a page, branch, or > command...",
    "shell.palette.empty": "No matching commands or pages.",

    "shell.access_protection": "Protected Workspace",
    "shell.admin_section": "Administration",

    "err.iam.impersonate_self_forbidden": "You cannot impersonate your own active account.",
    "err.iam.impersonation_chained_forbidden": "Chained impersonation is not permitted.",
    "err.iam.impersonation_forbidden_action":
      "This action is blocked while impersonating another user.",
    "err.iam.impersonation_expired": "Your impersonation session has expired.",
    "err.iam.not_impersonating": "You are not currently impersonating a user.",
    "err.iam.session_not_found": "Session not found or outside your tenant.",
    "err.iam.session_revoked": "Your session was revoked. Please sign in again.",
    "err.admin.password_required_for_new_user":
      "An initial password is required when creating a new user account.",
    "err.admin.reserved_role_forbidden": "Built-in administrator roles cannot be overwritten.",
    "err.admin.unknown_permission": "One or more permission codes are invalid.",
    "err.admin.job_not_actionable": "This background job cannot be modified in its current state.",
    "err.membership.not_found": "Member not found in this organization.",
    "err.org_unit.not_found": "Branch or organization unit not found.",
    "err.user.not_found": "User account not found.",

    "impersonation.banner.title": "Impersonating {target}",
    "impersonation.banner.by": "Signed in by {actor}",
    "impersonation.banner.reason": "Reason: {reason}",
    "impersonation.banner.remaining": "Expires in {time}",
    "impersonation.banner.exit": "Exit Impersonation",
    "impersonation.modal.title": "Sign in as User",
    "impersonation.modal.subtitle":
      "Your actions will be recorded with dual audit attribution under the target user's exact permissions.",
    "impersonation.modal.reason": "Audit Reason (min 5 characters)",
    "impersonation.modal.reason_placeholder": "e.g. Investigating ticket billing discrepancy #402",
    "impersonation.modal.duration": "Session Timeout",
    "impersonation.modal.minutes": "{mins} minutes",
    "impersonation.modal.confirm": "Start Impersonation",
    "impersonation.started": "Now viewing workspace as {target}.",
    "impersonation.stopped": "Returned to administrator session.",

    "notify.title": "Notifications",
    "notify.empty": "You're all caught up.",
    "notify.mark_all_read": "Mark all read",
    "notify.unread_badge": "{count} unread",
    "notify.new_toast": "New notification received",

    "workflow.diagram.title": "Workflow Diagram",
    "workflow.diagram.empty": "Select a workflow definition to inspect its state transitions.",
    "workflow.diagram.readonly": "Read-only Code-First Flow",
    "workflow.diagram.current_state": "Active State",
    "workflow.diagram.approvals": "Approval Steps",
    "workflow.diagram.no_approvals": "No approval tasks required for the current state.",
    "workflow.approval.step": "Step {step} — Role: {role}",

    "admin.title": "Admin Console",
    "admin.nav.users": "Users & Branches",
    "admin.nav.roles": "Roles & Permissions",
    "admin.nav.workflows": "Workflows & Approvals",
    "admin.nav.settings": "Config & Secret Vault",
    "admin.nav.audit": "Audit Logs & Sessions",
    "admin.nav.jobs": "Job Queue Monitor",
    "admin.nav.tenants": "Tenants & Quotas",
    "admin.nav.webhooks": "Webhooks & API Keys",
    "admin.nav.custom_fields": "Custom Fields",
    "admin.nav.reports": "Report Designer",
    "admin.nav.backups": "Backup & Restore",
    "admin.nav.privacy": "Privacy & PDP",

    "admin.users.title": "Users & Branch Structure",
    "admin.users.subtitle": "Manage organization branches, staff memberships, roles, and passwords.",
    "admin.users.add_member": "Add Member",
    "admin.users.add_branch": "Add Branch / Org Unit",
    "admin.users.impersonate": "Sign in as User",
    "admin.users.reset_password": "Reset Password",
    "admin.users.search_placeholder": "Search by name or email...",
    "admin.users.col_member": "Member",
    "admin.users.col_branch": "Default Branch",
    "admin.users.col_roles": "Assigned Roles",
    "admin.users.col_status": "Status",
    "admin.users.col_actions": "Actions",
    "admin.users.save_success": "Member settings saved.",

    "admin.roles.title": "Roles & Permissions",
    "admin.roles.subtitle": "Configure role access matrices, branch data scope, and run live access diagnostics.",
    "admin.roles.create_role": "Create Role",
    "admin.roles.scope_label": "Data Access Scope",
    "admin.roles.scope_own": "Own Branch Only",
    "admin.roles.scope_all": "All Branches",
    "admin.roles.test_title": "Test Access (Access Simulator)",
    "admin.roles.test_subtitle": "Verify server-side access rules for a specific member, permission, and branch.",
    "admin.roles.test_run": "Run Access Check",
    "admin.roles.test_allowed": "Access Granted",
    "admin.roles.test_denied_inactive": "Denied: Member account or membership is inactive.",
    "admin.roles.test_denied_branch_scope": "Denied: Member's roles are restricted to their own branch.",
    "admin.roles.test_denied_missing_permission": "Denied: Member lacks the required permission.",
    "admin.roles.save_success": "Role and access rules updated.",

    "admin.workflows.title": "Workflows & Approval Policies",
    "admin.workflows.subtitle": "Inspect code-first state machines, tune live approval thresholds, and handle pending approvals.",
    "admin.workflows.policies_title": "Live Approval Policies",
    "admin.workflows.pending_title": "Pending Approvals Queue",
    "admin.workflows.approve": "Approve",
    "admin.workflows.reject": "Reject",

    "admin.settings.title": "Configuration & Secret Vault",
    "admin.settings.subtitle": "Manage hierarchical tenant/branch settings, feature flags, and encrypted API keys.",
    "admin.settings.tab_configs": "Config & Feature Flags",
    "admin.settings.tab_vault": "Secret Vault",
    "admin.settings.vault_notice": "Secret values are encrypted at rest and never readable after saving.",

    "admin.audit.title": "Audit Logs & Active Sessions",
    "admin.audit.subtitle": "Review immutable database audit trails (including impersonation actor attribution) and active logins.",
    "admin.audit.tab_logs": "Audit Trail",
    "admin.audit.tab_sessions": "Active Sessions",
    "admin.audit.impersonated_only": "Impersonated Actions Only",
    "admin.audit.col_actor": "Triggered By",
    "admin.audit.revoke_session": "Revoke Session",

    "admin.jobs.title": "Background Job Queue Monitor",
    "admin.jobs.subtitle": "Monitor tenant-scoped background jobs, retry failures, or cancel scheduled work.",
    "admin.jobs.retry": "Retry Now",
    "admin.jobs.cancel": "Cancel Job",

    "admin.tenants.title": "Tenants & Usage Quotas",
    "admin.tenants.subtitle": "Provision workspaces, manage lifecycle states, export redacted archives, and configure quotas.",
    "admin.tenants.provision": "Provision Tenant",
    "admin.tenants.suspend": "Suspend",
    "admin.tenants.resume": "Resume",
    "admin.tenants.export_archive": "Export Archive",
    "admin.tenants.purge": "Schedule Purge",
    "admin.tenants.quotas_title": "Usage & Quotas",
    "admin.quotas.metric": "Metric",
    "admin.quotas.current": "Current Usage",
    "admin.quotas.soft_limit": "Soft Limit",
    "admin.quotas.hard_limit": "Hard Limit",
    "admin.quotas.period": "Period",
    "admin.quotas.save": "Save Quota",

    "admin.webhooks.title": "Webhooks & API Keys",
    "admin.webhooks.subtitle": "Configure HMAC-signed outbound webhooks, inspect delivery logs, and manage service account API keys.",
    "admin.webhooks.add_endpoint": "Add Endpoint",
    "admin.webhooks.deliveries": "Delivery Logs",
    "admin.webhooks.replay": "Replay",
    "admin.webhooks.rotate_secret": "Rotate Secret",
    "admin.apikeys.title": "Service Accounts & API Keys",
    "admin.apikeys.create_key": "Generate API Key",
    "admin.apikeys.revoke": "Revoke",
    "admin.apikeys.secret_notice": "Copy this secret now. It will not be shown again.",

    "admin.custom_fields.title": "Custom Fields",
    "admin.custom_fields.subtitle": "Define tenant-specific fields with server-side validation and automatic UI schema injection.",
    "admin.custom_fields.add_field": "Add Custom Field",
    "admin.custom_fields.entity_type": "Entity Type",
    "admin.custom_fields.field_key": "Field Key",
    "admin.custom_fields.field_type": "Field Type",
    "admin.custom_fields.required": "Required",

    "admin.reports.title": "Report Templates & Designer",
    "admin.reports.subtitle": "Design printable PDF, thermal receipt, CSV, and XLSX report templates with live millimeter rulers.",
    "admin.reports.new_template": "New Template",
    "admin.reports.run_now": "Run Report",

    "report.designer.settings": "Page & Ruler Settings",
    "report.designer.paper_size": "Paper Size",
    "report.designer.paper_a4": "A4 (210 x 297 mm)",
    "report.designer.paper_letter": "Letter (215.9 x 279.4 mm)",
    "report.designer.paper_thermal80": "Thermal 80mm",
    "report.designer.orientation": "Orientation",
    "report.designer.portrait": "Portrait",
    "report.designer.landscape": "Landscape",
    "report.designer.margins_mm": "Margins (mm)",
    "report.designer.margin_top": "Top",
    "report.designer.margin_right": "Right",
    "report.designer.margin_bottom": "Bottom",
    "report.designer.margin_left": "Left",
    "report.designer.show_ruler": "Show mm Rulers",
    "report.designer.snap_to_grid": "Snap to Grid",
    "report.designer.grid_mm": "Grid Step (mm)",
    "report.designer.variables": "Variables ($)",
    "report.designer.variables_hint": "Click a variable to insert into the selected block or copy.",
    "report.designer.blocks": "Layout Blocks",
    "report.designer.add_text": "Add Text",
    "report.designer.add_table": "Add Table",
    "report.designer.add_barcode": "Add Barcode",
    "report.designer.add_divider": "Add Divider",
    "report.designer.block_type": "Block Type",
    "report.designer.block_x": "X (mm)",
    "report.designer.block_y": "Y (mm)",
    "report.designer.block_w": "Width (mm)",
    "report.designer.block_h": "Height (mm)",
    "report.designer.block_content": "Content / Template",
    "report.designer.block_font_size": "Font Size (pt)",
    "report.designer.block_align": "Alignment",
    "report.designer.block_barcode_format": "Barcode Format",
    "report.designer.block_data_source": "Data Source",
    "report.designer.preview": "Live Paper Preview",
    "report.designer.no_blocks": "No blocks yet. Add a text, table, barcode, or divider block.",
    "report.designer.save": "Save Definition",

    "collab.title": "Collaboration",
    "collab.tab.comments": "Comments",
    "collab.tab.activity": "Activity Feed",
    "collab.tab.attachments": "Attachments",
    "collab.comment.placeholder": "Write a comment or @mention a teammate...",
    "collab.comment.internal": "Internal note (staff only)",
    "collab.comment.post": "Post Comment",
    "collab.comment.reply": "Reply",
    "collab.comment.empty": "No comments yet.",
    "collab.comment.delete": "Delete",
    "collab.activity.empty": "No activity recorded yet.",
    "collab.attachments.upload": "Upload Attachment",
    "collab.attachments.empty": "No attachments yet.",
    "collab.attachments.detach": "Detach",
    "collab.attachments.quarantined": "Quarantined",
    "collab.live_connected": "Live updates active",

    "barcode.loading": "Rendering barcode...",
    "barcode.error": "Failed to render barcode.",
    "barcode.empty": "No barcode content provided.",
  },
  "id-ID": {
    "err.validation.failed": "Validasi gagal ({count} kesalahan).",
    "err.validation.required": "Kolom {field} wajib diisi.",
    "err.validation.min_len": "Kolom {field} terlalu pendek.",
    "err.validation.max_len": "Kolom {field} terlalu panjang.",
    "err.validation.string.min_len": "Kolom {field} terlalu pendek.",
    "err.validation.string.max_len": "Kolom {field} terlalu panjang.",
    "err.validation.string.email": "Kolom {field} harus berupa alamat email yang valid.",
    "err.validation.string.pattern": "Kolom {field} tidak sesuai format yang diminta.",
    "err.validation.string.uuid": "Kolom {field} harus berupa UUID yang valid.",
    "err.validation.invalid_decimal": "Kolom {field} harus berupa angka desimal yang valid.",
    "err.validation.division_by_zero": "Pembagian dengan nol tidak diizinkan.",
    "err.validation.precision_exceeded":
      "Nominal melebihi batas desimal ({scale}) untuk mata uang {currency}.",
    "err.validation.out_of_range": "Nilai berada di luar rentang yang didukung.",
    "err.validation.unsupported_currency": "Mata uang {currency} tidak didukung.",
    "err.validation.invalid_timestamp": "Format waktu tidak valid.",
    "err.validation.invalid_timezone": "Zona waktu IANA tidak valid.",
    "err.validation.invalid_trace_id": "ID pelacakan tidak valid.",
    "err.validation.invalid_version": "Nomor versi tidak valid.",
    "err.validation.min_items": "Jumlah item terlalu sedikit.",
    "err.validation.max_items": "Jumlah item terlalu banyak.",
    "err.validation.min_value": "Nilai kurang dari batas minimum.",
    "err.validation.tenant_mismatch": "Konteks tenant tidak cocok.",

    "err.iam.unauthenticated": "Autentikasi diperlukan.",
    "err.iam.permission_denied": "Anda tidak memiliki izin untuk melakukan aksi ini.",
    "err.iam.invalid_credentials": "Email atau kata sandi tidak valid.",
    "err.iam.account_inactive": "Akun Anda tidak aktif.",
    "err.iam.tenant_access_denied": "Anda tidak memiliki akses ke tenant ini.",
    "err.iam.tenant_suspended": "Tenant ini sedang dinonaktifkan.",
    "err.iam.invalid_refresh_token": "Token refresh sesi tidak valid atau kedaluwarsa.",
    "err.iam.token_expired": "Token autentikasi sudah kedaluwarsa.",
    "err.iam.csrf_invalid": "Validasi token keamanan gagal. Silakan muat ulang halaman.",
    "err.iam.org_unit_not_found": "Unit organisasi tidak ditemukan.",

    "err.resource.not_found": "Data yang diminta tidak ditemukan.",
    "err.resource.already_exists": "Data sudah terdaftar.",
    "err.tenant.not_found": "Tenant tidak ditemukan.",
    "err.file.not_found": "File yang diminta tidak ditemukan.",
    "err.concurrency.version_conflict":
      "Data telah diperbarui pengguna lain. Muat ulang data terbaru.",
    "err.integrity.reference_in_use":
      "{target_entity} tidak dapat dihapus karena masih direferensikan oleh {count, plural, other {# entitas lain}}.",
    "err.workflow.invalid_transition": "Perubahan status tidak diizinkan.",
    "err.resiliency.rate_limited": "Terlalu banyak permintaan. Silakan coba lagi nanti.",
    "err.resiliency.unavailable": "Layanan sedang tidak tersedia. Silakan coba lagi.",
    "err.system.internal": "Terjadi kesalahan internal pada sistem.",
    "err.storage.invalid_object_key": "Kunci objek penyimpanan tidak valid.",

    "err.user.email_exists": "Email ini sudah terdaftar.",
    "err.tenant.slug_exists": "Slug tenant ini sudah digunakan.",
    "err.org_unit.code_exists": "Kode unit organisasi ini sudah ada.",
    "err.group.code_exists": "Kode grup ini sudah ada.",
    "err.membership.already_exists": "Pengguna sudah menjadi anggota tenant ini.",
    "err.role.code_exists": "Kode peran ini sudah ada.",
    "err.cedar_policy.policy_id_exists": "ID kebijakan ini sudah ada.",
    "err.service_account.name_exists": "Nama akun layanan ini sudah ada.",
    "err.outbox.duplicate_idempotency_key": "Kunci idempotensi duplikat.",
    "err.file.object_key_exists": "Kunci objek file ini sudah ada.",
    "err.ticket.duplicate_number": "Nomor tiket duplikat.",

    "err.query.duplicate_sort_field": "Kolom pengurutan duplikat.",
    "err.query.invalid_cursor": "Kursor paginasi tidak valid.",
    "err.query.invalid_filter_field": "Kolom filter tidak diizinkan.",
    "err.query.invalid_filter_value": "Nilai filter tidak valid.",
    "err.query.invalid_operator": "Operator filter tidak valid.",
    "err.query.invalid_sort_direction": "Arah pengurutan tidak valid.",
    "err.query.invalid_sort_field": "Kolom pengurutan tidak diizinkan.",
    "err.query.search_not_supported": "Pencarian tidak didukung pada entitas ini.",
    "err.query.unsupported_operator": "Operator filter tidak didukung.",

    "shell.powered_by": "Ditenagai oleh Yggdrasil",
    "shell.workspace_selection": "Pemilihan Ruang Kerja",
    "shell.select_tenant_branch": "Pilih Organisasi & Cabang",
    "shell.select_tenant_subtitle": "Pilih organisasi dan cabang untuk melanjutkan",
    "shell.switch_tenant": "Ganti organisasi / cabang",
    "shell.collapse_sidebar": "Ciutkan bilah samping",
    "shell.expand_sidebar": "Bentangkan bilah samping",
    "shell.navigation": "Navigasi",
    "shell.sync.online": "Tersinkron",
    "shell.sync.syncing": "Menyinkronkan",
    "shell.sync.offline": "Luring",
    "shell.sync.stale": "Tembolok",
    "shell.theme.toggle": "Ganti tema warna",
    "shell.theme.light": "Tema terang",
    "shell.theme.dark": "Tema gelap",
    "shell.locale.switch": "Ganti bahasa",
    "shell.user.sign_out": "Keluar",
    "shell.user.switch_workspace": "Ganti ruang kerja",
    "shell.version_conflict.title": "Konflik Versi Data",
    "shell.version_conflict.description":
      "Data telah diperbarui pengguna lain. Muat ulang data terbaru untuk melanjutkan.",
    "shell.version_conflict.reload": "Muat ulang data",
    "shell.version_conflict.dismiss": "Tutup",
    "shell.force_update.title": "Pembaruan Klien Diperlukan",
    "shell.force_update.description":
      "Versi Yggdrasil yang lebih baru diperlukan ({minVersion}). Silakan muat ulang peramban.",

    "auth.login.title": "Masuk ke Yggdrasil Engine",
    "auth.login.subtitle": "Masukkan kredensial Anda untuk mengakses ruang kerja",
    "auth.login.email": "Email",
    "auth.login.email_placeholder": "anda@perusahaan.co.id",
    "auth.login.password": "Kata Sandi",
    "auth.login.password_show": "Tampilkan kata sandi",
    "auth.login.password_hide": "Sembunyikan kata sandi",
    "auth.login.tenant_slug": "Slug organisasi (opsional)",
    "auth.login.tenant_slug_placeholder": "mis. nusantara-retail",
    "auth.login.submit": "Masuk",
    "auth.login.submitting": "Sedang masuk...",
    "auth.login.security_note": "Dilindungi sesi terenkripsi",
    "auth.select_tenant.no_memberships":
      "Tidak ditemukan keanggotaan organisasi aktif untuk akun Anda.",
    "auth.select_tenant.continue": "Buka ruang kerja",
    "auth.select_tenant.org_unit_optional": "ID Cabang / Unit Organisasi (opsional)",

    "ui.action.save": "Simpan",
    "ui.action.cancel": "Batal",
    "ui.action.close": "Tutup",
    "ui.action.retry": "Coba Lagi",
    "ui.action.dismiss": "Tutup",
    "ui.action.copy": "Salin",
    "ui.action.copied": "Tersalin",
    "ui.action.reload": "Muat Ulang",
    "ui.action.back_home": "Kembali ke Beranda",
    "ui.action.open_detail": "Buka Detail",
    "ui.action.edit": "Ubah",
    "ui.action.delete": "Hapus",
    "ui.action.print": "Cetak",
    "ui.action.export_csv": "Ekspor CSV",
    "ui.readonly": "BACA SAJA",
    "ui.empty.default_title": "Tidak ada data",
    "ui.dropzone.prompt": "Seret & lepas file di sini, atau pilih dari perangkat",
    "ui.view.builtin_fallback":
      'Komponen bawaan "{key}" tidak terdaftar di bundel klien ini. Menampilkan tampilan skema cadangan.',
    "ui.view.no_route": "Tampilan untuk rute ini tidak ditemukan.",

    "shell.access_protection": "Workspace Terproteksi",
    "shell.admin_section": "Administrasi",
    "ui.autocomplete.placeholder": "Cari kode atau nama...",
    "ui.autocomplete.clear": "Bersihkan pilihan",
    "ui.autocomplete.searching": "Mencari...",
    "ui.autocomplete.empty": "Item tidak ditemukan.",
    "ui.autocomplete.create_action": 'Tambah item baru "{query}"',
    "ui.autocomplete.create_title": "Item Tidak Ditemukan",
    "ui.autocomplete.create_message": 'Item "{query}" belum ada. Apakah Anda ingin menambahkannya sebagai item baru?',
    "ui.autocomplete.create_confirm": "Ya, Tambah Item Baru",
    "ui.form.draft_found": "Ada draf lokal yang belum tersimpan ({time}). Lanjutkan?",
    "ui.form.draft_restore": "Lanjutkan Draf",
    "ui.form.draft_discard": "Buang",
    "shell.palette.title": "Palet Perintah",
    "shell.palette.button": "Cari atau lompat...",
    "shell.palette.placeholder": "Ketik halaman, cabang, atau > perintah...",
    "shell.palette.empty": "Tidak ada perintah atau halaman yang cocok.",

    "err.iam.impersonate_self_forbidden": "Anda tidak dapat melakukan impersonasi ke akun Anda sendiri.",
    "err.iam.impersonation_chained_forbidden": "Impersonasi berantai tidak diizinkan.",
    "err.iam.impersonation_forbidden_action":
      "Aksi ini diblokir selama sesi impersonasi berlangsung.",
    "err.iam.impersonation_expired": "Sesi impersonasi Anda telah berakhir.",
    "err.iam.not_impersonating": "Anda tidak sedang berada dalam mode impersonasi.",
    "err.iam.session_not_found": "Sesi tidak ditemukan atau bukan milik organisasi Anda.",
    "err.iam.session_revoked": "Sesi Anda telah dicabut. Silakan masuk kembali.",
    "err.admin.password_required_for_new_user":
      "Kata sandi awal wajib diisi saat membuat akun pengguna baru.",
    "err.admin.reserved_role_forbidden": "Peran bawaan administrator sistem tidak dapat ditimpa.",
    "err.admin.unknown_permission": "Satu atau lebih kode hak akses tidak dikenal.",
    "err.admin.job_not_actionable": "Tugas latar belakang tidak dapat diubah pada status saat ini.",
    "err.membership.not_found": "Anggota tidak ditemukan pada organisasi ini.",
    "err.org_unit.not_found": "Cabang atau unit organisasi tidak ditemukan.",
    "err.user.not_found": "Akun pengguna tidak ditemukan.",

    "impersonation.banner.title": "Masuk sebagai {target}",
    "impersonation.banner.by": "Diakses oleh {actor}",
    "impersonation.banner.reason": "Alasan: {reason}",
    "impersonation.banner.remaining": "Sisa waktu {time}",
    "impersonation.banner.exit": "Keluar Impersonasi",
    "impersonation.modal.title": "Masuk sebagai User",
    "impersonation.modal.subtitle":
      "Setiap aksi tercatat ganda di audit log dan sepenuhnya mengikuti hak akses pengguna target.",
    "impersonation.modal.reason": "Alasan Audit (min 5 karakter)",
    "impersonation.modal.reason_placeholder": "mis. Investigasi selisih tagihan tiket #402",
    "impersonation.modal.duration": "Batas Waktu Sesi",
    "impersonation.modal.minutes": "{mins} menit",
    "impersonation.modal.confirm": "Mulai Impersonasi",
    "impersonation.started": "Kini melihat ruang kerja sebagai {target}.",
    "impersonation.stopped": "Kembali ke sesi administrator.",

    "notify.title": "Notifikasi",
    "notify.empty": "Semua notifikasi telah dibaca.",
    "notify.mark_all_read": "Tandai semua dibaca",
    "notify.unread_badge": "{count} belum dibaca",
    "notify.new_toast": "Notifikasi baru diterima",

    "workflow.diagram.title": "Diagram Alur Kerja",
    "workflow.diagram.empty": "Pilih definisi alur kerja untuk melihat transisi statusnya.",
    "workflow.diagram.readonly": "Alur Berbasis Kode (Baca-Saja)",
    "workflow.diagram.current_state": "Status Aktif",
    "workflow.diagram.approvals": "Tahapan Persetujuan",
    "workflow.diagram.no_approvals": "Tidak ada tugas persetujuan pada status saat ini.",
    "workflow.approval.step": "Langkah {step} — Peran: {role}",

    "admin.title": "Konsol Admin",
    "admin.nav.users": "Pengguna & Cabang",
    "admin.nav.roles": "Peran & Hak Akses",
    "admin.nav.workflows": "Alur Kerja & Persetujuan",
    "admin.nav.settings": "Pengaturan & Vault",
    "admin.nav.audit": "Log Audit & Sesi",
    "admin.nav.jobs": "Monitor Antrean Tugas",
    "admin.nav.tenants": "Tenant & Kuota",
    "admin.nav.webhooks": "Webhook & Kunci API",
    "admin.nav.custom_fields": "Kolom Kustom",
    "admin.nav.reports": "Desainer Laporan",
    "admin.nav.backups": "Cadangan & Pulihkan",
    "admin.nav.privacy": "Privasi & UU PDP",

    "admin.users.title": "Pengguna & Struktur Cabang",
    "admin.users.subtitle": "Kelola cabang organisasi, keanggotaan staf, peran, dan pengaturan ulang kata sandi.",
    "admin.users.add_member": "Tambah Anggota",
    "admin.users.add_branch": "Tambah Cabang / Unit",
    "admin.users.impersonate": "Masuk sebagai User",
    "admin.users.reset_password": "Reset Kata Sandi",
    "admin.users.search_placeholder": "Cari nama atau email...",
    "admin.users.col_member": "Anggota",
    "admin.users.col_branch": "Cabang Utama",
    "admin.users.col_roles": "Peran",
    "admin.users.col_status": "Status",
    "admin.users.col_actions": "Aksi",
    "admin.users.save_success": "Data anggota berhasil disimpan.",

    "admin.roles.title": "Peran & Hak Akses",
    "admin.roles.subtitle": "Atur matriks hak akses, cakupan data cabang, dan jalankan simulasi izin secara langsung.",
    "admin.roles.create_role": "Buat Peran Baru",
    "admin.roles.scope_label": "Cakupan Data Cabang",
    "admin.roles.scope_own": "Cabang Sendiri",
    "admin.roles.scope_all": "Semua Cabang",
    "admin.roles.test_title": "Uji Hak Akses",
    "admin.roles.test_subtitle": "Simulasikan evaluasi aturan akses server untuk pengguna, izin, dan cabang tertentu.",
    "admin.roles.test_run": "Uji Sekarang",
    "admin.roles.test_allowed": "Akses Diizinkan",
    "admin.roles.test_denied_inactive": "Ditolak: Akun atau keanggotaan pengguna tidak aktif.",
    "admin.roles.test_denied_branch_scope": "Ditolak: Peran pengguna hanya berlaku di cabang miliknya.",
    "admin.roles.test_denied_missing_permission": "Ditolak: Pengguna belum memiliki hak akses yang diminta.",
    "admin.roles.save_success": "Peran dan aturan akses berhasil diperbarui.",

    "admin.workflows.title": "Alur Kerja & Kebijakan Persetujuan",
    "admin.workflows.subtitle": "Tinjau diagram alur berbasis kode, ubah ambang persetujuan secara langsung, dan putuskan tugas persetujuan.",
    "admin.workflows.policies_title": "Kebijakan Persetujuan Aktif",
    "admin.workflows.pending_title": "Antrean Persetujuan Tertunda",
    "admin.workflows.approve": "Setujui",
    "admin.workflows.reject": "Tolak",

    "admin.settings.title": "Pengaturan Dinamis & Brankas Rahasia",
    "admin.settings.subtitle": "Kelola konfigurasi bertingkat cabang/tenant, feature flag, serta kredensial API terenkripsi.",
    "admin.settings.tab_configs": "Konfigurasi & Feature Flag",
    "admin.settings.tab_vault": "Brankas Rahasia",
    "admin.settings.vault_notice": "Nilai rahasia terenkripsi di database dan tidak pernah dapat dibaca ulang setelah disimpan.",

    "admin.audit.title": "Log Audit & Sesi Aktif",
    "admin.audit.subtitle": "Pantau jejak audit database (termasuk aktor impersonasi) dan sesi login yang sedang berjalan.",
    "admin.audit.tab_logs": "Jejak Audit",
    "admin.audit.tab_sessions": "Sesi Aktif",
    "admin.audit.impersonated_only": "Hanya Aksi Impersonasi",
    "admin.audit.col_actor": "Dieksekusi Oleh",
    "admin.audit.revoke_session": "Cabut Sesi",

    "admin.jobs.title": "Monitor Antrean Tugas Latar Belakang",
    "admin.jobs.subtitle": "Pantau tugas latar belakang milik organisasi, jalankan ulang yang gagal, atau batalkan antrean.",
    "admin.jobs.retry": "Jalankan Ulang",
    "admin.jobs.cancel": "Batalkan Tugas",

    "admin.tenants.title": "Tenant & Kuota Pemakaian",
    "admin.tenants.subtitle": "Siapkan ruang kerja baru, kelola status aktif, ekspor arsip teredaksi, dan atur kuota.",
    "admin.tenants.provision": "Buat Tenant",
    "admin.tenants.suspend": "Tangguhkan",
    "admin.tenants.resume": "Aktifkan Kembali",
    "admin.tenants.export_archive": "Ekspor Arsip",
    "admin.tenants.purge": "Jadwalkan Penghapusan",
    "admin.tenants.quotas_title": "Pemakaian & Kuota",
    "admin.quotas.metric": "Metrik",
    "admin.quotas.current": "Pemakaian Saat Ini",
    "admin.quotas.soft_limit": "Batas Peringatan",
    "admin.quotas.hard_limit": "Batas Keras",
    "admin.quotas.period": "Periode",
    "admin.quotas.save": "Simpan Kuota",

    "admin.webhooks.title": "Webhook & Kunci API",
    "admin.webhooks.subtitle": "Atur webhook keluar bertanda tangan HMAC, pantau log pengiriman, dan kelola kunci API akun layanan.",
    "admin.webhooks.add_endpoint": "Tambah Endpoint",
    "admin.webhooks.deliveries": "Log Pengiriman",
    "admin.webhooks.replay": "Kirim Ulang",
    "admin.webhooks.rotate_secret": "Putar Rahasia",
    "admin.apikeys.title": "Akun Layanan & Kunci API",
    "admin.apikeys.create_key": "Buat Kunci API",
    "admin.apikeys.revoke": "Cabut",
    "admin.apikeys.secret_notice": "Salin rahasia ini sekarang. Nilai ini tidak akan ditampilkan lagi.",

    "admin.custom_fields.title": "Kolom Kustom",
    "admin.custom_fields.subtitle": "Definisikan kolom khusus tenant dengan validasi server dan injeksi skema UI otomatis.",
    "admin.custom_fields.add_field": "Tambah Kolom Kustom",
    "admin.custom_fields.entity_type": "Tipe Entitas",
    "admin.custom_fields.field_key": "Kunci Kolom",
    "admin.custom_fields.field_type": "Tipe Kolom",
    "admin.custom_fields.required": "Wajib Diisi",

    "admin.reports.title": "Templat & Desainer Laporan",
    "admin.reports.subtitle": "Rancang templat PDF, struk termal 80mm, CSV, dan XLSX dengan penggaris milimeter langsung.",
    "admin.reports.new_template": "Templat Baru",
    "admin.reports.run_now": "Jalankan Laporan",

    "report.designer.settings": "Pengaturan Kertas & Penggaris",
    "report.designer.paper_size": "Ukuran Kertas",
    "report.designer.paper_a4": "A4 (210 x 297 mm)",
    "report.designer.paper_letter": "Letter (215,9 x 279,4 mm)",
    "report.designer.paper_thermal80": "Termal 80mm",
    "report.designer.orientation": "Orientasi",
    "report.designer.portrait": "Potret",
    "report.designer.landscape": "Lanskap",
    "report.designer.margins_mm": "Margin (mm)",
    "report.designer.margin_top": "Atas",
    "report.designer.margin_right": "Kanan",
    "report.designer.margin_bottom": "Bawah",
    "report.designer.margin_left": "Kiri",
    "report.designer.show_ruler": "Tampilkan Penggaris mm",
    "report.designer.snap_to_grid": "Tempel ke Grid",
    "report.designer.grid_mm": "Langkah Grid (mm)",
    "report.designer.variables": "Variabel ($)",
    "report.designer.variables_hint": "Klik variabel untuk menyisipkan ke blok terpilih atau menyalin.",
    "report.designer.blocks": "Blok Tata Letak",
    "report.designer.add_text": "Tambah Teks",
    "report.designer.add_table": "Tambah Tabel",
    "report.designer.add_barcode": "Tambah Barcode",
    "report.designer.add_divider": "Tambah Pembatas",
    "report.designer.block_type": "Tipe Blok",
    "report.designer.block_x": "X (mm)",
    "report.designer.block_y": "Y (mm)",
    "report.designer.block_w": "Lebar (mm)",
    "report.designer.block_h": "Tinggi (mm)",
    "report.designer.block_content": "Konten / Templat",
    "report.designer.block_font_size": "Ukuran Font (pt)",
    "report.designer.block_align": "Perataan",
    "report.designer.block_barcode_format": "Format Barcode",
    "report.designer.block_data_source": "Sumber Data",
    "report.designer.preview": "Pratinjau Kertas Langsung",
    "report.designer.no_blocks": "Belum ada blok. Tambahkan blok teks, tabel, barcode, atau pembatas.",
    "report.designer.save": "Simpan Definisi",

    "collab.title": "Kolaborasi",
    "collab.tab.comments": "Komentar",
    "collab.tab.activity": "Aktivitas",
    "collab.tab.attachments": "Lampiran",
    "collab.comment.placeholder": "Tulis komentar atau @mention rekan tim...",
    "collab.comment.internal": "Catatan internal (khusus staf)",
    "collab.comment.post": "Kirim Komentar",
    "collab.comment.reply": "Balas",
    "collab.comment.empty": "Belum ada komentar.",
    "collab.comment.delete": "Hapus",
    "collab.activity.empty": "Belum ada aktivitas tercatat.",
    "collab.attachments.upload": "Unggah Lampiran",
    "collab.attachments.empty": "Belum ada lampiran.",
    "collab.attachments.detach": "Lepas",
    "collab.attachments.quarantined": "Dikuarantina",
    "collab.live_connected": "Pembaruan langsung aktif",

    "barcode.loading": "Membuat barcode...",
    "barcode.error": "Gagal membuat barcode.",
    "barcode.empty": "Konten barcode belum diisi.",
  },
};

let activeLocale: string = readInitialLocale();

function readInitialLocale(): string {
  if (typeof window !== "undefined") {
    try {
      const saved = window.localStorage?.getItem(LOCALE_STORAGE_KEY);
      if (saved && saved.trim()) {
        return normalizeTag(saved);
      }
    } catch {
      // Ignore storage access restriction
    }
  }
  return DEFAULT_LOCALE;
}

function normalizeTag(tag: string): string {
  const parts = tag
    .trim()
    .replaceAll("_", "-")
    .split("-")
    .map((p) => p.trim())
    .filter(Boolean);
  if (parts.length === 0) return "";
  if (parts.length === 1) return parts[0].toLowerCase();
  return `${parts[0].toLowerCase()}-${parts[1].toUpperCase()}`;
}

export function getActiveLocale(): string {
  return activeLocale;
}

export function setActiveLocale(localeTag: string): void {
  const norm = normalizeTag(localeTag);
  if (!norm) return;
  activeLocale = norm.startsWith("id") ? "id-ID" : "en-US";
  if (typeof window !== "undefined") {
    try {
      window.localStorage?.setItem(LOCALE_STORAGE_KEY, activeLocale);
    } catch {
      // Ignore storage restriction
    }
  }
  if (typeof document !== "undefined" && document.documentElement) {
    document.documentElement.lang = activeLocale.startsWith("id") ? "id" : "en";
  }
}

export function registerMessages(localeTag: string, entries: Record<string, string>): void {
  const key = normalizeTag(localeTag).toLowerCase();
  if (!key) return;
  if (!DEFAULT_MESSAGES[key]) {
    DEFAULT_MESSAGES[key] = {};
  }
  Object.assign(DEFAULT_MESSAGES[key], entries);
}

function localeFallbackChain(localeTag: string): string[] {
  const clean = normalizeTag(localeTag);
  const seen = new Set<string>();
  const chain: string[] = [];
  const add = (candidate: string) => {
    const low = candidate.toLowerCase();
    if (!low || seen.has(low)) return;
    seen.add(low);
    chain.push(candidate);
  };

  if (clean) {
    const parts = clean.split("-");
    for (let i = parts.length; i >= 1; i--) {
      add(parts.slice(0, i).join("-"));
    }
  }
  add("en-US");
  add("en");
  return chain;
}

function lookupTemplate(localeTag: string, key: string): { template: string; resolvedLocale: string } | null {
  const chain = localeFallbackChain(localeTag);
  for (const tag of chain) {
    const exactBucket = DEFAULT_MESSAGES[tag] ?? DEFAULT_MESSAGES[tag.toLowerCase()];
    if (exactBucket && key in exactBucket) {
      return { template: exactBucket[key], resolvedLocale: tag };
    }
    const matchingKey = Object.keys(DEFAULT_MESSAGES).find(
      (k) => k.toLowerCase() === tag.toLowerCase(),
    );
    if (matchingKey && key in DEFAULT_MESSAGES[matchingKey]) {
      return { template: DEFAULT_MESSAGES[matchingKey][key], resolvedLocale: matchingKey };
    }
  }
  return null;
}

function isICUSpecial(ch: string): boolean {
  return ch === "{" || ch === "}" || ch === "#" || ch === "|";
}

function findMatchingBrace(str: string, openIdx: number): number {
  let depth = 0;
  let inQuote = false;
  for (let i = openIdx; i < str.length; i++) {
    const ch = str[i];
    if (ch === "'") {
      if (i + 1 < str.length && str[i + 1] === "'") {
        i++;
        continue;
      }
      if (inQuote) {
        inQuote = false;
        continue;
      }
      if (i + 1 < str.length && isICUSpecial(str[i + 1])) {
        inQuote = true;
        continue;
      }
      continue;
    }
    if (inQuote) continue;
    if (ch === "{") {
      depth++;
    } else if (ch === "}") {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function parsePluralOptions(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  let i = 0;
  while (i < text.length) {
    while (i < text.length && /\s/.test(text[i])) i++;
    if (i >= text.length) break;
    const keyStart = i;
    while (i < text.length && !/\s/.test(text[i]) && text[i] !== "{") i++;
    const optKey = text.slice(keyStart, i).trim();
    while (i < text.length && /\s/.test(text[i])) i++;
    if (i >= text.length || text[i] !== "{") break;
    const end = findMatchingBrace(text, i);
    if (end < 0) break;
    out[optKey] = text.slice(i + 1, end);
    i = end + 1;
  }
  return out;
}

function pluralCategory(localeTag: string, n: number): "one" | "other" {
  const lang = localeTag.toLowerCase().split("-")[0];
  if (lang === "id" || lang === "ja" || lang === "ko" || lang === "zh" || lang === "vi" || lang === "th") {
    return "other";
  }
  return n === 1 ? "one" : "other";
}

function evalICUBlock(
  inner: string,
  localeTag: string,
  params: Record<string, string | number>,
): string {
  const comma1 = inner.indexOf(",");
  if (comma1 < 0) {
    const name = inner.trim();
    if (name in params && params[name] !== undefined) {
      return String(params[name]);
    }
    return `{${inner}}`;
  }

  const varName = inner.slice(0, comma1).trim();
  const rest = inner.slice(comma1 + 1);
  const comma2 = rest.indexOf(",");
  if (comma2 < 0) {
    if (varName in params && params[varName] !== undefined) {
      return String(params[varName]);
    }
    return `{${inner}}`;
  }

  const argType = rest.slice(0, comma2).trim();
  const casesText = rest.slice(comma2 + 1);
  if (argType !== "plural") {
    if (varName in params && params[varName] !== undefined) {
      return String(params[varName]);
    }
    return `{${inner}}`;
  }

  const options = parsePluralOptions(casesText);
  if (Object.keys(options).length === 0) {
    return `{${inner}}`;
  }

  const rawVal = params[varName];
  const poundStr = rawVal !== undefined ? String(rawVal) : "";
  const numVal = typeof rawVal === "number" ? rawVal : Number(rawVal);
  const isNum = rawVal !== undefined && rawVal !== "" && Number.isFinite(numVal);

  if (isNum && Number.isInteger(numVal)) {
    const exactKey = `=${numVal}`;
    if (exactKey in options) {
      return formatICUMessage(options[exactKey], localeTag, params, poundStr);
    }
  }

  if (isNum) {
    const cat = pluralCategory(localeTag, numVal);
    if (cat in options) {
      return formatICUMessage(options[cat], localeTag, params, poundStr);
    }
  }

  if ("other" in options) {
    return formatICUMessage(options.other, localeTag, params, poundStr);
  }
  return `{${inner}}`;
}

function formatICUMessage(
  tmpl: string,
  localeTag: string,
  params: Record<string, string | number>,
  poundValue = "",
): string {
  let out = "";
  let inQuote = false;
  let i = 0;

  while (i < tmpl.length) {
    const ch = tmpl[i];
    if (ch === "'") {
      if (i + 1 < tmpl.length && tmpl[i + 1] === "'") {
        out += "'";
        i += 2;
        continue;
      }
      if (inQuote) {
        inQuote = false;
        i++;
        continue;
      }
      if (i + 1 < tmpl.length && isICUSpecial(tmpl[i + 1])) {
        inQuote = true;
        i++;
        continue;
      }
      out += "'";
      i++;
      continue;
    }
    if (inQuote) {
      out += ch;
      i++;
      continue;
    }
    if (ch === "#" && poundValue !== "") {
      out += poundValue;
      i++;
      continue;
    }
    if (ch !== "{") {
      out += ch;
      i++;
      continue;
    }

    const end = findMatchingBrace(tmpl, i);
    if (end < 0) {
      out += tmpl.slice(i);
      break;
    }
    const inner = tmpl.slice(i + 1, end);
    out += evalICUBlock(inner, localeTag, params);
    i = end + 1;
  }

  return out;
}

/**
 * Translates an i18n key using ICU MessageFormat (`{param}`, `{count, plural, ...}`)
 * across `id-ID` and `en-US` with BCP-47 fallback and safe fallback string handling.
 */
export function translate(
  key: string,
  params: Record<string, string | number> = {},
  fallback?: string,
  localeTag?: string,
): string {
  if (!key) {
    return fallback ?? "";
  }
  const targetLocale = localeTag || activeLocale;
  const found = lookupTemplate(targetLocale, key);
  if (!found) {
    const fb = fallback !== undefined && fallback !== "" ? fallback : key;
    return formatICUMessage(fb, targetLocale, params);
  }
  return formatICUMessage(found.template, found.resolvedLocale, params);
}
