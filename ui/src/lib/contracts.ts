import type { FieldSchema, FormSchema, GridSchema } from "$gen/ygg/ui/v1/schema_pb";

export interface FieldErrorInfo {
  field: string;
  code: string;
  i18nKey: string;
  params: Record<string, string>;
  message: string;
}

export interface NormalizedRpcError {
  code: string;
  i18nKey: string;
  traceId: string;
  params: Record<string, string>;
  fieldErrors: Record<string, FieldErrorInfo[]>;
  retryable: boolean;
  summary: string;
  connectCode: number;
}

export interface FormWidgetProps {
  field: FieldSchema;
  value: unknown;
  errors: FieldErrorInfo[];
  disabled: boolean;
  inputId: string;
  errorId?: string;
  onChange: (nextValue: unknown) => void;
  onBlur?: () => void;
}

export interface GridRowAction<T extends Record<string, unknown> = Record<string, unknown>> {
  id: string;
  label: string;
  icon?: string;
  requiredAction?: string;
  danger?: boolean;
  separatorBefore?: boolean;
  onSelect: (row: T) => void | Promise<void>;
}

export interface EntityTab {
  id: string;
  label: string;
  icon?: string;
  renderMode: "schema" | "builtin";
  componentKey?: string;
  requiredAction?: string;
  schema?: FormSchema;
  gridSchema?: GridSchema;
  data?: Record<string, unknown> | Record<string, unknown>[];
}

export interface SchemaBundle {
  name: string;
  etag: string;
  form: FormSchema;
  grid: GridSchema;
}
