package crud_test

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	crudpb "github.com/Servora-Kit/servora/api/go/servora/crud/v1"
	"github.com/Servora-Kit/servora/crud"
	examplev1 "github.com/Servora-Kit/servora/crud/testdata/examplepb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestUnsignedPageTokenCodecAndPrepareListDecode(t *testing.T) {
	t.Parallel()

	codec := crud.NewUnsignedPageTokenCodec()
	payload := &crudpb.PageTokenPayload{
		Version:            crud.CurrentPageTokenVersion,
		ContextFingerprint: make([]byte, 32),
		Cursor: []*crudpb.CursorValue{{
			Value: &crudpb.CursorValue_StringValue{StringValue: "alice"},
		}},
	}

	token, err := codec.Encode(payload)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if _, err := base64.RawURLEncoding.DecodeString(token); err != nil {
		t.Fatalf("token is not unpadded Base64URL: %v", err)
	}
	decoded, err := codec.Decode(token)
	if err != nil || !proto.Equal(decoded, payload) {
		t.Fatalf("Decode = (%v, %v), want %v", decoded, err, payload)
	}

	for _, bad := range []string{"%%%", "", "AA"} {
		if _, err := codec.Decode(bad); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
			t.Fatalf("Decode(%q) error = %v, want INVALID_PAGE_TOKEN", bad, err)
		}
	}

	plan := crud.MustBuildResourcePlan[*examplev1.User](
		examplev1.UserCRUDDescriptor(),
		crud.WithPageTokenCodec(codec),
	)
	query, err := plan.PrepareList(crud.ListInput{PageToken: token, Skip: 7})
	if err != nil {
		t.Fatalf("PrepareList: %v", err)
	}
	if got, want := query.Skip(), int64(7); got != want {
		t.Fatalf("Skip() = %d, want %d", got, want)
	}
	if !proto.Equal(query.PageTokenPayload(), payload) {
		t.Fatalf("PageTokenPayload() = %v, want %v", query.PageTokenPayload(), payload)
	}

	failingPlan := crud.MustBuildResourcePlan[*examplev1.User](
		examplev1.UserCRUDDescriptor(),
		crud.WithPageTokenCodec(failingPageTokenCodec{}),
	)
	if _, err := failingPlan.PrepareList(crud.ListInput{PageToken: "opaque"}); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
		t.Fatalf("PrepareList failing codec error = %v, want INVALID_PAGE_TOKEN", err)
	}
}

func TestComputeContextFingerprintAndEquivalentWildcards(t *testing.T) {
	t.Parallel()

	first := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{
		ResourceType: "ab",
		Collection:   "c",
	})
	second := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{
		ResourceType: "a",
		Collection:   "bc",
	})
	if first == second {
		t.Fatal("fingerprint collides across component lengths")
	}
	withScope := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{
		ResourceType:     "ab",
		Collection:       "c",
		ScopeFingerprint: []byte("scope-2"),
	})
	if first == withScope {
		t.Fatal("fingerprint ignores scope")
	}

	profileV1 := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{
		ResourceType: "test.dev/Resource",
		Order: []crud.FingerprintOrderTerm{{
			Key: "name", FieldPath: "display_name", ProfileID: "proto/string:utf8-binary:v1", LogicalType: crud.LogicalString,
		}},
	})
	profileV2 := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{
		ResourceType: "test.dev/Resource",
		Order: []crud.FingerprintOrderTerm{{
			Key: "name", FieldPath: "display_name", ProfileID: "proto/string:utf8-binary:v2", LogicalType: crud.LogicalString,
		}},
	})
	if profileV1 == profileV2 {
		t.Fatal("fingerprint ignores comparison profile")
	}

	plan := userResourcePlan()
	q1, err := plan.PrepareList(crud.ListInput{Filter: `display_name = "**foo**"`})
	if err != nil {
		t.Fatalf("PrepareList(q1): %v", err)
	}
	q2, err := plan.PrepareList(crud.ListInput{Filter: `display_name = "*foo*"`})
	if err != nil {
		t.Fatalf("PrepareList(q2): %v", err)
	}
	fp1 := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{ResourceType: plan.ResourceType(), Filter: q1.Filter().String()})
	fp2 := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{ResourceType: plan.ResourceType(), Filter: q2.Filter().String()})
	if fp1 != fp2 {
		t.Fatal("equivalent wildcard filters produced distinct fingerprints")
	}
}

