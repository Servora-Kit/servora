set minimum-version := "1.57.0"
set dotenv-load
set unstable
set lists

[windows]
set shell := ["powershell.exe", "-NoLogo", "-NoProfile", "-Command"]

ROOT_DIR := justfile_directory()
JUST := just_executable()
GOMOD_UNIX := join(ROOT_DIR, "scripts/gomod.sh")
GOMOD_WINDOWS := join(ROOT_DIR, "scripts/gomod.ps1")
BUF_GO_GEN_TEMPLATE := env("BUF_GO_GEN_TEMPLATE", "buf.go.gen.yaml")
BUF_TS_GEN_TEMPLATE := env("BUF_TS_GEN_TEMPLATE", "buf.typescript.gen.yaml")
BUF_BREAKING_AGAINST := env("BUF_BREAKING_AGAINST", ".git#ref=origin/main")
PNPM := env("PNPM", "pnpm")
VERSION_ENV := env("VERSION", "")
VERSION := if VERSION_ENV != "" { VERSION_ENV } else { `git describe --tags --always --dirty` }
GIT_COMMIT := `git rev-parse HEAD`
GOVERSION := `go version`

# Show available recipes
[default]
help:
    @just --list

# Print build environment
env:
    @echo "ROOT_DIR:   {{ ROOT_DIR }}"
    @echo "VERSION:    {{ VERSION }}"
    @echo "GIT_COMMIT: {{ GIT_COMMIT }}"
    @echo "GOVERSION:  {{ GOVERSION }}"

# Install pinned CLI tools, git hooks, and frontend dependencies
[unix]
init:
    @mise install
    @prek install
    @"{{ JUST }}" --justfile "{{ join(ROOT_DIR, "justfile") }}" web-install

[windows]
init:
    @mise install
    @prek install
    @& "{{ JUST }}" --justfile "{{ join(ROOT_DIR, "justfile") }}" web-install

# List all Go modules in topological dependency order
[unix]
modules:
    @bash "{{ GOMOD_UNIX }}" list

[windows]
modules:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" list

# Download Go module dependencies across all modules
[unix]
dep *args:
    @bash "{{ GOMOD_UNIX }}" dep {{ args }}

[windows]
dep *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" dep {{ args }}

# Run go mod tidy across all modules in topological order
[unix]
tidy *args:
    @bash "{{ GOMOD_UNIX }}" tidy {{ args }}

[windows]
tidy *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" tidy {{ args }}

# Verify lockstep intra-repo require versions and local replaces
[unix]
verify-versions version="":
    @if [ -n "{{ version }}" ]; then bash "{{ GOMOD_UNIX }}" verify-versions "{{ version }}"; else bash "{{ GOMOD_UNIX }}" verify-versions; fi

[windows]
verify-versions version="":
    @if (-not [string]::IsNullOrWhiteSpace("{{ version }}")) { powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" verify-versions "{{ version }}" } else { powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" verify-versions }

# Synchronize intra-repo require versions across all child modules and tidy
[unix]
sync-version version:
    @bash "{{ GOMOD_UNIX }}" sync-version "{{ version }}"

[windows]
sync-version version:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" sync-version "{{ version }}"

# Create local root vX.Y.Z tag and all <subpath>/vX.Y.Z tags
[unix]
tag version:
    @bash "{{ GOMOD_UNIX }}" tag "{{ version }}"

[windows]
tag version:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" tag "{{ version }}"

# Generate proto Go code
[working-directory(ROOT_DIR)]
gen-go:
    @buf generate --template "{{ BUF_GO_GEN_TEMPLATE }}"

# Generate TypeScript code for Servora built-in proto
[working-directory(ROOT_DIR)]
gen-ts:
    @buf generate --template "{{ BUF_TS_GEN_TEMPLATE }}"

# Generate both Go and TypeScript proto code
gen: gen-go gen-ts

