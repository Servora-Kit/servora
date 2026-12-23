package crud

import (
	"fmt"
	"reflect"

	crudmapper "github.com/Servora-Kit/servora/crud/mapper"
	svrk8s "github.com/Servora-Kit/servora/infra/k8s"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// TimeConverters returns mapper TypeConverters bridging metav1.Time <-> *timestamppb.Timestamp
// and types.UID -> string. Zero metav1.Time values project to a nil Timestamp pointer.
func TimeConverters() []crudmapper.TypeConverter {
	return []crudmapper.TypeConverter{
		{
			SrcType: types.UID(""),
			DstType: "",
			Fn: func(source any) (any, error) {
				return string(source.(types.UID)), nil
			},
		},
		{
			SrcType: types.UID(""),
			DstType: (*string)(nil),
			Fn: func(source any) (any, error) {
				s := string(source.(types.UID))
				if s == "" {
					return (*string)(nil), nil
				}
				return &s, nil
			},
		},
		{
			SrcType: metav1.Time{},
			DstType: (*timestamppb.Timestamp)(nil),
			Fn: func(source any) (any, error) {
				t := source.(metav1.Time)
				return svrk8s.ProtoTimestamp(t.Time), nil
			},
		},
		{
			SrcType: (*metav1.Time)(nil),
			DstType: (*timestamppb.Timestamp)(nil),
			Fn: func(source any) (any, error) {
				tp := source.(*metav1.Time)
				if tp == nil {
					return (*timestamppb.Timestamp)(nil), nil
				}
				return svrk8s.ProtoTimestamp(tp.Time), nil
			},
		},
		{
			SrcType: (*timestamppb.Timestamp)(nil),
			DstType: metav1.Time{},
			Fn: func(source any) (any, error) {
				ts := source.(*timestamppb.Timestamp)
				if ts == nil {
					return metav1.Time{}, nil
				}
				return metav1.NewTime(ts.AsTime().UTC()), nil
			},
		},
	}
}

// WithTimeConverters installs metav1.Time <-> *timestamppb.Timestamp converters on a ResourceMapper.
func WithTimeConverters() crudmapper.Option {
	return crudmapper.WithConverters(TimeConverters()...)
}

// WithConditionStatus registers a metav1.ConditionStatus -> Proto enum converter on a ResourceMapper,
// enabling automatic structural projection of []metav1.Condition slices into repeated Proto Condition messages.
func WithConditionStatus[E ~int32](trueVal, falseVal, unknownVal, unspecifiedVal E) crudmapper.Option {
	return crudmapper.WithEnum(func(status metav1.ConditionStatus) (E, error) {
		switch status {
		case metav1.ConditionTrue:
			return trueVal, nil
		case metav1.ConditionFalse:
			return falseVal, nil
		case metav1.ConditionUnknown:
			return unknownVal, nil
		default:
			return unspecifiedVal, nil
		}
	})
}

// IsReconciling reports whether a Kubernetes object is deleting or has un-observed spec changes.
func IsReconciling(obj metav1.Object, observedGeneration int64) bool {
	if obj == nil {
		return false
	}
	return !obj.GetDeletionTimestamp().IsZero() || observedGeneration < obj.GetGeneration()
}

// WithObjectMeta installs metav1.Time converters and a post-projection hook that populates
// standard AIP/Kubernetes metadata fields (uid, etag, generation, observed_generation, reconciling,
// create_time) on DTO whenever those top-level fields exist on DTO's descriptor.
func WithObjectMeta[DTO proto.Message, Obj any](observedGen func(*Obj) int64) crudmapper.Option {
	objPtrType := reflect.TypeFor[*Obj]()
	if !objPtrType.Implements(reflect.TypeFor[metav1.Object]()) {
		return crudmapper.WithPostToDTOHook(func(_ *Obj, _ DTO) error {
			return fmt.Errorf("k8scrud: %v does not implement metav1.Object", objPtrType)
		})
	}
	return crudmapper.WithOptions(
		WithTimeConverters(),
		crudmapper.WithPostToDTOHook(func(po *Obj, dto DTO) error {
			metaObj, ok := any(po).(metav1.Object)
			if !ok {
				return fmt.Errorf("k8scrud: %T does not implement metav1.Object", po)
			}
			msg := dto.ProtoReflect()
			fields := msg.Descriptor().Fields()

			if f := fields.ByName("uid"); f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() {
				msg.Set(f, protoreflect.ValueOfString(string(metaObj.GetUID())))
			}
			if f := fields.ByName("etag"); f != nil && f.Kind() == protoreflect.StringKind && !f.IsList() {
				msg.Set(f, protoreflect.ValueOfString(metaObj.GetResourceVersion()))
			}
			if f := fields.ByName("generation"); f != nil && f.Kind() == protoreflect.Int64Kind && !f.IsList() {
				msg.Set(f, protoreflect.ValueOfInt64(metaObj.GetGeneration()))
			}
			var obs int64
			if observedGen != nil {
				obs = observedGen(po)
				if f := fields.ByName("observed_generation"); f != nil && f.Kind() == protoreflect.Int64Kind && !f.IsList() {
					msg.Set(f, protoreflect.ValueOfInt64(obs))
				}
			}
			if f := fields.ByName("reconciling"); f != nil && f.Kind() == protoreflect.BoolKind && !f.IsList() {
				msg.Set(f, protoreflect.ValueOfBool(IsReconciling(metaObj, obs)))
			}
			if ts := svrk8s.ProtoTimestamp(metaObj.GetCreationTimestamp().Time); ts != nil {
				if f := fields.ByName("create_time"); f != nil &&
					f.Kind() == protoreflect.MessageKind &&
					!f.IsList() &&
					f.Message().FullName() == "google.protobuf.Timestamp" {
					msg.Set(f, protoreflect.ValueOfMessage(ts.ProtoReflect()))
				}
			}
			return nil
		}),
	)
}
