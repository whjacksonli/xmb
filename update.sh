#!/bin/bash

red='\033[0;31m'
green='\033[0;32m'
blue='\033[0;34m'
yellow='\033[0;33m'
plain='\033[0m'

resolve_xmb_env() {
    local primary="XMB_${1}" legacy="XUI_${1}" default_val="${2:-}" val=""
    if [[ ${!primary+x} ]]; then
        val="${!primary}"
    elif [[ ${!legacy+x} ]]; then
        val="${!legacy}"
    fi
    if [[ -n "$val" ]]; then
        printf '%s' "$val"
    else
        printf '%s' "$default_val"
    fi
}

xui_folder="$(resolve_xmb_env MAIN_FOLDER /usr/local/xmb)"
xui_service="$(resolve_xmb_env SERVICE /etc/systemd/system)"
xui_repo="$(resolve_xmb_env REPO whjacksonli/xmb)"
xui_github="https://github.com/${xui_repo}"
xui_raw="https://raw.githubusercontent.com/${xui_repo}"
xui_stage_dir=""

_fail() {
    echo -e "${red}$*${plain}" >&2
    exit 2
}

xui_update_run_id="$(resolve_xmb_env UPDATE_RUN_ID 0)"
[[ "${xui_update_run_id}" =~ ^[0-9]+$ ]] || xui_update_run_id="0"
xui_update_status_file="$(resolve_xmb_env UPDATE_STATUS_FILE /etc/xmb/update-status.json)"

_write_update_status() {
    local state="$1" exit_code="$2" status_dir tmp_file target_status="${xui_update_status_file}"
    if [[ "$target_status" == "/etc/x-ui/update-status.json" && -d "/etc/xmb" && ! -d "/etc/x-ui" ]]; then
        target_status="/etc/xmb/update-status.json"
    fi
    status_dir="$(dirname "${target_status}")"
    mkdir -p "${status_dir}" > /dev/null 2>&1
    tmp_file="${target_status}.tmp.$$"
    printf '{"runId":"%s","state":"%s","exitCode":%s,"finishedAt":%s}\n' \
        "${xui_update_run_id}" "${state}" "${exit_code}" "$(date +%s)" > "${tmp_file}" 2> /dev/null
    mv -f "${tmp_file}" "${target_status}" > /dev/null 2>&1
}

_report_update_exit() {
    local code=$?
    if [[ "$xui_stage_dir" == "${xui_folder%/*}/.xmb-update."* && -d "$xui_stage_dir" && ! -L "$xui_stage_dir" ]]; then
        rm -rf -- "${xui_stage_dir}"
    fi
    if [[ "${code}" -eq 0 ]]; then
        _write_update_status "success" "0"
    else
        _write_update_status "failed" "${code}"
    fi
}
trap _report_update_exit EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

[[ $EUID -eq 0 ]] || _fail "Please run this script with root privilege."
[[ "$(uname -s)" == "Linux" ]] || _fail "Only Linux amd64 is supported."

arch() {
    case "$(uname -m)" in
        x86_64 | x64 | amd64) echo amd64 ;;
        *) echo "Only Linux amd64 is supported." >&2; return 1 ;;
    esac
}
arch > /dev/null || exit 2

if [[ -r /etc/os-release ]]; then
    source /etc/os-release
elif [[ -r /usr/lib/os-release ]]; then
    source /usr/lib/os-release
else
    _fail "Cannot identify the operating system."
fi
release=$ID
case "${release}" in
    ubuntu | debian) ;;
    *) _fail "Only Debian and Ubuntu (Linux amd64) are supported." ;;
esac
command -v curl > /dev/null 2>&1 || _fail "curl is required."
echo "The OS release is: $release (amd64)"

download_release() {
    local proxy_args=() update_proxy
    update_proxy="$(resolve_xmb_env UPDATE_PROXY)"
    [[ -z "$update_proxy" ]] || proxy_args=(--proxy "$update_proxy")
    curl "${proxy_args[@]}" --retry 5 --retry-delay 3 \
        --connect-timeout 15 --max-time 600 "$@"
}