# Bootstrap base Go protobuf types before running custom plugins that import api/go
[unix]
[working-directory(ROOT_DIR)]
_gen-go-pb:
    @buf generate --template '{"version":"v2","plugins":[{"local":["go","tool","protoc-gen-go"],"out":"api/go","opt":"paths=source_relative"}]}'

[windows]
[working-directory(ROOT_DIR)]
_gen-go-pb:
    @buf generate --template '{\"version\":\"v2\",\"plugins\":[{\"local\":[\"go\",\"tool\",\"protoc-gen-go\"],\"out\":\"api/go\",\"opt\":\"paths=source_relative\"}]}'

# Wipe generated Go and TypeScript directories and regenerate
gen-fresh: clean _gen-go-pb gen

# Regenerate under GOWORK=off and verify zero tracked or untracked drift
[unix]
[working-directory(ROOT_DIR)]
gen-check:
    #!/usr/bin/env bash
    set -euo pipefail
    GOWORK=off "{{ JUST }}" --justfile "{{ join(ROOT_DIR, "justfile") }}" gen
    paths=(
        'api/go'
        'web/packages/proto-utils/src/gen'
    )
    status=0
    if ! git diff --exit-code --stat -- "${paths[@]}"; then
        echo "Generated files are out of date (tracked diffs above)." >&2
        status=1
    fi
    untracked=$(git ls-files --others --exclude-standard -- "${paths[@]}")
    if [ -n "$untracked" ]; then
        echo "Untracked generated files detected:" >&2
        printf '%s\n' "$untracked" >&2
        status=1
    fi
    exit "$status"

[script("powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File")]
[windows]
[working-directory(ROOT_DIR)]
gen-check:
    $ErrorActionPreference = "Stop"
    $env:GOWORK = "off"
    & "{{ JUST }}" --justfile "{{ join(ROOT_DIR, "justfile") }}" gen
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    $paths = @(
        "api/go",
        "web/packages/proto-utils/src/gen"
    )
    $failed = $false
    git diff --exit-code --stat -- @paths
    if ($LASTEXITCODE -ne 0) {
        [Console]::Error.WriteLine("Generated files are out of date (tracked diffs above).")
        $failed = $true
    }
    $untracked = git ls-files --others --exclude-standard -- @paths
    if ($untracked) {
        [Console]::Error.WriteLine(("Untracked generated files detected:`n" + ($untracked -join "`n")))
        $failed = $true
    }
    if ($failed) { exit 1 }

# Remove generated Go and TypeScript directories
[unix]
clean:
    rm -rf -- "{{ join(ROOT_DIR, "api/go") }}" "{{ join(ROOT_DIR, "web/packages/proto-utils/src/gen") }}"

[windows]
clean:
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue @("{{ join(ROOT_DIR, "api/go") }}", "{{ join(ROOT_DIR, "web/packages/proto-utils/src/gen") }}")

# Build all Go modules with CGO_ENABLED=0 and GOWORK=off
[unix]
build *args:
    @bash "{{ GOMOD_UNIX }}" build {{ args }}

[windows]
build *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" build {{ args }}

# Run gofmt across all Go modules
[unix]
fmt:
    @bash "{{ GOMOD_UNIX }}" fmt

[windows]
fmt:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" fmt

# Run go vet across all Go modules
[unix]
vet *args:
    @bash "{{ GOMOD_UNIX }}" vet {{ args }}

[windows]
vet *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" vet {{ args }}

# Run unit tests (-short -race, no external deps) across all Go modules
[unix]
test *args:
    @bash "{{ GOMOD_UNIX }}" test {{ args }}

[windows]
test *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" test {{ args }}

# Run all tests with race detector across all Go modules
[unix]
test-all *args:
    @bash "{{ GOMOD_UNIX }}" test-all {{ args }}

[windows]
test-all *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" test-all {{ args }}

# Run unit tests with coverage profile across all Go modules
[unix]
cover *args:
    @bash "{{ GOMOD_UNIX }}" test -coverprofile=coverage.out {{ args }}

