#!/usr/bin/env bash
# Multi-module topological runner, lockstep version verifier, and release tag helper.
# Always executes with GOWORK=off so repository gates never depend on an untracked parent go.work.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
export GOWORK=off

usage() {
    cat <<'EOF'
Usage: ./scripts/gomod.sh <command> [args...]

Commands:
  list                      List all Go module relative paths in topological order
  tidy                      Run 'go mod tidy' across all modules in topological order
  dep                       Run 'go mod download' across all modules in topological order
  fmt                       Run 'go fmt ./...' across all modules
  vet                       Run 'go vet ./...' across all modules
  build [args...]           Run 'CGO_ENABLED=0 go build ./...' across all modules
  lint [args...]            Run 'golangci-lint run ./...' across all modules
  test [args...]            Run 'go test -short -race -count=1 ./...' across all modules
  test-all [args...]        Run 'go test -race -count=1 ./...' across all modules
  verify-versions [vX.Y.Z]  Verify all intra-repo module requires share the same version and valid local replaces
  sync-version <vX.Y.Z>     Update all intra-repo module requires to <vX.Y.Z> and run topological tidy
  tag <vX.Y.Z>              Create local root tag <vX.Y.Z> and <subpath>/<vX.Y.Z> tags for all child modules
EOF
}

root_module_path() {
    awk '$1 == "module" { print $2; exit }' "${ROOT_DIR}/go.mod"
}

discover_raw_modules() {
    (
        cd "${ROOT_DIR}"
        find . \
            \( -name '.git' -o -name '.gitnexus' -o -name '.claude' -o -name '.opencode' \
               -o -name '.codegraph' -o -name '.agent' -o -name '.agents' -o -name '.omp' \
               -o -name 'node_modules' -o -name 'dist' -o -name 'vendor' -o -name 'testdata' \) -prune \
            -o -type f -name 'go.mod' -print \
        | sed -e 's|^\./||' -e 's|/go\.mod$||' -e 's|^go\.mod$|.|' \
        | LC_ALL=C sort
    )
}

module_name_of() {
    local rel="$1"
    awk '$1 == "module" { print $2; exit }' "${ROOT_DIR}/${rel}/go.mod"
}

intra_requires_of() {
    local rel="$1"
    local root_mod="$2"
    go -C "${ROOT_DIR}/${rel}" mod edit -print | awk -v prefix="${root_mod}" '
        $1 == "require" && $2 == "(" { in_req = 1; next }
        in_req && $1 == ")" { in_req = 0; next }
        $1 == "require" && $2 != "(" {
            if ($2 == prefix || index($2, prefix "/") == 1) print $2, $3
            next
        }
        in_req && NF >= 2 {
            if ($1 == prefix || index($1, prefix "/") == 1) print $1, $2
        }
    '
}

intra_replaces_of() {
    local rel="$1"
    local root_mod="$2"
    go -C "${ROOT_DIR}/${rel}" mod edit -print | awk -v prefix="${root_mod}" '
        $1 == "replace" && $2 == "(" { in_rep = 1; next }
        in_rep && $1 == ")" { in_rep = 0; next }
        $1 == "replace" && $2 != "(" {
            if (($2 == prefix || index($2, prefix "/") == 1) && $3 == "=>") print $2, $4
            if (($2 == prefix || index($2, prefix "/") == 1) && $4 == "=>") print $2, $5
            next
        }
        in_rep && NF >= 3 {
            if (($1 == prefix || index($1, prefix "/") == 1) && $2 == "=>") print $1, $3
            if (($1 == prefix || index($1, prefix "/") == 1) && $3 == "=>") print $1, $4
        }
    '
}

