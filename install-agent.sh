#!/usr/bin/env bash
set -euo pipefail

red='\033[0;31m'
green='\033[0;32m'
yellow='\033[0;33m'
plain='\033[0m'

AGENT_DIR="/usr/local/xmb-agent"
CONF_DIR="/etc/xmb-agent"
SERVICE_FILE="/etc/systemd/system/xmb-agent.service"
XMB_REPO="${XMB_REPO:=whjacksonli/xmb}"
XMB_GITHUB="https://github.com/${XMB_REPO}"
DEFAULT_XRAY_TAG="${XMB_XRAY_TAG:=v26.10.31}"

fail() {
    echo -e "${red}[ERR] $*${plain}" >&2
    exit 1
}

info() {
    echo -e "${green}[INF] $*${plain}"
}

warn() {
    echo -e "${yellow}[WRN] $*${plain}"
}

[[ $EUID -eq 0 ]] || fail "Please run install-agent.sh as root (e.g. with sudo)."
[[ "$(uname -s)" == "Linux" ]] || fail "Only Linux amd64 is supported."
case "$(uname -m)" in
    x86_64 | x64 | amd64) ;;
    *) fail "Only Linux amd64 is supported." ;;
esac

MASTER_URL="${XMB_MASTER_URL:-}"
NODE_TOKEN="${XMB_NODE_TOKEN:-}"
MASTER_KEY="${XMB_MASTER_KEY:-}"
MASTER_KEY_EXPLICIT=0
CERT_PIN="${XMB_CERT_PIN:-}"
PIN_EXPLICIT=0
INSECURE_TLS="false"
INSECURE_EXPLICIT=0
RELEASE_TAG="${XMB_AGENT_VERSION:-}"
FALLBACK_URLS=()
FALLBACK_PINS=()
FALLBACK_INSECURE=()

