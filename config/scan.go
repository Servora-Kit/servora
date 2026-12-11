package config

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	confv1 "github.com/Servora-Kit/servora/api/go/servora/conf/v1"
	kconfig "github.com/go-kratos/kratos/v3/config"
	"google.golang.org/protobuf/proto"
)

// ConfApplier 是配置消息解码后执行默认值填充、必填检查与 protovalidate 值校验的统一接口。
type ConfApplier interface {
	Apply() error
}

var (
	acronymBoundary = regexp.MustCompile(`([A-Z]+)([A-Z][a-z])`)
	wordBoundary    = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// Scan 按描述符 section 标记读取对应顶层配置段（缺段跳过解码与 Apply），
// 未标记 section 的目标扫描整份配置；解码成功后自动调用 ConfApplier.Apply()。
func Scan(cfg kconfig.Config, targets ...any) error {
	if cfg == nil {
		return errors.New("config: scan: nil config")
	}
	for i, target := range targets {
		if target == nil {
			return fmt.Errorf("config: scan target[%d]: nil", i)
		}
		if isTypedNil(target) {
			return fmt.Errorf("config: scan target[%d]: typed nil %T", i, target)
		}
		if message, ok := target.(proto.Message); ok && isSection(message) {
			if err := scanSectionTarget(cfg, i, target, sectionKey(message)); err != nil {
				return err
			}
			continue
		}
		if err := scanConfigTarget(cfg, i, target); err != nil {
			return err
		}
	}
	return nil
}

func scanConfigTarget(cfg kconfig.Config, index int, target any) error {
	if err := cfg.Scan(target); err != nil {
		return fmt.Errorf("config: scan target[%d] config: %w", index, err)
	}
	if applier, ok := target.(ConfApplier); ok {
		if err := applier.Apply(); err != nil {
			return fmt.Errorf("config: apply target[%d] config: %w", index, err)
		}
	}
	return nil
}

func scanSectionTarget(cfg kconfig.Config, index int, target any, key string) error {
	if err := cfg.Value(key).Scan(target); err != nil {
		if errors.Is(err, kconfig.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("config: scan target[%d] section %q: %w", index, key, err)
	}
	if applier, ok := target.(ConfApplier); ok {
		if err := applier.Apply(); err != nil {
			return fmt.Errorf("config: apply target[%d] section %q: %w", index, key, err)
		}
	}
	return nil
}

func isSection(message proto.Message) bool {
	opts := message.ProtoReflect().Descriptor().Options()
	return opts != nil && proto.GetExtension(opts, confv1.E_Section).(bool)
}

func sectionKey(message proto.Message) string {
	desc := message.ProtoReflect().Descriptor()
	if opts := desc.Options(); opts != nil && proto.HasExtension(opts, confv1.E_SectionKey) {
		if key, _ := proto.GetExtension(opts, confv1.E_SectionKey).(string); key != "" {
			return key
		}
	}
	name := string(desc.Name())
	name = acronymBoundary.ReplaceAllString(name, "${1}_${2}")
	return strings.ToLower(wordBoundary.ReplaceAllString(name, "${1}_${2}"))
}

func isTypedNil(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}
