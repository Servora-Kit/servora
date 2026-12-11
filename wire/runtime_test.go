package wire

import (
	"reflect"
	"slices"
	"testing"

	"github.com/Servora-Kit/servora/bootstrap"
)

func TestRuntimeExportedFieldsMatchProviderSet(t *testing.T) {
	t.Parallel()

	want := []string{
		"App",
		"Obs",
		"Config",
		"Logger",
		"Metrics",
		"Registrar",
		"Discovery",
	}

	rtType := reflect.TypeFor[bootstrap.Runtime]()
	var gotExported []string
	for i := range rtType.NumField() {
		f := rtType.Field(i)
		if f.IsExported() {
			gotExported = append(gotExported, f.Name)
		}
	}

	if !slices.Equal(gotExported, want) {
		t.Fatalf("bootstrap.Runtime exported fields = %v, want %v (keep wire.ProviderSet in sync)", gotExported, want)
	}
}
