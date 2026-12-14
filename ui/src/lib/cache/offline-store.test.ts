import "fake-indexeddb/auto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  clearOfflineCache,
  deleteFormDraft,
  enqueueCommand,
  getCachedManifest,
  getCachedSchema,
  getFormDraft,
  listQueuedCommands,
  OFFLINE_DB_NAME,
  putCachedManifest,
  putCachedSchema,
  putFormDraft,
  removeQueuedCommand,
  STORE_COMMAND_QUEUE,
  STORE_DRAFTS,
  STORE_MANIFESTS,
  STORE_SCHEMAS,
} from "./offline-store";

describe("offline-store (T6 IndexedDB & memory fallback)", () => {
  beforeEach(async () => {
    await clearOfflineCache();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("creates ygg_offline_v1 stores and caches manifests & schemas with ETags", async () => {
    await putCachedManifest({
      key: "tenant:t1:ou:ou1",
      etag: '"etag-m-1"',
      manifestJson: { appName: "Helpdesk", etag: '"etag-m-1"' },
      updatedAt: "2026-11-22T12:00:00.000Z",
    });

    const manifest = await getCachedManifest("tenant:t1:ou:ou1");
    expect(manifest).not.toBeNull();
    expect(manifest?.etag).toBe('"etag-m-1"');
    expect(manifest?.manifestJson.appName).toBe("Helpdesk");

    await putCachedSchema({
      name: "helpdesk.v1.Ticket",
      etag: '"etag-s-1"',
      formJson: { name: "helpdesk.v1.Ticket", fields: [] },
      gridJson: { name: "helpdesk.v1.Ticket", columns: [] },
      updatedAt: "2026-11-22T12:00:00.000Z",
    });

    const schema = await getCachedSchema("helpdesk.v1.Ticket");
    expect(schema).not.toBeNull();
    expect(schema?.etag).toBe('"etag-s-1"');

    await enqueueCommand({
      id: "cmd-1",
      procedure: "/helpdesk.v1.TicketService/CreateTicket",
      payload: { title: "Printer jam" },
      createdAt: "2026-11-22T12:00:00.000Z",
      attempts: 0,
    });
    expect(await listQueuedCommands()).toHaveLength(1);
    await removeQueuedCommand("cmd-1");

    await putFormDraft({
      key: "form:helpdesk.v1.Ticket",
      schemaName: "helpdesk.v1.Ticket",
      values: { title: "Draft Printer" },
      activeOneofs: {},
      updatedAt: "2026-12-14T15:00:00.000Z",
    });
    const draft = await getFormDraft("form:helpdesk.v1.Ticket");
    expect(draft?.values.title).toBe("Draft Printer");
    await deleteFormDraft("form:helpdesk.v1.Ticket");
    expect(await getFormDraft("form:helpdesk.v1.Ticket")).toBeNull();
    expect(STORE_DRAFTS).toBe("drafts");
    expect(await listQueuedCommands()).toHaveLength(0);

    // Verify the underlying IndexedDB schema names directly
    const db = await new Promise<IDBDatabase>((resolve, reject) => {
      const req = indexedDB.open(OFFLINE_DB_NAME);
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
    });
    expect(db.objectStoreNames.contains(STORE_MANIFESTS)).toBe(true);
    expect(db.objectStoreNames.contains(STORE_SCHEMAS)).toBe(true);
    expect(db.objectStoreNames.contains(STORE_COMMAND_QUEUE)).toBe(true);
    db.close();

    await clearOfflineCache();
    expect(await getCachedManifest("tenant:t1:ou:ou1")).toBeNull();
    expect(await getCachedSchema("helpdesk.v1.Ticket")).toBeNull();
  });

  it("falls back cleanly to in-memory storage when indexedDB is unavailable", async () => {
    vi.stubGlobal("indexedDB", undefined);

    await putCachedManifest({
      key: "tenant:fallback",
      etag: '"etag-mem"',
      manifestJson: { appName: "Fallback" },
      updatedAt: "2026-11-22T12:00:00.000Z",
    });
    const manifest = await getCachedManifest("tenant:fallback");
    expect(manifest?.etag).toBe('"etag-mem"');

    await putCachedSchema({
      name: "demo.v1.Item",
      etag: '"etag-item"',
      formJson: { name: "demo.v1.Item" },
      gridJson: { name: "demo.v1.Item" },
      updatedAt: "2026-11-22T12:00:00.000Z",
    });
    const schema = await getCachedSchema("demo.v1.Item");
    expect(schema?.etag).toBe('"etag-item"');

    await enqueueCommand({
      id: "cmd-mem-1",
      procedure: "/demo.v1.ItemService/Create",
      payload: { name: "Alpha" },
      createdAt: "2026-11-22T12:00:00.000Z",
      attempts: 1,
    });
    expect(await listQueuedCommands()).toHaveLength(1);

    await clearOfflineCache();
    expect(await getCachedManifest("tenant:fallback")).toBeNull();
    expect(await getCachedSchema("demo.v1.Item")).toBeNull();
    expect(await listQueuedCommands()).toHaveLength(0);
  });
});
