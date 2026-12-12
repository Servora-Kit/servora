import type { ApiError } from "./api-error.js";

export interface KratosErrorBody {
  code: number;
  reason: string;
  message: string;
  metadata?: Record<string, string>;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isStringRecord(value: unknown): value is Record<string, string> {
  if (!isRecord(value)) return false;

  for (const key in value) {
    if (Object.hasOwn(value, key) && typeof value[key] !== "string") {
      return false;
    }
  }
  return true;
}

export function parseKratosErrorBody(value: unknown): KratosErrorBody | null {
  try {
    if (!isRecord(value)) return null;
    if (!Number.isInteger(value.code)) return null;
    if (typeof value.reason !== "string") return null;
    if (typeof value.message !== "string") return null;
    if (Object.hasOwn(value, "metadata") && !isStringRecord(value.metadata)) {
      return null;
    }

    return value as unknown as KratosErrorBody;
  } catch {
    return null;
  }
}

export function parseKratosError(error: ApiError): KratosErrorBody | null {
  if (error.kind !== "http") return null;
  return parseKratosErrorBody(error.responseBody);
}

export function isKratosReason(error: ApiError, reason: string): boolean {
  return parseKratosError(error)?.reason === reason;
}
