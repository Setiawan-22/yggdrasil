import { create, type JsonObject } from "@bufbuild/protobuf";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { createClient } from "@connectrpc/connect";
import {
  CreateTicketRequestSchema,
  TicketService,
  TicketStatus,
  UpdateTicketRequestSchema,
  type CreateTicketRequest,
  type Ticket,
  type UpdateTicketRequest,
} from "$gen/helpdesk/v1/ticket_pb";
import { transport } from "$lib/rpc";

export const ticketClient = createClient(TicketService, transport);

const STATUS_TO_SLUG: Record<number, string> = {
  [TicketStatus.OPEN]: "open",
  [TicketStatus.PENDING_APPROVAL]: "pending_approval",
  [TicketStatus.IN_PROGRESS]: "in_progress",
  [TicketStatus.RESOLVED]: "resolved",
  [TicketStatus.CLOSED]: "closed",
};

const STATUS_TO_ENUM_NAME: Record<number, string> = {
  [TicketStatus.OPEN]: "TICKET_STATUS_OPEN",
  [TicketStatus.PENDING_APPROVAL]: "TICKET_STATUS_PENDING_APPROVAL",
  [TicketStatus.IN_PROGRESS]: "TICKET_STATUS_IN_PROGRESS",
  [TicketStatus.RESOLVED]: "TICKET_STATUS_RESOLVED",
  [TicketStatus.CLOSED]: "TICKET_STATUS_CLOSED",
};

const STATUS_TO_LABEL: Record<number, string> = {
  [TicketStatus.OPEN]: "Open",
  [TicketStatus.PENDING_APPROVAL]: "Pending Approval",
  [TicketStatus.IN_PROGRESS]: "In Progress",
  [TicketStatus.RESOLVED]: "Resolved",
  [TicketStatus.CLOSED]: "Closed",
};

export function slugToTicketStatus(raw: unknown): TicketStatus {
  if (typeof raw === "number") {
    if (
      raw === TicketStatus.OPEN ||
      raw === TicketStatus.IN_PROGRESS ||
      raw === TicketStatus.RESOLVED ||
      raw === TicketStatus.CLOSED ||
      raw === TicketStatus.PENDING_APPROVAL
    ) {
      return raw;
    }
    return TicketStatus.UNSPECIFIED;
  }

  if (typeof raw !== "string") {
    return TicketStatus.UNSPECIFIED;
  }

  const normalized = raw.trim().toLowerCase().replace(/[\s-]+/g, "_");
  switch (normalized) {
    case "1":
    case "open":
    case "ticket_status_open":
      return TicketStatus.OPEN;
    case "2":
    case "in_progress":
    case "ticket_status_in_progress":
      return TicketStatus.IN_PROGRESS;
    case "3":
    case "resolved":
    case "ticket_status_resolved":
      return TicketStatus.RESOLVED;
    case "4":
    case "closed":
    case "ticket_status_closed":
      return TicketStatus.CLOSED;
    case "5":
    case "pending_approval":
    case "ticket_status_pending_approval":
      return TicketStatus.PENDING_APPROVAL;
    default:
      return TicketStatus.UNSPECIFIED;
  }
}

export function ticketStatusToSlug(status: TicketStatus | string | number): string {
  const enumVal = slugToTicketStatus(status);
  return STATUS_TO_SLUG[enumVal] ?? "unspecified";
}

export function ticketStatusToEnumName(status: TicketStatus | string | number): string {
  const enumVal = slugToTicketStatus(status);
  return STATUS_TO_ENUM_NAME[enumVal] ?? "";
}

export function ticketStatusLabel(status: TicketStatus | string | number): string {
  const enumVal = slugToTicketStatus(status);
  return STATUS_TO_LABEL[enumVal] ?? "Unspecified";
}

