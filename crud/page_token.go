package crud

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
)

// CurrentPageTokenVersion is the only payload version understood by this release.
const CurrentPageTokenVersion uint32 = 1

const (
	contextFingerprintDomain = "servora.crud.query-context.v1"
	filterProfileID          = "servora.crud.filter.v1"
)

// PageTokenCodec is the replaceable opaque transport for the fixed PageTokenPayload.
type PageTokenCodec interface {
	Encode(*crudpb.PageTokenPayload) (string, error)
	Decode(string) (*crudpb.PageTokenPayload, error)
}

// UnsignedPageTokenCodec uses deterministic Proto binary and unpadded Base64URL.
// It intentionally provides no integrity or confidentiality.
type UnsignedPageTokenCodec struct{}

// NewUnsignedPageTokenCodec returns the framework default codec.
func NewUnsignedPageTokenCodec() UnsignedPageTokenCodec { return UnsignedPageTokenCodec{} }

// Encode serializes one supported payload deterministically.
func (UnsignedPageTokenCodec) Encode(payload *crudpb.PageTokenPayload) (string, error) {
	if payload == nil {
		return "", InvalidPageToken("page_token", "payload is nil")
	}
	if payload.GetVersion() != CurrentPageTokenVersion {
		return "", InvalidPageToken(
			"page_token",
			"unsupported payload version %d",
			payload.GetVersion(),
		)
	}
	encoded, err := (proto.MarshalOptions{Deterministic: true}).Marshal(payload)
	if err != nil {
		return "", InvalidPageToken("page_token", "marshal payload: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

// Decode parses one unpadded Base64URL token and rejects unsupported versions.
func (UnsignedPageTokenCodec) Decode(token string) (*crudpb.PageTokenPayload, error) {
	encoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, InvalidPageToken("page_token", "decode Base64URL: %v", err)
	}
	payload := new(crudpb.PageTokenPayload)
	if err := proto.Unmarshal(encoded, payload); err != nil {
		return nil, InvalidPageToken("page_token", "unmarshal payload: %v", err)
	}
	if payload.GetVersion() != CurrentPageTokenVersion {
		return nil, InvalidPageToken(
			"page_token",
			"unsupported payload version %d",
			payload.GetVersion(),
		)
	}
	return payload, nil
}

var _ PageTokenCodec = UnsignedPageTokenCodec{}

// LogicalType identifies the canonical Proto comparison and cursor type.
type LogicalType string

const (
	LogicalString    LogicalType = "string"
	LogicalBool      LogicalType = "bool"
	LogicalEnum      LogicalType = "enum"
	LogicalInt32     LogicalType = "int32"
	LogicalInt64     LogicalType = "int64"
	LogicalUint32    LogicalType = "uint32"
	LogicalUint64    LogicalType = "uint64"
	LogicalFloat32   LogicalType = "float32"
	LogicalFloat64   LogicalType = "float64"
	LogicalBytes     LogicalType = "bytes"
	LogicalTimestamp LogicalType = "timestamp"
	LogicalDuration  LogicalType = "duration"
)

// Valid reports whether the logical type belongs to the canonical set.
func (logicalType LogicalType) Valid() bool {
	switch logicalType {
	case LogicalString, LogicalBool, LogicalEnum, LogicalInt32, LogicalInt64,
		LogicalUint32, LogicalUint64, LogicalFloat32, LogicalFloat64, LogicalBytes,
		LogicalTimestamp, LogicalDuration:
		return true
	default:
		return false
	}
}

// FingerprintOrderTerm describes one resolved order term included in context fingerprinting.
type FingerprintOrderTerm struct {
	Key         string
	FieldPath   string
	ProfileID   string
	LogicalType LogicalType
	Direction   OrderDirection
	Nullable    bool
}

// ContextFingerprintInput contains the complete canonical List context.
// IncludeTotal is intentionally absent because Count does not affect membership or ordering.
type ContextFingerprintInput struct {
	ResourceType     string
	Collection       string
	Filter           string
	Order            []FingerprintOrderTerm
	ScopeFingerprint []byte
}

// ComputeContextFingerprint hashes length-delimited canonical query components.
func ComputeContextFingerprint(input ContextFingerprintInput) [sha256.Size]byte {
	hasher := sha256.New()
	writeFingerprintPart(hasher, []byte(contextFingerprintDomain))
	writeFingerprintPart(hasher, []byte(filterProfileID))
	writeFingerprintPart(hasher, []byte(input.ResourceType))
	writeFingerprintPart(hasher, []byte(input.Collection))
	writeFingerprintPart(hasher, []byte(input.Filter))
	var count [8]byte
	binary.BigEndian.PutUint64(count[:], uint64(len(input.Order)))
	writeFingerprintPart(hasher, count[:])
	for _, term := range input.Order {
		writeFingerprintPart(hasher, []byte(term.Key))
		writeFingerprintPart(hasher, []byte(term.FieldPath))
		writeFingerprintPart(hasher, []byte(term.ProfileID))
		writeFingerprintPart(hasher, []byte(term.LogicalType))
		writeFingerprintPart(hasher, []byte{byte(term.Direction)})
		if term.Nullable {
			writeFingerprintPart(hasher, []byte{1})
		} else {
			writeFingerprintPart(hasher, []byte{0})
		}
	}
	writeFingerprintPart(hasher, input.ScopeFingerprint)
	var result [sha256.Size]byte
	copy(result[:], hasher.Sum(nil))
	return result
}

type fingerprintWriter interface {
	Write([]byte) (int, error)
}

func writeFingerprintPart(writer fingerprintWriter, value []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = writer.Write(length[:])
	_, _ = writer.Write(value)
}

// CursorSpec describes the expected type and nullability of one positional cursor value.
type CursorSpec struct {
	Key         string
	LogicalType LogicalType
	Nullable    bool
}

// CursorValue is one validated, backend-neutral cursor value.
type CursorValue struct {
	logicalType            LogicalType
	null                   bool
	stringValue            string
	boolValue              bool
	intValue               int64
	uintValue              uint64
	doubleValue            float64
	bytesValue             []byte
	timestamp              time.Time
	timestampOffsetSeconds int32
	duration               durationScalar
}

// LogicalType returns the expected canonical type.
func (value CursorValue) LogicalType() LogicalType { return value.logicalType }

// IsNull reports whether this value represents a backend NULL.
func (value CursorValue) IsNull() bool { return value.null }

// StringValue returns a string cursor.
func (value CursorValue) StringValue() (string, bool) {
	return value.stringValue, !value.null && value.logicalType == LogicalString
}

// BoolValue returns a bool cursor.
func (value CursorValue) BoolValue() (bool, bool) {
	return value.boolValue, !value.null && value.logicalType == LogicalBool
}

// Int64Value returns a signed integer or enum cursor.
func (value CursorValue) Int64Value() (int64, bool) {
	valid := value.logicalType == LogicalInt32 || value.logicalType == LogicalInt64 || value.logicalType == LogicalEnum
	return value.intValue, !value.null && valid
}

// Uint64Value returns an unsigned integer cursor.
func (value CursorValue) Uint64Value() (uint64, bool) {
	valid := value.logicalType == LogicalUint32 || value.logicalType == LogicalUint64
	return value.uintValue, !value.null && valid
}

// DoubleValue returns a finite floating-point cursor.
func (value CursorValue) DoubleValue() (float64, bool) {
	valid := value.logicalType == LogicalFloat32 || value.logicalType == LogicalFloat64
	return value.doubleValue, !value.null && valid
}

// BytesValue returns a copy of a bytes cursor.
func (value CursorValue) BytesValue() ([]byte, bool) {
	if value.null || value.logicalType != LogicalBytes {
		return nil, false
	}
	return slices.Clone(value.bytesValue), true
}

// TimestampValue returns a timestamp cursor with its original storage offset.
func (value CursorValue) TimestampValue() (time.Time, bool) {
	if value.null || value.logicalType != LogicalTimestamp {
		return time.Time{}, false
	}
	return value.timestamp.In(time.FixedZone("", int(value.timestampOffsetSeconds))), true
}

// DurationValue returns a copy of a duration cursor.
func (value CursorValue) DurationValue() (*durationpb.Duration, bool) {
	if value.null || value.logicalType != LogicalDuration {
		return nil, false
	}
	return value.duration.proto(), true
}

// ValidatePageTokenPayload validates context and positional cursor types before database access.
func ValidatePageTokenPayload(
	payload *crudpb.PageTokenPayload,
	expectedFingerprint [sha256.Size]byte,
	specs []CursorSpec,
) ([]CursorValue, error) {
	if payload == nil {
		return nil, InvalidPageToken("page_token", "payload is nil")
	}
	if payload.GetVersion() != CurrentPageTokenVersion {
		return nil, InvalidPageToken("page_token", "unsupported payload version %d", payload.GetVersion())
	}
	fingerprint := payload.GetContextFingerprint()
	if len(fingerprint) != sha256.Size {
		return nil, InvalidPageToken("page_token", "context fingerprint must be %d bytes", sha256.Size)
	}
	if subtle.ConstantTimeCompare(fingerprint, expectedFingerprint[:]) != 1 {
		return nil, InvalidPageToken("page_token", "context fingerprint does not match the current query")
	}
	if len(payload.GetCursor()) != len(specs) {
		return nil, InvalidPageToken(
			"page_token",
			"cursor count %d does not match final order count %d",
			len(payload.GetCursor()),
			len(specs),
		)
	}
	values := make([]CursorValue, len(specs))
	for index, spec := range specs {
		value, err := validateCursorValue(payload.GetCursor()[index], spec)
		if err != nil {
			return nil, InvalidPageToken("page_token", "cursor[%d]: %v", index, err)
		}
		values[index] = value
	}
	return values, nil
}

func validateCursorValue(cursor *crudpb.CursorValue, spec CursorSpec) (CursorValue, error) {
	if cursor == nil || cursor.GetValue() == nil {
		return CursorValue{}, fmt.Errorf("oneof value is unset")
	}
	logicalType := spec.LogicalType
	if !logicalType.Valid() {
		return CursorValue{}, fmt.Errorf("binding logical type %q is invalid", logicalType)
	}
	if logicalType != LogicalTimestamp && cursor.GetTimestampOffsetSeconds() != 0 {
		return CursorValue{}, fmt.Errorf("timestamp offset is set for logical type %q", logicalType)
	}
	if nullValue, ok := cursor.GetValue().(*crudpb.CursorValue_NullValue); ok {
		if nullValue == nil {
			return CursorValue{}, fmt.Errorf("oneof value is unset")
		}
		if nullValue.NullValue != structpb.NullValue_NULL_VALUE {
			return CursorValue{}, fmt.Errorf("invalid NullValue %d", nullValue.NullValue)
		}
		if cursor.GetTimestampOffsetSeconds() != 0 {
			return CursorValue{}, fmt.Errorf("NULL cursor has a timestamp offset")
		}
		if !spec.Nullable {
			return CursorValue{}, fmt.Errorf("binding %q is non-null", spec.Key)
		}
		return CursorValue{logicalType: logicalType, null: true}, nil
	}

	value := CursorValue{logicalType: logicalType}
	switch logicalType {
	case LogicalString:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_StringValue)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		value.stringValue = arm.StringValue
	case LogicalBool:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_BoolValue)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		value.boolValue = arm.BoolValue
	case LogicalEnum:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_Int64Value)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if arm.Int64Value < math.MinInt32 || arm.Int64Value > math.MaxInt32 {
			return CursorValue{}, fmt.Errorf("enum number %d is out of int32 range", arm.Int64Value)
		}
		value.intValue = arm.Int64Value
	case LogicalInt64:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_Int64Value)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		value.intValue = arm.Int64Value
	case LogicalInt32:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_Int64Value)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if arm.Int64Value < math.MinInt32 || arm.Int64Value > math.MaxInt32 {
			return CursorValue{}, fmt.Errorf("int32 value %d is out of range", arm.Int64Value)
		}
		value.intValue = arm.Int64Value
	case LogicalUint64:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_Uint64Value)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		value.uintValue = arm.Uint64Value
	case LogicalUint32:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_Uint64Value)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if arm.Uint64Value > math.MaxUint32 {
			return CursorValue{}, fmt.Errorf("uint32 value %d is out of range", arm.Uint64Value)
		}
		value.uintValue = arm.Uint64Value
	case LogicalFloat32, LogicalFloat64:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_DoubleValue)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if math.IsNaN(arm.DoubleValue) || math.IsInf(arm.DoubleValue, 0) {
			return CursorValue{}, fmt.Errorf("floating-point value must be finite")
		}
		if logicalType == LogicalFloat32 {
			converted := float32(arm.DoubleValue)
			if float64(converted) != arm.DoubleValue || (arm.DoubleValue == 0 && math.Signbit(float64(converted)) != math.Signbit(arm.DoubleValue)) {
				return CursorValue{}, fmt.Errorf("float32 value %g is not exactly representable", arm.DoubleValue)
			}
		}
		value.doubleValue = arm.DoubleValue
	case LogicalBytes:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_BytesValue)
		if !ok || arm == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		value.bytesValue = slices.Clone(arm.BytesValue)
	case LogicalTimestamp:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_TimestampValue)
		if !ok || arm == nil || arm.TimestampValue == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if err := arm.TimestampValue.CheckValid(); err != nil {
			return CursorValue{}, fmt.Errorf("invalid timestamp: %w", err)
		}
		value.timestamp = arm.TimestampValue.AsTime()
		offset := cursor.GetTimestampOffsetSeconds()
		if offset <= -24*60*60 || offset >= 24*60*60 || offset%60 != 0 {
			return CursorValue{}, fmt.Errorf("timestamp offset %d is outside the supported whole-minute range", offset)
		}
		value.timestampOffsetSeconds = offset
	case LogicalDuration:
		arm, ok := cursor.GetValue().(*crudpb.CursorValue_DurationValue)
		if !ok || arm == nil || arm.DurationValue == nil {
			return CursorValue{}, cursorArmMismatch(logicalType)
		}
		if err := arm.DurationValue.CheckValid(); err != nil {
			return CursorValue{}, fmt.Errorf("invalid duration: %w", err)
		}
		value.duration = durationScalarFromProto(arm.DurationValue)
	default:
		return CursorValue{}, fmt.Errorf("logical type %q is unsupported", logicalType)
	}
	return value, nil
}

func cursorArmMismatch(logicalType LogicalType) error {
	return fmt.Errorf("oneof arm does not match logical type %q", logicalType)
}
