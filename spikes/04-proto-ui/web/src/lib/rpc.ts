import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import { fromJson, toJson, type JsonObject } from "@bufbuild/protobuf";
import {
  CreateTicketRequestSchema,
  TicketSchema,
  TicketService,
  type CreateTicketRequest,
  type Ticket,
} from "../gen/demo/v1/ticket_pb";
import { ErrorDetailSchema } from "../gen/ygg/err/v1/error_pb";

const transport = createConnectTransport({
  baseUrl: import.meta.env.VITE_API_BASE_URL ?? "/api",
});

export const ticketClient = createClient(TicketService, transport);

export interface FieldErrorInfo {
  code: string;
  i18nKey: string;
  message: string;
}

export interface NormalizedRpcError {
  code: string;
  i18nKey: string;
  traceId: string;
  params: Record<string, string>;
  fieldErrors: Record<string, FieldErrorInfo>;
  summary: string;
}

const knownTicketFieldKeys = new Set<string>();
for (const field of TicketSchema.fields) {
  knownTicketFieldKeys.add(field.name);
  knownTicketFieldKeys.add(field.jsonName);
}

export function buildCreateTicketRequest(ticketJson: JsonObject): CreateTicketRequest {
  const unknownKeys = Object.keys(ticketJson).filter((key) => !knownTicketFieldKeys.has(key));
  if (unknownKeys.length > 0) {
    console.warn(
      `buildCreateTicketRequest: dropping unknown field(s) [${unknownKeys.join(", ")}] not present in generated TicketSchema. Run \`buf generate\` after modifying ticket.proto so CreateTicketRequestSchema includes the new field descriptor.`,
    );
  }
  return fromJson(
    CreateTicketRequestSchema,
    { ticket: ticketJson },
    { ignoreUnknownFields: true },
  );
}

export function serializeTicket(ticket: Ticket): unknown {
  return toJson(TicketSchema, ticket);
}

export function parseConnectError(err: unknown): NormalizedRpcError {
  const connectErr = ConnectError.from(err);
  const [detail] = connectErr.findDetails(ErrorDetailSchema);

  const fieldErrors: Record<string, FieldErrorInfo> = {};
  if (detail) {
    for (const fe of detail.fieldErrors) {
      fieldErrors[fe.field] = {
        code: fe.code,
        i18nKey: fe.i18nKey,
        message: fe.message || fe.i18nKey || fe.code,
      };
    }
    return {
      code: detail.code || Code[connectErr.code],
      i18nKey: detail.i18nKey,
      traceId: detail.traceId,
      params: detail.params,
      fieldErrors,
      summary: connectErr.rawMessage || detail.i18nKey || detail.code,
    };
  }

  return {
    code: Code[connectErr.code] ?? "UNKNOWN",
    i18nKey: "errors.unknown",
    traceId: "",
    params: {},
    fieldErrors,
    summary: connectErr.rawMessage,
  };
}
