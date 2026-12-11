import type { Dialog } from "../gen/client.js";

type FieldType = "string" | "number" | "integer" | "boolean" | "array";
type FieldValue = string | number | boolean | string[];

interface FieldOption {
  label: string;
  value: string;
}

export interface MCPField {
  name: string;
  title: string;
  description: string | undefined;
  type: FieldType;
  options: FieldOption[];
  required: boolean;
  defaultValue: unknown;
  min: number | undefined;
  max: number | undefined;
  format?: string;
}

export type MCPElicitation =
  | { mode: "form"; serverName: string; fields: MCPField[] }
  | { mode: "url"; serverName: string; href: string; host: string }
  | { mode: "unsupported"; serverName: string };

export interface AgentQuestionField {
  readonly field: MCPField;
  readonly otherField?: MCPField;
}

export function isMCPElicitation(dialog: Dialog): boolean {
  const { kind, payloadJson } = dialog;
  return kind === "mcp_elicitation" ||
    (kind === "confirm" && typeof payloadJson["serverName"] === "string" &&
      typeof payloadJson["mode"] === "string");
}

function isAgentQuestionBaseField(field: MCPField): boolean {
  return field.type === "string" || (field.type === "array" && field.options.length > 0);
}

function isPairedOtherField(field: MCPField): boolean {
  return (
    field.type === "string" &&
    field.options.length === 0 &&
    field.title.trim().toLowerCase() === "other"
  );
}

function hasUnsupportedQuestionConstraints(field: MCPField): boolean {
  if (field.min !== undefined || field.max !== undefined || field.format !== undefined) {
    return true;
  }
  if (field.options.length > 1) {
    const seen = new Set<string>();
    for (const opt of field.options) {
      if (seen.has(opt.label)) return true;
      seen.add(opt.label);
    }
  }
  return false;
}

/**
 * Extracts structured agent questions from an Antigravity `ask_question`
 * MCP form elicitation. Genuine third-party MCP servers, URL elicitations,
 * and forms with non-question field types return null and stay in MCPElicitationForm.
 */
export function extractAgentQuestionElicitation(
  dialog: Dialog,
): readonly AgentQuestionField[] | null {
  if (!isMCPElicitation(dialog)) return null;
  const inspected = inspectMCPElicitation(dialog);
  if (inspected.mode !== "form") return null;
  const server = inspected.serverName.trim();
  if (server !== "" && server !== "Antigravity") return null;

  const byName = new Map<string, MCPField>();
  for (const field of inspected.fields) {
    if (hasUnsupportedQuestionConstraints(field)) return null;
    byName.set(field.name, field);
  }

  const otherByBase = new Map<string, MCPField>();
  const pairedOtherNames = new Set<string>();
  for (const field of inspected.fields) {
    if (!field.name.endsWith("_other") || !isPairedOtherField(field)) continue;
    const baseName = field.name.slice(0, -"_other".length);
    const base = byName.get(baseName);
    if (
      base &&
      isAgentQuestionBaseField(base) &&
      base.options.length > 0 &&
      !base.required &&
      !field.required &&
      !isPairedOtherField(base)
    ) {
      otherByBase.set(baseName, field);
      pairedOtherNames.add(field.name);
    }
  }

  const questions: AgentQuestionField[] = [];
  for (const field of inspected.fields) {
    if (pairedOtherNames.has(field.name)) continue;
    if (!isAgentQuestionBaseField(field) || isPairedOtherField(field)) return null;
    const otherField = otherByBase.get(field.name);
    questions.push(otherField ? { field, otherField } : { field });
  }
  if (questions.length === 0) return null;

  if (questions.every((q) => /^q\d+$/.test(q.field.name))) {
    questions.sort(
      (a, b) => Number(a.field.name.slice(1)) - Number(b.field.name.slice(1)),
    );
  }
  return questions;
}

export function isAgentQuestionElicitation(dialog: Dialog): boolean {
  return extractAgentQuestionElicitation(dialog) !== null;
}

