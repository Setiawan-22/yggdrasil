import type {
  LoginResponse,
  MembershipSummary,
  MeResponse,
  PrincipalInfo,
  RefreshResponse,
  SessionSummary,
  StartImpersonationResponse,
  StopImpersonationResponse,
  SwitchTenantBranchResponse,
} from "$gen/ygg/iam/v1/iam_pb";
import { clearOfflineCache } from "../cache/offline-store";
import { getActiveLocale, setActiveLocale } from "../locale/i18n";
import { authClient, clearAuthTokens, parseConnectError, setAuthTokens } from "../rpc";
import { clearTenantThemeTokens } from "./shell.svelte";

class AuthStore {
  principal = $state<PrincipalInfo | null>(null);
  memberships = $state<MembershipSummary[]>([]);
  accessToken = $state("");
  csrfToken = $state("");
  locale = $state<string>(getActiveLocale());
  loading = $state(false);
  initialized = $state(false);

  isAuthenticated = $derived(Boolean(this.principal?.userId));
  isImpersonating = $derived(Boolean(this.principal?.impersonatedByUserId));

  async login(email: string, password: string, tenantSlug = ""): Promise<LoginResponse> {
    this.loading = true;
    try {
      const resp = await authClient.login({
        email: email.trim(),
        password,
        tenantSlug: tenantSlug.trim(),
      });
      this.accessToken = resp.accessToken;
      this.csrfToken = resp.csrfToken;
      this.principal = resp.principal ?? null;
      this.memberships = resp.memberships ?? [];
      this.initialized = true;
      setAuthTokens(resp.accessToken, resp.csrfToken);
      if (resp.principal?.locale) {
        setActiveLocale(resp.principal.locale);
        this.locale = getActiveLocale();
      }
      return resp;
    } finally {
      this.loading = false;
    }
  }

  async logout(): Promise<void> {
    this.loading = true;
    try {
      try {
        await authClient.logout({});
      } catch {
        // Proceed with local session teardown even if server session already expired
      }
      this.clearSession();
      await clearOfflineCache();
    } finally {
      this.loading = false;
    }
  }

  async refresh(refreshToken = ""): Promise<RefreshResponse> {
    this.loading = true;
    try {
      const resp = await authClient.refresh({ refreshToken });
      this.accessToken = resp.accessToken;
      this.csrfToken = resp.csrfToken;
      this.principal = resp.principal ?? this.principal;
      setAuthTokens(resp.accessToken, resp.csrfToken);
      if (resp.principal?.locale) {
        setActiveLocale(resp.principal.locale);
        this.locale = getActiveLocale();
      }
      return resp;
    } finally {
      this.loading = false;
    }
  }

  async switchTenantBranch(
    tenantId: string,
    orgUnitId = "",
  ): Promise<SwitchTenantBranchResponse> {
    this.loading = true;
    try {
      clearTenantThemeTokens();
      const resp = await authClient.switchTenantBranch({
        tenantId,
        orgUnitId,
      });
      this.accessToken = resp.accessToken;
      this.principal = resp.principal ?? this.principal;
      setAuthTokens(resp.accessToken);
      return resp;
    } finally {
      this.loading = false;
    }
  }

  async loadMe(): Promise<MeResponse | null> {
    this.loading = true;
    try {
      const resp = await authClient.me({});
      this.principal = resp.principal ?? null;
      this.memberships = resp.memberships ?? [];
      this.initialized = true;
      if (resp.principal?.locale) {
        setActiveLocale(resp.principal.locale);
        this.locale = getActiveLocale();
      }
      return resp;
    } catch (err) {
      const norm = parseConnectError(err);
      if (norm.code === "UNAUTHENTICATED") {
        this.clearSession();
        this.initialized = true;
        return null;
      }
      this.initialized = true;
      throw err;
    } finally {
      this.loading = false;
    }
  }

  async startImpersonation(
    targetUserId: string,
    reason: string,
    durationMinutes = 15,
  ): Promise<StartImpersonationResponse> {
    this.loading = true;
    try {
      clearTenantThemeTokens();
      const resp = await authClient.startImpersonation({
        targetUserId,
        reason: reason.trim(),
        durationMinutes,
      });
      this.accessToken = resp.accessToken;
      this.csrfToken = resp.csrfToken;
      this.principal = resp.principal ?? null;
      setAuthTokens(resp.accessToken, resp.csrfToken);
      await this.loadMe();
      return resp;
    } finally {
      this.loading = false;
    }
  }

  async stopImpersonation(): Promise<StopImpersonationResponse> {
    this.loading = true;
    try {
      clearTenantThemeTokens();
      const resp = await authClient.stopImpersonation({});
      this.accessToken = resp.accessToken;
      this.csrfToken = resp.csrfToken;
      this.principal = resp.principal ?? null;
      setAuthTokens(resp.accessToken, resp.csrfToken);
      await this.loadMe();
      return resp;
    } finally {
      this.loading = false;
    }
  }

  async listSessions(includeTenantSessions = false, limit = 50): Promise<SessionSummary[]> {
    const resp = await authClient.listSessions({
      includeTenantSessions,
      limit,
    });
    return resp.items ?? [];
  }

  async revokeSession(sessionId: string): Promise<void> {
    await authClient.revokeSession({ sessionId });
  }

  clearSession(): void {
    this.accessToken = "";
    this.csrfToken = "";
    this.principal = null;
    this.memberships = [];
    clearAuthTokens();
    clearTenantThemeTokens();
  }

  setLocale(localeTag: string): void {
    setActiveLocale(localeTag);
    this.locale = getActiveLocale();
    if (this.principal) {
      this.principal = {
        ...this.principal,
        locale: this.locale,
      };
    }
  }
}

export const authStore = new AuthStore();