topological_modules() {
    local root_mod
    root_mod="$(root_module_path)"

    local raw=()
    while IFS= read -r line; do
        [[ -n "${line}" ]] && raw+=("${line}")
    done < <(discover_raw_modules)

    local resolved_mods=()
    local resolved_rels=()
    local remaining=("${raw[@]}")

    while [[ "${#remaining[@]}" -gt 0 ]]; do
        local next_remaining=()
        local batch_rels=()
        local batch_mods=()

        for rel in "${remaining[@]}"; do
            local ready=1
            while IFS=' ' read -r dep_mod _dep_ver; do
                [[ -z "${dep_mod}" ]] && continue
                local found=0
                if [[ "${#resolved_mods[@]}" -gt 0 ]]; then
                    for rmod in "${resolved_mods[@]}"; do
                        if [[ "${rmod}" == "${dep_mod}" ]]; then
                            found=1
                            break
                        fi
                    done
                fi
                if [[ "${found}" -eq 0 ]]; then
                    ready=0
                    break
                fi
            done < <(intra_requires_of "${rel}" "${root_mod}")

            if [[ "${ready}" -eq 1 ]]; then
                batch_rels+=("${rel}")
                batch_mods+=("$(module_name_of "${rel}")")
            else
                next_remaining+=("${rel}")
            fi
        done

        if [[ "${#batch_rels[@]}" -eq 0 ]]; then
            echo "gomod: cyclic or unresolved intra-repo module dependencies among: ${next_remaining[*]}" >&2
            exit 1
        fi

        resolved_rels+=("${batch_rels[@]}")
        resolved_mods+=("${batch_mods[@]}")
        remaining=("${next_remaining[@]+"${next_remaining[@]}"}")
    done

    printf '%s\n' "${resolved_rels[@]}"
}

