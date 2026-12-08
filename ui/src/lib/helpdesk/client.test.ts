import { create } from "@bufbuild/protobuf";
import { TimestampSchema } from "@bufbuild/protobuf/wkt";
import { describe, expect, it, vi } from "vitest";
import { TicketSchema, TicketStatus } from "$gen/helpdesk/v1/ticket_pb";
import { builtinRegistry, loadBuiltinComponent } from "$lib/component-registry";

vi.mock("../builtins/HelpdeskQueueSummary.svelte", () => ({
  default: function HelpdeskQueueSummaryStub() {},
}));
import {
  buildCreateTicketRequest,
  buildUpdateTicketRequest,
  fileToUint8Array,
  slugToTicketStatus,
  ticketRecordToFormInitial,
  ticketStatusToSlug,
  ticketToRecord,
} from "./client";

describe("helpdesk client helpers & builtin registry", () => {
  it("converts TicketStatus enums and slugs symmetrically", () => {
    expect(ticketStatusToSlug(TicketStatus.OPEN)).toBe("open");
    expect(ticketStatusToSlug(TicketStatus.PENDING_APPROVAL)).toBe("pending_approval");
    expect(ticketStatusToSlug(TicketStatus.IN_PROGRESS)).toBe("in_progress");
    expect(ticketStatusToSlug(TicketStatus.RESOLVED)).toBe("resolved");
    expect(ticketStatusToSlug(TicketStatus.CLOSED)).toBe("closed");
    expect(ticketStatusToSlug("TICKET_STATUS_IN_PROGRESS")).toBe("in_progress");
    expect(ticketStatusToSlug("TICKET_STATUS_PENDING_APPROVAL")).toBe("pending_approval");
    expect(ticketStatusToSlug(TicketStatus.UNSPECIFIED)).toBe("unspecified");

    expect(slugToTicketStatus("open")).toBe(TicketStatus.OPEN);
    expect(slugToTicketStatus("pending_approval")).toBe(TicketStatus.PENDING_APPROVAL);
    expect(slugToTicketStatus("5")).toBe(TicketStatus.PENDING_APPROVAL);
    expect(slugToTicketStatus("in_progress")).toBe(TicketStatus.IN_PROGRESS);
    expect(slugToTicketStatus("TICKET_STATUS_RESOLVED")).toBe(TicketStatus.RESOLVED);
    expect(slugToTicketStatus("4")).toBe(TicketStatus.CLOSED);
    expect(slugToTicketStatus("unknown")).toBe(TicketStatus.UNSPECIFIED);
  });

  it("maps Ticket proto message to dual snake_case + camelCase record via ticketToRecord", () => {
    const ticket = create(TicketSchema, {
      id: "01900000-0000-7000-8000-000000000010",
      ticketNo: "TKT-2026-0001",
      title: "Printer offline",
      description: "Floor 3 laser printer unreachable",
      status: TicketStatus.IN_PROGRESS,
      priority: 2,
      estimatedCost: "125000.50",
      currencyCode: "IDR",
      orgUnitId: "01900000-0000-7000-8000-000000000101",
      orgUnitName: "Jakarta HQ",
      requesterMembershipId: "01900000-0000-7000-8000-000000000201",
      assigneeMembershipId: "01900000-0000-7000-8000-000000000202",
      attachmentFileId: "01900000-0000-7000-8000-000000000301",
      version: 4n,
      createdAt: create(TimestampSchema, { seconds: 1767225600n, nanos: 0 }),
      updatedAt: create(TimestampSchema, { seconds: 1767229200n, nanos: 0 }),
    });

    const record = ticketToRecord(ticket);

    expect(record.id).toBe("01900000-0000-7000-8000-000000000010");
    expect(record.ticket_no).toBe("TKT-2026-0001");
    expect(record.ticketNo).toBe("TKT-2026-0001");
    expect(record.status).toBe("in_progress");
    expect(record.priority).toBe(2);
    expect(record.estimated_cost).toBe("125000.50");
    expect(record.estimatedCost).toBe("125000.50");
    expect(record.currency_code).toBe("IDR");
    expect(record.currencyCode).toBe("IDR");
    expect(record.org_unit_id).toBe("01900000-0000-7000-8000-000000000101");
    expect(record.orgUnitId).toBe("01900000-0000-7000-8000-000000000101");
    expect(record.org_unit_name).toBe("Jakarta HQ");
    expect(record.orgUnitName).toBe("Jakarta HQ");
    expect(record.assignee_membership_id).toBe("01900000-0000-7000-8000-000000000202");
    expect(record.assigneeMembershipId).toBe("01900000-0000-7000-8000-000000000202");
    expect(record.attachment_file_id).toBe("01900000-0000-7000-8000-000000000301");
    expect(record.attachmentFileId).toBe("01900000-0000-7000-8000-000000000301");
    expect(record.version).toBe("4");
    expect(record.created_at).toBe("2026-01-01T00:00:00.000Z");
    expect(record.createdAt).toBe("2026-01-01T00:00:00.000Z");
    expect(record.updated_at).toBe("2026-01-01T01:00:00.000Z");
    expect(record.updatedAt).toBe("2026-01-01T01:00:00.000Z");
  });

  it("converts ticket records back into DynamicForm initial values with enum names", () => {
    const initial = ticketRecordToFormInitial({
      id: "01900000-0000-7000-8000-000000000010",
      ticketNo: "TKT-2026-0001",
      title: "VPN down",
      status: "resolved",
      priority: 1,
      estimatedCost: "50000.00",
      currencyCode: "IDR",
    });

    expect(initial.status).toBe("TICKET_STATUS_RESOLVED");
    expect(initial.ticket_no).toBe("TKT-2026-0001");
    expect(initial.estimated_cost).toBe("50000.00");
    expect(initial.currency_code).toBe("IDR");
    expect(initial.priority).toBe(1);
  });

  it("builds CreateTicketRequest with camelCase or snake_case payloads and orgUnit fallback", () => {
    const req = buildCreateTicketRequest(
      {
        title: "  Urgent Printer Outage  ",
        description: "Cannot print invoices",
        status: "TICKET_STATUS_IN_PROGRESS",
        priority: 2,
        estimatedCost: "125000.50",
        currencyCode: "usd",
        assigneeMembershipId: "01900000-0000-7000-8000-000000000202",
      },
      "01900000-0000-7000-8000-000000000101",
    );

    expect(req.title).toBe("Urgent Printer Outage");
    expect(req.description).toBe("Cannot print invoices");
    expect(req.status).toBe(TicketStatus.IN_PROGRESS);
    expect(req.priority).toBe(2);
    expect(req.estimatedCost).toBe("125000.50");
    expect(req.currencyCode).toBe("USD");
    expect(req.orgUnitId).toBe("01900000-0000-7000-8000-000000000101");
    expect(req.assigneeMembershipId).toBe("01900000-0000-7000-8000-000000000202");

    const defaultsReq = buildCreateTicketRequest({
      title: "Network slow",
      status: "open",
      priority: "4",
      estimated_cost: "99.95",
      currency_code: "idr",
      org_unit_id: "01900000-0000-7000-8000-000000000102",
    });

    expect(defaultsReq.status).toBe(TicketStatus.OPEN);
    expect(defaultsReq.priority).toBe(4);
    expect(defaultsReq.estimatedCost).toBe("99.95");
    expect(defaultsReq.currencyCode).toBe("IDR");
    expect(defaultsReq.orgUnitId).toBe("01900000-0000-7000-8000-000000000102");
  });

  it("builds UpdateTicketRequest handling number, bigint, and string versions", () => {
    const r1 = buildUpdateTicketRequest("01900000-0000-7000-8000-000000000010", 3, {
      title: "Updated title",
      status: "TICKET_STATUS_CLOSED",
      priority: 1,
      estimatedCost: "250000.00",
      currencyCode: "IDR",
    });
    expect(r1.id).toBe("01900000-0000-7000-8000-000000000010");
    expect(r1.version).toBe(3n);
    expect(r1.status).toBe(TicketStatus.CLOSED);
    expect(r1.priority).toBe(1);

    const r2 = buildUpdateTicketRequest("01900000-0000-7000-8000-000000000010", 7n, {
      title: "Bigint version",
      status: "resolved",
      priority: "2",
    });
    expect(r2.version).toBe(7n);
    expect(r2.status).toBe(TicketStatus.RESOLVED);
    expect(r2.estimatedCost).toBe("0.00");
    expect(r2.currencyCode).toBe("IDR");

    const r3 = buildUpdateTicketRequest("01900000-0000-7000-8000-000000000010", "12", {
      title: "String version",
      status: "open",
      priority: 3,
    });
    expect(r3.version).toBe(12n);
  });

  it("reads File contents into Uint8Array via fileToUint8Array", async () => {
    const file = new File(["hello-yggdrasil"], "note.txt", { type: "text/plain" });
    const bytes = await fileToUint8Array(file);
    expect(bytes).toBeInstanceOf(Uint8Array);
    expect(new TextDecoder().decode(bytes)).toBe("hello-yggdrasil");
  });

  it("resolves registered HelpdeskQueueSummary builtin and returns null for missing builtin", async () => {
    expect(Object.hasOwn(builtinRegistry, "builtins/HelpdeskQueueSummary")).toBe(true);
    const summaryComp = await loadBuiltinComponent("builtins/HelpdeskQueueSummary");
    expect(summaryComp).not.toBeNull();

    const missingComp = await loadBuiltinComponent("builtins/MissingHelpdeskWidget");
    expect(missingComp).toBeNull();
  });
});
