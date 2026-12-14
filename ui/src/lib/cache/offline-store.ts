import type { JsonObject } from "@bufbuild/protobuf";

export const OFFLINE_DB_NAME = "ygg_offline_v1";
export const OFFLINE_DB_VERSION = 2;

export const STORE_MANIFESTS = "manifests";
export const STORE_SCHEMAS = "schemas";
export const STORE_COMMAND_QUEUE = "command_queue";
export const STORE_DRAFTS = "drafts";

export interface CachedManifestRecord {
  key: string;
  etag: string;
  manifestJson: JsonObject;
  updatedAt: string;
}

export interface CachedSchemaRecord {
  name: string;
  etag: string;
  formJson: JsonObject;
  gridJson: JsonObject;
  updatedAt: string;
}

export interface QueuedCommandRecord {
  id: string;
  procedure: string;
  payload: JsonObject;
  createdAt: string;
  attempts: number;
  lastError?: string;
}

export interface FormDraftRecord {
  key: string;
  schemaName: string;
  values: Record<string, unknown>;
  activeOneofs: Record<string, string>;
  updatedAt: string;
}

const memManifests = new Map<string, CachedManifestRecord>();
const memSchemas = new Map<string, CachedSchemaRecord>();
const memCommands = new Map<string, QueuedCommandRecord>();
const memDrafts = new Map<string, FormDraftRecord>();

let openedDbPromise: Promise<IDBDatabase> | null = null;
let openedForIdb: IDBFactory | undefined;

function getIDBFactory(): IDBFactory | undefined {
  if (typeof globalThis === "undefined") return undefined;
  return (globalThis as { indexedDB?: IDBFactory }).indexedDB;
}

function resetConnection(): void {
  openedDbPromise = null;
  openedForIdb = undefined;
}

function openOfflineDB(): Promise<IDBDatabase | null> {
  const idb = getIDBFactory();
  if (!idb) {
    resetConnection();
    return Promise.resolve(null);
  }

  if (openedDbPromise && openedForIdb === idb) {
    return openedDbPromise.catch(() => {
      resetConnection();
      return null;
    });
  }

  openedForIdb = idb;
  openedDbPromise = new Promise<IDBDatabase>((resolve, reject) => {
    try {
      const req = idb.open(OFFLINE_DB_NAME, OFFLINE_DB_VERSION);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(STORE_MANIFESTS)) {
          db.createObjectStore(STORE_MANIFESTS, { keyPath: "key" });
        }
        if (!db.objectStoreNames.contains(STORE_SCHEMAS)) {
          db.createObjectStore(STORE_SCHEMAS, { keyPath: "name" });
        }
        if (!db.objectStoreNames.contains(STORE_COMMAND_QUEUE)) {
          db.createObjectStore(STORE_COMMAND_QUEUE, { keyPath: "id" });
        }
        if (!db.objectStoreNames.contains(STORE_DRAFTS)) {
          db.createObjectStore(STORE_DRAFTS, { keyPath: "key" });
        }
      };
      req.onsuccess = () => {
        const db = req.result;
        db.onversionchange = () => {
          db.close();
          resetConnection();
        };
        resolve(db);
      };
      req.onerror = () => {
        reject(req.error ?? new Error("Failed to open IndexedDB"));
      };
      req.onblocked = () => {
        reject(new Error("IndexedDB open blocked"));
      };
    } catch (err) {
      reject(err);
    }
  });

  return openedDbPromise.catch(() => {
    resetConnection();
    return null;
  });
}

function runTx<T>(
  storeName: string,
  mode: IDBTransactionMode,
  op: (store: IDBObjectStore) => IDBRequest<T>,
): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    openOfflineDB().then((db) => {
      if (!db) {
        reject(new Error("IDB_UNAVAILABLE"));
        return;
      }
      try {
        const tx = db.transaction(storeName, mode);
        const store = tx.objectStore(storeName);
        const req = op(store);
        let result: T;
        req.onsuccess = () => {
          result = req.result;
        };
        tx.oncomplete = () => resolve(result);
        tx.onerror = () => reject(tx.error ?? req.error ?? new Error("IndexedDB transaction failed"));
        tx.onabort = () => reject(tx.error ?? new Error("IndexedDB transaction aborted"));
      } catch (err) {
        reject(err);
      }
    });
  });
}

