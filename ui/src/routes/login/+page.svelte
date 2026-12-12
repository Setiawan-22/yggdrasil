<script lang="ts">
  import { onMount, tick } from "svelte";
  import { goto } from "$app/navigation";
  import { page } from "$app/state";
  import { BrandLogo, Button, Card, Icon, Input } from "$lib/components/ui";
  import type { FieldErrorInfo } from "$lib/contracts";
  import { translate } from "$lib/locale/i18n";
  import { isSafeRedirectPath, parseConnectError, shellClient } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { themeStore } from "$lib/stores/theme.svelte";

  let email = $state("");
  let password = $state("");
  let tenantSlug = $state("");
  let showPassword = $state(false);
  let singleTenant = $state(false);

  onMount(async () => {
    try {
      const cfg = await shellClient.getPublicConfig({});
      singleTenant = cfg.singleTenant;
    } catch {
      // Fallback to multi-tenant login form if public config is unavailable.
    }
  });

  let fieldErrors = $state<Record<string, FieldErrorInfo[]>>({});
  let formError = $state("");
  let traceId = $state("");

  let emailRef = $state<HTMLInputElement | null>(null);
  let passwordRef = $state<HTMLInputElement | null>(null);
  let tenantSlugRef = $state<HTMLInputElement | null>(null);

  const activeLocale = $derived(authStore.locale);

  function errorsFor(...keys: string[]): string[] {
    const out: string[] = [];
    for (const k of keys) {
      const list = fieldErrors[k];
      if (list) {
        for (const item of list) {
          out.push(item.message);
        }
      }
    }
    return out;
  }

  function clearFieldError(...keys: string[]) {
    let changed = false;
    const next = { ...fieldErrors };
    for (const k of keys) {
      if (k in next) {
        delete next[k];
        changed = true;
      }
    }
    if (changed) {
      fieldErrors = next;
    }
  }

  async function focusFirstInvalid() {
    await tick();
    if (errorsFor("email").length > 0) {
      emailRef?.focus();
    } else if (errorsFor("password").length > 0) {
      passwordRef?.focus();
    } else if (errorsFor("tenant_slug", "tenantSlug").length > 0) {
      tenantSlugRef?.focus();
    }
  }

  async function handleSubmit(event: SubmitEvent) {
    event.preventDefault();
    formError = "";
    traceId = "";
    fieldErrors = {};

    const clientErrors: Record<string, FieldErrorInfo[]> = {};
    if (!email.trim()) {
      clientErrors.email = [
        {
          field: "email",
          code: "REQUIRED",
          i18nKey: "err.validation.required",
          params: { field: "email" },
          message: translate("err.validation.required", { field: "email" }, undefined, activeLocale),
        },
      ];
    }
    if (!password) {
      clientErrors.password = [
        {
          field: "password",
          code: "REQUIRED",
          i18nKey: "err.validation.required",
          params: { field: "password" },
          message: translate(
            "err.validation.required",
            { field: "password" },
            undefined,
            activeLocale,
          ),
        },
      ];
    }
    if (Object.keys(clientErrors).length > 0) {
      fieldErrors = clientErrors;
      await focusFirstInvalid();
      return;
    }

    try {
      const resp = await authStore.login(email, password, tenantSlug);
      const safeRedirect = isSafeRedirectPath(page.url.searchParams.get("redirectTo") ?? "/");
      if (!resp.principal?.activeTenantId && resp.memberships.length > 0) {
        const dest =
          safeRedirect !== "/"
            ? `/select-tenant?redirectTo=${encodeURIComponent(safeRedirect)}`
            : "/select-tenant";
        await goto(dest);
        return;
      }
      await goto(safeRedirect);
    } catch (err) {
      const norm = parseConnectError(err);
      fieldErrors = norm.fieldErrors;
      traceId = norm.traceId;
      formError = norm.summary;
      await focusFirstInvalid();
    }
  }
</script>