validate_semver() {
    local ver="$1"
    if [[ ! "${ver}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
        echo "gomod: invalid semantic version '${ver}' (expected vMAJOR.MINOR.PATCH)" >&2
        exit 1
    fi
}

run_in_each_module() {
    local label="$1"
    shift
    local mods=()
    while IFS= read -r m; do
        [[ -n "${m}" ]] && mods+=("${m}")
    done < <(topological_modules)

    for rel in "${mods[@]}"; do
        echo "==> [${label}] ${rel}"
        (
            cd "${ROOT_DIR}/${rel}"
            "$@"
        )
    done
}

verify_versions() {
    local expected="${1:-}"
    if [[ -n "${expected}" ]]; then
        validate_semver "${expected}"
    fi

    local root_mod
    root_mod="$(root_module_path)"

    local mods=()
    while IFS= read -r m; do
        [[ -n "${m}" ]] && mods+=("${m}")
    done < <(topological_modules)

    local locked_version="${expected}"
    local status=0

    for rel in "${mods[@]}"; do
        local expected_mod_name="${root_mod}"
        if [[ "${rel}" != "." ]]; then
            expected_mod_name="${root_mod}/${rel}"
        fi
        local actual_mod_name
        actual_mod_name="$(module_name_of "${rel}")"
        if [[ "${actual_mod_name}" != "${expected_mod_name}" ]]; then
            echo "gomod: ${rel}/go.mod declares module '${actual_mod_name}', want '${expected_mod_name}'" >&2
            status=1
        fi

        [[ "${rel}" == "." ]] && continue

        local req_count=0
        while IFS=' ' read -r dep_mod dep_ver; do
            [[ -z "${dep_mod}" ]] && continue
            req_count=$((req_count + 1))

            if [[ -z "${locked_version}" ]]; then
                locked_version="${dep_ver}"
            elif [[ "${dep_ver}" != "${locked_version}" ]]; then
                echo "gomod: version mismatch in ${rel}/go.mod: ${dep_mod} requires ${dep_ver}, expected ${locked_version}" >&2
                status=1
            fi

            local want_target_dir="${ROOT_DIR}"
            if [[ "${dep_mod}" != "${root_mod}" ]]; then
                local sub="${dep_mod#"${root_mod}/"}"
                want_target_dir="${ROOT_DIR}/${sub}"
            fi

            local rep_target=""
            while IFS=' ' read -r rep_mod rep_path; do
                if [[ "${rep_mod}" == "${dep_mod}" ]]; then
                    rep_target="${rep_path}"
                    break
                fi
            done < <(intra_replaces_of "${rel}" "${root_mod}")

            if [[ -z "${rep_target}" ]]; then
                echo "gomod: ${rel}/go.mod is missing local replace for ${dep_mod}" >&2
                status=1
            else
                local resolved_rep
                resolved_rep="$(cd "${ROOT_DIR}/${rel}" && cd "${rep_target}" 2>/dev/null && pwd || true)"
                if [[ "${resolved_rep}" != "${want_target_dir}" ]]; then
                    echo "gomod: ${rel}/go.mod replace for ${dep_mod} points to '${rep_target}' (${resolved_rep}), want '${want_target_dir}'" >&2
                    status=1
                fi
            fi
        done < <(intra_requires_of "${rel}" "${root_mod}")

        if [[ "${req_count}" -eq 0 ]]; then
            echo "gomod: child module ${rel}/go.mod has no intra-repo require on ${root_mod}" >&2
            status=1
        fi
    done

    if [[ "${status}" -ne 0 ]]; then
        exit "${status}"
    fi
    echo "Verified ${#mods[@]} Go modules in lockstep (${locked_version:-no-child-modules})."
}

sync_version() {
    local target="${1:-}"
    if [[ -z "${target}" ]]; then
        echo "Usage: ./scripts/gomod.sh sync-version <vX.Y.Z>" >&2
        exit 1
    fi
    validate_semver "${target}"

    local root_mod
    root_mod="$(root_module_path)"

    local mods=()
    while IFS= read -r m; do
        [[ -n "${m}" ]] && mods+=("${m}")
    done < <(topological_modules)

    for rel in "${mods[@]}"; do
        if [[ "${rel}" != "." ]]; then
            while IFS=' ' read -r dep_mod _dep_ver; do
                [[ -z "${dep_mod}" ]] && continue
                go -C "${ROOT_DIR}/${rel}" mod edit -require="${dep_mod}@${target}"
            done < <(intra_requires_of "${rel}" "${root_mod}")
        fi
        echo "==> [tidy] ${rel}"
        go -C "${ROOT_DIR}/${rel}" mod tidy
    done

    verify_versions "${target}"
}

tag_release() {
    local target="${1:-}"
    if [[ -z "${target}" ]]; then
        echo "Usage: ./scripts/gomod.sh tag <vX.Y.Z>" >&2
        exit 1
    fi
    validate_semver "${target}"

    if [[ -n "$(git -C "${ROOT_DIR}" status --porcelain)" ]]; then
        echo "gomod: working tree is not clean; commit or stash changes before tagging" >&2
        exit 1
    fi

    verify_versions "${target}"

    local tags=("${target}")
    while IFS= read -r rel; do
        [[ -z "${rel}" || "${rel}" == "." ]] && continue
        tags+=("${rel}/${target}")
    done < <(topological_modules)

    for t in "${tags[@]}"; do
        if git -C "${ROOT_DIR}" rev-parse -q --verify "refs/tags/${t}" >/dev/null; then
            echo "gomod: tag '${t}' already exists locally" >&2
            exit 1
        fi
    done

    for t in "${tags[@]}"; do
        git -C "${ROOT_DIR}" tag "${t}"
        echo "Created tag: ${t}"
    done
}

cmd="${1:-}"
if [[ -z "${cmd}" ]]; then
    usage >&2
    exit 1
fi
shift

case "${cmd}" in
    list)
        topological_modules
        ;;
    tidy)
        run_in_each_module "go mod tidy" go mod tidy "$@"
        ;;
    dep)
        run_in_each_module "go mod download" go mod download "$@"
        ;;
    fmt)
        run_in_each_module "go fmt" go fmt ./...
        ;;
    vet)
        run_in_each_module "go vet" go vet "$@" ./...
        ;;
    build)
        run_in_each_module "go build (CGO_ENABLED=0)" env CGO_ENABLED=0 go build "$@" ./...
        ;;
    lint)
        run_in_each_module "golangci-lint" golangci-lint run "$@" ./...
        ;;
    test)
        run_in_each_module "go test -short -race" go test -short -race -count=1 "$@" ./...
        ;;
    test-all)
        run_in_each_module "go test -race" go test -race -count=1 "$@" ./...
        ;;
    verify-versions)
        verify_versions "${1:-}"
        ;;
    sync-version)
        sync_version "${1:-}"
        ;;
    tag)
        tag_release "${1:-}"
        ;;
    -h|--help|help)
        usage
        ;;
    *)
        echo "gomod: unknown command '${cmd}'" >&2
        usage >&2
        exit 1
        ;;
esac
