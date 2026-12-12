// Package plugintest contains reusable protoc plugin test helpers for Servora
// and downstream plugin authors.
package plugintest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// DescriptorClosure returns roots and their imports in dependency-first order.
func DescriptorClosure(roots ...protoreflect.FileDescriptor) []*descriptorpb.FileDescriptorProto {
	seen := make(map[string]struct{})
	var descriptors []*descriptorpb.FileDescriptorProto
	var visit func(protoreflect.FileDescriptor)
	visit = func(file protoreflect.FileDescriptor) {
		if file == nil {
			return
		}
		if _, duplicate := seen[file.Path()]; duplicate {
			return
		}
		seen[file.Path()] = struct{}{}
		imports := file.Imports()
		for index := range imports.Len() {
			visit(imports.Get(index).FileDescriptor)
		}
		descriptors = append(descriptors, protodesc.ToFileDescriptorProto(file))
	}
	for _, root := range roots {
		visit(root)
	}
	return descriptors
}

// ResponseFiles extracts generated path-to-content pairs from a plugin response.
func ResponseFiles(plugin *protogen.Plugin) map[string]string {
	files := make(map[string]string)
	if plugin == nil {
		return files
	}
	for _, file := range plugin.Response().File {
		files[file.GetName()] = file.GetContent()
	}
	return files
}

// OnlyGeneratedFile returns the content of the unique generated file matching baseName.
func OnlyGeneratedFile(t testing.TB, files map[string]string, baseName string) string {
	t.Helper()
	content, err := findGeneratedFile(files, baseName)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// AssertGeneratedGoCompiles type-checks generated source against the caller test's local Go module.
func AssertGeneratedGoCompiles(t testing.TB, source, packageName string) {
	t.Helper()
	assertGeneratedGo(t, source, packageName, "")
}

// AssertGeneratedGoTests compiles generated source and runs the supplied behavior test.
func AssertGeneratedGoTests(t testing.TB, source, packageName, testSource string) {
	t.Helper()
	assertGeneratedGo(t, source, packageName, testSource)
}

type hostModule struct {
	path      string
	dir       string
	goVersion string
	replaces  string
}

var resolveHostModule = sync.OnceValues(func() (hostModule, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return hostModule{}, fmt.Errorf("getwd: %w", err)
	}
	mainCmd := exec.Command("go", "list", "-m", "-f", "{{.Path}}\t{{.Dir}}\t{{.GoVersion}}")
	mainCmd.Dir = cwd
	mainCmd.Env = append(os.Environ(), "GOWORK=off")
	mainOut, err := mainCmd.CombinedOutput()
	if err != nil {
		return hostModule{}, fmt.Errorf("resolve host go.mod in %s: %w\n%s", cwd, err, mainOut)
	}
	parts := strings.Split(strings.TrimSpace(string(mainOut)), "\t")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return hostModule{}, fmt.Errorf("unexpected go list -m output: %q", string(mainOut))
	}
	goVersion := "1.24"
	if len(parts) >= 3 && parts[2] != "" {
		goVersion = parts[2]
	}
	host := hostModule{
		path:      parts[0],
		dir:       parts[1],
		goVersion: goVersion,
	}

	tmpl := fmt.Sprintf(
		`{{if and .Main (ne .Path %q)}}replace {{.Path}} => {{.Dir}}{{else if and .Replace .Replace.Dir}}replace {{.Path}} => {{.Replace.Dir}}{{end}}`,
		host.path,
	)
	repCmd := exec.Command("go", "list", "-m", "-f", tmpl, "all")
	repCmd.Dir = host.dir
	if repOut, repErr := repCmd.Output(); repErr == nil {
		var lines []string
		for _, line := range strings.Split(string(repOut), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				lines = append(lines, trimmed)
			}
		}
		if len(lines) > 0 {
			host.replaces = strings.Join(lines, "\n") + "\n"
		}
	}
	return host, nil
})

func assertGeneratedGo(t testing.TB, source, packageName, testSource string) {
	t.Helper()
	host, err := resolveHostModule()
	if err != nil {
		t.Fatalf("resolve host Go module: %v", err)
	}
	dir := t.TempDir()
	goMod := fmt.Sprintf(
		"module sandbox\n\ngo %s\n\nrequire %s v0.0.0\n\nreplace %s => %s\n%s",
		host.goVersion, host.path, host.path, host.dir, host.replaces,
	)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	rewritten := strings.Replace(source, "package "+packageName, "package sandbox", 1)
	if rewritten == source {
		t.Fatalf("generated source does not declare package %q\n--- source ---\n%s", packageName, source)
	}
	if err := os.WriteFile(filepath.Join(dir, "generated.go"), []byte(rewritten), 0o644); err != nil {
		t.Fatalf("write generated source: %v", err)
	}
	command := "vet"
	if testSource != "" {
		rewrittenTest := strings.Replace(testSource, "package "+packageName, "package sandbox", 1)
		if rewrittenTest == testSource {
			t.Fatalf("behavior test does not declare package %q", packageName)
		}
		if err := os.WriteFile(filepath.Join(dir, "generated_test.go"), []byte(rewrittenTest), 0o644); err != nil {
			t.Fatalf("write generated behavior test: %v", err)
		}
		command = "test"
	}
	cmd := exec.Command("go", command, "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s generated source: %v\n%s\n--- source ---\n%s", command, err, output, rewritten)
	}
}

func findGeneratedFile(files map[string]string, baseName string) (string, error) {
	matches := make([]string, 0, 1)
	for name := range files {
		if name == baseName || strings.HasSuffix(name, "/"+baseName) {
			matches = append(matches, name)
		}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no generated file %q; files: %v", baseName, SortedKeys(files))
	case 1:
		return files[matches[0]], nil
	default:
		return "", fmt.Errorf("multiple generated files %q: %v", baseName, matches)
	}
}

// SortedKeys returns map keys in lexical order for stable test diagnostics.
func SortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
