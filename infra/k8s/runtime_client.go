package k8s

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// SchemeAdder registers a group/version's Kubernetes Go types into a runtime.Scheme.
type SchemeAdder func(*runtime.Scheme) error

// NewScheme builds a runtime.Scheme pre-populated with standard Kubernetes core types
// followed by every supplied SchemeAdder.
func NewScheme(adders ...SchemeAdder) (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, fmt.Errorf("k8s: add core scheme: %w", err)
	}
	for index, add := range adders {
		if add == nil {
			continue
		}
		if err := add(s); err != nil {
			return nil, fmt.Errorf("k8s: add scheme %d: %w", index, err)
		}
	}
	return s, nil
}

// NewRuntimeClient constructs a controller-runtime client.Client for restCfg with standard
// Kubernetes core types and every supplied CRD SchemeAdder registered.
func NewRuntimeClient(restCfg *rest.Config, adders ...SchemeAdder) (ctrlclient.Client, error) {
	if restCfg == nil {
		return nil, fmt.Errorf("k8s: rest config is nil")
	}
	scheme, err := NewScheme(adders...)
	if err != nil {
		return nil, err
	}
	cl, err := ctrlclient.New(restCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("k8s: create controller-runtime client: %w", err)
	}
	return cl, nil
}

// ProtoTimestamp converts a Kubernetes timestamp value to a UTC Protobuf Timestamp,
// returning nil when Kubernetes leaves the timestamp unset (zero).
func ProtoTimestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t.UTC())
}
