import { describe, expect, it } from "vitest";
import { create, type MessageInitShape } from "@bufbuild/protobuf";
import type { Component } from "svelte";
import {
  EnumOptionSchema,
  FieldSchemaSchema,
  FormSchemaSchema,
  type FieldSchema,
  type FormSchema,
} from "$gen/ygg/ui/v1/schema_pb";
import type { FieldErrorInfo, FormWidgetProps } from "$lib/contracts";
import {
  buildFormPayload,
  buildSectionRenderItems,
  groupFormFields,
  guardDecimalFields,
  initFormState,
  mergeFieldErrors,
  resolveWidgetComponent,
  resolveWidgetKind,
  validateFormValues,
} from "./form-utils";

function makeField(overrides: MessageInitShape<typeof FieldSchemaSchema>): FieldSchema {
  return create(FieldSchemaSchema, {
    name: "field",
    jsonName: "field",
    number: 1,
    protoType: "string",
    label: "Field",
    group: "general",
    order: 10,
    ...overrides,
  });
}

function makeSchema(fields: FieldSchema[], name = "helpdesk.v1.Ticket"): FormSchema {
  return create(FormSchemaSchema, { name, fields });
}

describe("form-utils", () => {
  it("groups fields by group || 'general', omits hidden fields, and sorts by (order, number)", () => {
    const schema = makeSchema([
      makeField({ name: "notes", jsonName: "notes", number: 5, order: 20, group: "details" }),
      makeField({ name: "id", jsonName: "id", number: 1, order: 1, hidden: true, group: "general" }),
      makeField({ name: "title", jsonName: "title", number: 4, order: 10, group: "" }),
      makeField({ name: "code", jsonName: "code", number: 2, order: 10, group: "general" }),
      makeField({ name: "priority", jsonName: "priority", number: 3, order: 5, group: "details" }),
    ]);

    const sections = groupFormFields(schema);
    expect(sections.map((s) => s.group)).toEqual(["details", "general"]);
    expect(sections[0].fields.map((f) => f.name)).toEqual(["priority", "notes"]);
    // Same order (10) falls back to protobuf field number (2 < 4), hidden "id" omitted.
    expect(sections[1].fields.map((f) => f.name)).toEqual(["code", "title"]);
  });

  it("strips hidden and readonly fields from emitted JsonObject payload (H-4)", () => {
    const schema = makeSchema([
      makeField({ name: "id", jsonName: "id", number: 1, hidden: true }),
      makeField({ name: "ticket_number", jsonName: "ticketNumber", number: 2, readonly: true }),
      makeField({ name: "title", jsonName: "title", number: 3 }),
      makeField({ name: "is_urgent", jsonName: "isUrgent", number: 4, protoType: "bool" }),
    ]);

    const { values, activeOneofs } = initFormState(schema, {
      id: "01900000-0000-7000-8000-000000000001",
      ticket_number: "TKT-2026-0001",
      title: "  Printer offline  ",
      is_urgent: true,
    });

    const payload = buildFormPayload(schema, values, activeOneofs);
    expect(payload).toEqual({
      title: "Printer offline",
      isUrgent: true,
    });
    expect("id" in payload).toBe(false);
    expect("ticketNumber" in payload).toBe(false);
    expect("ticket_number" in payload).toBe(false);
  });

  it("guards decimal fields before submission and preserves arbitrary precision strings", () => {
    const schema = makeSchema([
      makeField({
        name: "estimated_cost",
        jsonName: "estimatedCost",
        number: 1,
        protoType: "decimal",
        widget: "decimal",
        required: true,
      }),
      makeField({
        name: "discount",
        jsonName: "discount",
        number: 2,
        protoType: "string",
        widget: "decimal",
        required: false,
      }),
    ]);

    const bad = guardDecimalFields(schema, {
      estimated_cost: "12.34abc",
      discount: "",
    });
    expect(bad.ok).toBe(false);
    if (!bad.ok) {
      expect(bad.errors.estimated_cost).toHaveLength(1);
      expect(bad.errors.estimated_cost[0].code).toBe("INVALID_DECIMAL");
    }

    const reqMissing = guardDecimalFields(schema, {
      estimated_cost: "   ",
      discount: "",
    });
    expect(reqMissing.ok).toBe(false);
    if (!reqMissing.ok) {
      expect(reqMissing.errors.estimated_cost[0].code).toBe("REQUIRED");
    }

    const highPrecision = "98765432109876543210123456.789012345678";
    const good = guardDecimalFields(schema, {
      estimated_cost: ` ${highPrecision} `,
      discount: "-0.00",
    });
    expect(good.ok).toBe(true);
    if (good.ok) {
      expect(good.values.estimated_cost).toBe(highPrecision);
      expect(good.values.discount).toBe("0");
    }

    const payload = buildFormPayload(schema, {
      estimated_cost: highPrecision,
      discount: "-0.00",
    });
    expect(payload.estimatedCost).toBe(highPrecision);
    expect(payload.discount).toBe("0");
  });

  it("validates integer and float fields before payload serialization (H-8)", () => {
    const schema = makeSchema([
      makeField({ name: "estimated_hours", jsonName: "estimatedHours", number: 1, protoType: "int32" }),
      makeField({ name: "big_counter", jsonName: "bigCounter", number: 2, protoType: "int64" }),
    ]);

    const errs = validateFormValues(schema, {
      estimated_hours: "6.5",
      big_counter: "9007199254740993",
    });
    expect(errs.estimated_hours).toHaveLength(1);
    expect(errs.estimated_hours[0].code).toBe("INVALID_INTEGER");
    expect(errs.big_counter).toBeUndefined();

    const payload = buildFormPayload(schema, {
      estimated_hours: "8",
      big_counter: "9007199254740993",
    });
    expect(payload).toEqual({
      estimatedHours: 8,
      bigCounter: "9007199254740993",
    });
  });

  it("supports repeated scalar arrays in validation and payload", () => {
    const schema = makeSchema([
      makeField({ name: "tags", jsonName: "tags", number: 1, repeated: true, required: true }),
      makeField({
        name: "milestones",
        jsonName: "milestones",
        number: 2,
        protoType: "decimal",
        widget: "decimal",
        repeated: true,
      }),
    ]);

    const emptyErrs = validateFormValues(schema, { tags: ["", "  "], milestones: [] });
    expect(emptyErrs.tags).toHaveLength(1);
    expect(emptyErrs.tags[0].code).toBe("REQUIRED");

    const badDecimal = guardDecimalFields(schema, {
      tags: ["ops"],
      milestones: ["10.50", "bad"],
    });
    expect(badDecimal.ok).toBe(false);
    if (!badDecimal.ok) {
      expect(badDecimal.errors.milestones[0].code).toBe("INVALID_DECIMAL");
    }

    const payload = buildFormPayload(schema, {
      tags: [" urgent ", "", "hardware"],
      milestones: ["100.25", "200.75"],
    });
    expect(payload).toEqual({
      tags: ["urgent", "hardware"],
      milestones: ["100.25", "200.75"],
    });
  });

  it("supports oneof selector groups and omits inactive branch keys from payload", () => {
    const schema = makeSchema([
      makeField({
        name: "notify_email",
        jsonName: "notifyEmail",
        number: 1,
        order: 1,
        oneof: "contact_target",
        required: true,
      }),
      makeField({
        name: "notify_phone",
        jsonName: "notifyPhone",
        number: 2,
        order: 2,
        oneof: "contact_target",
        required: true,
      }),
    ]);

    const initialized = initFormState(schema, { notifyPhone: "+628111111" });
    expect(initialized.activeOneofs.contact_target).toBe("notify_phone");

    const items = buildSectionRenderItems(groupFormFields(schema)[0].fields);
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("oneof");

    const values = {
      notify_email: "stale@example.com",
      notify_phone: "+628111111",
    };

    // Inactive branch (notify_email) must not produce validation errors even if required & empty.
    const errs = validateFormValues(schema, { notify_email: "", notify_phone: "+628111111" }, initialized.activeOneofs);
    expect(Object.keys(errs)).toHaveLength(0);

    const payload = buildFormPayload(schema, values, initialized.activeOneofs);
    expect(payload).toEqual({ notifyPhone: "+628111111" });
    expect("notifyEmail" in payload).toBe(false);
  });

  it("merges ALL FieldErrorInfo[] items from client and server by field.name and field.jsonName", () => {
    const field = makeField({
      name: "estimated_cost",
      jsonName: "estimatedCost",
      enumOptions: [
        create(EnumOptionSchema, { value: "LOW", label: "Low", number: 1 }),
      ],
    });

    const clientErr: FieldErrorInfo = {
      field: "estimated_cost",
      code: "CLIENT_DECIMAL",
      i18nKey: "err.validation.invalid_decimal",
      params: {},
      message: "Client decimal error",
    };
    const serverErrName: FieldErrorInfo = {
      field: "estimated_cost",
      code: "MIN_VALUE",
      i18nKey: "err.validation.min_value",
      params: {},
      message: "Must be >= 0",
    };
    const serverErrJson: FieldErrorInfo = {
      field: "estimatedCost",
      code: "BUDGET_EXCEEDED",
      i18nKey: "err.ticket.budget_exceeded",
      params: {},
      message: "Exceeds branch approval limit",
    };

    const merged = mergeFieldErrors(
      field,
      {
        estimated_cost: [serverErrName],
        estimatedCost: [serverErrJson],
      },
      {
        estimated_cost: [clientErr],
      },
    );

    expect(merged).toHaveLength(3);
    expect(merged.map((e) => e.code)).toEqual([
      "CLIENT_DECIMAL",
      "MIN_VALUE",
      "BUDGET_EXCEEDED",
    ]);
  });

  it("resolves default widget kinds and custom widgetRegistry components cleanly", () => {
    const fakeWidget = (() => {}) as unknown as Component<FormWidgetProps>;
    const customField = makeField({ name: "assignee_id", widget: "user_picker" });
    const fallbackField = makeField({ name: "priority", protoType: "enum", widget: "" });

    expect(resolveWidgetKind(fallbackField)).toBe("select");
    expect(resolveWidgetComponent(customField, { user_picker: fakeWidget })).toBe(fakeWidget);
    expect(resolveWidgetComponent(customField, { assignee_id: fakeWidget })).toBe(fakeWidget);
    expect(resolveWidgetComponent(fallbackField, { user_picker: fakeWidget })).toBeUndefined();
  });
});