export function ticketStatusDetailVariant(
  status: TicketStatus | string | number,
): "default" | "primary" | "success" | "warning" | "danger" {
  switch (slugToTicketStatus(status)) {
    case TicketStatus.OPEN:
    case TicketStatus.PENDING_APPROVAL:
      return "warning";
    case TicketStatus.IN_PROGRESS:
      return "primary";
    case TicketStatus.RESOLVED:
      return "success";
    default:
      return "default";
  }
}

export function timestampToIso(ts?: Timestamp): string {
  if (!ts) {
    return "";
  }
  const ms = Number(ts.seconds) * 1000 + Math.floor((ts.nanos ?? 0) / 1_000_000);
  if (!Number.isFinite(ms)) {
    return "";
  }
  const date = new Date(ms);
  return Number.isNaN(date.getTime()) ? "" : date.toISOString();
}

export function ticketToRecord(t: Ticket): Record<string, unknown> {
  const createdAtIso = timestampToIso(t.createdAt);
  const updatedAtIso = timestampToIso(t.updatedAt);
  const statusSlug = ticketStatusToSlug(t.status);
  const versionStr = t.version !== undefined && t.version !== null ? t.version.toString() : "0";

  return {
    id: t.id,
    ticket_no: t.ticketNo,
    ticketNo: t.ticketNo,
    title: t.title,
    description: t.description,
    status: statusSlug,
    priority: t.priority,
    estimated_cost: t.estimatedCost,
    estimatedCost: t.estimatedCost,
    currency_code: t.currencyCode,
    currencyCode: t.currencyCode,
    org_unit_id: t.orgUnitId,
    orgUnitId: t.orgUnitId,
    org_unit_name: t.orgUnitName,
    orgUnitName: t.orgUnitName,
    requester_membership_id: t.requesterMembershipId,
    requesterMembershipId: t.requesterMembershipId,
    assignee_membership_id: t.assigneeMembershipId,
    assigneeMembershipId: t.assigneeMembershipId,
    attachment_file_id: t.attachmentFileId,
    attachmentFileId: t.attachmentFileId,
    version: versionStr,
    created_at: createdAtIso,
    createdAt: createdAtIso,
    updated_at: updatedAtIso,
    updatedAt: updatedAtIso,
  };
}

export function ticketRecordToFormInitial(r: Record<string, unknown>): Record<string, unknown> {
  const statusEnum = ticketStatusToEnumName(
    (r.status as TicketStatus | string | number | undefined) ?? "",
  );
  const ticketNo = r.ticket_no ?? r.ticketNo ?? "";
  const estimatedCost = r.estimated_cost ?? r.estimatedCost ?? "";
  const currencyCode = r.currency_code ?? r.currencyCode ?? "IDR";
  const orgUnitId = r.org_unit_id ?? r.orgUnitId ?? "";
  const orgUnitName = r.org_unit_name ?? r.orgUnitName ?? "";
  const requesterMembershipId = r.requester_membership_id ?? r.requesterMembershipId ?? "";
  const assigneeMembershipId = r.assignee_membership_id ?? r.assigneeMembershipId ?? "";
  const attachmentFileId = r.attachment_file_id ?? r.attachmentFileId ?? "";
  const createdAt = r.created_at ?? r.createdAt ?? "";
  const updatedAt = r.updated_at ?? r.updatedAt ?? "";

  return {
    ...r,
    ticket_no: ticketNo,
    ticketNo,
    status: statusEnum || (typeof r.status === "string" ? r.status : ""),
    estimated_cost: estimatedCost,
    estimatedCost,
    currency_code: currencyCode,
    currencyCode,
    org_unit_id: orgUnitId,
    orgUnitId,
    org_unit_name: orgUnitName,
    orgUnitName,
    requester_membership_id: requesterMembershipId,
    requesterMembershipId,
    assignee_membership_id: assigneeMembershipId,
    assigneeMembershipId,
    attachment_file_id: attachmentFileId,
    attachmentFileId,
    created_at: createdAt,
    createdAt,
    updated_at: updatedAt,
    updatedAt,
  };
}