[windows]
cover *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" test -coverprofile=coverage.out {{ args }}

# Run web, proto, version lockstep, and Go static checks
lint: web-check web-typecheck lint-proto verify-versions lint-go

# Run golangci-lint across all Go modules
[unix]
lint-go *args:
    @bash "{{ GOMOD_UNIX }}" lint {{ args }}

[windows]
lint-go *args:
    @powershell -NoProfile -ExecutionPolicy Bypass -File "{{ GOMOD_WINDOWS }}" lint {{ args }}

# Run buf lint
[working-directory(ROOT_DIR)]
lint-proto *args:
    @buf lint {{ args }}

# Format proto files in place
[working-directory(ROOT_DIR)]
fmt-proto:
    @buf format -w

# Check proto file formatting
[working-directory(ROOT_DIR)]
fmt-proto-check *args:
    @buf format -d --exit-code {{ args }}

# Check proto breaking changes against BUF_BREAKING_AGAINST
[working-directory(ROOT_DIR)]
breaking *args:
    @buf breaking --exclude-imports --against "{{ BUF_BREAKING_AGAINST }}" {{ args }}

# Update BSR dependencies (buf.lock)
[working-directory(ROOT_DIR)]
bsr-update:
    @buf dep update

# Push proto to BSR (local fallback; CI handles pushes via buf-ci.yml)
[unix]
[working-directory(ROOT_DIR)]
bsr-push:
    #!/usr/bin/env bash
    set -euo pipefail
    git_tag="$(git tag --points-at HEAD 2>/dev/null | grep -E '^v[0-9]' | head -n 1 || true)"
    if [ -n "$git_tag" ]; then
        echo "==> Pushing to BSR with labels: $git_tag, main"
        buf push --exclude-unnamed --label "$git_tag" --label main
    else
        echo "==> No Git version tag on HEAD, pushing with label: main"
        buf push --exclude-unnamed --label main
    fi

[script("powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File")]
[windows]
[working-directory(ROOT_DIR)]
bsr-push:
    $ErrorActionPreference = "Stop"
    $gitTag = (git tag --points-at HEAD 2>$null | Where-Object { $_ -match '^v[0-9]' } | Select-Object -First 1)
    if ($gitTag) {
        Write-Output "==> Pushing to BSR with labels: $gitTag, main"
        buf push --exclude-unnamed --label $gitTag --label main
    } else {
        Write-Output "==> No Git version tag on HEAD, pushing with label: main"
        buf push --exclude-unnamed --label main
    }
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# Install frontend workspace dependencies
[unix]
[working-directory("web")]
web-install:
    @"{{ PNPM }}" install --frozen-lockfile

[windows]
[working-directory("web")]
web-install:
    @& "{{ PNPM }}" install --frozen-lockfile

# Run Biome check across the frontend workspace
[unix]
[working-directory("web")]
web-check:
    @"{{ PNPM }}" run check

[windows]
[working-directory("web")]
web-check:
    @& "{{ PNPM }}" run check

# Typecheck @servora/proto-utils
[unix]
[working-directory("web/packages/proto-utils")]
web-typecheck:
    @"{{ PNPM }}" run typecheck

[windows]
[working-directory("web/packages/proto-utils")]
web-typecheck:
    @& "{{ PNPM }}" run typecheck

# Build @servora/proto-utils
[unix]
[working-directory("web/packages/proto-utils")]
web-build:
    @"{{ PNPM }}" run build

[windows]
[working-directory("web/packages/proto-utils")]
web-build:
    @& "{{ PNPM }}" run build

# Build, typecheck tests, and run @servora/proto-utils unit tests
[unix]
[working-directory("web/packages/proto-utils")]
web-test:
    @"{{ PNPM }}" run test

[windows]
[working-directory("web/packages/proto-utils")]
web-test:
    @& "{{ PNPM }}" run test
