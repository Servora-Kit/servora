package crud

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/google/uuid"
)

// NewUUIDv7 generates a canonical time-ordered RFC 9562 UUIDv7 string identifier.
func NewUUIDv7() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("generate UUIDv7: %w", err)
	}
	return id.String(), nil
}

// NewETag generates an opaque RFC 9110 weak ETag concurrency control token (W/"<24-hex>").
func NewETag() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate etag: %w", err)
	}
	return fmt.Sprintf("W/%q", hex.EncodeToString(raw[:])), nil
}