export function inspectMCPElicitation(dialog: Dialog): MCPElicitation {
  const payload = dialog.payloadJson;
  const serverName = typeof payload["serverName"] === "string" ? payload["serverName"] : "";
  if (payload["mode"] === "url") {
    try {
      if (typeof payload["url"] === "string") {
        const url = new URL(payload["url"]);
        if (["http:", "https:"].includes(url.protocol) && !url.username && !url.password) {
          return { mode: "url", href: payload["url"], host: url.host, serverName };
        }
      }
    } catch {
      return { mode: "unsupported", serverName };
    }
  }

  const schema = payload["requestedSchema"];
  if ((payload["mode"] !== "form" && payload["mode"] !== undefined) ||
      !isRecord(schema) || schema["type"] !== "object" || !isRecord(schema["properties"])) {
    return { mode: "unsupported", serverName };
  }

  const fields: MCPField[] = [];
  const required = Array.isArray(schema["required"]) ? schema["required"] : [];
  for (const [name, property] of Object.entries(schema["properties"])) {
    if (!isRecord(property) || !isFieldType(property["type"])) {
      return { mode: "unsupported", serverName };
    }
    const type = property["type"];
    fields.push({
      name,
      title: typeof property["title"] === "string" ? property["title"] : name,
      description: typeof property["description"] === "string" ? property["description"] : undefined,
      type,
      options: fieldOptions(property, type),
      required: required.includes(name),
      defaultValue: property["default"],
      min: numberProperty(property, type === "array" ? "minItems" : type === "string" ? "minLength" : "minimum"),
      max: numberProperty(property, type === "array" ? "maxItems" : type === "string" ? "maxLength" : "maximum"),
      ...(typeof property["format"] === "string" && property["format"].trim() !== ""
        ? { format: property["format"] }
        : {}),
    });
  }
  return { mode: "form", fields, serverName };
}

export function readMCPElicitationForm(
  fields: readonly MCPField[],
  data: FormData,
): { content: Record<string, FieldValue> } | { error: string } {
  const entries: [string, FieldValue][] = [];
  for (const field of fields) {
    const values = data.getAll(field.name);
    const first = values[0];
    if (field.type === "array") {
      const selected = values.flatMap((value) => {
        const option = field.options[Number(value)];
        return option ? [option.value] : [];
      });
      if (selected.length > 0 || field.required) {
        if (!withinBounds(field, selected.length)) {
          return { error: `${field.title}: select the requested number of options.` };
        }
        entries.push([field.name, selected]);
      }
    } else if (typeof first !== "string" || (first === "" && !field.required)) {
      if (field.required) return { error: `${field.title} is required.` };
    } else if (field.type === "boolean") {
      if (first === "") return { error: `${field.title} is required.` };
      entries.push([field.name, first === "true"]);
    } else if (field.type === "number" || field.type === "integer") {
      if (first === "") return { error: `${field.title} is required.` };
      const number = Number(first);
      if (!Number.isFinite(number) || (field.type === "integer" && !Number.isInteger(number)) || !withinBounds(field, number)) {
        return { error: `${field.title}: enter a number in the requested range.` };
      }
      entries.push([field.name, number]);
    } else if (field.options.length > 0) {
      const option = first === "" ? undefined : field.options[Number(first)];
      if (!option) return { error: `${field.title} is required.` };
      entries.push([field.name, option.value]);
    } else {
      if (!withinBounds(field, Array.from(first).length)) {
        return { error: `${field.title}: enter text of the requested length.` };
      }
      entries.push([field.name, first]);
    }
  }
  return { content: Object.fromEntries(entries) };
}

function withinBounds(field: MCPField, value: number): boolean {
  return (field.min === undefined || value >= field.min) &&
    (field.max === undefined || value <= field.max);
}

function fieldOptions(property: Record<string, unknown>, type: FieldType): FieldOption[] {
  const items = property["items"];
  const choices = type === "array" && isRecord(items) ? items : property;
  const titled = choices[type === "array" ? "anyOf" : "oneOf"];
  if (Array.isArray(titled)) {
    return titled.flatMap((item: unknown) =>
      isRecord(item) && typeof item["const"] === "string" && typeof item["title"] === "string"
        ? [{ label: item["title"], value: item["const"] }]
        : []);
  }
  const enumeration = choices["enum"];
  const names = choices["enumNames"];
  if (!Array.isArray(enumeration)) return [];
  return enumeration.flatMap((value: unknown, index) => {
    const name: unknown = Array.isArray(names) ? names[index] : undefined;
    return typeof value === "string"
      ? [{ label: typeof name === "string" ? name : value, value }]
      : [];
  });
}

function isFieldType(value: unknown): value is FieldType {
  return value === "string" || value === "number" || value === "integer" ||
    value === "boolean" || value === "array";
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function numberProperty(record: Record<string, unknown>, key: string): number | undefined {
  const value = record[key];
  return typeof value === "number" ? value : undefined;
}
