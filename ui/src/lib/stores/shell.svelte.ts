import { fromJson, toJson, type JsonObject } from "@bufbuild/protobuf";
import { GetManifestResponseSchema, type GetManifestResponse } from "$gen/ygg/shell/v1/shell_pb";
import { getCachedManifest, putCachedManifest } from "../cache/offline-store";
import type { NormalizedRpcError } from "../contracts";
import { CLIENT_VERSION, handleRpcError, shellClient } from "../rpc";
import {
  applyTenantThemeTokens,
  clearTenantThemeTokens,
  isSafeThemeTokenEntry,
} from "./theme-helpers";

export type SyncState = "online" | "syncing" | "offline" | "stale";

export { applyTenantThemeTokens, clearTenantThemeTokens, isSafeThemeTokenEntry };

class ShellStore {
  syncState = $state<SyncState>("online");
  manifest = $state<GetManifestResponse | null>(null);
  sidebarCollapsed = $state(false);
  versionConflict = $state<NormalizedRpcError | null>(null);
  loading = $state(false);

  private grantedPermissionsSet = $derived(new Set(this.manifest?.grantedPermissions ?? []));

  get singleTenant(): boolean {
    return Boolean(this.manifest?.singleTenant);
  }

  hasPermission(action: string): boolean {
    if (!action) return false;
    return this.grantedPermissionsSet.has(action) || this.grantedPermissionsSet.has("*");
  }

  toggleSidebar(): void {
    this.sidebarCollapsed = !this.sidebarCollapsed;
  }

  setVersionConflict(err: NormalizedRpcError | null): void {
    this.versionConflict = err;
  }

  clearManifest(): void {
    this.manifest = null;
    this.syncState = "online";
    clearTenantThemeTokens();
  }

  async loadManifest(
    tenantKey = "active",
    forceRefresh = false,
  ): Promise<GetManifestResponse | null> {
    const cacheKey = `manifest:${tenantKey || "active"}`;
    this.loading = true;
    this.syncState = "syncing";

    const cached = await getCachedManifest(cacheKey);
    if (cached && !this.manifest && !forceRefresh) {
      try {
        const hydrated = fromJson(GetManifestResponseSchema, cached.manifestJson, {
          ignoreUnknownFields: true,
        });
        this.manifest = hydrated;
        applyTenantThemeTokens(hydrated.activeTenant?.themeTokens);
      } catch {
        // Ignore corrupted cache entry and fetch live
      }
    }

    try {
      const resp = await shellClient.getManifest({
        clientVersion: CLIENT_VERSION,
        capabilities: ["schema", "builtin", "offline-t6"],
      });
      this.manifest = resp;
      this.syncState = "online";
      applyTenantThemeTokens(resp.activeTenant?.themeTokens);

      await putCachedManifest({
        key: cacheKey,
        etag: resp.etag,
        manifestJson: toJson(GetManifestResponseSchema, resp) as JsonObject,
        updatedAt: new Date().toISOString(),
      });
      return resp;
    } catch (err) {
      const isOffline = typeof navigator !== "undefined" && navigator.onLine === false;
      if (cached) {
        try {
          const hydrated = fromJson(GetManifestResponseSchema, cached.manifestJson, {
            ignoreUnknownFields: true,
          });
          this.manifest = hydrated;
          applyTenantThemeTokens(hydrated.activeTenant?.themeTokens);
          this.syncState = isOffline ? "offline" : "stale";
          return hydrated;
        } catch {
          // Fall through to RPC error handling
        }
      }
      this.syncState = isOffline ? "offline" : "stale";
      handleRpcError(err);
      return null;
    } finally {
      this.loading = false;
    }
  }
}

export const shellStore = new ShellStore();
