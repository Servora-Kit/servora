export type ApiErrorKind = "http" | "network" | "timeout" | "cancelled";

export class ApiError extends Error {
  readonly kind: ApiErrorKind;
  readonly httpStatus?: number;
  readonly responseBody?: unknown;
  readonly service: string;
  readonly method: string;

  constructor(options: {
    kind: ApiErrorKind;
    message: string;
    httpStatus?: number;
    responseBody?: unknown;
    service: string;
    method: string;
    cause?: unknown;
  }) {
    super(options.message, { cause: options.cause });
    this.name = "ApiError";
    this.kind = options.kind;
    this.httpStatus = options.httpStatus;
    this.responseBody = options.responseBody;
    this.service = options.service;
    this.method = options.method;
  }
}
