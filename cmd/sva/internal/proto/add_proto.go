package proto

import (
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
	"github.com/Servora-Kit/servora/cmd/sva/internal/project"
	"github.com/Servora-Kit/servora/cmd/sva/internal/workspacewrite"
)

// AddProtoOptions configures AIP-191 source .proto generation.
type AddProtoOptions struct {
	RootDir string
	Path    string
	DryRun  bool
}

// AddProtoResult summarizes the generated .proto file.
type AddProtoResult struct {
	Path      string                     `json:"path" yaml:"path"`
	Package   string                     `json:"package" yaml:"package"`
	GoPackage string                     `json:"go_package" yaml:"go_package"`
	DryRun    bool                       `json:"dry_run" yaml:"dry_run"`
	Plan      workspacewrite.Plan        `json:"-" yaml:"-"`
	Ops       []workspacewrite.OpSummary `json:"operations" yaml:"operations"`
}

var aipProtoTemplate = template.Must(template.New("aip.proto").Parse(`syntax = "proto3";

package {{.Package}};

import "buf/validate/validate.proto";
import "google/api/annotations.proto";
import "google/api/field_behavior.proto";
import "google/api/resource.proto";
import "google/protobuf/empty.proto";
import "google/protobuf/field_mask.proto";
import "google/protobuf/timestamp.proto";

option go_package = "{{.GoPackage}}";

// {{.Resource}}Service manages {{.ResourceSnake}} resources.
service {{.Resource}}Service {
  // List{{.Resource}}s returns a page of {{.ResourceSnake}} resources.
  rpc List{{.Resource}}s(List{{.Resource}}sRequest) returns (List{{.Resource}}sResponse) {
    option (google.api.http) = {get: "{{.HTTPBase}}"};
  }

  // Get{{.Resource}} retrieves one {{.ResourceSnake}} resource by name.
  rpc Get{{.Resource}}(Get{{.Resource}}Request) returns ({{.Resource}}) {
    option (google.api.http) = {get: "/{{.Version}}/{name={{.Plural}}/*}"};
  }

  // Create{{.Resource}} creates a new {{.ResourceSnake}} resource.
  rpc Create{{.Resource}}(Create{{.Resource}}Request) returns ({{.Resource}}) {
    option (google.api.http) = {
      post: "{{.HTTPBase}}"
      body: "{{.ResourceSnake}}"
    };
  }

  // Update{{.Resource}} updates an existing {{.ResourceSnake}} resource.
  rpc Update{{.Resource}}(Update{{.Resource}}Request) returns ({{.Resource}}) {
    option (google.api.http) = {
      patch: "/{{.Version}}/{{"{"}}{{.ResourceSnake}}.name={{.Plural}}/*}"
      body: "{{.ResourceSnake}}"
    };
  }

  // Delete{{.Resource}} removes a {{.ResourceSnake}} resource.
  rpc Delete{{.Resource}}(Delete{{.Resource}}Request) returns (google.protobuf.Empty) {
    option (google.api.http) = {delete: "/{{.Version}}/{name={{.Plural}}/*}"};
  }
}

// {{.Resource}} represents a domain resource.
message {{.Resource}} {
  option (google.api.resource) = {
    type: "{{.ResourceType}}"
    pattern: "{{.Plural}}/{{"{"}}{{.ResourceSnake}}}"
    singular: "{{.ResourceSnake}}"
    plural: "{{.Plural}}"
  };

  string name = 1 [(google.api.field_behavior) = IDENTIFIER];
  optional string display_name = 2 [
    (google.api.field_behavior) = REQUIRED,
    (buf.validate.field).string.min_len = 1
  ];
  google.protobuf.Timestamp create_time = 3 [(google.api.field_behavior) = OUTPUT_ONLY];
  google.protobuf.Timestamp update_time = 4 [(google.api.field_behavior) = OUTPUT_ONLY];
}

// List{{.Resource}}sRequest requests a page of {{.ResourceSnake}} resources.
message List{{.Resource}}sRequest {
  int32 page_size = 1 [(google.api.field_behavior) = OPTIONAL];
  string page_token = 2 [(google.api.field_behavior) = OPTIONAL];
}

// List{{.Resource}}sResponse returns a page of {{.ResourceSnake}} resources.
message List{{.Resource}}sResponse {
  repeated {{.Resource}} {{.Plural}} = 1;
  string next_page_token = 2;
}

// Get{{.Resource}}Request identifies one {{.ResourceSnake}} resource.
message Get{{.Resource}}Request {
  string name = 1 [
    (google.api.field_behavior) = REQUIRED,
    (google.api.resource_reference) = {type: "{{.ResourceType}}"},
    (buf.validate.field).string.min_len = 1
  ];
}

// Create{{.Resource}}Request carries the new {{.ResourceSnake}} payload.
message Create{{.Resource}}Request {
  {{.Resource}} {{.ResourceSnake}} = 1 [
    (google.api.field_behavior) = REQUIRED,
    (buf.validate.field).required = true
  ];
}

// Update{{.Resource}}Request carries mutable fields for updating a {{.ResourceSnake}}.
message Update{{.Resource}}Request {
  {{.Resource}} {{.ResourceSnake}} = 1 [
    (google.api.field_behavior) = REQUIRED,
    (buf.validate.field).required = true
  ];
  google.protobuf.FieldMask update_mask = 2 [(google.api.field_behavior) = OPTIONAL];
}

// Delete{{.Resource}}Request identifies one {{.ResourceSnake}} resource to remove.
message Delete{{.Resource}}Request {
  string name = 1 [
    (google.api.field_behavior) = REQUIRED,
    (google.api.resource_reference) = {type: "{{.ResourceType}}"},
    (buf.validate.field).string.min_len = 1
  ];
}
`))

