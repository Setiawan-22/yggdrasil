import { describe, expect, it } from "vitest";
import { create } from "@bufbuild/protobuf";
import type { Component } from "svelte";
import {
  EnumOptionSchema,
  FieldSchemaSchema,
  FormSchemaSchema,
} from "$gen/ygg/ui/v1/schema_pb";
import type { EntityTab } from "$lib/contracts";
import { loadBuiltinComponent } from "$lib/component-registry";
import {
  filterPermittedTabs,
  formatDetailFieldValue,
  resolveBuiltinOrFallback,
} from "./detail-utils";

function makeTicketSchema() {
  return create(FormSchemaSchema, {
    name: "helpdesk.v1.Ticket",
    fields: [
      create(FieldSchemaSchema, {
        name: "id",
        jsonName: "id",
        number: 1,
        hidden: true,
      }),
      create(FieldSchemaSchema, {
        name: "title",
        jsonName: "title",
        number: 2,
        label: "Title",
      }),
      create(FieldSchemaSchema, {
        name: "priority",
        jsonName: "priority",
        number: 3,
        protoType: "enum",
        enumOptions: [
          create(EnumOptionSchema, { value: "PRIORITY_HIGH", label: "High", number: 2 }),
        ],
      }),
      create(FieldSchemaSchema, {
        name: "estimated_cost",
        jsonName: "estimatedCost",
        number: 4,
        protoType: "decimal",
        widget: "decimal",
      }),
    ],
  });
}

describe("component-fallback & detail-utils", () => {
  it("falls back safely to schema summary when componentKey is empty/missing", async () => {
    const schema = makeTicketSchema();
    const res = await resolveBuiltinOrFallback("", schema);

    expect(res.mode).toBe("schema_fallback");
    if (res.mode === "schema_fallback") {
      expect(res.reason).toBe("missing_key");
      expect(res.fallbackSchema).toBe(schema);
      expect(res.message.length).toBeGreaterThan(0);
    }
  });

  it("falls back safely via real loadBuiltinComponent when builtin key is not registered", async () => {
    const schema = makeTicketSchema();
    const res = await resolveBuiltinOrFallback("helpdesk/QueueSummary", schema, loadBuiltinComponent);

    expect(res.mode).toBe("schema_fallback");
    if (res.mode === "schema_fallback") {
      expect(res.reason).toBe("not_registered");
      expect(res.fallbackSchema).toBe(schema);
      expect(res.message).toContain("helpdesk/QueueSummary");
    }
  });

  it("catches loader errors without throwing and returns safe schema fallback", async () => {
    const schema = makeTicketSchema();
    const failingLoader = async () => {
      throw new Error("chunk load failed");
    };

    const res = await resolveBuiltinOrFallback("broken/Widget", schema, failingLoader);
    expect(res.mode).toBe("schema_fallback");
    if (res.mode === "schema_fallback") {
      expect(res.reason).toBe("load_error");
      expect(res.fallbackSchema).toBe(schema);
    }
  });

  it("returns builtin component when loader succeeds", async () => {
    const schema = makeTicketSchema();
    const FakeBuiltin = (() => {}) as unknown as Component<any>;

    const res = await resolveBuiltinOrFallback(
      "helpdesk/TicketQueue",
      schema,
      async () => FakeBuiltin,
    );

    expect(res.mode).toBe("builtin");
    if (res.mode === "builtin") {
      expect(res.component).toBe(FakeBuiltin);
    }
  });

  it("filters entity tabs by Cedar permissions and formats detail values cleanly", () => {
    const schema = makeTicketSchema();
    const tabs: EntityTab[] = [
      { id: "overview", label: "Overview", renderMode: "schema" },
      {
        id: "audit",
        label: "Audit Trail",
        renderMode: "builtin",
        componentKey: "core/AuditTimeline",
        requiredAction: "audit.read",
      },
    ];

    expect(filterPermittedTabs(tabs, []).map((t) => t.id)).toEqual(["overview"]);
    expect(filterPermittedTabs(tabs, ["audit.read"]).map((t) => t.id)).toEqual([
      "overview",
      "audit",
    ]);

    const record = {
      title: "Network outage",
      priority: "PRIORITY_HIGH",
      estimatedCost: "1234567890.50",
    };

    expect(formatDetailFieldValue(schema.fields[1], record)).toBe("Network outage");
    expect(formatDetailFieldValue(schema.fields[2], record)).toBe("High");
    expect(formatDetailFieldValue(schema.fields[3], record)).toBe("1234567890.50");
  });
});