function readStringField(payload: JsonObject, ...keys: string[]): string {
  for (const key of keys) {
    const val = payload[key];
    if (typeof val === "string") {
      return val.trim();
    }
    if (typeof val === "number" && Number.isFinite(val)) {
      return String(val);
    }
  }
  return "";
}

function parsePriority(raw: unknown, fallback = 3): number {
  if (typeof raw === "number" && Number.isFinite(raw)) {
    return Math.trunc(raw);
  }
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (trimmed !== "") {
      const n = Number(trimmed);
      if (Number.isFinite(n)) {
        return Math.trunc(n);
      }
    }
  }
  return fallback;
}

function parseVersionBigInt(version: number | bigint | string): bigint {
  if (typeof version === "bigint") {
    return version;
  }
  if (typeof version === "number") {
    return Number.isFinite(version) ? BigInt(Math.trunc(version)) : 0n;
  }
  const trimmed = String(version ?? "").trim();
  if (!trimmed || !/^-?\d+$/.test(trimmed)) {
    return 0n;
  }
  return BigInt(trimmed);
}

export function buildCreateTicketRequest(
  payload: JsonObject,
  activeOrgUnitId?: string,
): CreateTicketRequest {
  const parsedStatus = slugToTicketStatus(payload.status);
  const status = parsedStatus === TicketStatus.UNSPECIFIED ? TicketStatus.OPEN : parsedStatus;
  const estimatedCost = readStringField(payload, "estimatedCost", "estimated_cost") || "0.00";
  const currencyCode = (readStringField(payload, "currencyCode", "currency_code") || "IDR").toUpperCase();
  const orgUnitId =
    readStringField(payload, "orgUnitId", "org_unit_id") || (activeOrgUnitId?.trim() ?? "");

  return create(CreateTicketRequestSchema, {
    title: readStringField(payload, "title"),
    description: readStringField(payload, "description"),
    status,
    priority: parsePriority(payload.priority, 3),
    estimatedCost,
    currencyCode,
    orgUnitId,
    assigneeMembershipId: readStringField(payload, "assigneeMembershipId", "assignee_membership_id"),
  });
}

export function buildUpdateTicketRequest(
  id: string,
  version: number | bigint | string,
  payload: JsonObject,
): UpdateTicketRequest {
  const parsedStatus = slugToTicketStatus(payload.status);
  const status = parsedStatus === TicketStatus.UNSPECIFIED ? TicketStatus.OPEN : parsedStatus;
  const estimatedCost = readStringField(payload, "estimatedCost", "estimated_cost") || "0.00";
  const currencyCode = (readStringField(payload, "currencyCode", "currency_code") || "IDR").toUpperCase();

  return create(UpdateTicketRequestSchema, {
    id: id.trim(),
    version: parseVersionBigInt(version),
    title: readStringField(payload, "title"),
    description: readStringField(payload, "description"),
    status,
    priority: parsePriority(payload.priority, 3),
    estimatedCost,
    currencyCode,
    assigneeMembershipId: readStringField(payload, "assigneeMembershipId", "assignee_membership_id"),
  });
}

export async function fileToUint8Array(file: File): Promise<Uint8Array> {
  if (typeof file.arrayBuffer === "function") {
    return new Uint8Array(await file.arrayBuffer());
  }
  if (typeof FileReader !== "undefined") {
    return await new Promise<Uint8Array>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => {
        if (reader.result instanceof ArrayBuffer) {
          resolve(new Uint8Array(reader.result));
        } else {
          reject(new Error("Failed to read file as ArrayBuffer"));
        }
      };
      reader.onerror = () => {
        reject(reader.error ?? new Error("Failed to read file"));
      };
      reader.readAsArrayBuffer(file);
    });
  }
  return new Uint8Array(await new Response(file).arrayBuffer());
}