<div class="flex min-h-screen flex-col items-center justify-between bg-ygg-bg px-4 py-6 text-ygg-text">
  <div class="h-4" aria-hidden="true"></div>

  <Card class="w-full max-w-[440px]" padding="lg">
    <div class="flex items-start justify-between gap-3">
      <div class="flex items-center gap-3">
        <div
          class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg border border-ygg-border bg-ygg-surface-muted/60 p-1 shadow-ygg-sm"
        >
          <BrandLogo variant="mark" size={28} />
        </div>
        <div class="flex flex-col">
          <span class="text-base font-bold tracking-tight text-ygg-text">Yggdrasil</span>
          <span
            class="mt-0.5 inline-flex w-fit items-center gap-1.5 rounded-full border border-ygg-primary/20 bg-ygg-primary-subtle px-2 py-0.5 text-[11px] font-medium text-ygg-primary"
          >
            <span class="h-1.5 w-1.5 rounded-full bg-ygg-primary" aria-hidden="true"></span>
            <span>Yggdrasil Engine</span>
          </span>
        </div>
      </div>
      <div class="flex items-center gap-2">
        <button
          type="button"
          onclick={() => themeStore.toggle()}
          aria-label={translate("shell.theme_toggle", {}, undefined, activeLocale)}
          title={translate("shell.theme_toggle", {}, undefined, activeLocale)}
          class="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md border border-ygg-border bg-ygg-surface text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text"
        >
          <Icon name={themeStore.resolved === "dark" ? "sun" : "moon"} size={14} />
        </button>
        <span class="font-mono text-[11px] font-medium text-ygg-text-muted">v0.2</span>
      </div>
    </div>

    <div class="mt-4">
      <h1 class="text-xl font-bold tracking-tight text-ygg-text">
        {translate("auth.login.title", {}, undefined, activeLocale)}
      </h1>
      <p class="mt-1 text-sm text-ygg-text-muted">
        {translate("auth.login.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>

    {#if formError}
      <div
        role="alert"
        class="mt-4 rounded-md border border-ygg-danger/40 bg-ygg-danger-bg px-3 py-2.5 text-xs text-ygg-danger"
      >
        <p class="font-medium">{formError}</p>
        {#if traceId}
          <p class="mt-1 font-mono text-[11px] tabular-nums">trace_id: {traceId}</p>
        {/if}
      </div>
    {/if}

    <form novalidate onsubmit={handleSubmit} class="mt-5 flex flex-col gap-4">
      <Input
        bind:inputRef={emailRef}
        name="email"
        type="email"
        label={translate("auth.login.email", {}, undefined, activeLocale)}
        placeholder={translate("auth.login.email_placeholder", {}, undefined, activeLocale)}
        autocomplete="username"
        required
        bind:value={email}
        errors={errorsFor("email")}
        oninput={() => clearFieldError("email")}
      />

      <Input
        bind:inputRef={passwordRef}
        name="password"
        type={showPassword ? "text" : "password"}
        label={translate("auth.login.password", {}, undefined, activeLocale)}
        autocomplete="current-password"
        required
        bind:value={password}
        errors={errorsFor("password")}
        oninput={() => clearFieldError("password")}
      >
        {#snippet trailing()}
          <button
            type="button"
            aria-pressed={showPassword}
            aria-label={translate(
              showPassword ? "auth.login.password_hide" : "auth.login.password_show",
              {},
              undefined,
              activeLocale,
            )}
            onclick={() => {
              showPassword = !showPassword;
            }}
            class="inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded text-ygg-text-muted transition hover:bg-ygg-surface-muted hover:text-ygg-text focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus"
          >
            <Icon name={showPassword ? "eye-off" : "eye"} size={15} />
          </button>
        {/snippet}
      </Input>

      {#if !singleTenant}
        <Input
          bind:inputRef={tenantSlugRef}
          name="tenant_slug"
          type="text"
          label={translate("auth.login.tenant_slug", {}, undefined, activeLocale)}
          placeholder={translate("auth.login.tenant_slug_placeholder", {}, undefined, activeLocale)}
          autocomplete="organization"
          bind:value={tenantSlug}
          errors={errorsFor("tenant_slug", "tenantSlug")}
          oninput={() => clearFieldError("tenant_slug", "tenantSlug")}
        />
      {/if}

      <Button type="submit" variant="primary" loading={authStore.loading} class="mt-1 w-full">
        {translate(
          authStore.loading ? "auth.login.submitting" : "auth.login.submit",
          {},
          undefined,
          activeLocale,
        )}
      </Button>
    </form>

    <div class="mt-6 border-t border-ygg-border pt-4">
      <div class="flex items-center justify-center gap-2 text-xs text-ygg-text-muted">
        <span class="h-1.5 w-1.5 rounded-full bg-ygg-success" aria-hidden="true"></span>
        <span>{translate("auth.login.security_note", {}, undefined, activeLocale)}</span>
      </div>
    </div>
  </Card>

  <footer class="text-xs text-ygg-text-muted tabular-nums">v0.2.0</footer>
</div>
