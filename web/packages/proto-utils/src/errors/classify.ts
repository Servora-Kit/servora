import {
  type CrudErrorReason,
  isCrudErrorReason,
} from "../gen/servora/crud/v1/errors.errors.js";
import {
  isSecurityErrorReason,
  type SecurityErrorReason,
} from "../gen/servora/security/errors/v1/errors.errors.js";
import { ApiError, type ApiErrorKind } from "./api-error.js";
import { type KratosErrorBody, parseKratosErrorBody } from "./kratos.js";

export type ClassifiedApiErrorKind = ApiErrorKind | "unknown";

interface ApiErrorLike {
  readonly kind: ApiErrorKind;
  readonly httpStatus?: number;
  readonly responseBody?: unknown;
  readonly service: string;
  readonly method: string;
}

const apiErrorKinds = new Set<string>([
  "http",
  "network",
  "timeout",
  "cancelled",
]);

function isApiErrorLike(error: unknown): error is ApiErrorLike {
  if (error instanceof ApiError) return true;
  if (!(error instanceof Error) || error.name !== "ApiError") return false;
  const candidate = error as Partial<ApiErrorLike>;
  return (
    typeof candidate.kind === "string" &&
    apiErrorKinds.has(candidate.kind) &&
    typeof candidate.service === "string" &&
    typeof candidate.method === "string"
  );
}

export type ClassifiedApiError = Readonly<{
  kind: ClassifiedApiErrorKind;
  httpStatus?: number;
  reason?: string;
  serverMessage?: string;
  metadata?: Readonly<Record<string, string>>;
  kratos?: KratosErrorBody;
  crudReason?: CrudErrorReason;
  securityReason?: SecurityErrorReason;
  isCrudError: boolean;
  isSecurityError: boolean;
  isTimeout: boolean;
  isUnauthenticated: boolean;
  isForbidden: boolean;
  service?: string;
  method?: string;
}>;

/**
 * Classifies an unknown thrown value into a UI-copy-free structured shape combining
 * `ApiError` transport kinds, parsed Kratos error bodies, and generated Servora
 * CRUD / Security reason guards. Supports cross-workspace / cross-realm `ApiError` instances.
 */
export function classifyApiError(error: unknown): ClassifiedApiError {
  if (!isApiErrorLike(error)) {
    return Object.freeze({
      kind: "unknown" as const,
      serverMessage:
        error instanceof Error && error.message.trim().length > 0
          ? error.message
          : undefined,
      isCrudError: false,
      isSecurityError: false,
      isTimeout: false,
      isUnauthenticated: false,
      isForbidden: false,
    });
  }

  if (error.kind !== "http") {
    return Object.freeze({
      kind: error.kind,
      service: error.service,
      method: error.method,
      isCrudError: false,
      isSecurityError: false,
      isTimeout: error.kind === "timeout",
      isUnauthenticated: false,
      isForbidden: false,
    });
  }

  const kratos = parseKratosErrorBody(error.responseBody) ?? undefined;
  const reason = kratos?.reason;
  const crudReason = isCrudErrorReason(reason) ? reason : undefined;
  const securityReason = isSecurityErrorReason(reason) ? reason : undefined;
  const serverMessage =
    kratos && kratos.message.trim().length > 0 ? kratos.message : undefined;

  return Object.freeze({
    kind: "http" as const,
    httpStatus: error.httpStatus,
    reason,
    serverMessage,
    metadata: kratos?.metadata,
    kratos,
    crudReason,
    securityReason,
    isCrudError: crudReason !== undefined,
    isSecurityError: securityReason !== undefined,
    isTimeout: reason === "GATEWAY_TIMEOUT" || error.httpStatus === 504,
    isUnauthenticated:
      securityReason === "SECURITY_ERROR_REASON_UNAUTHENTICATED" ||
      error.httpStatus === 401,
    isForbidden:
      securityReason === "SECURITY_ERROR_REASON_PERMISSION_DENIED" ||
      error.httpStatus === 403,
    service: error.service,
    method: error.method,
  });
}
