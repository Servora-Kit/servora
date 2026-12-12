// Package main 实现 protoc-gen-servora-crud 插件，读取 google.api.resource、google.api.resource_definition 与标准 CRUD 方法签名：
//   - target=go：生成 *_crud.pb.go（资源 descriptor、类型化字段路径与基于 go.einride.tech/aip/resourcename 的资源名解析器）。
//   - target=ts：生成 *.crud.ts（轻量资源名、字段路径与更新掩码常量，仅引用 @servora/proto-utils/crud）。
package main

import (
	"flag"
	"fmt"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/types/pluginpb"
)

func main() {
	var target string
	flags := flag.NewFlagSet("protoc-gen-servora-crud", flag.ContinueOnError)
	flags.StringVar(&target, "target", "go", "generation target: go or ts")
	protogen.Options{ParamFunc: flags.Set}.Run(func(gen *protogen.Plugin) error {
		gen.SupportedFeatures = uint64(pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL)
		return generate(gen, target)
	})
}

type fileResources struct {
	file      *protogen.File
	resources []*resourceInfo
}

type resourceCatalog struct {
	files   []fileResources
	ordered []*resourceInfo
}

func generate(gen *protogen.Plugin, target string) error {
	if target != "go" && target != "ts" {
		return fmt.Errorf("crud: unknown target %q (want go or ts)", target)
	}
	catalog, err := buildResourceCatalog(gen)
	if err != nil {
		return err
	}
	if err := validateStandardMethods(gen.Files, catalog.ordered); err != nil {
		return err
	}
	for _, group := range catalog.files {
		switch target {
		case "go":
			generateGoFile(gen, group.file, group.resources)
		case "ts":
			generateTypeScriptFile(gen, group.file, group.resources)
		}
	}
	return nil
}

func buildResourceCatalog(gen *protogen.Plugin) (resourceCatalog, error) {
	var catalog resourceCatalog
	generatedImports := make(map[protogen.GoImportPath]map[string]string)
	var packagePool []*resourceInfo

	for _, file := range gen.Files {
		if !file.Generate {
			continue
		}
		resources, err := discoverResources(file)
		if err != nil {
			return resourceCatalog{}, err
		}
		if len(resources) == 0 {
			continue
		}
		seenNames := generatedImports[file.GoImportPath]
		if seenNames == nil {
			seenNames = make(map[string]string, len(resources))
			generatedImports[file.GoImportPath] = seenNames
		}
		for _, res := range resources {
			if prev, exists := seenNames[res.typeName]; exists {
				return resourceCatalog{}, fmt.Errorf(
					"crud: conflicting generated resource symbol %q between %s and %s",
					res.typeName, prev, res.label,
				)
			}
			seenNames[res.typeName] = res.label
		}
		catalog.files = append(catalog.files, fileResources{file: file, resources: resources})
		catalog.ordered = append(catalog.ordered, resources...)
		packagePool = append(packagePool, resources...)
	}

	// Include non-generated sibling files from the same Go package so cross-file parent accessors resolve consistently.
	for _, file := range gen.Files {
		if file.Generate || generatedImports[file.GoImportPath] == nil {
			continue
		}
		siblings, err := discoverResources(file)
		if err == nil {
			packagePool = append(packagePool, siblings...)
		}
	}

	resolveParentAccessors(catalog.ordered, packagePool)
	return catalog, nil
}