type aipProtoData struct {
	Package       string
	GoPackage     string
	Resource      string
	ResourceSnake string
	ResourceType  string
	Plural        string
	Version       string
	HTTPBase      string
}

// BuildAddProtoPlan generates an AIP-191 compliant starter .proto file under proto/.
func BuildAddProtoPlan(opts AddProtoOptions) (*AddProtoResult, error) {
	rawPath := filepath.ToSlash(strings.TrimSpace(opts.Path))
	if rawPath == "" {
		return nil, output.UsageError("proto path is required (e.g. order/v1/order.proto)")
	}
	rawPath = strings.TrimPrefix(rawPath, "./")
	if !strings.HasSuffix(rawPath, ".proto") {
		rawPath += ".proto"
	}
	relUnderProto := strings.TrimPrefix(rawPath, "proto/")
	relUnderProto = path.Clean(relUnderProto)
	if strings.HasPrefix(relUnderProto, "..") || relUnderProto == "." || !strings.Contains(relUnderProto, "/") {
		return nil, output.UsageError(fmt.Sprintf("proto path %q must include a versioned package directory (e.g. order/v1/order.proto)", opts.Path))
	}

	rootMod, err := project.ReadModulePath(opts.RootDir)
	if err != nil {
		return nil, err
	}

	dirUnderProto := path.Dir(relUnderProto)
	pkgName := strings.ReplaceAll(dirUnderProto, "/", ".")
	pkgSegments := strings.Split(dirUnderProto, "/")
	goPkgAlias := buildGoPkgAlias(pkgSegments)
	goPackage := fmt.Sprintf("%s/api/gen/go/%s;%s", rootMod, dirUnderProto, goPkgAlias)

	base := strings.TrimSuffix(path.Base(relUnderProto), ".proto")
	resource := toPascalCase(base)
	resourceSnake := toSnakeCase(base)
	plural := resourceSnake + "s"
	versionSeg := pkgSegments[len(pkgSegments)-1]

	var buf bytes.Buffer
	if err := aipProtoTemplate.Execute(&buf, aipProtoData{
		Package:       pkgName,
		GoPackage:     goPackage,
		Resource:      resource,
		ResourceSnake: resourceSnake,
		ResourceType:  fmt.Sprintf("%s.servora.dev/%s", resourceSnake, resource),
		Plural:        plural,
		Version:       versionSeg,
		HTTPBase:      fmt.Sprintf("/%s/%s", versionSeg, plural),
	}); err != nil {
		return nil, output.InternalError("render proto template", err)
	}

	targetRel := "proto/" + relUnderProto
	plan := workspacewrite.Plan{
		RootDir: opts.RootDir,
		Ops: []workspacewrite.Op{{
			Path:    targetRel,
			Kind:    workspacewrite.OpCreate,
			Content: buf.Bytes(),
			Mode:    0o644,
		}},
	}

	return &AddProtoResult{
		Path:      targetRel,
		Package:   pkgName,
		GoPackage: goPackage,
		DryRun:    opts.DryRun,
		Plan:      plan,
		Ops:       plan.Summaries(),
	}, nil
}

// ApplyAddProtoPlan writes the planned .proto file atomically.
func ApplyAddProtoPlan(res *AddProtoResult) error {
	if res.DryRun {
		return nil
	}
	return workspacewrite.Apply(res.Plan)
}

func buildGoPkgAlias(segments []string) string {
	if len(segments) >= 2 {
		return strings.ReplaceAll(segments[len(segments)-2]+segments[len(segments)-1], "-", "")
	}
	return strings.ReplaceAll(segments[0], "-", "")
}
