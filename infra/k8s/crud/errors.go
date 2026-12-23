// Package crud provides Kubernetes controller-runtime CRUD operations, optimistic ETag concurrency
// checks, ObjectMeta/Condition mapper options, and AIP-160 slice-backed namespace list queries.
package crud

import (
	"context"
	"errors"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

var (
	// ErrNotFound indicates the target Kubernetes object does not exist.
	ErrNotFound = errors.New("k8scrud: not found")
	// ErrAlreadyExists indicates a Kubernetes object with the same name already exists.
	ErrAlreadyExists = errors.New("k8scrud: already exists")
	// ErrEtagMismatch indicates the object's ResourceVersion does not match the caller's expected ETag.
	ErrEtagMismatch = errors.New("k8scrud: etag mismatch")
	// ErrConflict indicates an optimistic concurrency or state conflict reported by the Kubernetes API server.
	ErrConflict = errors.New("k8scrud: conflict")
	// ErrInvalid indicates the Kubernetes API server rejected the request as invalid or malformed.
	ErrInvalid = errors.New("k8scrud: invalid")
	// ErrUnavailable indicates the Kubernetes API server or cluster is temporarily unavailable.
	ErrUnavailable = errors.New("k8scrud: cluster unavailable")
)

// ClassifyError wraps Kubernetes API errors with k8scrud sentinel errors while preserving
// context cancellation/deadline errors and already-classified sentinels.
func ClassifyError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrAlreadyExists) ||
		errors.Is(err, ErrEtagMismatch) ||
		errors.Is(err, ErrConflict) ||
		errors.Is(err, ErrInvalid) ||
		errors.Is(err, ErrUnavailable) {
		return err
	}
	switch {
	case apierrors.IsNotFound(err):
		return errors.Join(ErrNotFound, err)
	case apierrors.IsAlreadyExists(err):
		return errors.Join(ErrAlreadyExists, err)
	case apierrors.IsConflict(err):
		return errors.Join(ErrConflict, err)
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return errors.Join(ErrInvalid, err)
	default:
		return errors.Join(ErrUnavailable, err)
	}
}
