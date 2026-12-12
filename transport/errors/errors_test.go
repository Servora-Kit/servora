package errors_test

import (
	"context"
	stderrors "errors"
	"net/http"
	"testing"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	securityerrorspb "github.com/Servora-Kit/servora/api/go/servora/security/errors/v1"
	terrors "github.com/Servora-Kit/servora/transport/errors"
	kerrors "github.com/go-kratos/kratos/v3/errors"
)

func TestMapPriorityAndFaultIsolation(t *testing.T) {
	t.Parallel()

	unavailable := kerrors.ServiceUnavailable("DEMO_DOWNSTREAM_UNAVAILABLE", "demo downstream unavailable")
	errDomainSentinel := stderrors.New("domain conflict")
	explicitCause := stderrors.New("explicit inner cause")
	errWithExplicitCause := stderrors.New("outer trigger")

	mapper := func(err error, se *kerrors.Error) *kerrors.Error {
		switch {
		case stderrors.Is(err, errDomainSentinel):
			return kerrors.Conflict("DEMO_CONFLICT", terrors.Message(se, "conflict fallback"))
		case stderrors.Is(err, errWithExplicitCause):
			return kerrors.BadRequest("EXPLICIT_CAUSE", "has custom cause").WithCause(explicitCause)
		default:
			return nil
		}
	}

	if got := terrors.Map(context.Background(), nil, unavailable, mapper); got != nil {
		t.Fatalf("Map(nil) = %v, want nil", got)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	expiredCtx, cancelExpired := context.WithTimeout(context.Background(), -1)
	defer cancelExpired()

	cases := []struct {
		name        string
		ctx         context.Context
		err         error
		unavailable *kerrors.Error
		wantCode    int32
		wantReason  string
		wantMessage string
		wantCause   error
	}{
		{
			name:        "caller canceled wins over domain error",
			ctx:         canceledCtx,
			err:         errDomainSentinel,
			unavailable: unavailable,
			wantCode:    499,
			wantReason:  "CLIENT_CLOSED",
			wantMessage: "client closed request",
			wantCause:   errDomainSentinel,
		},
		{
			name:        "caller deadline wins over downstream error",
			ctx:         expiredCtx,
			err:         context.DeadlineExceeded,
			unavailable: unavailable,
			wantCode:    http.StatusGatewayTimeout,
			wantReason:  "GATEWAY_TIMEOUT",
			wantMessage: "request deadline exceeded",
			wantCause:   context.DeadlineExceeded,
		},
		{
			name:        "downstream deadline with active caller ctx isolates to 503",
			ctx:         context.Background(),
			err:         context.DeadlineExceeded,
			unavailable: unavailable,
			wantCode:    http.StatusServiceUnavailable,
			wantReason:  "DEMO_DOWNSTREAM_UNAVAILABLE",
			wantMessage: "demo downstream unavailable",
			wantCause:   context.DeadlineExceeded,
		},
		{
			name:        "domain mapper attaches cause automatically",
			ctx:         context.Background(),
			err:         errDomainSentinel,
			unavailable: unavailable,
			wantCode:    http.StatusConflict,
			wantReason:  "DEMO_CONFLICT",
			wantMessage: "domain conflict",
			wantCause:   errDomainSentinel,
		},
		{
			name:        "domain mapper preserves pre-attached cause",
			ctx:         context.Background(),
			err:         errWithExplicitCause,
			unavailable: unavailable,
			wantCode:    http.StatusBadRequest,
			wantReason:  "EXPLICIT_CAUSE",
			wantMessage: "has custom cause",
			wantCause:   explicitCause,
		},
		{
			name:        "public CRUD 400 preserves reason and diagnostic message",
			ctx:         context.Background(),
			err:         crudpb.ErrorCrudErrorReasonInvalidFilter("undeclared identifier 'displayName'"),
			unavailable: unavailable,
			wantCode:    http.StatusBadRequest,
			wantReason:  crudpb.CrudErrorReason_CRUD_ERROR_REASON_INVALID_FILTER.String(),
			wantMessage: "undeclared identifier 'displayName'",
		},
		{
			name:        "forged 400 with CRUD_ERROR_REASON_INTERNAL normalizes to INVALID_ARGUMENT",
			ctx:         context.Background(),
			err:         kerrors.BadRequest(crudpb.CrudErrorReason_CRUD_ERROR_REASON_INTERNAL.String(), "bad input"),
			unavailable: unavailable,
			wantCode:    http.StatusBadRequest,
			wantReason:  "INVALID_ARGUMENT",
			wantMessage: "bad input",
		},
		{
			name:        "downstream 400 non-CRUD normalizes reason to INVALID_ARGUMENT and keeps message",
			ctx:         context.Background(),
			err:         kerrors.BadRequest("CUSTOM_DOWNSTREAM_BAD_REQ", "password must be at least 8 characters"),
			unavailable: unavailable,
			wantCode:    http.StatusBadRequest,
			wantReason:  "INVALID_ARGUMENT",
			wantMessage: "password must be at least 8 characters",
		},
		{
			name:        "downstream 401 M2M auth failure isolates to 503",
			ctx:         context.Background(),
			err:         securityerrorspb.ErrorSecurityErrorReasonUnauthenticated("invalid client token"),
			unavailable: unavailable,
			wantCode:    http.StatusServiceUnavailable,
			wantReason:  "DEMO_DOWNSTREAM_UNAVAILABLE",
			wantMessage: "demo downstream unavailable",
		},
		{
			name:        "nil unavailable fallback defaults safely to 503 UNAVAILABLE",
			ctx:         context.Background(),
			err:         stderrors.New("socket reset"),
			unavailable: nil,
			wantCode:    http.StatusServiceUnavailable,
			wantReason:  "UNAVAILABLE",
			wantMessage: "downstream service is temporarily unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := terrors.Map(tc.ctx, tc.err, tc.unavailable, mapper)
			se, ok := stderrors.AsType[*kerrors.Error](got)
			if !ok {
				t.Fatalf("Map() = %T (%v), want *kerrors.Error", got, got)
			}
			if se.Code != tc.wantCode || se.Reason != tc.wantReason || se.Message != tc.wantMessage {
				t.Fatalf("Map() = (%d, %q, %q), want (%d, %q, %q)", se.Code, se.Reason, se.Message, tc.wantCode, tc.wantReason, tc.wantMessage)
			}
			if tc.wantCause != nil && !stderrors.Is(got, tc.wantCause) {
				t.Fatalf("Map() cause chain missing %v", tc.wantCause)
			}
		})
	}
}

func TestMessageFallback(t *testing.T) {
	t.Parallel()

	if got := terrors.Message(nil, "fallback"); got != "fallback" {
		t.Fatalf("Message(nil) = %q, want fallback", got)
	}
	if got := terrors.Message(kerrors.BadRequest("R", "   "), "fallback"); got != "fallback" {
		t.Fatalf("Message(blank) = %q, want fallback", got)
	}
	if got := terrors.Message(kerrors.BadRequest("R", "specific detail"), "fallback"); got != "specific detail" {
		t.Fatalf("Message(non-empty) = %q, want specific detail", got)
	}
}
