package crud

import (
	"context"
	"fmt"

	corecrud "github.com/Servora-Kit/servora/crud"
	slicecrud "github.com/Servora-Kit/servora/crud/slice"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Get loads one Kubernetes object by key and classifies API errors into k8scrud sentinels.
func Get[Obj ctrlclient.Object](
	ctx context.Context,
	cl ctrlclient.Client,
	key types.NamespacedName,
	obj Obj,
) error {
	if cl == nil {
		return ErrUnavailable
	}
	return ClassifyError(cl.Get(ctx, key, obj))
}

// Create persists one new Kubernetes object and classifies API errors into k8scrud sentinels.
func Create[Obj ctrlclient.Object](
	ctx context.Context,
	cl ctrlclient.Client,
	obj Obj,
) error {
	if cl == nil {
		return ErrUnavailable
	}
	return ClassifyError(cl.Create(ctx, obj))
}

// ListNamespace lists Kubernetes objects in namespace (treating NotFound namespace as empty),
// then executes AIP-160 filtering, deterministic NULLS LAST sorting, and keyset cursor pagination via slicecrud.
func ListNamespace[Item any, ListObj ctrlclient.ObjectList](
	ctx context.Context,
	cl ctrlclient.Client,
	namespace string,
	listObj ListObj,
	extract func(ListObj) []Item,
	query corecrud.ListQuery,
	fields *slicecrud.ListFields[Item],
	scopeFingerprint []byte,
	listOpts ...ctrlclient.ListOption,
) (corecrud.ListResult[Item], error) {
	if cl == nil {
		return corecrud.ListResult[Item]{}, ErrUnavailable
	}
	opts := make([]ctrlclient.ListOption, 0, len(listOpts)+1)
	if namespace != "" {
		opts = append(opts, ctrlclient.InNamespace(namespace))
	}
	opts = append(opts, listOpts...)

	var items []Item
	if err := cl.List(ctx, listObj, opts...); err != nil {
		if !apierrors.IsNotFound(err) {
			return corecrud.ListResult[Item]{}, ClassifyError(err)
		}
	} else if extract != nil {
		items = extract(listObj)
	}
	return slicecrud.List(items, query, fields, scopeFingerprint)
}

// Update fetches obj by key, enforces expectedEtag against ResourceVersion when non-empty,
// invokes mutate, and updates obj. When expectedEtag is empty, one conflict retry is performed automatically.
func Update[Obj ctrlclient.Object](
	ctx context.Context,
	cl ctrlclient.Client,
	key types.NamespacedName,
	obj Obj,
	expectedEtag string,
	mutate func(Obj) error,
) error {
	if cl == nil {
		return ErrUnavailable
	}
	if mutate == nil {
		return fmt.Errorf("k8scrud: update mutate callback is nil")
	}
	attempts := 1
	if expectedEtag == "" {
		attempts = 2
	}
	for attempt := range attempts {
		if err := cl.Get(ctx, key, obj); err != nil {
			return ClassifyError(err)
		}
		if expectedEtag != "" && obj.GetResourceVersion() != expectedEtag {
			return ErrEtagMismatch
		}
		if err := mutate(obj); err != nil {
			return err
		}
		err := cl.Update(ctx, obj)
		if err == nil {
			return nil
		}
		if apierrors.IsConflict(err) && expectedEtag == "" && attempt == 0 {
			continue
		}
		if apierrors.IsConflict(err) && expectedEtag != "" {
			return ErrEtagMismatch
		}
		return ClassifyError(err)
	}
	return ErrConflict
}

type deleteConfig struct {
	expectedEtag    string
	allowMissing    bool
	preDeleteMutate func(ctrlclient.Object) error
}

// DeleteOption customizes Delete behavior.
type DeleteOption func(*deleteConfig)

// WithExpectedEtag enforces optimistic concurrency against ResourceVersion prior to deletion.
func WithExpectedEtag(etag string) DeleteOption {
	return func(c *deleteConfig) {
		c.expectedEtag = etag
	}
}

// WithAllowMissing makes deleting a non-existent object succeed idempotently.
func WithAllowMissing(allow bool) DeleteOption {
	return func(c *deleteConfig) {
		c.allowMissing = allow
	}
}

// WithPreDeleteMutate mutates and updates the object before issuing Delete (for example,
// setting a cascade deletion policy annotation), with automatic conflict retry when expectedEtag is empty.
func WithPreDeleteMutate[Obj ctrlclient.Object](fn func(Obj) error) DeleteOption {
	return func(c *deleteConfig) {
		if fn == nil {
			return
		}
		c.preDeleteMutate = func(obj ctrlclient.Object) error {
			typed, ok := obj.(Obj)
			if !ok {
				return fmt.Errorf("k8scrud: pre-delete mutate received %T", obj)
			}
			return fn(typed)
		}
	}
}

// Delete removes one Kubernetes object with optional ETag validation, pre-delete mutation, and allow_missing semantics.
func Delete[Obj ctrlclient.Object](
	ctx context.Context,
	cl ctrlclient.Client,
	key types.NamespacedName,
	obj Obj,
	opts ...DeleteOption,
) error {
	if cl == nil {
		return ErrUnavailable
	}
	var cfg deleteConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	if err := cl.Get(ctx, key, obj); err != nil {
		if apierrors.IsNotFound(err) && cfg.allowMissing {
			return nil
		}
		return ClassifyError(err)
	}
	if cfg.expectedEtag != "" && obj.GetResourceVersion() != cfg.expectedEtag {
		return ErrEtagMismatch
	}

	if cfg.preDeleteMutate != nil {
		attempts := 1
		if cfg.expectedEtag == "" {
			attempts = 2
		}
		for attempt := range attempts {
			if err := cfg.preDeleteMutate(obj); err != nil {
				return err
			}
			err := cl.Update(ctx, obj)
			if err == nil {
				break
			}
			if apierrors.IsNotFound(err) && cfg.allowMissing {
				return nil
			}
			if apierrors.IsConflict(err) && cfg.expectedEtag == "" && attempt == 0 {
				if getErr := cl.Get(ctx, key, obj); getErr != nil {
					if apierrors.IsNotFound(getErr) && cfg.allowMissing {
						return nil
					}
					return ClassifyError(getErr)
				}
				continue
			}
			if apierrors.IsConflict(err) && cfg.expectedEtag != "" {
				return ErrEtagMismatch
			}
			return ClassifyError(err)
		}
	}

	if err := cl.Delete(ctx, obj); err != nil {
		if apierrors.IsNotFound(err) && cfg.allowMissing {
			return nil
		}
		return ClassifyError(err)
	}
	return nil
}
