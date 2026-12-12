// Package errors provides cross-service downstream error mapping, client diagnostic
// pass-through, and 503 fault isolation helpers for Servora service adapters.
package errors

import (
	"context"
	stderrors "errors"
	"net/http"
	"strings"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

// DomainMapper translates a usecase or downstream error into a service-specific
// Kratos error. Returning nil delegates to generic 400 pass-through and 503 fault isolation.
type DomainMapper func(err error, se *kerrors.Error) *kerrors.Error

// Map translates err into a public Kratos error in deterministic priority order:
//  1. Returns nil when err == nil.
//  2. Maps caller cancellation or deadline expiration on ctx to 499 CLIENT_CLOSED
//     or 504 GATEWAY_TIMEOUT.
//  3. Runs mapper when non-nil; if mapper returns a non-nil *kerrors.Error, attaches
//     err as cause (when not already set) and returns it.
//  4. Passes through downstream 400 client errors, preserving public CrudErrorReason
//     codes and diagnostic messages while normalizing other 400 reasons to INVALID_ARGUMENT.
//  5. Isolates all remaining errors (downstream 401/403 M2M auth failures, downstream
//     timeouts, 5xx, or untyped errors) into unavailable with err attached as cause.
func Map(
	ctx context.Context,
	err error,
	unavailable *kerrors.Error,
	mapper DomainMapper,
) error {
	if err == nil {
		return nil
	}

	ctxErr := ctx.Err()
	switch {
	case stderrors.Is(ctxErr, context.Canceled):
		return kerrors.ClientClosed("CLIENT_CLOSED", "client closed request").WithCause(err)
	case stderrors.Is(ctxErr, context.DeadlineExceeded):
		return kerrors.GatewayTimeout("GATEWAY_TIMEOUT", "request deadline exceeded").WithCause(err)
	}

	se := kerrors.FromError(err)
	if mapper != nil {
		if mapped := mapper(err, se); mapped != nil {
			if mapped.Unwrap() == nil {
				return mapped.WithCause(err)
			}
			return mapped
		}
	}

	if se.Code == http.StatusBadRequest {
		if v, ok := crudpb.CrudErrorReason_value[se.Reason]; ok {
			reason := crudpb.CrudErrorReason(v)
			if reason != crudpb.CrudErrorReason_CRUD_ERROR_REASON_UNSPECIFIED &&
				reason != crudpb.CrudErrorReason_CRUD_ERROR_REASON_INTERNAL {
				return kerrors.BadRequest(se.Reason, Message(se, "invalid request parameters")).WithCause(err)
			}
		}
		return kerrors.BadRequest("INVALID_ARGUMENT", Message(se, "invalid request argument")).WithCause(err)
	}

	if unavailable == nil {
		return kerrors.ServiceUnavailable("UNAVAILABLE", "downstream service is temporarily unavailable").WithCause(err)
	}
	return unavailable.WithCause(err)
}

// Message returns se.Message when non-blank, or fallback otherwise.
func Message(se *kerrors.Error, fallback string) string {
	if se != nil && strings.TrimSpace(se.Message) != "" {
		return se.Message
	}
	return fallback
}
