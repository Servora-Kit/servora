package cache

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
)

type Keyspace struct {
	namespace string
	version   atomic.Uint64
}

func NewKeyspace(namespace string) *Keyspace {
	ks := &Keyspace{namespace: strings.TrimSpace(namespace)}
	ks.version.Store(1)
	return ks
}

func (k *Keyspace) Version() uint64 {
	if k == nil {
		return 0
	}
	return k.version.Load()
}

func (k *Keyspace) Invalidate(_ context.Context) uint64 {
	if k == nil {
		return 0
	}
	return k.version.Add(1)
}

func (k *Keyspace) Key(parts ...any) string {
	prefix := "cache"
	if k != nil && k.namespace != "" {
		prefix = k.namespace
	}
	version := uint64(0)
	if k != nil {
		version = k.Version()
	}
	return fmt.Sprintf("%s:v%d:%s", prefix, version, StableKey(parts...))
}

func StableKey(parts ...any) string {
	encoded := []byte("servora.cache.key.v1\x00")
	for _, part := range parts {
		value := stableEncode(part)
		if _, isString := part.(string); isString {
			encoded = append(encoded, 's')
		} else {
			encoded = append(encoded, 'j')
		}
		encoded = binary.AppendUvarint(encoded, uint64(len(value)))
		encoded = append(encoded, value...)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func stableEncode(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case []string:
		cp := append([]string(nil), x...)
		sort.Strings(cp)
		data, _ := json.Marshal(cp, json.Deterministic(true), json.FormatNilMapAsNull(true), json.FormatNilSliceAsNull(true))
		return string(data)
	default:
		data, _ := json.Marshal(x, json.Deterministic(true), json.FormatNilMapAsNull(true), json.FormatNilSliceAsNull(true))
		return string(data)
	}
}
