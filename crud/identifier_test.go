package crud

import (
	"regexp"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

var weakETagPattern = regexp.MustCompile(`^W/"[0-9a-f]{24}"$`)

func TestNewUUIDv7(t *testing.T) {
	t.Parallel()

	first, err := NewUUIDv7()
	require.NoError(t, err)
	second, err := NewUUIDv7()
	require.NoError(t, err)
	require.NotEqual(t, first, second)

	parsed, err := uuid.Parse(first)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(7), parsed.Version())
	require.Equal(t, uuid.RFC4122, parsed.Variant())
}

func TestNewETag(t *testing.T) {
	t.Parallel()

	first, err := NewETag()
	require.NoError(t, err)
	second, err := NewETag()
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	require.Regexp(t, weakETagPattern, first)
	require.Regexp(t, weakETagPattern, second)
}
