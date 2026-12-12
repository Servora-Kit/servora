package mapper

import (
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/jinzhu/copier"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TypeConverter is a copier conversion contract accepted by WithConverters.
type TypeConverter = copier.TypeConverter

// WithEnum registers read-projection converters from storage type S to Proto enum E and *E.
// When S is a non-pointer type, *S -> *E is also registered for nullable storage columns.
func WithEnum[S any, E ~int32](fromStorage func(S) (E, error)) Option {
	return optionFunc(func(options *mapperOptions) error {
		if fromStorage == nil {
			return fmt.Errorf("mapper: enum converter is nil")
		}
		sourceType := reflect.TypeFor[S]()
		if sourceType.Kind() == reflect.Interface {
			return fmt.Errorf("mapper: enum source type %v cannot be an interface", sourceType)
		}
		var zeroS S
		var zeroE E
		options.converters = append(options.converters,
			copier.TypeConverter{
				SrcType: zeroS,
				DstType: zeroE,
				Fn: func(source any) (any, error) {
					typed, ok := source.(S)
					if !ok {
						return nil, fmt.Errorf("enum source has type %T, want %v", source, sourceType)
					}
					return fromStorage(typed)
				},
			},
			copier.TypeConverter{
				SrcType: zeroS,
				DstType: (*E)(nil),
				Fn: func(source any) (any, error) {
					typed, ok := source.(S)
					if !ok {
						return nil, fmt.Errorf("enum source has type %T, want %v", source, sourceType)
					}
					converted, err := fromStorage(typed)
					if err != nil {
						return nil, err
					}
					return &converted, nil
				},
			},
		)
		if sourceType.Kind() != reflect.Pointer {
			options.converters = append(options.converters, copier.TypeConverter{
				SrcType: (*S)(nil),
				DstType: (*E)(nil),
				Fn: func(source any) (any, error) {
					ptr, ok := source.(*S)
					if !ok {
						return nil, fmt.Errorf("enum pointer source has type %T, want *%v", source, sourceType)
					}
					if ptr == nil {
						return (*E)(nil), nil
					}
					converted, err := fromStorage(*ptr)
					if err != nil {
						return nil, err
					}
					return &converted, nil
				},
			})
		}
		return nil
	})
}

func builtinConverters() []copier.TypeConverter {
	return []copier.TypeConverter{
		{
			SrcType: time.Time{}, DstType: (*timestamppb.Timestamp)(nil),
			Fn: func(source any) (any, error) {
				value := timestamppb.New(source.(time.Time))
				if err := value.CheckValid(); err != nil {
					return nil, fmt.Errorf("invalid timestamp: %w", err)
				}
				return value, nil
			},
		},
		{
			SrcType: (*time.Time)(nil), DstType: (*timestamppb.Timestamp)(nil),
			Fn: func(source any) (any, error) {
				value := source.(*time.Time)
				if value == nil {
					return (*timestamppb.Timestamp)(nil), nil
				}
				result := timestamppb.New(*value)
				if err := result.CheckValid(); err != nil {
					return nil, fmt.Errorf("invalid timestamp: %w", err)
				}
				return result, nil
			},
		},
		{
			SrcType: "", DstType: (*string)(nil),
			Fn: func(source any) (any, error) {
				value := source.(string)
				return &value, nil
			},
		},
		{
			SrcType: (*string)(nil), DstType: "",
			Fn: func(source any) (any, error) {
				value := source.(*string)
				if value == nil {
					return "", nil
				}
				return *value, nil
			},
		},
		{
			SrcType: false, DstType: (*bool)(nil),
			Fn: func(source any) (any, error) {
				value := source.(bool)
				return &value, nil
			},
		},
		{
			SrcType: (*bool)(nil), DstType: false,
			Fn: func(source any) (any, error) {
				value := source.(*bool)
				if value == nil {
					return false, nil
				}
				return *value, nil
			},
		},
		{
			SrcType: int32(0), DstType: (*int32)(nil),
			Fn: func(source any) (any, error) {
				value := source.(int32)
				return &value, nil
			},
		},
		{
			SrcType: (*int32)(nil), DstType: int32(0),
			Fn: func(source any) (any, error) {
				value := source.(*int32)
				if value == nil {
					return int32(0), nil
				}
				return *value, nil
			},
		},
		{
			SrcType: int64(0), DstType: (*int64)(nil),
			Fn: func(source any) (any, error) {
				value := source.(int64)
				return &value, nil
			},
		},
		{
			SrcType: (*int64)(nil), DstType: int64(0),
			Fn: func(source any) (any, error) {
				value := source.(*int64)
				if value == nil {
					return int64(0), nil
				}
				return *value, nil
			},
		},
		{
			SrcType: uuid.UUID{}, DstType: "",
			Fn: func(source any) (any, error) { return source.(uuid.UUID).String(), nil },
		},
		{
			SrcType: int(0), DstType: int32(0),
			Fn: func(source any) (any, error) {
				value := source.(int)
				if int64(value) < math.MinInt32 || int64(value) > math.MaxInt32 {
					return nil, fmt.Errorf("int value %d is out of int32 range", value)
				}
				return int32(value), nil
			},
		},
	}
}