export async function getCachedManifest(key: string): Promise<CachedManifestRecord | null> {
  if (!key) return null;
  try {
    const db = await openOfflineDB();
    if (!db) {
      return memManifests.get(key) ?? null;
    }
    const found = await runTx<CachedManifestRecord | undefined>(STORE_MANIFESTS, "readonly", (s) =>
      s.get(key),
    );
    return found ?? null;
  } catch {
    return memManifests.get(key) ?? null;
  }
}

export async function putCachedManifest(entry: CachedManifestRecord): Promise<void> {
  const cloned = structuredClone(entry);
  memManifests.set(cloned.key, cloned);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_MANIFESTS, "readwrite", (s) => s.put(cloned));
  } catch {
    // Already captured in memory fallback
  }
}

export async function getCachedSchema(name: string): Promise<CachedSchemaRecord | null> {
  if (!name) return null;
  try {
    const db = await openOfflineDB();
    if (!db) {
      return memSchemas.get(name) ?? null;
    }
    const found = await runTx<CachedSchemaRecord | undefined>(STORE_SCHEMAS, "readonly", (s) =>
      s.get(name),
    );
    return found ?? null;
  } catch {
    return memSchemas.get(name) ?? null;
  }
}

export async function putCachedSchema(entry: CachedSchemaRecord): Promise<void> {
  const cloned = structuredClone(entry);
  memSchemas.set(cloned.name, cloned);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_SCHEMAS, "readwrite", (s) => s.put(cloned));
  } catch {
    // Already captured in memory fallback
  }
}

export async function enqueueCommand(cmd: QueuedCommandRecord): Promise<void> {
  const cloned = structuredClone(cmd);
  memCommands.set(cloned.id, cloned);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_COMMAND_QUEUE, "readwrite", (s) => s.put(cloned));
  } catch {
    // Already captured in memory fallback
  }
}

export async function listQueuedCommands(): Promise<QueuedCommandRecord[]> {
  try {
    const db = await openOfflineDB();
    if (!db) {
      return Array.from(memCommands.values());
    }
    const rows = await runTx<QueuedCommandRecord[]>(STORE_COMMAND_QUEUE, "readonly", (s) =>
      s.getAll(),
    );
    return rows ?? [];
  } catch {
    return Array.from(memCommands.values());
  }
}

export async function removeQueuedCommand(id: string): Promise<void> {
  memCommands.delete(id);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_COMMAND_QUEUE, "readwrite", (s) => s.delete(id));
  } catch {
    // Memory already cleaned
  }
}

export async function getFormDraft(key: string): Promise<FormDraftRecord | null> {
  try {
    const db = await openOfflineDB();
    if (!db) {
      return memDrafts.get(key) ?? null;
    }
    const row = await runTx<FormDraftRecord | undefined>(STORE_DRAFTS, "readonly", (s) => s.get(key));
    return row ?? memDrafts.get(key) ?? null;
  } catch {
    return memDrafts.get(key) ?? null;
  }
}

export async function putFormDraft(record: FormDraftRecord): Promise<void> {
  const cloned = structuredClone(record);
  memDrafts.set(cloned.key, cloned);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_DRAFTS, "readwrite", (s) => s.put(cloned));
  } catch {
    // Already captured in memory fallback
  }
}

export async function deleteFormDraft(key: string): Promise<void> {
  memDrafts.delete(key);
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await runTx(STORE_DRAFTS, "readwrite", (s) => s.delete(key));
  } catch {
    // Memory already cleaned
  }
}

export async function clearOfflineCache(): Promise<void> {
  memManifests.clear();
  memSchemas.clear();
  memCommands.clear();
  memDrafts.clear();
  try {
    const db = await openOfflineDB();
    if (!db) return;
    await Promise.all([
      runTx(STORE_MANIFESTS, "readwrite", (s) => s.clear()),
      runTx(STORE_SCHEMAS, "readwrite", (s) => s.clear()),
      runTx(STORE_COMMAND_QUEUE, "readwrite", (s) => s.clear()),
      runTx(STORE_DRAFTS, "readwrite", (s) => s.clear()),
    ]);
  } catch {
    // Memory already cleared
  }
}
