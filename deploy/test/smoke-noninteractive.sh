#!/usr/bin/env bash
#
# smoke-noninteractive.sh — verify the non-interactive install path.
#
# Runs install.sh inside an Ubuntu container with NO TTY (piped) and
# XMB_NONINTERACTIVE=1 (legacy XUI_NONINTERACTIVE=1 also supported), then asserts:
#   * /etc/xmb/install-result.env exists (mode 600) with random, non-default creds
#   * the panel reports hasDefaultCredential: false (no admin/admin remains)
#   * the panel HTTP server actually serves on the generated port/base path
#   * with a [version] argument: the installed binary reports exactly that version
#
# Requires Docker and network access (install.sh downloads the released binary).
# Usage: bash deploy/test/smoke-noninteractive.sh [version]
#   With no argument install.sh resolves releases/latest. Pass an explicit tag
#   (e.g. v2.0.10) to verify that exact release — the tag-triggered CI run does
#   this so it cannot silently validate the previous release.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IMAGE="${SMOKE_IMAGE:-ubuntu:24.04}"
XMB_SMOKE_VERSION="${1:-}"

if ! command -v docker > /dev/null 2>&1; then
    echo "ERROR: docker is required for this smoke test." >&2
    exit 1
fi

echo "== non-interactive install smoke test (image: $IMAGE, version: ${XMB_SMOKE_VERSION:-latest}) =="

docker run --rm \
    -v "${REPO_ROOT}/install.sh:/root/install.sh:ro" \
    -e XMB_NONINTERACTIVE=1 \
    -e XMB_SSL_MODE=none \
    -e XMB_SMOKE_VERSION="$XMB_SMOKE_VERSION" \
    -e DEBIAN_FRONTEND=noninteractive \
    "$IMAGE" bash -euo pipefail -c '
        apt-get update -qq
        apt-get install -y -qq curl tar openssl ca-certificates > /dev/null

        echo "--- running install.sh piped (no TTY), version: ${XMB_SMOKE_VERSION:-latest} ---"
        # Piping guarantees stdin is not a TTY, exercising the auto non-interactive path.
        if [ -n "${XMB_SMOKE_VERSION:-}" ]; then
            cat /root/install.sh | bash -s -- "$XMB_SMOKE_VERSION"
        else
            cat /root/install.sh | bash
        fi

        echo "--- assertions ---"
        if [ -n "${XMB_SMOKE_VERSION:-}" ]; then
            installed=$(/usr/local/xmb/xmb -v)
            [ "$installed" = "${XMB_SMOKE_VERSION#v}" ] \
                || { echo "FAIL: installed version $installed, want ${XMB_SMOKE_VERSION#v}"; exit 1; }
        fi

        RESULT=/etc/xmb/install-result.env
        test -f "$RESULT" || { echo "FAIL: $RESULT missing"; exit 1; }

        perms=$(stat -c %a "$RESULT")
        [ "$perms" = "600" ] || { echo "FAIL: $RESULT perms=$perms (want 600)"; exit 1; }

        # shellcheck disable=SC1090
        . "$RESULT"
        [ -n "${XMB_USERNAME:-}" ] && [ "$XMB_USERNAME" != "admin" ] \
            || { echo "FAIL: XMB_USERNAME missing or still admin"; exit 1; }
        [ -n "${XMB_PASSWORD:-}" ] && [ "$XMB_PASSWORD" != "admin" ] \
            || { echo "FAIL: XMB_PASSWORD missing or still admin"; exit 1; }
        [ -n "${XMB_PANEL_PORT:-}" ] || { echo "FAIL: XMB_PANEL_PORT missing"; exit 1; }
        [ -n "${XMB_WEB_BASE_PATH:-}" ] || { echo "FAIL: XMB_WEB_BASE_PATH missing"; exit 1; }
        [ -n "${XMB_ACCESS_URL:-}" ] || { echo "FAIL: XMB_ACCESS_URL missing"; exit 1; }
        [ -n "${XMB_API_TOKEN:-}" ] || { echo "FAIL: XMB_API_TOKEN missing"; exit 1; }
        [ -n "${XMB_DB_TYPE:-}" ] || { echo "FAIL: XMB_DB_TYPE missing"; exit 1; }

        [ "${XUI_USERNAME:-}" = "$XMB_USERNAME" ] || { echo "FAIL: XUI_USERNAME mismatch"; exit 1; }
        [ "${XUI_PASSWORD:-}" = "$XMB_PASSWORD" ] || { echo "FAIL: XUI_PASSWORD mismatch"; exit 1; }
        [ "${XUI_PANEL_PORT:-}" = "$XMB_PANEL_PORT" ] || { echo "FAIL: XUI_PANEL_PORT mismatch"; exit 1; }
        [ "${XUI_WEB_BASE_PATH:-}" = "$XMB_WEB_BASE_PATH" ] || { echo "FAIL: XUI_WEB_BASE_PATH mismatch"; exit 1; }
        [ "${XUI_ACCESS_URL:-}" = "$XMB_ACCESS_URL" ] || { echo "FAIL: XUI_ACCESS_URL mismatch"; exit 1; }
        [ "${XUI_API_TOKEN:-}" = "$XMB_API_TOKEN" ] || { echo "FAIL: XUI_API_TOKEN mismatch"; exit 1; }
        [ "${XUI_DB_TYPE:-}" = "$XMB_DB_TYPE" ] || { echo "FAIL: XUI_DB_TYPE mismatch"; exit 1; }

        # No default admin in the DB.
        /usr/local/xmb/xmb setting -show | grep -q "hasDefaultCredential: false" \
            || { echo "FAIL: hasDefaultCredential is not false"; exit 1; }

        echo "--- verifying the panel serves HTTP ---"
        cd /usr/local/xmb
        ./xmb > /tmp/xmb.log 2>&1 &
        xpid=$!
        for _ in $(seq 1 15); do
            code=$(curl -s -o /dev/null -w "%{http_code}" \
                "http://127.0.0.1:${XMB_PANEL_PORT}/${XMB_WEB_BASE_PATH}/" 2>/dev/null || true)
            case "$code" in 200|301|302|307|308) break ;; esac
            sleep 1
        done
        kill "$xpid" 2>/dev/null || true
        echo "panel HTTP status: ${code:-none}"
        case "${code:-}" in
            200|301|302|307|308) : ;;
            *) echo "FAIL: panel did not serve (status ${code:-none})"; tail -n 30 /tmp/xmb.log; exit 1 ;;
        esac

        echo "SMOKE_PASS: port=$XMB_PANEL_PORT"
    '

echo "== non-interactive smoke test PASSED =="
