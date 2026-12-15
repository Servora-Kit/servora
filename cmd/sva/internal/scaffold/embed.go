// Package scaffold implements Plan -> Apply project initialization (--clean) and offline backend service scaffolding.
package scaffold

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"text/template"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
)

//go:embed all:templates
var embeddedTemplates embed.FS

type serviceTemplateData struct {
	ServiceName         string
	ServiceImportPrefix string
	ConfPackage         string
	HTTPPort            int
	GRPCPort            int
}

// renderCleanServiceFiles renders the embedded clean Servora backend skeleton for both
// `sva add service` (micro) and `sva new --clean` (monolith).
func renderCleanServiceFiles(destPrefix string, data serviceTemplateData) (map[string][]byte, error) {
	files := make(map[string][]byte)
	err := fs.WalkDir(embeddedTemplates, "templates/service", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		raw, err := embeddedTemplates.ReadFile(p)
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, "templates/service/")
		rel = strings.TrimSuffix(rel, ".tmpl")
		// In multi-service Buf v2 workspaces, each service's private conf proto must use a unique filename (<service>.proto).
		if destPrefix != "" && rel == "internal/conf/conf.proto" {
			rel = "internal/conf/" + strings.ReplaceAll(data.ServiceName, "-", "_") + ".proto"
		}
		outRel := rel
		if destPrefix != "" {
			outRel = path.Join(destPrefix, rel)
		}

		tmpl, err := template.New(rel).Parse(string(raw))
		if err != nil {
			return fmt.Errorf("parse template %s: %w", p, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return fmt.Errorf("render template %s: %w", p, err)
		}
		files[outRel] = buf.Bytes()
		return nil
	})
	if err != nil {
		return nil, output.InternalError("render embedded service skeleton", err)
	}
	return files, nil
}
