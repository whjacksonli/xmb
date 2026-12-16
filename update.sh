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

xmb_folder="$(resolve_xmb_env MAIN_FOLDER /usr/local/xmb)"
xmb_service="$(resolve_xmb_env SERVICE /etc/systemd/system)"
xmb_repo="$(resolve_xmb_env REPO whjacksonli/xmb)"
xmb_github="https://github.com/${xmb_repo}"
xmb_raw="https://raw.githubusercontent.com/${xmb_repo}"
xmb_stage_dir=""

xmb_update_run_id="$(resolve_xmb_env UPDATE_RUN_ID 0)"
[[ "${xmb_update_run_id}" =~ ^[0-9]+$ ]] || xmb_update_run_id="0"
xmb_update_status_file="$(resolve_xmb_env UPDATE_STATUS_FILE /etc/xmb/update-status.json)"
xmb_update_phase="init"
xmb_update_reason=""
xmb_update_rollback_state=""
xmb_update_backup_dir=""
xmb_update_recovery_hint=""
xmb_update_target_version=""
xmb_update_lock_acquired=0
xmb_update_lock_mode=""
xmb_update_lock_path=""
xmb_panel_port=""
xmb_service_stopped=0
xmb_active_service="xmb"
xmb_program_changed=0
xmb_migration_started=0
xmb_migration_succeeded=0
xmb_schema_compatible=0

_sanitize_status_text() {
    local raw="$1"
    printf '%s' "$raw" \
        | tr '\r\n\t' '   ' \
        | sed -E \
            -e 's#(postgres(ql)?://[^/:[:space:]]+:)[^@[:space:]]+@#\1***@#g' \
            -e 's/(password[[:space:]]*=[[:space:]]*)([^[:space:]'\''"]+|'\''[^'\'']*'\''|"[^"]*")/\1***/gi' \
            -e 's/(PGPASSWORD=)[^[:space:]]+/\1***/g' \
        | awk '{ gsub(/[[:space:]]+/, " "); sub(/^ /, ""); sub(/ $/, ""); print substr($0, 1, 500) }'
}

_json_escape() {
    local raw="$1"
    printf '%s' "$raw" | awk '
        BEGIN { ORS = "" }
        {
            if (NR > 1) printf "\\n"
            s = $0
            gsub(/\\/, "\\\\", s)
            gsub(/"/, "\\\"", s)
            gsub(/\r/, "\\r", s)
            gsub(/\t/, "\\t", s)
            printf "%s", s
        }'
}