resolve_latest_stable_tag() {
    local effective tag
    effective=$(download_release -fsSLI -o /dev/null -w '%{url_effective}' "${xui_github}/releases/latest") || return 1
    tag="${effective##*/releases/tag/}"
    [[ "$tag" != "$effective" && "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 1
    printf '%s\n' "$tag"
}

verify_release_archive() {
    local archive="$1" url="$2" expected actual
    if ! download_release -fLsS -o "${archive}.sha256" "${url}.sha256"; then
        rm -f -- "${archive}.sha256"
        echo "Cannot download the required SHA-256 checksum." >&2
        return 1
    fi
    expected=$(awk 'NR == 1 {print $1}' "${archive}.sha256" | tr 'A-F' 'a-f')
    actual=$(sha256sum "$archive" | awk '{print $1}')
    rm -f -- "${archive}.sha256"
    if [[ ! "$expected" =~ ^[0-9a-f]{64}$ || "$expected" != "$actual" ]]; then
        echo "Checksum mismatch for $(basename "$archive")." >&2
        return 1
    fi
    echo "SHA-256 verified: $actual"
}

gen_random_string() {
    local length="$1"
    openssl rand -base64 $((length * 2)) \
        | tr -dc 'a-zA-Z0-9' \
        | head -c "$length"
}

xui_env_file_path() {
    echo "/etc/default/xmb"
}

load_xui_env() {
    local env_file db_type db_dsn
    env_file="$(xui_env_file_path)"
    if [[ -r "$env_file" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "$env_file"
        set +a
    elif [[ -r "/etc/default/x-ui" ]]; then
        set -a
        # shellcheck disable=SC1091
        source "/etc/default/x-ui"
        set +a
    fi
    if [[ ${XMB_DB_TYPE+x} ]]; then
        db_type="$(printf '%s' "${XMB_DB_TYPE}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
        db_dsn="$(resolve_xmb_env DB_DSN)"
        case "$db_type" in
            postgres | postgresql | pg)
                if [[ -n "$db_dsn" ]]; then
                    export XUI_DB_TYPE="postgres"
                    export XUI_DB_DSN="${db_dsn}"
                else
                    unset XUI_DB_TYPE XUI_DB_DSN
                fi
                ;;
            *)
                export XUI_DB_TYPE="sqlite"
                if [[ ${XMB_DB_DSN+x} && -z "${XMB_DB_DSN}" ]]; then
                    unset XUI_DB_DSN
                fi
                ;;
        esac
    elif [[ ${XMB_DB_DSN+x} ]]; then
        if [[ -n "${XMB_DB_DSN}" ]]; then
            export XUI_DB_DSN="${XMB_DB_DSN}"
        else
            unset XUI_DB_DSN
        fi
    fi
}

base_deps_present() {
    local cmd
    for cmd in curl tar socat openssl crontab; do
        command -v "$cmd" > /dev/null 2>&1 || return 1
    done
    [[ -d /usr/share/zoneinfo ]] || return 1
}

install_base() {
    if [[ "$(resolve_xmb_env FORCE_DEPS 0)" != "1" ]] && base_deps_present; then
        echo -e "${green}Dependency packages are already present; skipping package refresh.${plain}"
        return 0
    fi
    echo -e "${green}Updating and install dependency packages...${plain}"
    apt-get update > /dev/null 2>&1 && apt-get install -y -q cron curl tar tzdata socat openssl > /dev/null 2>&1
}

setup_fail2ban() {
    if [[ ! -x /usr/bin/xmb ]] || ! grep -Fq 'setup_fail2ban_for_lifecycle()' /usr/bin/xmb; then
        echo -e "${yellow}This release does not support the persistent IP Limit setup policy. Skipping automatic setup.${plain}"
        return 0
    fi
    local rc=0
    if [[ ${XMB_ENABLE_FAIL2BAN+x} ]]; then
        XUI_ENABLE_FAIL2BAN="${XMB_ENABLE_FAIL2BAN}" /usr/bin/xmb setup-fail2ban update || rc=$?
    else
        /usr/bin/xmb setup-fail2ban update || rc=$?
    fi
    if [[ $rc -ne 0 ]]; then
        echo -e "${yellow}Fail2ban setup did not finish. Use the IP Limit menu to check its configuration.${plain}"
    fi
    return 0
}

_install_xui_service_unit() {
    local source="$1"
    local source_is_url="$2"
    local dest="${xui_service}/xmb.service"
    local temp_file="${dest}.tmp.$$"

    rm -f "$temp_file"
    if [[ "$source_is_url" == "true" ]]; then
        download_release -fLRo "$temp_file" "$source" > /dev/null 2>&1
    else
        cp -f "$source" "$temp_file" > /dev/null 2>&1
    fi
    if [[ $? -ne 0 ]]; then
        rm -f "$temp_file"
        return 1
    fi
    if [[ ! -s "$temp_file" ]]; then
        rm -f "$temp_file"
        return 1
    fi
    mv -f "$temp_file" "$dest"
    if [[ $? -ne 0 ]]; then
        rm -f "$temp_file"
        return 1
    fi
    return 0
}

migrate_legacy_xui() {
    local target_folder="${1:-/usr/local/xmb}"
    local target_etc="${XMB_LEGACY_TARGET_ETC:-/etc/xmb}"
    local legacy_etc="${XMB_LEGACY_SRC_ETC:-/etc/x-ui}"
    local legacy_folder="${XMB_LEGACY_SRC_FOLDER:-/usr/local/x-ui}"
    local legacy_env="${XMB_LEGACY_SRC_ENV:-/etc/default/x-ui}"
    local target_env="${XMB_LEGACY_TARGET_ENV:-/etc/default/xmb}"
    local legacy_cli="${XMB_LEGACY_SRC_CLI:-/usr/bin/x-ui}"
    local legacy_log="${XMB_LEGACY_SRC_LOG:-/var/log/x-ui}"
    local target_log="${XMB_LEGACY_TARGET_LOG:-/var/log/xmb}"
    local legacy_unit="${xui_service}/x-ui.service"
    local item base_item

    if [[ ! -d "$legacy_etc" && ! -d "$legacy_folder" && ! -f "$legacy_unit" && ! -e "$legacy_cli" && ! -f "$legacy_env" ]]; then
        return 0
    fi

    echo "Detected legacy x-ui installation; migrating data and cleaning old x-ui service..."
    systemctl stop x-ui > /dev/null 2>&1 || true
    systemctl disable x-ui > /dev/null 2>&1 || true
    rm -f -- "$legacy_unit" "$legacy_cli"

    if [[ -d "$legacy_etc" ]]; then
        install -d -m 700 "$target_etc" 2> /dev/null || mkdir -p "$target_etc"
        cp -an "$legacy_etc/." "$target_etc/" 2> /dev/null || cp -a "$legacy_etc/." "$target_etc/"
        if [[ -f "$target_etc/x-ui.db" && ! -f "$target_etc/xmb.db" ]]; then
            mv -f "$target_etc/x-ui.db" "$target_etc/xmb.db"
            [[ ! -f "$target_etc/x-ui.db-wal" ]] || mv -f "$target_etc/x-ui.db-wal" "$target_etc/xmb.db-wal"
            [[ ! -f "$target_etc/x-ui.db-shm" ]] || mv -f "$target_etc/x-ui.db-shm" "$target_etc/xmb.db-shm"
        else
            rm -f -- "$target_etc/x-ui.db" "$target_etc/x-ui.db-wal" "$target_etc/x-ui.db-shm"
        fi
        rm -rf -- "$legacy_etc"
    fi

    if [[ -f "$legacy_env" ]]; then
        if [[ ! -f "$target_env" ]]; then
            mkdir -p "$(dirname "$target_env")"
            sed -e 's#/etc/x-ui#/etc/xmb#g' \
                -e 's#/var/log/x-ui#/var/log/xmb#g' \
                -e 's#/usr/local/x-ui#/usr/local/xmb#g' \
                "$legacy_env" > "$target_env"
            chmod 600 "$target_env" 2> /dev/null || true
        fi
        rm -f -- "$legacy_env"
    fi

    if [[ -d "$legacy_folder" ]]; then
        mkdir -p "$target_folder/bin"
        if [[ -d "$legacy_folder/bin" ]]; then
            for item in "$legacy_folder/bin"/*; do
                [[ -e "$item" ]] || continue
                base_item="$(basename "$item")"
                case "$base_item" in
                    config.json) ;;
                    *) [[ -e "$target_folder/bin/$base_item" ]] || cp -a "$item" "$target_folder/bin/$base_item" ;;
                esac
            done
        fi
        rm -rf -- "$legacy_folder"
    fi

    if [[ -d "$legacy_log" ]]; then
        mkdir -p "$target_log"
        cp -an "$legacy_log/." "$target_log/" 2> /dev/null || true
        rm -rf -- "$legacy_log"
    fi
    return 0
}

config_after_update() {
    local settings path port cert access_scheme="http"
    if ! settings=$("${xui_folder}/xmb" setting -show true) ||
        ! path=$(printf '%s\n' "$settings" | awk '
            /^get .* failed, error info:/ { failed = 1 }
            /^hasDefaultCredential: (true|false)$/ { credentials++ }
            /^port: [0-9]+$/ { ports++ }
            /^webBasePath:/ { paths++; sub(/^webBasePath: ?/, ""); value = $0 }
            END {
                if (failed || credentials != 1 || ports != 1 || paths != 1 || (value != "" && value !~ /^\//)) exit 1
                print value
            }'); then
        echo "Unable to read panel settings; existing settings were left unchanged." >&2
        return 1
    fi
    port=$(printf '%s\n' "$settings" | awk '/^port: / {print $2}')
    if [[ -z "$path" || "$path" == "/" ]]; then
        path="/$(gen_random_string 18)/"
        "${xui_folder}/xmb" setting -webBasePath "$path" || return 1
    fi
    cert=$("${xui_folder}/xmb" setting -getCert true 2>/dev/null | awk -F': ' '/^cert:/ {print $2; exit}')
    [[ -z "$cert" ]] || access_scheme="https"
    echo "Existing certificate settings are preserved."
    echo "Panel access: ${access_scheme}://<your-server>:${port}${path}"
}

_xray_version_of() {
    local bin="$1"
    [[ -x "$bin" && ! -L "$bin" ]] || return 1
    "$bin" -version 2>/dev/null | awk 'NR == 1 && $1 == "Xray" && $2 ~ /^[0-9]+(\.[0-9]+)*$/ { print $2; exit }'
}

_version_gt() {
    awk -v a="$1" -v b="$2" 'BEGIN {
        na = split(a, va, ".")
        nb = split(b, vb, ".")
        n = (na > nb ? na : nb)
        for (i = 1; i <= n; i++) {
            ai = (i <= na ? va[i] + 0 : 0)
            bi = (i <= nb ? vb[i] + 0 : 0)
            if (ai > bi) exit 0
            if (ai < bi) exit 1
        }
        exit 1
    }'
}

_should_preserve_installed_xray() {
    local installed="$1" candidate_bin="$2" bin_dir="$3"
    local installed_sha manual_sha manual_ver bundled_sha installed_ver candidate_ver

    if [[ "$(resolve_xmb_env FORCE_BUNDLED_XRAY 0)" == "1" ]]; then
        return 1
    fi
    if [[ ! -x "$installed" || -L "$installed" ]]; then
        return 1
    fi

    if [[ "$(resolve_xmb_env KEEP_XRAY 0)" == "1" ]]; then
        installed_ver=$(_xray_version_of "$installed" || true)
        echo "Preserving installed Xray ${installed_ver:-binary} as requested by XMB_KEEP_XRAY=1."
        return 0
    fi

    installed_sha=$(sha256sum "$installed" | awk '{print $1}' | tr 'A-F' 'a-f')
    if [[ -r "$bin_dir/xray-manual.sha256" ]]; then
        manual_sha=$(awk 'NR == 1 {print $1}' "$bin_dir/xray-manual.sha256" | tr 'A-F' 'a-f')
        manual_ver=$(awk 'NR == 1 {print $2}' "$bin_dir/xray-manual.sha256")
        if [[ "$manual_sha" =~ ^[0-9a-f]{64}$ && "$manual_sha" == "$installed_sha" ]]; then
            echo "Preserving manually installed Xray ${manual_ver:-binary} (set XMB_FORCE_BUNDLED_XRAY=1 to replace with bundled Xray)."
            return 0
        fi
    fi

    if [[ -r "$bin_dir/xray-bundled.sha256" ]]; then
        bundled_sha=$(awk 'NR == 1 {print $1}' "$bin_dir/xray-bundled.sha256" | tr 'A-F' 'a-f')
        if [[ "$bundled_sha" =~ ^[0-9a-f]{64}$ && "$bundled_sha" != "$installed_sha" ]]; then
            echo "Preserving customized Xray binary (set XMB_FORCE_BUNDLED_XRAY=1 to replace with bundled Xray)."
            return 0
        fi
    fi

    installed_ver=$(_xray_version_of "$installed" || true)
    candidate_ver=$(_xray_version_of "$candidate_bin" || true)
    if [[ -n "$installed_ver" && -n "$candidate_ver" ]] && _version_gt "$installed_ver" "$candidate_ver"; then
        echo "Preserving newer installed Xray ${installed_ver} over bundled ${candidate_ver} (set XMB_FORCE_BUNDLED_XRAY=1 to replace)."
        return 0
    fi

    return 1
}

update_xmb() {
    local legacy_cutover=0 existing_bin_dir
    if [[ "$xui_folder" == "/usr/local/x-ui" ]]; then
        xui_folder="/usr/local/xmb"
        legacy_cutover=1
    elif [[ "$xui_folder" == "/usr/local/xmb" && ! -x "$xui_folder/xmb" && -x "/usr/local/x-ui/x-ui" ]]; then
        legacy_cutover=1
    fi
    load_xui_env
    if [[ "$legacy_cutover" -eq 0 ]]; then
        [[ "$xui_folder" == /* && "$xui_folder" != "/" && -x "$xui_folder/xmb" ]] ||
            _fail "A valid installed XMB_MAIN_FOLDER (or XUI_MAIN_FOLDER) is required."
    fi

    local tag_version archive url candidate unit_name
    tag_version="$(resolve_xmb_env UPDATE_TAG)"
    [[ "$tag_version" != "dev" ]] || tag_version="dev-latest"
    if [[ -z "$tag_version" || "$tag_version" == "latest" ]]; then
        tag_version=$(resolve_latest_stable_tag) || _fail "Cannot resolve the latest stable release."
        echo "Latest stable release: $tag_version"
    fi
    [[ "$tag_version" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || _fail "Invalid release tag."
    mkdir -p "${xui_folder%/*}"
    xui_stage_dir=$(mktemp -d "${xui_folder%/*}/.xmb-update.XXXXXX") ||
        _fail "Cannot create the update staging directory."
    archive="$xui_stage_dir/xmb-linux-amd64.tar.gz"
    url="$xui_github/releases/download/$tag_version/xmb-linux-amd64.tar.gz"
    download_release -fLsS -o "$archive" "$url" || _fail "Failed to download the panel."
    [[ -s "$archive" ]] || _fail "The downloaded archive is empty."
    verify_release_archive "$archive" "$url" || _fail "Panel archive verification failed."

    tar -tzf "$archive" > "$xui_stage_dir/archive-files" || _fail "The panel archive is invalid."
    if grep -Eq '(^/|(^|/)\.\.(/|$))' "$xui_stage_dir/archive-files"; then
        _fail "The panel archive contains an unsafe path."
    fi
    tar -xzf "$archive" -C "$xui_stage_dir" || _fail "Cannot extract the panel archive."
    candidate="$xui_stage_dir/xmb"
    for name in xmb xmb.sh bin/xray-linux-amd64; do
        [[ -s "$candidate/$name" && ! -L "$candidate/$name" ]] || _fail "The archive is missing $name."
    done
    unit_name=xmb.service.debian
    [[ -s "$candidate/$unit_name" ]] || _fail "The archive is missing $unit_name."
    chmod +x "$candidate/xmb" "$candidate/xmb.sh" "$candidate/bin/xray-linux-amd64"
    [[ ! -e "$candidate/bin/config.json" ]] || _fail "The archive must not contain a runtime config.json."

    existing_bin_dir="$xui_folder/bin"
    if [[ "$legacy_cutover" -eq 1 && -d "/usr/local/x-ui/bin" && ! -d "$existing_bin_dir" ]]; then
        existing_bin_dir="/usr/local/x-ui/bin"
    fi

    local candidate_xray_sha preserved_xray=0 kept_by_env=0 installed_xray_sha installed_xray_ver
    candidate_xray_sha=$(sha256sum "$candidate/bin/xray-linux-amd64" | awk '{print $1}' | tr 'A-F' 'a-f')
    if _should_preserve_installed_xray "$existing_bin_dir/xray-linux-amd64" "$candidate/bin/xray-linux-amd64" "$existing_bin_dir"; then
        rm -f -- "$candidate/bin/xray-linux-amd64"
        preserved_xray=1
        if [[ "$(resolve_xmb_env KEEP_XRAY 0)" == "1" ]]; then
            installed_xray_sha=$(sha256sum "$existing_bin_dir/xray-linux-amd64" | awk '{print $1}' | tr 'A-F' 'a-f')
            installed_xray_ver=$(_xray_version_of "$existing_bin_dir/xray-linux-amd64" || true)
            printf '%s  %s\n' "$installed_xray_sha" "${installed_xray_ver:+v$installed_xray_ver}" > "$candidate/bin/xray-manual.sha256"
            chmod 644 "$candidate/bin/xray-manual.sha256"
            kept_by_env=1
        fi
    else
        printf '%s  xray-linux-amd64\n' "$candidate_xray_sha" > "$candidate/bin/xray-bundled.sha256"
        chmod 644 "$candidate/bin/xray-bundled.sha256"
    fi
    chown -R root:root "$candidate" && chmod -R go-w "$candidate" || _fail "Cannot secure staged program files."

    if [[ "$legacy_cutover" -eq 1 ]]; then
        migrate_legacy_xui "$xui_folder"
    else
        echo "All update resources are verified; stopping xmb."
        systemctl stop xmb || _fail "Cannot stop xmb; the installation was not changed."
        if [[ "$xui_folder" == "/usr/local/xmb" ]]; then
            migrate_legacy_xui "$xui_folder"
        fi
    fi

    mkdir -p "$xui_folder/bin"
    cp -a "$candidate/." "$xui_folder/" || _fail "Cannot install the new program files."
    if [[ "$preserved_xray" -eq 0 ]]; then
        rm -f -- "$xui_folder/bin/xray-manual.sha256"
    elif [[ "$kept_by_env" -eq 1 ]]; then
        rm -f -- "$xui_folder/bin/xray-bundled.sha256"
    fi
    local cli_temp="/usr/bin/xmb.tmp.$$"
    if ! cp "$candidate/xmb.sh" "$cli_temp" || ! chmod 755 "$cli_temp" ||
        ! mv -f "$cli_temp" /usr/bin/xmb; then
        rm -f -- "$cli_temp"
        _fail "Cannot install the xmb management script."
    fi
    if [[ -f "$xui_folder/bin/config.json" ]]; then chmod 600 "$xui_folder/bin/config.json"; fi
    "$xui_folder/xmb" migrate || _fail "Database migration failed; xmb remains stopped."
    config_after_update || _fail "Cannot finish panel settings; xmb remains stopped."
    setup_fail2ban
    _install_xui_service_unit "$candidate/$unit_name" false || _fail "Cannot install the service unit."
    systemctl daemon-reload && systemctl enable xmb && systemctl start xmb ||
        _fail "Cannot start xmb."
    echo "xmb $tag_version update finished."
}

install_base
update_xmb