while [[ $# -gt 0 ]]; do
    case "$1" in
        --master)
            MASTER_URL="${2:-}"
            shift 2
            ;;
        --token)
            NODE_TOKEN="${2:-}"
            shift 2
            ;;
        --master-key)
            MASTER_KEY_EXPLICIT=1
            mk_val="${2:-}"
            if [[ "${mk_val,,}" == "none" || -z "$mk_val" ]]; then
                MASTER_KEY=""
            else
                MASTER_KEY="$mk_val"
            fi
            shift 2
            ;;
        --no-master-key)
            MASTER_KEY_EXPLICIT=1
            MASTER_KEY=""
            shift
            ;;
        --insecure-tls)
            INSECURE_EXPLICIT=1
            INSECURE_TLS="true"
            shift
            ;;
        --no-insecure-tls)
            INSECURE_EXPLICIT=1
            INSECURE_TLS="false"
            shift
            ;;
        --pin)
            PIN_EXPLICIT=1
            pin_val="${2:-}"
            if [[ "${pin_val,,}" == "none" || -z "$pin_val" ]]; then
                CERT_PIN=""
            else
                CERT_PIN="$pin_val"
            fi
            shift 2
            ;;
        --no-pin)
            PIN_EXPLICIT=1
            CERT_PIN=""
            shift
            ;;
        --fallback-master)
            [[ -n "${2:-}" ]] || fail "--fallback-master requires a URL argument."
            FALLBACK_URLS+=("$2")
            FALLBACK_PINS+=("")
            FALLBACK_INSECURE+=("false")
            shift 2
            ;;
        --fallback-pin)
            [[ ${#FALLBACK_URLS[@]} -gt 0 ]] || fail "--fallback-pin must follow --fallback-master."
            last_idx=$((${#FALLBACK_URLS[@]} - 1))
            fb_pin_val="${2:-}"
            if [[ "${fb_pin_val,,}" == "none" || -z "$fb_pin_val" ]]; then
                FALLBACK_PINS[$last_idx]=""
            else
                FALLBACK_PINS[$last_idx]="$fb_pin_val"
            fi
            shift 2
            ;;
        --fallback-no-pin)
            [[ ${#FALLBACK_URLS[@]} -gt 0 ]] || fail "--fallback-no-pin must follow --fallback-master."
            last_idx=$((${#FALLBACK_URLS[@]} - 1))
            FALLBACK_PINS[$last_idx]=""
            shift
            ;;
        --fallback-insecure-tls)
            [[ ${#FALLBACK_URLS[@]} -gt 0 ]] || fail "--fallback-insecure-tls must follow --fallback-master."
            last_idx=$((${#FALLBACK_URLS[@]} - 1))
            FALLBACK_INSECURE[$last_idx]="true"
            shift
            ;;
        --version)
            RELEASE_TAG="${2:-}"
            shift 2
            ;;
        --dev)
            RELEASE_TAG="dev-latest"
            shift
            ;;
        *)
            fail "Unknown argument: $1"
            ;;
    esac
done

if [[ -z "$MASTER_URL" && -r "${CONF_DIR}/agent.json" ]]; then
    MASTER_URL=$(sed -n 's/.*"masterUrl"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${CONF_DIR}/agent.json" | head -n1)
fi
if [[ -z "$NODE_TOKEN" && -r "${CONF_DIR}/agent.json" ]]; then
    NODE_TOKEN=$(sed -n 's/.*"nodeToken"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${CONF_DIR}/agent.json" | head -n1)
fi
if [[ "$MASTER_KEY_EXPLICIT" -eq 0 && -z "$MASTER_KEY" && -r "${CONF_DIR}/agent.json" ]]; then
    MASTER_KEY=$(sed -n 's/.*"masterKey"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${CONF_DIR}/agent.json" | head -n1)
fi
if [[ "$PIN_EXPLICIT" -eq 0 && "$MASTER_KEY_EXPLICIT" -eq 0 && -z "$CERT_PIN" && -r "${CONF_DIR}/agent.json" ]]; then
    CERT_PIN=$(sed -n 's/.*"certSha256"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${CONF_DIR}/agent.json" | head -n1)
fi
if [[ "$INSECURE_EXPLICIT" -eq 0 && "$MASTER_KEY_EXPLICIT" -eq 0 && -r "${CONF_DIR}/agent.json" ]]; then
    prev_insecure=$(sed -n 's/.*"insecureSkipTlsVerify"[[:space:]]*:[[:space:]]*\(true\|false\).*/\1/p' "${CONF_DIR}/agent.json" | head -n1)
    if [[ "$prev_insecure" == "true" ]]; then
        INSECURE_TLS="true"
    fi
fi

if [[ -z "$MASTER_URL" && -t 0 ]]; then
    read -rp "Master WSS URL (e.g. wss://panel.example.com:2053/xmb-agent/ws): " MASTER_URL
fi
if [[ -z "$NODE_TOKEN" && -t 0 ]]; then
    read -rp "Node Token (xmbt_...): " NODE_TOKEN
fi
if [[ "$MASTER_KEY_EXPLICIT" -eq 0 && -z "$MASTER_KEY" && -t 0 ]]; then
    read -rp "Optional Master Ed25519 Public Key (recommended, leave blank to skip): " MASTER_KEY
fi
if [[ "$PIN_EXPLICIT" -eq 0 && -z "$MASTER_KEY" && -z "$CERT_PIN" && -t 0 ]]; then
    read -rp "Optional Master TLS SHA-256 Pin (leave blank for system CA): " CERT_PIN
fi

[[ -n "$MASTER_URL" ]] || fail "--master <wss://...> is required."
[[ -n "$NODE_TOKEN" && "$NODE_TOKEN" != "<NODE_TOKEN>" ]] || fail "--token <NodeToken> is required."

ensure_deps() {
    local missing=0
    for cmd in curl tar unzip sha256sum; do
        command -v "$cmd" > /dev/null 2>&1 || missing=1
    done
    [[ $missing -eq 1 ]] || return 0

    if [[ -r /etc/os-release ]]; then
        . /etc/os-release
        case "${ID:-}" in
            ubuntu | debian)
                apt-get update && apt-get install -y -q curl tar unzip ca-certificates
                ;;
            *)
                fail "Only Debian and Ubuntu (Linux amd64) are supported."
                ;;
        esac
    else
        fail "Cannot detect OS (/etc/os-release missing)."
    fi
}

resolve_release_tag() {
    if [[ -n "$RELEASE_TAG" ]]; then
        [[ "$RELEASE_TAG" == "dev" ]] && RELEASE_TAG="dev-latest"
        printf '%s\n' "$RELEASE_TAG"
        return 0
    fi
    local effective tag
    if effective=$(curl -fsSLI --retry 3 --connect-timeout 10 -o /dev/null -w '%{url_effective}' "${XMB_GITHUB}/releases/latest" 2>/dev/null); then
        tag="${effective##*/releases/tag/}"
        if [[ "$tag" != "$effective" && "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
            printf '%s\n' "$tag"
            return 0
        fi
    fi
    printf 'dev-latest\n'
}

verify_sha256_file() {
    local archive="$1" sum_file="$2"
    local expected actual
    expected=$(awk 'NR == 1 {print $1}' "$sum_file" | tr 'A-F' 'a-f')
    actual=$(sha256sum "$archive" | awk '{print $1}')
    [[ "$expected" =~ ^[0-9a-f]{64}$ && "$expected" == "$actual" ]] || fail "SHA-256 verification failed for $(basename "$archive")."
}

json_escape() {
    printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'
}

ensure_deps

TAG="$(resolve_release_tag)"
info "Installing xmb-agent (${TAG}) into ${AGENT_DIR} ..."

STAGE_DIR="$(mktemp -d /tmp/xmb-agent-stage.XXXXXX)"
cleanup() {
    rm -rf -- "$STAGE_DIR"
}
trap cleanup EXIT

AGENT_URL="${XMB_GITHUB}/releases/download/${TAG}/xmb-agent-linux-amd64.tar.gz"
curl -fL --retry 5 --retry-delay 3 -o "${STAGE_DIR}/xmb-agent.tar.gz" "$AGENT_URL"
curl -fL --retry 5 --retry-delay 3 -o "${STAGE_DIR}/xmb-agent.tar.gz.sha256" "${AGENT_URL}.sha256"
verify_sha256_file "${STAGE_DIR}/xmb-agent.tar.gz" "${STAGE_DIR}/xmb-agent.tar.gz.sha256"

tar -xzf "${STAGE_DIR}/xmb-agent.tar.gz" -C "$STAGE_DIR"

mkdir -p "${AGENT_DIR}/bin" "${CONF_DIR}"
chmod 700 "${CONF_DIR}"

if [[ ! -x "${STAGE_DIR}/xmb-agent/bin/xray-linux-amd64" ]]; then
    if [[ -x "${AGENT_DIR}/bin/xray-linux-amd64" ]]; then
        info "Reusing existing local Xray binary at ${AGENT_DIR}/bin/xray-linux-amd64"
    else
        info "Downloading Xray-core ${DEFAULT_XRAY_TAG} ..."
        XRAY_URL="https://github.com/XTLS/Xray-core/releases/download/${DEFAULT_XRAY_TAG}/Xray-linux-64.zip"
        curl -fL --retry 5 --retry-delay 3 -o "${STAGE_DIR}/Xray-linux-64.zip" "$XRAY_URL"
        curl -fL --retry 5 --retry-delay 3 -o "${STAGE_DIR}/Xray-linux-64.zip.dgst" "${XRAY_URL}.dgst"
        expected_xray=$(awk -F'= ' '/^SHA2-256=/ {print $2; exit}' "${STAGE_DIR}/Xray-linux-64.zip.dgst" | tr -d '\r')
        [[ "$expected_xray" =~ ^[0-9a-fA-F]{64}$ ]] || fail "Invalid Xray digest."
        printf '%s  %s\n' "$expected_xray" "${STAGE_DIR}/Xray-linux-64.zip" | sha256sum --check -
        mkdir -p "${STAGE_DIR}/xray-extract"
        unzip -q "${STAGE_DIR}/Xray-linux-64.zip" -d "${STAGE_DIR}/xray-extract"
        install -m 0755 "${STAGE_DIR}/xray-extract/xray" "${AGENT_DIR}/bin/xray-linux-amd64"
        [[ -f "${STAGE_DIR}/xray-extract/geoip.dat" ]] && install -m 0644 "${STAGE_DIR}/xray-extract/geoip.dat" "${AGENT_DIR}/bin/geoip.dat"
        [[ -f "${STAGE_DIR}/xray-extract/geosite.dat" ]] && install -m 0644 "${STAGE_DIR}/xray-extract/geosite.dat" "${AGENT_DIR}/bin/geosite.dat"
    fi
fi

if systemctl is-active --quiet xmb-agent 2>/dev/null; then
    systemctl stop xmb-agent
fi

if [[ -f "${STAGE_DIR}/xmb-agent/xmb-agent" ]]; then
    install -m 0755 "${STAGE_DIR}/xmb-agent/xmb-agent" "${AGENT_DIR}/xmb-agent"
elif [[ -f "${STAGE_DIR}/xmb-agent" ]]; then
    install -m 0755 "${STAGE_DIR}/xmb-agent" "${AGENT_DIR}/xmb-agent"
else
    fail "Archive did not contain xmb-agent binary."
fi

if [[ -x "${STAGE_DIR}/xmb-agent/bin/xray-linux-amd64" ]]; then
    install -m 0755 "${STAGE_DIR}/xmb-agent/bin/xray-linux-amd64" "${AGENT_DIR}/bin/xray-linux-amd64"
fi
for dat in geoip.dat geosite.dat; do
    if [[ -f "${STAGE_DIR}/xmb-agent/bin/${dat}" ]]; then
        install -m 0644 "${STAGE_DIR}/xmb-agent/bin/${dat}" "${AGENT_DIR}/bin/${dat}"
    fi
done

if [[ -f "${STAGE_DIR}/xmb-agent/xmb-agent.service" ]]; then
    install -m 0644 "${STAGE_DIR}/xmb-agent/xmb-agent.service" "$SERVICE_FILE"
else
    cat > "$SERVICE_FILE" <<'EOF'
[Unit]
Description=XMB Lightweight Node Agent
After=network-online.target nss-lookup.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=/usr/local/xmb-agent
ExecStart=/usr/local/xmb-agent/xmb-agent -config /etc/xmb-agent/agent.json
Restart=always
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
fi

FALLBACKS_JSON=""
if [[ ${#FALLBACK_URLS[@]} -gt 0 ]]; then
    FALLBACKS_JSON=$'  "fallbacks": [\n'
    for i in "${!FALLBACK_URLS[@]}"; do
        fb_url=$(json_escape "${FALLBACK_URLS[$i]}")
        fb_pin=$(json_escape "${FALLBACK_PINS[$i]}")
        fb_insecure="${FALLBACK_INSECURE[$i]}"
        sep=","
        if [[ $i -eq $((${#FALLBACK_URLS[@]} - 1)) ]]; then
            sep=""
        fi
        FALLBACKS_JSON+="    {\"masterUrl\": \"${fb_url}\", \"certSha256\": \"${fb_pin}\", \"insecureSkipTlsVerify\": ${fb_insecure}}${sep}"$'\n'
    done
    FALLBACKS_JSON+=$'  ],\n'
fi

TMP_CONF="${CONF_DIR}/.agent.json.tmp.$$"
cat > "$TMP_CONF" <<EOF
{
  "masterUrl": "$(json_escape "$MASTER_URL")",
  "nodeToken": "$(json_escape "$NODE_TOKEN")",
  "masterKey": "$(json_escape "$MASTER_KEY")",
  "certSha256": "$(json_escape "$CERT_PIN")",
  "insecureSkipTlsVerify": ${INSECURE_TLS},
${FALLBACKS_JSON}  "xrayBin": "${AGENT_DIR}/bin/xray-linux-amd64",
  "assetDir": "${AGENT_DIR}/bin",
  "xrayConfigPath": "${CONF_DIR}/config.json",
  "statePath": "${CONF_DIR}/state.json"
}
EOF
chmod 0600 "$TMP_CONF"
mv -f "$TMP_CONF" "${CONF_DIR}/agent.json"

systemctl daemon-reload
systemctl enable xmb-agent
systemctl start xmb-agent

info "xmb-agent installed and started successfully."
systemctl --no-pager --full status xmb-agent || warn "Check logs via: journalctl -u xmb-agent -n 50 --no-pager"
