#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

CACHED_GO="/Users/wl/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64/bin/go"
if [[ -z "${GO:-}" ]]; then
    if [[ -x "$CACHED_GO" ]]; then
        GO="$CACHED_GO"
    elif command -v go >/dev/null 2>&1; then
        GO="$(command -v go)"
    else
        echo "ERROR: Go toolchain not found (set GO or install Go 1.27.4+)." >&2
        exit 1
    fi
fi

run_go=1
run_fe=1
while [[ $# -gt 0 ]]; do
    case "$1" in
        --go-only) run_fe=0; shift ;;
        --fe-only) run_go=0; shift ;;
        *)
            echo "Usage: bash scripts/test-local.sh [--go-only | --fe-only]" >&2
            exit 2
            ;;
    esac
done

echo "== [1/4] Diff hygiene & added line-comment check =="
bash scripts/check-no-line-comments.sh
git diff --check

mkdir -p internal/web/dist && touch internal/web/dist/.gitkeep

if [[ "$run_go" -eq 1 ]]; then
    echo "== [2/4] Go codegen freshness, gofmt check, vet & build ($("$GO" version)) =="
    "$GO" run ./tools/openapigen
    git diff --exit-code -- frontend/src/generated

    unformatted=$(find . -name '*.go' -not -path './frontend/*' -exec gofmt -s -l {} +)
    if [[ -n "$unformatted" ]]; then
        echo "ERROR: unformatted Go files detected (run gofmt -s -w on changed files only):" >&2
        printf '%s\n' "$unformatted" >&2
        exit 1
    fi

    go_pkgs=()
    while IFS= read -r pkg; do
        [[ -n "$pkg" ]] && go_pkgs+=("$pkg")
    done < <("$GO" list ./... | grep -v '/frontend/node_modules/')

    "$GO" vet "${go_pkgs[@]}"
    "$GO" build "${go_pkgs[@]}"

    if command -v golangci-lint >/dev/null 2>&1; then
        echo "Running golangci-lint..."
        golangci-lint run
    fi

    echo "== [3/4] Go test compile-only check (go test -c; execution deferred to CI) =="
    test_dirs=()
    while IFS= read -r dir; do
        [[ -n "$dir" ]] && test_dirs+=("$dir")
    done < <(find . -name '*_test.go' -not -path './frontend/*' | sed 's|/[^/]*$||' | sort -u)

    for dir in "${test_dirs[@]}"; do
        "$GO" test -c -o /dev/null "$dir"
    done
    echo "Compiled ${#test_dirs[@]} Go test package(s) without executing local Go tests."
fi

if [[ "$run_fe" -eq 1 ]]; then
    echo "== [4/4] Frontend Node check, lint, typecheck, unit tests & build =="
    if ! command -v node >/dev/null 2>&1; then
        echo "ERROR: Node.js not found. Activate Node $(tr -d '[:space:]' < .nvmrc) (e.g. 'nvm use')." >&2
        exit 1
    fi
    node_major=$(node -p 'process.versions.node.split(".")[0]')
    required_major=$(tr -d '[:space:]' < .nvmrc)
    if [[ "$node_major" -lt "$required_major" ]]; then
        echo "ERROR: Node.js v${required_major}+ required (found $(node -v)); run 'nvm use' or 'fnm use'." >&2
        exit 1
    fi
    (
        cd frontend
        npm run lint
        npm run typecheck
        npm test
        npm run build
    )
    touch internal/web/dist/.gitkeep
fi

echo "test-local: OK (Go test execution, race, Postgres durable-first, fuzz-smoke & govulncheck run in GitHub Actions CI)."