func TestValidatePageTokenPayloadChecksCursorSpecs(t *testing.T) {
	t.Parallel()

	fingerprint := crud.ComputeContextFingerprint(crud.ContextFingerprintInput{ResourceType: "test.dev/Resource"})
	int32Specs := []crud.CursorSpec{{Key: "count", LogicalType: crud.LogicalInt32}}

	tests := []struct {
		name    string
		payload *crudpb.PageTokenPayload
		specs   []crud.CursorSpec
		valid   bool
	}{
		{
			name:    "valid int32",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: math.MaxInt32}}),
			specs:   int32Specs,
			valid:   true,
		},
		{
			name:    "arm mismatch",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_StringValue{StringValue: "1"}}),
			specs:   int32Specs,
		},
		{
			name:    "int32 overflow",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: math.MaxInt32 + 1}}),
			specs:   int32Specs,
		},
		{
			name:    "non-null key null",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_NullValue{NullValue: structpb.NullValue_NULL_VALUE}}),
			specs:   int32Specs,
		},
		{
			name: "nullable key null",
			payload: pageTokenPayload(
				fingerprint,
				&crudpb.CursorValue{Value: &crudpb.CursorValue_NullValue{NullValue: structpb.NullValue_NULL_VALUE}},
				&crudpb.CursorValue{Value: &crudpb.CursorValue_Uint64Value{Uint64Value: 7}},
			),
			specs: []crud.CursorSpec{
				{Key: "nickname", LogicalType: crud.LogicalString, Nullable: true},
				{Key: "id", LogicalType: crud.LogicalUint64},
			},
			valid: true,
		},
		{
			name:    "enum overflow",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: math.MaxInt32 + 1}}),
			specs:   []crud.CursorSpec{{Key: "status", LogicalType: crud.LogicalEnum}},
		},
		{
			name:    "non-finite double",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_DoubleValue{DoubleValue: math.Inf(1)}}),
			specs:   []crud.CursorSpec{{Key: "score", LogicalType: crud.LogicalFloat64}},
		},
		{
			name:    "inexact float32",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_DoubleValue{DoubleValue: math.SmallestNonzeroFloat64}}),
			specs:   []crud.CursorSpec{{Key: "score", LogicalType: crud.LogicalFloat32}},
		},
		{
			name: "invalid timestamp offset",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{
				Value:                  &crudpb.CursorValue_TimestampValue{TimestampValue: timestamppb.New(time.Unix(1, 0))},
				TimestampOffsetSeconds: 24 * 60 * 60,
			}),
			specs: []crud.CursorSpec{{Key: "created_at", LogicalType: crud.LogicalTimestamp}},
		},
		{
			name:    "invalid duration",
			payload: pageTokenPayload(fingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_DurationValue{DurationValue: &durationpb.Duration{Seconds: 1, Nanos: -1}}}),
			specs:   []crud.CursorSpec{{Key: "elapsed", LogicalType: crud.LogicalDuration}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			values, err := crud.ValidatePageTokenPayload(test.payload, fingerprint, test.specs)
			if test.valid {
				if err != nil {
					t.Fatalf("ValidatePageTokenPayload: %v", err)
				}
				if test.name == "nullable key null" && !values[0].IsNull() {
					t.Fatal("nullable cursor did not preserve null state")
				}
				return
			}
			if !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
				t.Fatalf("validation error = %v, want INVALID_PAGE_TOKEN", err)
			}
		})
	}

	original := time.Date(2026, time.July, 22, 12, 0, 0, 123, time.FixedZone("UTC+8", 8*60*60))
	values, err := crud.ValidatePageTokenPayload(pageTokenPayload(fingerprint, &crudpb.CursorValue{
		Value:                  &crudpb.CursorValue_TimestampValue{TimestampValue: timestamppb.New(original)},
		TimestampOffsetSeconds: 8 * 60 * 60,
	}), fingerprint, []crud.CursorSpec{{Key: "created_at", LogicalType: crud.LogicalTimestamp}})
	if err != nil {
		t.Fatalf("ValidatePageTokenPayload timestamp: %v", err)
	}
	gotTime, ok := values[0].TimestampValue()
	if !ok || !gotTime.Equal(original) {
		t.Fatalf("TimestampValue = (%v, %t), want %v", gotTime, ok, original)
	}
	if _, offset := gotTime.Zone(); offset != 8*60*60 {
		t.Fatalf("TimestampValue offset = %d, want %d", offset, 8*60*60)
	}

	wrongFingerprint := fingerprint
	wrongFingerprint[0]++
	if _, err := crud.ValidatePageTokenPayload(
		pageTokenPayload(wrongFingerprint, &crudpb.CursorValue{Value: &crudpb.CursorValue_Int64Value{Int64Value: 1}}),
		fingerprint,
		int32Specs,
	); !crudpb.IsCrudErrorReasonInvalidPageToken(err) {
		t.Fatalf("wrong fingerprint error = %v, want INVALID_PAGE_TOKEN", err)
	}
}

func pageTokenPayload(fingerprint [sha256.Size]byte, cursor ...*crudpb.CursorValue) *crudpb.PageTokenPayload {
	return &crudpb.PageTokenPayload{
		Version:            crud.CurrentPageTokenVersion,
		ContextFingerprint: slices.Clone(fingerprint[:]),
		Cursor:             cursor,
	}
}

type failingPageTokenCodec struct{}

func (failingPageTokenCodec) Encode(*crudpb.PageTokenPayload) (string, error) {
	return "", errors.New("encode failure")
}

func (failingPageTokenCodec) Decode(string) (*crudpb.PageTokenPayload, error) {
	return nil, errors.New("decode failure")
}