_canonical_path() {
    local raw="$1"
    [[ -n "$raw" ]] || return 1
    if [[ "$raw" != /* ]]; then
        raw="$(pwd -P)/${raw}"
    fi
    local cur="$raw" suffix="" base resolved
    while [[ "$cur" != "/" && ! -e "$cur" ]]; do
        base="$(basename "$cur")"
        if [[ "$base" == ".." || "$base" == "." ]]; then
            return 1
        fi
        suffix="/${base}${suffix}"
        cur="$(dirname "$cur")"
    done
    if [[ -d "$cur" ]]; then
        resolved="$(cd "$cur" 2> /dev/null && pwd -P)" || return 1
    else
        local parent_dir parent_resolved
        parent_dir="$(dirname "$cur")"
        base="$(basename "$cur")"
        parent_resolved="$(cd "$parent_dir" 2> /dev/null && pwd -P)" || return 1
        if [[ "$parent_resolved" == "/" ]]; then
            resolved="/${base}"
        else
            resolved="${parent_resolved}/${base}"
        fi
    fi
    if [[ "$resolved" == "/" ]]; then
        if [[ -n "$suffix" ]]; then
            printf '%s' "$suffix"
        else
            printf '/'
        fi
    else
        printf '%s%s' "$resolved" "$suffix"
    fi
}

_path_is_same_or_child() {
    local path="$1" parent="$2"
    [[ -n "$path" && -n "$parent" ]] || return 1
    if [[ "$parent" == "/" ]]; then
        return 0
    fi
    [[ "$path" == "$parent" || "$path" == "${parent}/"* ]]
}

_paths_overlap() {
    local a="$1" b="$2"
    _path_is_same_or_child "$a" "$b" || _path_is_same_or_child "$b" "$a"
}

_validate_path_boundaries() {
    local app_path="$1" backup_path="$2" db_kind="$3" db_dir="$4" stage_path="${5:-}"
    local c_app c_backup c_db c_stage
    if [[ -L "$app_path" ]]; then
        xmb_update_reason="安装目录不能为符号链接（${app_path}）"
        return 1
    fi
    c_app="$(_canonical_path "$app_path")" || {
        xmb_update_reason="无法规范化安装目录路径（${app_path}）"
        return 1
    }
    if [[ -z "$c_app" || "$c_app" == "/" ]]; then
        xmb_update_reason="安装目录路径无效（${app_path}）"
        return 1
    fi
    c_backup="$(_canonical_path "$backup_path")" || {
        xmb_update_reason="无法规范化备份目录路径（${backup_path}）"
        return 1
    }
    if [[ -z "$c_backup" || "$c_backup" == "/" ]]; then
        xmb_update_reason="备份目录路径无效（${backup_path}）"
        return 1
    fi
    if _paths_overlap "$c_app" "$c_backup"; then
        xmb_update_reason="备份目录与安装目录存在重叠或递归包含（backup=${c_backup}, app=${c_app}），已中止"
        return 1
    fi
    if [[ -n "$stage_path" ]]; then
        c_stage="$(_canonical_path "$stage_path")" || {
            xmb_update_reason="无法规范化暂存目录路径（${stage_path}）"
            return 1
        }
        if _paths_overlap "$c_backup" "$c_stage"; then
            xmb_update_reason="备份目录不得位于清理暂存目录之内或与其重叠（backup=${c_backup}, stage=${c_stage}），已中止"
            return 1
        fi
        if _paths_overlap "$c_app" "$c_stage"; then
            xmb_update_reason="暂存目录不得与安装目录重叠（app=${c_app}, stage=${c_stage}），已中止"
            return 1
        fi
    fi
    if [[ "$db_kind" == "sqlite" && -n "$db_dir" ]]; then
        c_db="$(_canonical_path "$db_dir")" || {
            xmb_update_reason="无法规范化数据库目录路径（${db_dir}）"
            return 1
        }
        if [[ -z "$c_db" || "$c_db" == "/" ]]; then
            xmb_update_reason="数据库目录路径无效（${db_dir}）"
            return 1
        fi
        if _paths_overlap "$c_app" "$c_db"; then
            xmb_update_reason="数据库目录与安装目录存在重叠或包含（db=${c_db}, app=${c_app}），禁止覆盖风险操作"
            return 1
        fi
        if _paths_overlap "$c_backup" "$c_db"; then
            xmb_update_reason="备份目录与数据库目录存在重叠或包含（backup=${c_backup}, db=${c_db}），已中止"
            return 1
        fi
        if [[ -n "${c_stage:-}" ]] && _paths_overlap "$c_stage" "$c_db"; then
            xmb_update_reason="暂存目录与数据库目录存在重叠（stage=${c_stage}, db=${c_db}），已中止"
            return 1
        fi
    fi
    return 0
}

_write_update_status() {
    local state="$1" exit_code="$2" finished_at="${3:-}"
    local status_dir tmp_file target_status="${xmb_update_status_file}" now_ts
    local safe_reason safe_hint j_phase j_reason j_rollback j_backup j_hint j_target
    if [[ "$target_status" == "/etc/x-ui/update-status.json" && -d "/etc/xmb" && ! -d "/etc/x-ui" ]]; then
        target_status="/etc/xmb/update-status.json"
    fi
    now_ts="$(date +%s)"
    if [[ -z "$finished_at" ]]; then
        if [[ "$state" == "pending" ]]; then
            finished_at="0"
        else
            finished_at="${now_ts}"
        fi
    fi
    safe_reason="$(_sanitize_status_text "${xmb_update_reason}")"
    safe_hint="$(_sanitize_status_text "${xmb_update_recovery_hint}")"
    j_phase="$(_json_escape "${xmb_update_phase}")"
    j_reason="$(_json_escape "${safe_reason}")"
    j_rollback="$(_json_escape "${xmb_update_rollback_state}")"
    j_backup="$(_json_escape "${xmb_update_backup_dir}")"
    j_hint="$(_json_escape "${safe_hint}")"
    j_target="$(_json_escape "${xmb_update_target_version}")"

    status_dir="$(dirname "${target_status}")"
    mkdir -p "${status_dir}" > /dev/null 2>&1
    tmp_file="${target_status}.tmp.$$"
    printf '{"runId":"%s","state":"%s","exitCode":%s,"finishedAt":%s,"phase":"%s","reason":"%s","rollbackState":"%s","backupPath":"%s","recoveryHint":"%s","targetVersion":"%s","updatedAt":%s}\n' \
        "${xmb_update_run_id}" "${state}" "${exit_code}" "${finished_at}" \
        "${j_phase}" "${j_reason}" "${j_rollback}" "${j_backup}" "${j_hint}" "${j_target}" "${now_ts}" \
        > "${tmp_file}" 2> /dev/null
    mv -f "${tmp_file}" "${target_status}" > /dev/null 2>&1
}

_set_update_phase() {
    xmb_update_phase="$1"
    if [[ $# -ge 2 ]]; then
        xmb_update_reason="$2"
    fi
    if [[ "${xmb_update_lock_acquired:-0}" -eq 1 ]] && declare -F _write_update_status > /dev/null 2>&1; then
        _write_update_status "pending" "0" "0"
    fi
}

_fail() {
    local msg="$*"
    local safe_msg
    if declare -F _sanitize_status_text > /dev/null 2>&1; then
        safe_msg="$(_sanitize_status_text "$msg")"
    else
        safe_msg="$msg"
    fi
    if [[ -z "${xmb_update_reason:-}" ]]; then
        xmb_update_reason="${safe_msg}"
    fi
    echo -e "${red}${safe_msg}${plain}" >&2
    exit 2
}

_default_lock_file() {
    local configured
    configured="$(resolve_xmb_env UPDATE_LOCK_FILE)"
    if [[ -n "$configured" ]]; then
        printf '%s' "$configured"
        return 0
    fi
    if [[ $EUID -eq 0 ]]; then
        printf '%s' "/var/lock/xmb-update.lock"
    else
        printf '%s' "${xmb_folder%/*}/.xmb-update.lock"
    fi
}

_file_mtime_epoch() {
    local path="$1" ts=""
    ts="$(stat -c %Y "$path" 2> /dev/null || true)"
    if [[ ! "$ts" =~ ^[0-9]+$ ]]; then
        ts="$(stat -f %m "$path" 2> /dev/null || true)"
    fi
    if [[ "$ts" =~ ^[0-9]+$ ]]; then
        printf '%s' "$ts"
        return 0
    fi
    return 1
}

_write_mkdir_lock_pid() {
    local lock_holder_dir="$1"
    local pid_tmp="${lock_holder_dir}/.pid.$$"
    printf '%s\n' "$$" > "$pid_tmp" 2> /dev/null && mv -f "$pid_tmp" "${lock_holder_dir}/pid" 2> /dev/null
}

acquire_update_lock() {
    local lock_file lock_dir lock_holder_dir existing_pid grace_secs now_ts dir_mtime stale_dir
    lock_file="$(_default_lock_file)"
    lock_dir="$(dirname "$lock_file")"
    mkdir -p "$lock_dir" 2> /dev/null || {
        xmb_update_phase="lock"
        xmb_update_rollback_state="not_needed"
        xmb_update_reason="无法创建升级互斥锁目录：${lock_dir}"
        _fail "${xmb_update_reason}"
    }

    if command -v flock > /dev/null 2>&1 && [[ "$(resolve_xmb_env UPDATE_LOCK_BACKEND auto)" != "mkdir" ]]; then
        exec 9>> "$lock_file" || {
            xmb_update_phase="lock"
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="无法打开升级互斥锁文件：${lock_file}"
            _fail "${xmb_update_reason}"
        }
        if ! flock -n 9; then
            exec 9>&- 2> /dev/null || true
            xmb_update_phase="lock"
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="检测到另一项主控升级正在运行，已中止本次并发升级"
            _fail "${xmb_update_reason}"
        fi
        printf '%s\n' "$$" > "$lock_file" 2> /dev/null || true
        xmb_update_lock_acquired=1
        xmb_update_lock_mode="flock"
        xmb_update_lock_path="$lock_file"
        return 0
    fi

    lock_holder_dir="${lock_file}.d"
    grace_secs="$(resolve_xmb_env UPDATE_LOCK_GRACE_SECS 15)"
    [[ "$grace_secs" =~ ^[0-9]+$ && "$grace_secs" -ge 1 ]] || grace_secs=15

    if ! mkdir "$lock_holder_dir" 2> /dev/null; then
        existing_pid=""
        if [[ -r "${lock_holder_dir}/pid" ]]; then
            existing_pid="$(cat "${lock_holder_dir}/pid" 2> /dev/null | tr -dc '0-9')"
        fi
        if [[ -n "$existing_pid" ]]; then
            if kill -0 "$existing_pid" 2> /dev/null; then
                xmb_update_phase="lock"
                xmb_update_rollback_state="not_needed"
                xmb_update_reason="检测到另一项主控升级正在运行（PID ${existing_pid}），已中止本次并发升级"
                _fail "${xmb_update_reason}"
            fi
        else
            now_ts="$(date +%s)"
            dir_mtime="$(_file_mtime_epoch "$lock_holder_dir" 2> /dev/null || printf '%s' "$now_ts")"
            if (( now_ts - dir_mtime < grace_secs )); then
                xmb_update_phase="lock"
                xmb_update_rollback_state="not_needed"
                xmb_update_reason="检测到另一项主控升级正在初始化锁，已中止本次并发升级"
                _fail "${xmb_update_reason}"
            fi
        fi

        stale_dir="${lock_holder_dir}.stale.$$"
        if mv "$lock_holder_dir" "$stale_dir" 2> /dev/null; then
            local recheck_pid=""
            if [[ -r "${stale_dir}/pid" ]]; then
                recheck_pid="$(cat "${stale_dir}/pid" 2> /dev/null | tr -dc '0-9')"
            fi
            if [[ -n "$recheck_pid" ]] && kill -0 "$recheck_pid" 2> /dev/null; then
                mv "$stale_dir" "$lock_holder_dir" 2> /dev/null || true
                xmb_update_phase="lock"
                xmb_update_rollback_state="not_needed"
                xmb_update_reason="检测到另一项主控升级正在运行（PID ${recheck_pid}），已中止本次并发升级"
                _fail "${xmb_update_reason}"
            fi
            rm -rf -- "$stale_dir" 2> /dev/null || true
        fi

        if ! mkdir "$lock_holder_dir" 2> /dev/null; then
            xmb_update_phase="lock"
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="检测到另一项主控升级正在运行，已中止本次并发升级"
            _fail "${xmb_update_reason}"
        fi
    fi

    if ! _write_mkdir_lock_pid "$lock_holder_dir"; then
        rm -rf -- "$lock_holder_dir" 2> /dev/null || true
        xmb_update_phase="lock"
        xmb_update_rollback_state="not_needed"
        xmb_update_reason="无法写入升级互斥锁 PID 文件"
        _fail "${xmb_update_reason}"
    fi
    xmb_update_lock_acquired=1
    xmb_update_lock_mode="mkdir"
    xmb_update_lock_path="$lock_holder_dir"
    return 0
}

release_update_lock() {
    if [[ "${xmb_update_lock_acquired:-0}" -ne 1 ]]; then
        return 0
    fi
    if [[ "${xmb_update_lock_mode}" == "flock" ]]; then
        exec 9>&- 2> /dev/null || true
    elif [[ "${xmb_update_lock_mode}" == "mkdir" && -n "${xmb_update_lock_path}" && -d "${xmb_update_lock_path}" ]]; then
        local owner_pid=""
        if [[ -r "${xmb_update_lock_path}/pid" ]]; then
            owner_pid="$(cat "${xmb_update_lock_path}/pid" 2> /dev/null | tr -dc '0-9')"
        fi
        if [[ -z "$owner_pid" || "$owner_pid" == "$$" ]]; then
            rm -rf -- "${xmb_update_lock_path}" 2> /dev/null || true
        fi
    fi
    xmb_update_lock_acquired=0
}

_should_skip_status_clobber_on_lock_conflict() {
    if [[ "${xmb_update_lock_acquired:-0}" -eq 1 ]]; then
        return 1
    fi
    if [[ "${xmb_update_phase}" == "lock" ]]; then
        return 0
    fi
    if [[ -r "${xmb_update_status_file}" ]] && grep -Eq '"state"[[:space:]]*:[[:space:]]*"pending"' "${xmb_update_status_file}" 2> /dev/null; then
        return 0
    fi
    return 1
}

_report_update_exit() {
    local code=$?
    if [[ "$xmb_stage_dir" == "${xmb_folder%/*}/.xmb-update."* && -d "$xmb_stage_dir" && ! -L "$xmb_stage_dir" ]]; then
        rm -rf -- "${xmb_stage_dir}"
    fi
    if [[ "${code}" -eq 0 ]]; then
        xmb_update_phase="done"
        xmb_update_reason=""
        if [[ -z "${xmb_update_rollback_state}" ]]; then
            xmb_update_rollback_state="not_needed"
        fi
        _write_update_status "success" "0"
    else
        if ! _should_skip_status_clobber_on_lock_conflict; then
            _write_update_status "failed" "${code}"
        fi
    fi
    release_update_lock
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
    effective=$(download_release -fsSLI -o /dev/null -w '%{url_effective}' "${xmb_github}/releases/latest") || return 1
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

xmb_env_file_path() {
    local configured
    configured="$(resolve_xmb_env ENV_FILE)"
    if [[ -n "$configured" ]]; then
        echo "$configured"
    else
        echo "/etc/default/xmb"
    fi
}

load_xmb_env() {
    local env_file legacy_env db_type db_dsn
    env_file="$(xmb_env_file_path)"
    legacy_env="${XMB_LEGACY_SRC_ENV:-/etc/default/x-ui}"
    if [[ -r "$env_file" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "$env_file"
        set +a
    elif [[ -r "$legacy_env" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "$legacy_env"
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

_reload_env_after_legacy_migration() {
    local legacy_etc="${XMB_LEGACY_SRC_ETC:-/etc/x-ui}"
    local target_etc="${XMB_LEGACY_TARGET_ETC:-/etc/xmb}"
    local legacy_log="${XMB_LEGACY_SRC_LOG:-/var/log/x-ui}"
    local target_log="${XMB_LEGACY_TARGET_LOG:-/var/log/xmb}"
    if [[ "${XUI_DB_FOLDER:-}" == "$legacy_etc" ]]; then
        export XUI_DB_FOLDER="$target_etc"
    fi
    if [[ "${XMB_DB_FOLDER:-}" == "$legacy_etc" ]]; then
        export XMB_DB_FOLDER="$target_etc"
    fi
    if [[ "${XUI_LOG_FOLDER:-}" == "$legacy_log" ]]; then
        export XUI_LOG_FOLDER="$target_log"
    fi
    if [[ "${XMB_LOG_FOLDER:-}" == "$legacy_log" ]]; then
        export XMB_LOG_FOLDER="$target_log"
    fi
    load_xmb_env
    if [[ "${XUI_DB_FOLDER:-}" == "$legacy_etc" ]]; then
        export XUI_DB_FOLDER="$target_etc"
    fi
    if [[ "${XMB_DB_FOLDER:-}" == "$legacy_etc" ]]; then
        export XMB_DB_FOLDER="$target_etc"
    fi
}

resolve_db_backend() {
    local db_type
    db_type="$(resolve_xmb_env DB_TYPE sqlite)"
    db_type="$(printf '%s' "$db_type" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
    case "$db_type" in
        postgres | postgresql | pg) printf '%s' "postgres" ;;
        *) printf '%s' "sqlite" ;;
    esac
}

resolve_db_folder() {
    local legacy_cutover="${1:-0}"
    local configured
    configured="$(resolve_xmb_env DB_FOLDER)"
    if [[ -n "$configured" ]]; then
        printf '%s' "$configured"
        return 0
    fi
    local target_etc="${XMB_LEGACY_TARGET_ETC:-/etc/xmb}"
    local legacy_etc="${XMB_LEGACY_SRC_ETC:-/etc/x-ui}"
    if [[ "$legacy_cutover" -eq 1 && ! -f "${target_etc}/xmb.db" && -f "${legacy_etc}/x-ui.db" ]]; then
        printf '%s' "$legacy_etc"
        return 0
    fi
    printf '%s' "$target_etc"
}

resolve_sqlite_db_file() {
    local legacy_cutover="${1:-0}"
    local db_folder
    db_folder="$(resolve_db_folder "$legacy_cutover")"
    if [[ -f "${db_folder}/xmb.db" ]]; then
        printf '%s' "${db_folder}/xmb.db"
        return 0
    fi
    if [[ -f "${db_folder}/x-ui.db" ]]; then
        printf '%s' "${db_folder}/x-ui.db"
        return 0
    fi
    local legacy_etc="${XMB_LEGACY_SRC_ETC:-/etc/x-ui}"
    if [[ "$legacy_cutover" -eq 1 && -f "${legacy_etc}/x-ui.db" ]]; then
        printf '%s' "${legacy_etc}/x-ui.db"
        return 0
    fi
    printf '%s' "${db_folder}/xmb.db"
}

resolve_backup_root() {
    local configured
    configured="$(resolve_xmb_env UPDATE_BACKUP_DIR)"
    if [[ -n "$configured" ]]; then
        printf '%s' "$configured"
        return 0
    fi
    if [[ $EUID -eq 0 ]]; then
        printf '%s' "/var/backups/xmb"
    else
        printf '%s' "${xmb_folder%/*}/.xmb-backups"
    fi
}

_available_kb_for_path() {
    local probe="$1"
    while [[ -n "$probe" && "$probe" != "/" && ! -e "$probe" ]]; do
        probe="$(dirname "$probe")"
    done
    [[ -e "$probe" ]] || probe="/"
    df -Pk "$probe" 2> /dev/null | awk 'NR == 2 { print $4 }'
}

_dir_size_kb() {
    local target="$1"
    if [[ ! -e "$target" ]]; then
        printf '0'
        return 0
    fi
    du -sk "$target" 2> /dev/null | awk 'NR == 1 { print $1 }'
}

check_partition_space() {
    local label="$1" target_path="$2" required_kb="$3" avail_kb
    avail_kb="$(_available_kb_for_path "$target_path")"
    if [[ ! "$avail_kb" =~ ^[0-9]+$ ]]; then
        xmb_update_phase="preflight"
        xmb_update_rollback_state="not_needed"
        xmb_update_reason="无法检测 ${label}（${target_path}）所在分区的可用磁盘空间"
        _fail "${xmb_update_reason}"
    fi
    if (( avail_kb < required_kb )); then
        local req_mb=$(( (required_kb + 1023) / 1024 ))
        local avail_mb=$(( avail_kb / 1024 ))
        xmb_update_phase="preflight"
        xmb_update_rollback_state="not_needed"
        xmb_update_reason="${label}所在分区可用空间不足（需要至少 ${req_mb} MB，当前仅余 ${avail_mb} MB）"
        _fail "${xmb_update_reason}"
    fi
    return 0
}

check_update_preflight() {
    local legacy_cutover="${1:-0}"
    local active_app_folder="${2:-$xmb_folder}"
    local db_kind dsn backup_root stage_parent min_stage_kb min_install_kb min_backup_kb
    local app_kb db_kb db_file wal_file db_dir
    _set_update_phase "preflight" ""

    stage_parent="${xmb_folder%/*}"
    backup_root="$(resolve_backup_root)"
    db_kind="$(resolve_db_backend)"
    db_file=""
    db_dir=""
    if [[ "$db_kind" == "sqlite" ]]; then
        db_file="$(resolve_sqlite_db_file "$legacy_cutover")"
        db_dir="$(dirname "$db_file")"
    fi

    if ! _validate_path_boundaries "$xmb_folder" "$backup_root" "$db_kind" "$db_dir" ""; then
        xmb_update_phase="preflight"
        xmb_update_rollback_state="not_needed"
        _fail "${xmb_update_reason}"
    fi
    if [[ "$active_app_folder" != "$xmb_folder" ]]; then
        if ! _validate_path_boundaries "$active_app_folder" "$backup_root" "$db_kind" "$db_dir" ""; then
            xmb_update_phase="preflight"
            xmb_update_rollback_state="not_needed"
            _fail "${xmb_update_reason}"
        fi
    fi

    min_stage_kb="$(resolve_xmb_env UPDATE_MIN_STAGE_KB 153600)"
    min_install_kb="$(resolve_xmb_env UPDATE_MIN_INSTALL_KB 102400)"
    min_backup_kb="$(resolve_xmb_env UPDATE_MIN_BACKUP_KB 65536)"
    [[ "$min_stage_kb" =~ ^[0-9]+$ ]] || min_stage_kb=153600
    [[ "$min_install_kb" =~ ^[0-9]+$ ]] || min_install_kb=102400
    [[ "$min_backup_kb" =~ ^[0-9]+$ ]] || min_backup_kb=65536

    app_kb="$(_dir_size_kb "$active_app_folder")"
    [[ "$app_kb" =~ ^[0-9]+$ ]] || app_kb=0
    db_kb=0
    if [[ "$db_kind" == "sqlite" && -f "$db_file" ]]; then
        wal_file="${db_file}-wal"
        local f_kb w_kb
        f_kb="$(_dir_size_kb "$db_file")"
        w_kb="$(_dir_size_kb "$wal_file")"
        [[ "$f_kb" =~ ^[0-9]+$ ]] || f_kb=0
        [[ "$w_kb" =~ ^[0-9]+$ ]] || w_kb=0
        db_kb=$(( f_kb + w_kb ))
    fi

    local needed_backup_kb=$(( app_kb + db_kb * 2 + 16384 ))
    if (( needed_backup_kb < min_backup_kb )); then
        needed_backup_kb="$min_backup_kb"
    fi

    check_partition_space "更新暂存目录" "$stage_parent" "$min_stage_kb"
    check_partition_space "安装目标目录" "$xmb_folder" "$min_install_kb"
    check_partition_space "升级备份目录" "$backup_root" "$needed_backup_kb"

    if [[ "$db_kind" == "postgres" ]]; then
        dsn="$(resolve_xmb_env DB_DSN)"
        if [[ -z "$dsn" ]]; then
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="检测到 PostgreSQL 数据库模式但未配置 XMB_DB_DSN / XUI_DB_DSN，无法安全备份，已中止升级"
            _fail "${xmb_update_reason}"
        fi
        if ! command -v pg_dump > /dev/null 2>&1; then
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="检测到 PostgreSQL 数据库但未找到 pg_dump，无法执行原生安全备份，已中止升级；请先安装 postgresql-client 或执行 xmb pgclient"
            _fail "${xmb_update_reason}"
        fi
    else
        if [[ ! -f "$db_file" || ! -s "$db_file" ]]; then
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="未找到有效的 SQLite 数据库文件（${db_file}），无法执行升级前安全备份，已中止升级"
            _fail "${xmb_update_reason}"
        fi
        if [[ ! -r "$db_file" ]]; then
            xmb_update_rollback_state="not_needed"
            xmb_update_reason="SQLite 数据库文件不可读（${db_file}），无法安全备份，已中止升级"
            _fail "${xmb_update_reason}"
        fi
    fi
    return 0
}

_split_pg_dsn() {
    local dsn="$1"
    if [[ "$dsn" =~ ^postgres(ql)?:// ]]; then
        local scheme="${BASH_REMATCH[0]}"
        local rest="${dsn#"$scheme"}"
        local authority="${rest%%/*}"
        local tail=""
        if [[ "$rest" == */* ]]; then
            tail="/${rest#*/}"
        fi
        if [[ "$authority" == *@* ]]; then
            local userinfo="${authority%@*}"
            local hostport="${authority#*@}"
            if [[ "$userinfo" == *:* ]]; then
                local pg_user="${userinfo%%:*}"
                local pg_pass="${userinfo#*:}"
                printf '%s\n%s\n' "${pg_pass}" "${scheme}${pg_user}@${hostport}${tail}"
                return 0
            fi
        fi
        printf '\n%s\n' "$dsn"
        return 0
    fi

    local pg_pass="" sanitized=""
    pg_pass="$(printf '%s' "$dsn" | awk '
        {
            s = $0
            if (match(s, /(^|[[:space:]])password[[:space:]]*=[[:space:]]*('\''[^'\'']*'\''|"[^"]*"|[^[:space:]]+)/)) {
                tok = substr(s, RSTART, RLENGTH)
                sub(/^.*password[[:space:]]*=[[:space:]]*/, "", tok)
                if ((substr(tok, 1, 1) == "'\''" && substr(tok, length(tok), 1) == "'\''") ||
                    (substr(tok, 1, 1) == "\"" && substr(tok, length(tok), 1) == "\"")) {
                    tok = substr(tok, 2, length(tok) - 2)
                }
                print tok
            }
        }')"
    sanitized="$(printf '%s' "$dsn" | sed -E 's/(^|[[:space:]])password[[:space:]]*=[[:space:]]*('\''[^'\'']*'\''|"[^"]*"|[^[:space:]]+)/\1/g' | awk '{ gsub(/[[:space:]]+/, " "); sub(/^ /, ""); sub(/ $/, ""); print }')"
    printf '%s\n%s\n' "$pg_pass" "$sanitized"
}

_run_pg_dump_safe() {
    local dsn="$1"
    shift
    local parsed pg_pass sanitized_dsn
    parsed="$(_split_pg_dsn "$dsn")"
    pg_pass="$(printf '%s\n' "$parsed" | sed -n '1p')"
    sanitized_dsn="$(printf '%s\n' "$parsed" | sed -n '2p')"
    if [[ -n "$pg_pass" ]]; then
        PGPASSWORD="$pg_pass" pg_dump "$@" --dbname="$sanitized_dsn"
    else
        pg_dump "$@" --dbname="$sanitized_dsn"
    fi
}

_capture_db_schema_fingerprint() {
    local db_kind db_file dsn digest=""
    db_kind="$(resolve_db_backend)"
    if [[ "$db_kind" == "sqlite" ]]; then
        db_file="$(resolve_sqlite_db_file 0)"
        [[ -f "$db_file" && -s "$db_file" && -r "$db_file" ]] || return 1
        if command -v sqlite3 > /dev/null 2>&1; then
            local schema_out
            if ! schema_out="$(sqlite3 "$db_file" "SELECT type, name, sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY type, name;" 2> /dev/null)"; then
                return 1
            fi
            [[ -n "${schema_out//[[:space:]]/}" ]] || return 1
            digest="$(printf '%s\n' "$schema_out" | sha256sum | awk '{ print $1 }')" || return 1
            [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || return 1
            printf '%s' "$digest"
            return 0
        fi
        local db_hash wal_hash=""
        db_hash="$(sha256sum "$db_file" 2> /dev/null | awk '{ print $1 }')" || return 1
        [[ "$db_hash" =~ ^[0-9a-f]{64}$ ]] || return 1
        if [[ -f "${db_file}-wal" ]]; then
            wal_hash="$(sha256sum "${db_file}-wal" 2> /dev/null | awk '{ print $1 }')" || return 1
            [[ "$wal_hash" =~ ^[0-9a-f]{64}$ ]] || return 1
            digest="$(printf '%s:%s\n' "$db_hash" "$wal_hash" | sha256sum | awk '{ print $1 }')" || return 1
        else
            digest="$db_hash"
        fi
        [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || return 1
        printf '%s' "$digest"
        return 0
    fi

    dsn="$(resolve_xmb_env DB_DSN)"
    [[ -n "$dsn" ]] || return 1
    command -v pg_dump > /dev/null 2>&1 || return 1
    local schema_raw schema_norm
    if ! schema_raw="$(_run_pg_dump_safe "$dsn" --schema-only --no-owner --no-privileges 2> /dev/null)"; then
        return 1
    fi
    schema_norm="$(printf '%s\n' "$schema_raw" | grep -Ev '^[[:space:]]*(--|$)' || true)"
    [[ -n "${schema_norm//[[:space:]]/}" ]] || return 1
    digest="$(printf '%s\n' "$schema_norm" | sha256sum | awk '{ print $1 }')" || return 1
    [[ "$digest" =~ ^[0-9a-f]{64}$ ]] || return 1
    printf '%s' "$digest"
    return 0
}

_write_restore_guide() {
    local backup_dir="$1" db_kind="$2" db_backup_mode="$3" cli_path="$4" source_app="$5" source_unit_name="$6" source_db_base="$7"
    local guide="${backup_dir}/RESTORE.txt"
    {
        echo "XMB 主控升级备份与恢复指南"
        echo "备份时间: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
        echo "备份目录: ${backup_dir}"
        echo "备份源程序目录: ${source_app}"
        echo "目标安装目录: ${xmb_folder}"
        echo "服务目录: ${xmb_service}"
        echo "原服务单元: ${source_unit_name}"
        echo "管理脚本: ${cli_path}"
        echo "数据库类型: ${db_kind} (${db_backup_mode})"
        echo ""
        echo "恢复步骤（请先确认服务已停止: systemctl stop xmb）:"
        echo "1. 恢复程序目录（建议使用同分区暂存替换）:"
        echo "   cp -a ${backup_dir}/app ${source_app}.restore && mv ${source_app} ${source_app}.failed && mv ${source_app}.restore ${source_app}"
        echo "2. 恢复 CLI 管理脚本:"
        echo "   [ -f ${backup_dir}/cli/xmb ] && cp -a ${backup_dir}/cli/xmb ${cli_path} && chmod 755 ${cli_path}"
        echo "3. 恢复 systemd 服务文件:"
        echo "   [ -f ${backup_dir}/unit/${source_unit_name} ] && cp -a ${backup_dir}/unit/${source_unit_name} ${xmb_service}/${source_unit_name} && systemctl daemon-reload"
        echo "4. 恢复环境配置文件（如有变更）:"
        echo "   [ -f ${backup_dir}/config/default-xmb ] && cp -a ${backup_dir}/config/default-xmb $(xmb_env_file_path) && chmod 600 $(xmb_env_file_path)"
        if [[ "$db_kind" == "postgres" ]]; then
            echo "5. 恢复 PostgreSQL 数据库（请勿在命令行暴露密码，可使用 PGPASSWORD 环境变量）:"
            echo "   pg_restore --clean --if-exists --no-owner --no-privileges -d <你的数据库名> ${backup_dir}/db/xmb.pg.dump"
        else
            local db_folder
            db_folder="$(resolve_db_folder 0)"
            echo "5. 恢复 SQLite 数据库:"
            echo "   rm -f ${db_folder}/${source_db_base}-wal ${db_folder}/${source_db_base}-shm"
            echo "   cp -a ${backup_dir}/db/${source_db_base} ${db_folder}/${source_db_base} && chmod 600 ${db_folder}/${source_db_base}"
            echo "   [ -f ${backup_dir}/db/${source_db_base}-wal ] && cp -a ${backup_dir}/db/${source_db_base}-wal ${db_folder}/${source_db_base}-wal && chmod 600 ${db_folder}/${source_db_base}-wal"
            echo "   [ -f ${backup_dir}/db/${source_db_base}-shm ] && cp -a ${backup_dir}/db/${source_db_base}-shm ${db_folder}/${source_db_base}-shm && chmod 600 ${db_folder}/${source_db_base}-shm"
        fi
        echo "6. 重新启动服务:"
        echo "   systemctl start xmb && systemctl status xmb"
    } > "$guide"
    chmod 600 "$guide" 2> /dev/null || true
}

_prune_old_backups() {
    local backup_root="$1" keep_dir="$2" max_keep="${3:-5}"
    local count=0 entry
    while IFS= read -r entry; do
        [[ -n "$entry" && "$entry" != "$keep_dir" ]] || continue
        count=$((count + 1))
        if (( count >= max_keep )); then
            rm -rf -- "$entry" 2> /dev/null || true
        fi
    done < <(ls -1dt "${backup_root}"/upgrade-* 2> /dev/null || true)
}

backup_current_installation() {
    local cli_path="$1"
    local legacy_cutover="${2:-0}"
    local source_app="${3:-$xmb_folder}"
    local backup_root backup_dir db_kind db_folder db_file db_base env_file legacy_env dsn db_backup_mode="none"
    local source_cli="$cli_path" source_unit_name="xmb.service"
    local prev_umask
    _set_update_phase "backup" ""

    if [[ "$legacy_cutover" -eq 1 ]]; then
        local legacy_cli="${XMB_LEGACY_SRC_CLI:-/usr/bin/x-ui}"
        if [[ -e "$legacy_cli" && ! -e "$cli_path" ]]; then
            source_cli="$legacy_cli"
        fi
        if [[ -f "${xmb_service}/x-ui.service" && ! -f "${xmb_service}/xmb.service" ]]; then
            source_unit_name="x-ui.service"
        fi
    fi

    backup_root="$(resolve_backup_root)"
    db_kind="$(resolve_db_backend)"
    db_file=""
    db_folder=""
    db_base="xmb.db"
    if [[ "$db_kind" == "sqlite" ]]; then
        db_file="$(resolve_sqlite_db_file "$legacy_cutover")"
        db_folder="$(dirname "$db_file")"
        db_base="$(basename "$db_file")"
    fi

    if ! _validate_path_boundaries "$xmb_folder" "$backup_root" "$db_kind" "$db_folder" "$xmb_stage_dir"; then
        echo "${xmb_update_reason}" >&2
        return 1
    fi
    if [[ "$source_app" != "$xmb_folder" ]]; then
        if ! _validate_path_boundaries "$source_app" "$backup_root" "$db_kind" "$db_folder" "$xmb_stage_dir"; then
            echo "${xmb_update_reason}" >&2
            return 1
        fi
    fi

    prev_umask="$(umask)"
    umask 077
    mkdir -p "$backup_root" 2> /dev/null || {
        umask "$prev_umask"
        xmb_update_reason="无法创建备份根目录：${backup_root}"
        echo "${xmb_update_reason}" >&2
        return 1
    }
    chmod 700 "$backup_root" 2> /dev/null || true

    backup_dir="${backup_root}/upgrade-$(date +%Y%m%d-%H%M%S)-${xmb_update_run_id}-$$"
    if ! _validate_path_boundaries "$xmb_folder" "$backup_dir" "$db_kind" "$db_folder" "$xmb_stage_dir"; then
        umask "$prev_umask"
        echo "${xmb_update_reason}" >&2
        return 1
    fi
    if [[ "$source_app" != "$xmb_folder" ]]; then
        if ! _validate_path_boundaries "$source_app" "$backup_dir" "$db_kind" "$db_folder" "$xmb_stage_dir"; then
            umask "$prev_umask"
            echo "${xmb_update_reason}" >&2
            return 1
        fi
    fi

    if ! mkdir -p "$backup_dir/app" "$backup_dir/cli" "$backup_dir/unit" "$backup_dir/config" "$backup_dir/db"; then
        umask "$prev_umask"
        xmb_update_reason="无法创建升级备份目录：${backup_dir}"
        echo "${xmb_update_reason}" >&2
        return 1
    fi
    chmod 700 "$backup_dir" "$backup_dir/app" "$backup_dir/cli" "$backup_dir/unit" "$backup_dir/config" "$backup_dir/db" 2> /dev/null || true

    if [[ -d "$source_app" ]]; then
        if ! cp -a "$source_app/." "$backup_dir/app/"; then
            umask "$prev_umask"
            xmb_update_reason="备份原程序目录失败"
            echo "${xmb_update_reason}" >&2
            return 1
        fi
        [[ ! -f "$backup_dir/app/bin/config.json" ]] || chmod 600 "$backup_dir/app/bin/config.json" 2> /dev/null || true
    fi
    if [[ -e "$source_cli" ]]; then
        cp -a "$source_cli" "$backup_dir/cli/xmb" || {
            umask "$prev_umask"
            xmb_update_reason="备份 CLI 管理脚本失败"
            echo "${xmb_update_reason}" >&2
            return 1
        }
    fi
    if [[ -f "${xmb_service}/${source_unit_name}" ]]; then
        cp -a "${xmb_service}/${source_unit_name}" "$backup_dir/unit/${source_unit_name}" || {
            umask "$prev_umask"
            xmb_update_reason="备份 systemd 服务文件失败"
            echo "${xmb_update_reason}" >&2
            return 1
        }
        if [[ "$source_unit_name" != "xmb.service" ]]; then
            cp -a "${xmb_service}/${source_unit_name}" "$backup_dir/unit/xmb.service" 2> /dev/null || true
        fi
    fi
    env_file="$(xmb_env_file_path)"
    legacy_env="${XMB_LEGACY_SRC_ENV:-/etc/default/x-ui}"
    if [[ -f "$env_file" ]]; then
        cp -a "$env_file" "$backup_dir/config/default-xmb" || {
            umask "$prev_umask"
            xmb_update_reason="备份环境配置文件失败"
            echo "${xmb_update_reason}" >&2
            return 1
        }
        chmod 600 "$backup_dir/config/default-xmb" 2> /dev/null || true
    elif [[ -f "$legacy_env" ]]; then
        cp -a "$legacy_env" "$backup_dir/config/default-xmb" || {
            umask "$prev_umask"
            xmb_update_reason="备份旧版环境配置文件失败"
            echo "${xmb_update_reason}" >&2
            return 1
        }
        chmod 600 "$backup_dir/config/default-xmb" 2> /dev/null || true
    fi

    if [[ -n "$db_folder" && -f "${db_folder}/install-result.env" ]]; then
        cp -a "${db_folder}/install-result.env" "$backup_dir/config/install-result.env" 2> /dev/null || true
        chmod 600 "$backup_dir/config/install-result.env" 2> /dev/null || true
    fi

    if [[ "$db_kind" == "postgres" ]]; then
        dsn="$(resolve_xmb_env DB_DSN)"
        local dump_file="${backup_dir}/db/xmb.pg.dump"
        local dump_err_file="${xmb_stage_dir:-$backup_dir}/.pg_dump.err"
        if ! _run_pg_dump_safe "$dsn" --format=custom --no-owner --no-privileges --file="$dump_file" 2> "$dump_err_file"; then
            local raw_err
            raw_err="$(cat "$dump_err_file" 2> /dev/null || true)"
            rm -f -- "$dump_file" "$dump_err_file"
            umask "$prev_umask"
            xmb_update_reason="PostgreSQL 原生备份失败（$(_sanitize_status_text "${raw_err:-pg_dump exited non-zero}")），已中止升级"
            echo "${xmb_update_reason}" >&2
            return 1
        fi
        rm -f -- "$dump_err_file"
        if [[ ! -s "$dump_file" ]]; then
            rm -f -- "$dump_file"
            umask "$prev_umask"
            xmb_update_reason="PostgreSQL 备份文件为空，已中止升级"
            echo "${xmb_update_reason}" >&2
            return 1
        fi
        if command -v pg_restore > /dev/null 2>&1; then
            if ! pg_restore -l "$dump_file" > /dev/null 2>&1; then
                rm -f -- "$dump_file"
                umask "$prev_umask"
                xmb_update_reason="PostgreSQL 备份文件校验失败（pg_restore 无法读取），已中止升级"
                echo "${xmb_update_reason}" >&2
                return 1
            fi
        fi
        chmod 600 "$dump_file" 2> /dev/null || true
        db_backup_mode="pg_dump-custom"
    else
        if [[ ! -f "$db_file" || ! -s "$db_file" || ! -r "$db_file" ]]; then
            umask "$prev_umask"
            xmb_update_reason="未找到有效的 SQLite 数据库文件（${db_file}），无法完成一致备份，已中止升级"
            echo "${xmb_update_reason}" >&2
            return 1
        fi
        local dst_db="${backup_dir}/db/${db_base}"
        if command -v sqlite3 > /dev/null 2>&1; then
            if ! sqlite3 "$db_file" ".backup '${dst_db}'" > /dev/null 2>&1 || [[ ! -s "$dst_db" ]]; then
                rm -f -- "$dst_db"
                umask "$prev_umask"
                xmb_update_reason="SQLite 一致性备份失败（sqlite3 .backup 异常），已中止升级"
                echo "${xmb_update_reason}" >&2
                return 1
            fi
            chmod 600 "$dst_db" 2> /dev/null || true
            db_backup_mode="sqlite3-backup"
        else
            if ! cp -a "$db_file" "$dst_db" || [[ ! -s "$dst_db" ]]; then
                umask "$prev_umask"
                xmb_update_reason="SQLite 数据库拷贝备份失败，已中止升级"
                echo "${xmb_update_reason}" >&2
                return 1
            fi
            chmod 600 "$dst_db" 2> /dev/null || true
            if [[ -f "${db_file}-wal" ]]; then
                cp -a "${db_file}-wal" "${dst_db}-wal" || {
                    umask "$prev_umask"
                    xmb_update_reason="SQLite WAL 文件备份失败，已中止升级"
                    echo "${xmb_update_reason}" >&2
                    return 1
                }
                chmod 600 "${dst_db}-wal" 2> /dev/null || true
            fi
            if [[ -f "${db_file}-shm" ]]; then
                cp -a "${db_file}-shm" "${dst_db}-shm" || {
                    umask "$prev_umask"
                    xmb_update_reason="SQLite SHM 文件备份失败，已中止升级"
                    echo "${xmb_update_reason}" >&2
                    return 1
                }
                chmod 600 "${dst_db}-shm" 2> /dev/null || true
            fi
            db_backup_mode="stopped-file-copy-with-wal"
        fi
    fi

    _write_restore_guide "$backup_dir" "$db_kind" "$db_backup_mode" "$cli_path" "$source_app" "$source_unit_name" "$db_base"
    umask "$prev_umask"
    xmb_update_backup_dir="$backup_dir"
    _prune_old_backups "$backup_root" "$backup_dir" 5
    echo "Backup saved to ${backup_dir} (db=${db_kind}:${db_backup_mode})."
    return 0
}

_probe_panel_port() {
    local port="$1"
    [[ "$port" =~ ^[0-9]+$ ]] || return 0
    local probe_cmd
    probe_cmd="$(resolve_xmb_env HEALTHCHECK_PROBE_CMD)"
    if [[ -n "$probe_cmd" ]]; then
        XMB_HEALTHCHECK_PORT="$port" bash -c "$probe_cmd" > /dev/null 2>&1
        return $?
    fi
    if [[ "$(resolve_xmb_env HEALTHCHECK_SKIP_PORT 0)" == "1" ]]; then
        return 0
    fi
    if command -v ss > /dev/null 2>&1; then
        ss -ltn 2> /dev/null | awk -v p=":${port}$" '$4 ~ p { found = 1 } END { exit(found ? 0 : 1) }' && return 0
    fi
    (exec 3<>"/dev/tcp/127.0.0.1/${port}") > /dev/null 2>&1 && return 0
    return 1
}

verify_panel_health() {
    local is_rollback="${1:-0}"
    local timeout interval stable_needed deadline now_ts stable_count=0 last_pid=""
    local show_out active_state sub_state main_pid
    if [[ "$is_rollback" != "1" ]] && declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "healthcheck" ""
    fi

    timeout="$(resolve_xmb_env HEALTHCHECK_TIMEOUT 20)"
    interval="$(resolve_xmb_env HEALTHCHECK_INTERVAL 1)"
    stable_needed="$(resolve_xmb_env HEALTHCHECK_STABLE_CHECKS 2)"
    [[ "$timeout" =~ ^[0-9]+$ && "$timeout" -ge 1 ]] || timeout=20
    [[ "$interval" =~ ^[0-9]+$ && "$interval" -ge 1 ]] || interval=1
    [[ "$stable_needed" =~ ^[0-9]+$ && "$stable_needed" -ge 1 ]] || stable_needed=2

    now_ts="$(date +%s)"
    deadline=$(( now_ts + timeout ))

    while true; do
        if systemctl is-active --quiet xmb; then
            show_out="$(systemctl show -p ActiveState -p SubState -p MainPID xmb 2> /dev/null || true)"
            active_state="$(printf '%s\n' "$show_out" | awk -F= '/^ActiveState=/{print $2; exit}')"
            sub_state="$(printf '%s\n' "$show_out" | awk -F= '/^SubState=/{print $2; exit}')"
            main_pid="$(printf '%s\n' "$show_out" | awk -F= '/^MainPID=/{print $2; exit}')"

            if [[ -z "$active_state" && -z "$main_pid" ]]; then
                return 0
            fi

            if [[ "$active_state" == "active" && ( -z "$sub_state" || "$sub_state" == "running" ) && "$main_pid" =~ ^[0-9]+$ && "$main_pid" -gt 0 ]]; then
                if _probe_panel_port "$xmb_panel_port"; then
                    if [[ "$last_pid" == "$main_pid" ]]; then
                        stable_count=$((stable_count + 1))
                    else
                        last_pid="$main_pid"
                        stable_count=1
                    fi
                    if (( stable_count >= stable_needed )); then
                        return 0
                    fi
                else
                    stable_count=0
                    last_pid=""
                fi
            else
                stable_count=0
                last_pid=""
            fi
        else
            stable_count=0
            last_pid=""
        fi

        now_ts="$(date +%s)"
        if (( now_ts >= deadline )); then
            return 1
        fi
        sleep "$interval"
    done
}

restore_previous_program() {
    local cli_path="$1"
    local backup_dir="${xmb_update_backup_dir}"
    if [[ -z "$backup_dir" || ! -d "${backup_dir}/app" ]]; then
        return 1
    fi

    local saved_phase="${xmb_update_phase}" saved_reason="${xmb_update_reason}"
    local db_kind db_dir="" c_app c_parent restore_tmp failed_hold
    db_kind="$(resolve_db_backend)"
    if [[ "$db_kind" == "sqlite" ]]; then
        db_dir="$(dirname "$(resolve_sqlite_db_file 0)")"
    fi
    if ! _validate_path_boundaries "$xmb_folder" "$backup_dir" "$db_kind" "$db_dir" "$xmb_stage_dir"; then
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    fi

    c_app="$(_canonical_path "$xmb_folder")" || {
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    }
    c_parent="$(dirname "$c_app")"

    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "rollback" "正在从安全备份恢复旧版程序（不覆盖数据库）"
    fi

    if ! systemctl stop xmb > /dev/null 2>&1; then
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    fi

    restore_tmp="$(mktemp -d "${c_parent}/.xmb-restore.XXXXXX")" || {
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    }
    if ! cp -a "${backup_dir}/app/." "${restore_tmp}/"; then
        rm -rf -- "$restore_tmp"
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    fi

    failed_hold="${c_parent}/.xmb-failed.$$"
    rm -rf -- "$failed_hold"
    if [[ -e "$c_app" ]]; then
        if ! mv "$c_app" "$failed_hold"; then
            rm -rf -- "$restore_tmp"
            xmb_update_phase="${saved_phase}"
            xmb_update_reason="${saved_reason}"
            return 1
        fi
    fi

    if ! mv "$restore_tmp" "$c_app"; then
        if [[ -e "$failed_hold" && ! -e "$c_app" ]]; then
            mv "$failed_hold" "$c_app" 2> /dev/null || true
        fi
        rm -rf -- "$restore_tmp"
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    fi
    rm -rf -- "$failed_hold"

    if [[ -f "${backup_dir}/cli/xmb" ]]; then
        mkdir -p "$(dirname "$cli_path")" 2> /dev/null || true
        local cli_tmp="${cli_path}.restore.$$"
        if cp -a "${backup_dir}/cli/xmb" "$cli_tmp" && chmod 755 "$cli_tmp" && mv -f "$cli_tmp" "$cli_path"; then
            :
        else
            rm -f -- "$cli_tmp"
            xmb_update_phase="${saved_phase}"
            xmb_update_reason="${saved_reason}"
            return 1
        fi
    fi
    if [[ -f "${backup_dir}/unit/xmb.service" ]]; then
        local unit_tmp="${xmb_service}/xmb.service.restore.$$"
        if cp -a "${backup_dir}/unit/xmb.service" "$unit_tmp" && mv -f "$unit_tmp" "${xmb_service}/xmb.service"; then
            :
        else
            rm -f -- "$unit_tmp"
            xmb_update_phase="${saved_phase}"
            xmb_update_reason="${saved_reason}"
            return 1
        fi
    fi
    if [[ -f "${backup_dir}/config/default-xmb" ]]; then
        local env_dst env_tmp
        env_dst="$(xmb_env_file_path)"
        env_tmp="${env_dst}.restore.$$"
        if cp -a "${backup_dir}/config/default-xmb" "$env_tmp" && chmod 600 "$env_tmp" && mv -f "$env_tmp" "$env_dst"; then
            :
        else
            rm -f -- "$env_tmp"
        fi
    fi

    if ! systemctl daemon-reload > /dev/null 2>&1 || ! systemctl start xmb || ! verify_panel_health 1; then
        xmb_update_phase="${saved_phase}"
        xmb_update_reason="${saved_reason}"
        return 1
    fi
    xmb_update_phase="${saved_phase}"
    xmb_update_reason="${saved_reason}"
    return 0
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
    local cli_path="${XMB_CLI_PATH:-/usr/bin/xmb}"
    if [[ ! -x "$cli_path" ]] || ! grep -Fq 'setup_fail2ban_for_lifecycle()' "$cli_path"; then
        echo -e "${yellow}This release does not support the persistent IP Limit setup policy. Skipping automatic setup.${plain}"
        return 0
    fi
    local rc=0
    if [[ ${XMB_ENABLE_FAIL2BAN+x} ]]; then
        XUI_ENABLE_FAIL2BAN="${XMB_ENABLE_FAIL2BAN}" "$cli_path" setup-fail2ban update || rc=$?
    else
        "$cli_path" setup-fail2ban update || rc=$?
    fi
    if [[ $rc -ne 0 ]]; then
        echo -e "${yellow}Fail2ban setup did not finish. Use the IP Limit menu to check its configuration.${plain}"
    fi
    return 0
}

_install_xmb_service_unit() {
    local source="$1"
    local source_is_url="$2"
    local dest="${xmb_service}/xmb.service"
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
    local legacy_unit="${xmb_service}/x-ui.service"
    local item base_item tmp_file

    if [[ ! -d "$legacy_etc" && ! -d "$legacy_folder" && ! -f "$legacy_unit" && ! -e "$legacy_cli" && ! -f "$legacy_env" && ! -d "$legacy_log" ]]; then
        return 0
    fi

    if [[ -d "$legacy_etc" && -f "$legacy_etc/x-ui.db" ]]; then
        if [[ -f "$target_etc/xmb.db" || -f "$target_etc/xmb.db-wal" || -f "$target_etc/xmb.db-shm" ]]; then
            echo "Detected conflicting legacy and target databases (${legacy_etc}/x-ui.db and ${target_etc}/xmb.db); refusing to overwrite or delete either copy." >&2
            return 1
        fi
    fi

    echo "Detected legacy x-ui installation; migrating data and cleaning old x-ui service..."
    if ! systemctl stop x-ui > /dev/null 2>&1; then
        echo "Cannot stop legacy x-ui service; refusing to modify or delete legacy files." >&2
        return 1
    fi

    if [[ -d "$legacy_etc" ]]; then
        if ! (install -d -m 700 "$target_etc" 2> /dev/null || mkdir -p "$target_etc"); then
            echo "Cannot create target config directory: ${target_etc}" >&2
            return 1
        fi
        if [[ -f "$legacy_etc/x-ui.db" ]]; then
            tmp_file="${target_etc}/xmb.db.migrate.$$"
            if ! cp -a "$legacy_etc/x-ui.db" "$tmp_file" || [[ ! -s "$tmp_file" ]] || ! cmp -s "$legacy_etc/x-ui.db" "$tmp_file"; then
                rm -f -- "$tmp_file"
                echo "Failed to copy and verify legacy database; legacy directory left intact." >&2
                return 1
            fi
            chmod 600 "$tmp_file" 2> /dev/null || true
            if ! mv -f "$tmp_file" "${target_etc}/xmb.db"; then
                rm -f -- "$tmp_file"
                echo "Failed to place migrated database; legacy directory left intact." >&2
                return 1
            fi
            for suffix in -wal -shm; do
                if [[ -f "${legacy_etc}/x-ui.db${suffix}" ]]; then
                    tmp_file="${target_etc}/xmb.db${suffix}.migrate.$$"
                    if ! cp -a "${legacy_etc}/x-ui.db${suffix}" "$tmp_file" || ! cmp -s "${legacy_etc}/x-ui.db${suffix}" "$tmp_file"; then
                        rm -f -- "$tmp_file"
                        echo "Failed to copy and verify legacy database ${suffix} file; legacy directory left intact." >&2
                        return 1
                    fi
                    chmod 600 "$tmp_file" 2> /dev/null || true
                    if ! mv -f "$tmp_file" "${target_etc}/xmb.db${suffix}"; then
                        rm -f -- "$tmp_file"
                        echo "Failed to place migrated database ${suffix} file; legacy directory left intact." >&2
                        return 1
                    fi
                fi
            done
        fi
        for item in "$legacy_etc"/*; do
            [[ -e "$item" ]] || continue
            base_item="$(basename "$item")"
            case "$base_item" in
                x-ui.db | x-ui.db-wal | x-ui.db-shm) ;;
                *)
                    if [[ ! -e "${target_etc}/${base_item}" ]]; then
                        if ! cp -a "$item" "${target_etc}/${base_item}"; then
                            echo "Failed to copy legacy config item ${base_item}; legacy directory left intact." >&2
                            return 1
                        fi
                    fi
                    ;;
            esac
        done
    fi

    local env_migrated=0
    if [[ -f "$legacy_env" ]]; then
        if [[ ! -f "$target_env" ]]; then
            mkdir -p "$(dirname "$target_env")" || return 1
            tmp_file="${target_env}.migrate.$$"
            if ! sed -e "s#${legacy_etc}#${target_etc}#g" \
                -e "s#${legacy_log}#${target_log}#g" \
                -e "s#${legacy_folder}#${target_folder}#g" \
                -e 's#/etc/x-ui#/etc/xmb#g' \
                -e 's#/var/log/x-ui#/var/log/xmb#g' \
                -e 's#/usr/local/x-ui#/usr/local/xmb#g' \
                "$legacy_env" > "$tmp_file" || [[ ! -s "$tmp_file" ]]; then
                rm -f -- "$tmp_file"
                echo "Failed to migrate legacy environment file; legacy files left intact." >&2
                return 1
            fi
            chmod 600 "$tmp_file" 2> /dev/null || true
            if ! mv -f "$tmp_file" "$target_env"; then
                rm -f -- "$tmp_file"
                echo "Failed to place migrated environment file; legacy files left intact." >&2
                return 1
            fi
            env_migrated=1
        fi
    fi

    if [[ -d "$legacy_folder" ]]; then
        mkdir -p "$target_folder/bin" || return 1
        if [[ -d "$legacy_folder/bin" ]]; then
            for item in "$legacy_folder/bin"/*; do
                [[ -e "$item" ]] || continue
                base_item="$(basename "$item")"
                case "$base_item" in
                    config.json) ;;
                    *)
                        if [[ ! -e "$target_folder/bin/$base_item" ]]; then
                            if ! cp -a "$item" "$target_folder/bin/$base_item"; then
                                echo "Failed to copy legacy bin asset ${base_item}; legacy directory left intact." >&2
                                return 1
                            fi
                        fi
                        ;;
                esac
            done
        fi
    fi

    if [[ -d "$legacy_log" ]]; then
        mkdir -p "$target_log" || return 1
        for item in "$legacy_log"/*; do
            [[ -e "$item" ]] || continue
            base_item="$(basename "$item")"
            if [[ ! -e "${target_log}/${base_item}" ]]; then
                if ! cp -a "$item" "${target_log}/${base_item}"; then
                    echo "Failed to copy legacy log ${base_item}; legacy directory left intact." >&2
                    return 1
                fi
            fi
        done
    fi

    systemctl disable x-ui > /dev/null 2>&1 || true
    rm -f -- "$legacy_unit" "$legacy_cli"
    if [[ -d "$legacy_etc" ]]; then
        rm -rf -- "$legacy_etc"
    fi
    if [[ "$env_migrated" -eq 1 && -f "$legacy_env" ]]; then
        rm -f -- "$legacy_env"
    fi
    if [[ -d "$legacy_folder" ]]; then
        rm -rf -- "$legacy_folder"
    fi
    if [[ -d "$legacy_log" ]]; then
        rm -rf -- "$legacy_log"
    fi
    return 0
}

config_after_update() {
    local settings path port cert access_scheme="http"
    if ! settings=$("${xmb_folder}/xmb" setting -show true) ||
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
    xmb_panel_port="$port"
    if [[ -z "$path" || "$path" == "/" ]]; then
        path="/$(gen_random_string 18)/"
        "${xmb_folder}/xmb" setting -webBasePath "$path" || return 1
    fi
    cert=$("${xmb_folder}/xmb" setting -getCert true 2>/dev/null | awk -F': ' '/^cert:/ {print $2; exit}')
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
    local legacy_cutover=0 existing_bin_dir active_app_folder
    local cli_path="${XMB_CLI_PATH:-/usr/bin/xmb}"
    local legacy_folder="${XMB_LEGACY_SRC_FOLDER:-/usr/local/x-ui}"
    local schema_before="" schema_after=""

    if declare -F acquire_update_lock > /dev/null 2>&1; then
        acquire_update_lock
    fi

    if [[ "$xmb_folder" == "/usr/local/x-ui" ]]; then
        xmb_folder="/usr/local/xmb"
        legacy_cutover=1
    elif [[ "$xmb_folder" == "/usr/local/xmb" && ! -x "$xmb_folder/xmb" && -x "${legacy_folder}/x-ui" ]]; then
        legacy_cutover=1
    elif [[ "$xmb_folder" == "$legacy_folder" && -x "${legacy_folder}/x-ui" && -n "${XMB_LEGACY_TARGET_FOLDER:-}" ]]; then
        xmb_folder="${XMB_LEGACY_TARGET_FOLDER}"
        legacy_cutover=1
    fi

    if [[ "$legacy_cutover" -eq 1 ]]; then
        active_app_folder="${legacy_folder}"
        xmb_active_service="x-ui"
    else
        active_app_folder="${xmb_folder}"
        xmb_active_service="xmb"
    fi

    load_xmb_env
    if [[ "$legacy_cutover" -eq 0 ]]; then
        [[ "$xmb_folder" == /* && "$xmb_folder" != "/" && -x "$xmb_folder/xmb" ]] || {
            xmb_update_phase="preflight"
            xmb_update_rollback_state="not_needed"
            _fail "A valid installed XMB_MAIN_FOLDER (or XUI_MAIN_FOLDER) is required."
        }
    else
        [[ -x "${active_app_folder}/x-ui" || -x "${xmb_folder}/xmb" ]] || {
            xmb_update_phase="preflight"
            xmb_update_rollback_state="not_needed"
            _fail "A valid legacy x-ui installation is required."
        }
    fi

    if declare -F check_update_preflight > /dev/null 2>&1; then
        check_update_preflight "$legacy_cutover" "$active_app_folder"
    fi

    local tag_version archive url candidate unit_name
    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "download" ""
    fi
    tag_version="$(resolve_xmb_env UPDATE_TAG)"
    [[ "$tag_version" != "dev" ]] || tag_version="dev-latest"
    if [[ -z "$tag_version" || "$tag_version" == "latest" ]]; then
        tag_version=$(resolve_latest_stable_tag) || {
            xmb_update_rollback_state="not_needed"
            _fail "Cannot resolve the latest stable release."
        }
        echo "Latest stable release: $tag_version"
    fi
    [[ "$tag_version" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || {
        xmb_update_rollback_state="not_needed"
        _fail "Invalid release tag."
    }
    xmb_update_target_version="$tag_version"
    mkdir -p "${xmb_folder%/*}"
    xmb_stage_dir=$(mktemp -d "${xmb_folder%/*}/.xmb-update.XXXXXX") || {
        xmb_update_rollback_state="not_needed"
        _fail "Cannot create the update staging directory."
    }
    archive="$xmb_stage_dir/xmb-linux-amd64.tar.gz"
    url="$xmb_github/releases/download/$tag_version/xmb-linux-amd64.tar.gz"
    download_release -fLsS -o "$archive" "$url" || {
        xmb_update_rollback_state="not_needed"
        _fail "Failed to download the panel."
    }
    [[ -s "$archive" ]] || {
        xmb_update_rollback_state="not_needed"
        _fail "The downloaded archive is empty."
    }
    verify_release_archive "$archive" "$url" || {
        xmb_update_rollback_state="not_needed"
        _fail "Panel archive verification failed."
    }

    tar -tzf "$archive" > "$xmb_stage_dir/archive-files" || {
        xmb_update_rollback_state="not_needed"
        _fail "The panel archive is invalid."
    }
    if grep -Eq '(^/|(^|/)\.\.(/|$))' "$xmb_stage_dir/archive-files"; then
        xmb_update_rollback_state="not_needed"
        _fail "The panel archive contains an unsafe path."
    fi
    tar -xzf "$archive" -C "$xmb_stage_dir" || {
        xmb_update_rollback_state="not_needed"
        _fail "Cannot extract the panel archive."
    }
    candidate="$xmb_stage_dir/xmb"
    for name in xmb xmb.sh bin/xray-linux-amd64; do
        [[ -s "$candidate/$name" && ! -L "$candidate/$name" ]] || {
            xmb_update_rollback_state="not_needed"
            _fail "The archive is missing $name."
        }
    done
    unit_name=xmb.service.debian
    [[ -s "$candidate/$unit_name" ]] || {
        xmb_update_rollback_state="not_needed"
        _fail "The archive is missing $unit_name."
    }
    chmod +x "$candidate/xmb" "$candidate/xmb.sh" "$candidate/bin/xray-linux-amd64"
    [[ ! -e "$candidate/bin/config.json" ]] || {
        xmb_update_rollback_state="not_needed"
        _fail "The archive must not contain a runtime config.json."
    }

    existing_bin_dir="$xmb_folder/bin"
    if [[ "$legacy_cutover" -eq 1 && -d "${legacy_folder}/bin" && ! -d "$existing_bin_dir" ]]; then
        existing_bin_dir="${legacy_folder}/bin"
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
    chown -R root:root "$candidate" && chmod -R go-w "$candidate" || {
        xmb_update_rollback_state="not_needed"
        _fail "Cannot secure staged program files."
    }

    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "stop" ""
    fi
    echo "All update resources are verified; stopping ${xmb_active_service}."
    systemctl stop "${xmb_active_service}" || {
        xmb_update_rollback_state="not_needed"
        _fail "Cannot stop ${xmb_active_service}; the installation was not changed."
    }
    xmb_service_stopped=1

    if declare -F backup_current_installation > /dev/null 2>&1; then
        if ! backup_current_installation "$cli_path" "$legacy_cutover" "$active_app_folder"; then
            local backup_fail_reason="${xmb_update_reason:-升级前备份失败，已中止升级}"
            if [[ "$xmb_service_stopped" -eq 1 ]]; then
                if systemctl start "${xmb_active_service}" > /dev/null 2>&1; then
                    xmb_update_rollback_state="restored"
                    xmb_update_recovery_hint="未修改原安装文件与数据库，已重新启动原 ${xmb_active_service} 服务"
                else
                    xmb_update_rollback_state="failed"
                    xmb_update_recovery_hint="未修改原安装文件与数据库，但重启原服务失败，请手工执行 systemctl start ${xmb_active_service}"
                fi
            else
                xmb_update_rollback_state="not_needed"
            fi
            xmb_update_phase="backup"
            xmb_update_reason="${backup_fail_reason}"
            _fail "${backup_fail_reason}"
        fi
    fi

    if [[ "$legacy_cutover" -eq 1 ]]; then
        if ! migrate_legacy_xui "$xmb_folder"; then
            xmb_update_phase="migrate"
            xmb_update_rollback_state="manual_required"
            xmb_update_reason="旧版 x-ui 路径迁移失败（可能存在新旧库冲突或复制校验失败），已保留原目录与完整升级前备份"
            xmb_update_recovery_hint="请查看 ${xmb_update_backup_dir}/RESTORE.txt 核对新旧数据后再手动恢复"
            _fail "Legacy x-ui migration failed."
        fi
        if declare -F _reload_env_after_legacy_migration > /dev/null 2>&1; then
            _reload_env_after_legacy_migration
        fi
    fi

    if declare -F _capture_db_schema_fingerprint > /dev/null 2>&1; then
        schema_before="$(_capture_db_schema_fingerprint)" || schema_before=""
    fi

    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "install" ""
    fi
    xmb_program_changed=1
    mkdir -p "$xmb_folder/bin"
    if ! cp -a "$candidate/." "$xmb_folder/"; then
        xmb_update_phase="install"
        xmb_update_reason="安装新程序文件失败"
        if [[ "$legacy_cutover" -eq 0 ]] && declare -F restore_previous_program > /dev/null 2>&1 && restore_previous_program "$cli_path"; then
            xmb_update_rollback_state="restored"
            xmb_update_recovery_hint="数据库尚未迁移，已安全恢复旧版程序并重启服务；备份保留在 ${xmb_update_backup_dir}"
        else
            xmb_update_rollback_state="manual_required"
            xmb_update_recovery_hint="安装失败且未能自动恢复，请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤恢复"
        fi
        _fail "Cannot install the new program files."
    fi
    if [[ "$preserved_xray" -eq 0 ]]; then
        rm -f -- "$xmb_folder/bin/xray-manual.sha256"
    elif [[ "$kept_by_env" -eq 1 ]]; then
        rm -f -- "$xmb_folder/bin/xray-bundled.sha256"
    fi
    local cli_temp="${cli_path}.tmp.$$"
    if ! mkdir -p "$(dirname "$cli_path")" || ! cp "$candidate/xmb.sh" "$cli_temp" || ! chmod 755 "$cli_temp" ||
        ! mv -f "$cli_temp" "$cli_path"; then
        rm -f -- "$cli_temp"
        xmb_update_phase="install"
        xmb_update_reason="安装 xmb 管理脚本失败"
        if [[ "$legacy_cutover" -eq 0 ]] && declare -F restore_previous_program > /dev/null 2>&1 && restore_previous_program "$cli_path"; then
            xmb_update_rollback_state="restored"
            xmb_update_recovery_hint="数据库尚未迁移，已安全恢复旧版程序并重启服务；备份保留在 ${xmb_update_backup_dir}"
        else
            xmb_update_rollback_state="manual_required"
            xmb_update_recovery_hint="管理脚本安装失败且未能自动恢复，请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤恢复"
        fi
        _fail "Cannot install the xmb management script."
    fi
    if [[ -f "$xmb_folder/bin/config.json" ]]; then chmod 600 "$xmb_folder/bin/config.json"; fi

    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "migrate" ""
    fi
    xmb_migration_started=1
    if ! "$xmb_folder/xmb" migrate; then
        xmb_update_phase="migrate"
        xmb_update_rollback_state="manual_required"
        xmb_update_reason="数据库迁移失败，xmb 已保持停止且未自动回滚或覆盖数据库"
        if [[ -n "${xmb_update_backup_dir}" ]]; then
            xmb_update_recovery_hint="请勿盲目覆盖数据库；查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤核对日志并手动恢复旧程序与数据库备份"
            echo "Backup preserved at: ${xmb_update_backup_dir}" >&2
            echo "Recovery guide: ${xmb_update_backup_dir}/RESTORE.txt" >&2
        fi
        _fail "Database migration failed; xmb remains stopped."
    fi
    xmb_migration_succeeded=1

    if [[ "$legacy_cutover" -eq 0 ]] && declare -F _capture_db_schema_fingerprint > /dev/null 2>&1; then
        if schema_after="$(_capture_db_schema_fingerprint)"; then
            if [[ "$schema_before" =~ ^[0-9a-f]{64}$ && "$schema_after" =~ ^[0-9a-f]{64}$ && "$schema_before" == "$schema_after" ]]; then
                xmb_schema_compatible=1
            fi
        fi
    fi

    if ! config_after_update; then
        xmb_update_phase="migrate"
        xmb_update_rollback_state="manual_required"
        xmb_update_reason="更新后读取或写入面板配置失败，xmb 已保持停止"
        if [[ -n "${xmb_update_backup_dir}" ]]; then
            xmb_update_recovery_hint="请查看 ${xmb_update_backup_dir}/RESTORE.txt 核对配置与备份后再恢复服务"
            echo "Backup preserved at: ${xmb_update_backup_dir}" >&2
        fi
        _fail "Cannot finish panel settings; xmb remains stopped."
    fi
    setup_fail2ban
    if ! _install_xmb_service_unit "$candidate/$unit_name" false; then
        xmb_update_phase="install"
        xmb_update_reason="安装 systemd 服务单元文件失败"
        if [[ "$xmb_schema_compatible" -eq 1 ]] && declare -F restore_previous_program > /dev/null 2>&1; then
            if restore_previous_program "$cli_path"; then
                xmb_update_rollback_state="restored"
                xmb_update_recovery_hint="数据库结构未变更，已安全恢复旧版程序并重启服务；备份保留在 ${xmb_update_backup_dir}"
            else
                xmb_update_rollback_state="failed"
                xmb_update_reason="安装 systemd 服务单元文件失败，且自动回滚旧版本未成功"
                xmb_update_recovery_hint="请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤手动恢复"
            fi
        else
            xmb_update_rollback_state="manual_required"
            xmb_update_recovery_hint="无法确认旧版数据库兼容性，服务已保持停止；请查看 ${xmb_update_backup_dir}/RESTORE.txt 手动恢复"
        fi
        _fail "Cannot install the service unit."
    fi

    if declare -F _set_update_phase > /dev/null 2>&1; then
        _set_update_phase "start" ""
    fi
    if ! systemctl daemon-reload || ! systemctl enable xmb || ! systemctl start xmb; then
        xmb_update_phase="start"
        xmb_update_reason="新版主控服务启动失败"
        if [[ "$xmb_schema_compatible" -eq 1 ]] && declare -F restore_previous_program > /dev/null 2>&1; then
            if restore_previous_program "$cli_path"; then
                xmb_update_rollback_state="restored"
                xmb_update_recovery_hint="新版启动失败且已确认数据库结构兼容，已安全恢复旧版程序并重新启动（未覆盖数据库）；备份保留在 ${xmb_update_backup_dir}"
            else
                xmb_update_rollback_state="failed"
                xmb_update_reason="新版主控服务启动失败，且自动回滚旧版本未成功"
                xmb_update_recovery_hint="请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤手动恢复"
            fi
        else
            xmb_update_rollback_state="manual_required"
            xmb_update_recovery_hint="新版启动失败且数据库可能已变更，未自动覆盖数据库；请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤手动恢复"
            if [[ -n "${xmb_update_backup_dir}" ]]; then
                echo "Backup preserved at: ${xmb_update_backup_dir}" >&2
                echo "Recovery guide: ${xmb_update_backup_dir}/RESTORE.txt" >&2
            fi
        fi
        _fail "Cannot start xmb."
    fi

    if declare -F verify_panel_health > /dev/null 2>&1; then
        if ! verify_panel_health; then
            xmb_update_phase="healthcheck"
            xmb_update_reason="新版主控启动后健康检查未通过"
            if [[ "$xmb_schema_compatible" -eq 1 ]] && declare -F restore_previous_program > /dev/null 2>&1; then
                if restore_previous_program "$cli_path"; then
                    xmb_update_rollback_state="restored"
                    xmb_update_recovery_hint="健康检查未通过且已确认数据库结构兼容，已安全恢复旧版程序并验证运行（未覆盖数据库）；备份保留在 ${xmb_update_backup_dir}"
                else
                    xmb_update_rollback_state="failed"
                    xmb_update_reason="新版主控启动后健康检查未通过，且自动回滚旧版本未成功"
                    xmb_update_recovery_hint="请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤手动恢复"
                fi
            else
                xmb_update_rollback_state="manual_required"
                xmb_update_recovery_hint="健康检查未通过且无法确认旧版数据库兼容，未自动覆盖数据库；请查看 ${xmb_update_backup_dir}/RESTORE.txt 按步骤手动恢复"
                if [[ -n "${xmb_update_backup_dir}" ]]; then
                    echo "Backup preserved at: ${xmb_update_backup_dir}" >&2
                    echo "Recovery guide: ${xmb_update_backup_dir}/RESTORE.txt" >&2
                fi
            fi
            _fail "Panel health check failed after upgrade."
        fi
    fi

    echo "xmb $tag_version update finished."
}

install_base
update_xmb
