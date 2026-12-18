#!/bin/bash

red='\033[0;31m'
green='\033[0;32m'
blue='\033[0;34m'
yellow='\033[0;33m'
plain='\033[0m'

cur_dir=$(pwd)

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

[[ "$(uname -s)" == "Linux" ]] || { echo "Only Linux amd64 is supported." >&2; exit 1; }

# check root
[[ $EUID -ne 0 ]] && echo -e "${red}Fatal error: ${plain} Please run this script with root privilege \n " && exit 1

# Check OS and set release variable
if [[ -f /etc/os-release ]]; then
    source /etc/os-release
    release=$ID
elif [[ -f /usr/lib/os-release ]]; then
    source /usr/lib/os-release
    release=$ID
else
    echo "Failed to check the system OS, please contact the author!" >&2
    exit 1
fi
echo "The OS release is: $release"
case "${release}" in
    ubuntu | debian) ;;
    *) echo "Only Debian and Ubuntu (Linux amd64) are supported." >&2; exit 1 ;;
esac

arch() {
    case "$(uname -m)" in
        x86_64 | x64 | amd64) echo amd64 ;;
        *) echo "Only Linux amd64 is supported." >&2; return 1 ;;
    esac
}


arch > /dev/null || exit 1

echo "Arch: $(arch)"

# Non-interactive mode: triggered explicitly via XMB_NONINTERACTIVE=1 (or legacy XUI_NONINTERACTIVE=1), or
# implicitly when stdin is not a TTY (e.g. `curl ... | bash`, cloud-init).
# In this mode every prompt below is replaced by an env var or a sane default.
if [[ "$(resolve_xmb_env NONINTERACTIVE 0)" == "1" ]] || [[ ! -t 0 ]]; then
    NONINTERACTIVE=1
else
    NONINTERACTIVE=0
fi
export NONINTERACTIVE

# Simple helpers
is_ipv4() {
    [[ "$1" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] && return 0 || return 1
}
is_ipv6() {
    [[ "$1" =~ : ]] && return 0 || return 1
}
is_ip() {
    is_ipv4 "$1" || is_ipv6 "$1"
}
is_domain() {
    [[ "$1" =~ ^([A-Za-z0-9](-*[A-Za-z0-9])*\.)+(xn--[a-z0-9]{2,}|[A-Za-z]{2,})$ ]] && return 0 || return 1
}

# acme.sh's standalone server binds IPv4 by default; --listen-v6 makes it
# v6-only, which breaks HTTP-01 validation when the domain's A record points
# at this host's IPv4 (#4994). Only force IPv6 when the host has no global
# IPv4 address at all.
acme_listen_flag() {
    if ip -4 addr show scope global 2> /dev/null | grep -q "inet "; then
        echo ""
    else
        echo "--listen-v6"
    fi
}

# Port helpers
is_port_in_use() {
    local port="$1"
    if command -v ss > /dev/null 2>&1; then
        ss -ltn 2> /dev/null | awk -v p=":${port}$" '$4 ~ p {exit 0} END {exit 1}'
        return
    fi
    if command -v netstat > /dev/null 2>&1; then
        netstat -lnt 2> /dev/null | awk -v p=":${port} " '$4 ~ p {exit 0} END {exit 1}'
        return
    fi
    if command -v lsof > /dev/null 2>&1; then
        lsof -nP -iTCP:${port} -sTCP:LISTEN > /dev/null 2>&1 && return 0
    fi
    return 1
}

install_base() {
    apt-get update && apt-get install -y -q cron curl tar tzdata socat ca-certificates openssl
}

gen_random_string() {
    local length="$1"
    openssl rand -base64 $((length * 2)) \
        | tr -dc 'a-zA-Z0-9' \
        | head -c "$length"
}

# prompt_or_default VARNAME "prompt text" "default" [ENV_NAME]
# Interactive: read into VARNAME. Non-interactive: VARNAME = ${ENV_NAME:-default}.
# ENV_NAME defaults to VARNAME when omitted. Keeps every interactive prompt
# string byte-for-byte identical to the original `read -rp`.
prompt_or_default() {
    local __var="$1" __prompt="$2" __default="$3" __env="${4:-$1}"
    if [[ "$NONINTERACTIVE" == "1" ]]; then
        if [[ "$__env" == XMB_* || "$__env" == XUI_* ]]; then
            local __suffix="${__env#*_}"
            printf -v "$__var" '%s' "$(resolve_xmb_env "$__suffix" "$__default")"
        else
            printf -v "$__var" '%s' "${!__env:-$__default}"
        fi
    else
        # shellcheck disable=SC2229
        read -rp "$__prompt" "$__var"
    fi
}

# write_install_result <user> <pass> <port> <webpath> <scheme> <host> <token> <dbtype>
# Persists a parseable, root-only credentials file consumed by cloud-init/MOTD.
# Dual-writes XMB_* and legacy XUI_* equal-value pairs with printf '%q' so a pinned
# password/username containing spaces, quotes, $(...) or backticks is shell-escaped
# and the file stays safely source-able (consumers do '. install-result.env').
# This is a DIFFERENT file from the service env file (/etc/default/xmb).
write_install_result() {
    local u="$1" p="$2" port="$3" wbp="$4" scheme="$5" host="$6" token="$7" dbtype="$8"
    local result_file="/etc/xmb/install-result.env"
    local url_host="${host:-SERVER_IP_UNKNOWN}"
    local access_url="${scheme}://${url_host}:${port}/${wbp}"
    install -d -m 700 "/etc/xmb" 2> /dev/null
    local prev_umask
    prev_umask=$(umask)
    umask 077
    if {
        printf 'XMB_USERNAME=%q\n' "$u"
        printf 'XMB_PASSWORD=%q\n' "$p"
        printf 'XMB_PANEL_PORT=%q\n' "$port"
        printf 'XMB_WEB_BASE_PATH=%q\n' "$wbp"
        printf 'XMB_ACCESS_URL=%q\n' "$access_url"
        printf 'XMB_API_TOKEN=%q\n' "$token"
        printf 'XMB_DB_TYPE=%q\n' "$dbtype"
        printf 'XUI_USERNAME=%q\n' "$u"
        printf 'XUI_PASSWORD=%q\n' "$p"
        printf 'XUI_PANEL_PORT=%q\n' "$port"
        printf 'XUI_WEB_BASE_PATH=%q\n' "$wbp"
        printf 'XUI_ACCESS_URL=%q\n' "$access_url"
        printf 'XUI_API_TOKEN=%q\n' "$token"
        printf 'XUI_DB_TYPE=%q\n' "$dbtype"
    } > "$result_file"; then
        umask "$prev_umask"
        chmod 600 "$result_file" 2> /dev/null
        chown root:root "$result_file" 2> /dev/null || true
        echo -e "${green}Install result written to ${result_file} (mode 600).${plain}"
        return 0
    else
        umask "$prev_umask"
        echo -e "${yellow}Warning: failed to write ${result_file}.${plain}" >&2
        return 1
    fi
}

# RHEL-family initdb writes pg_hba.conf host rules with ident auth, which
# compares the OS username against the Postgres role and always rejects the
# randomly generated panel role over TCP (#5806). Prepend password-auth rules
# scoped to the panel database; first match wins, and md5 also accepts
# scram-sha-256-stored verifiers, so this works on every supported distro.
pg_ensure_hba_password_auth() {
    local pg_db="$1"
    local hba_file
    hba_file=$(sudo -u postgres psql -tAc 'SHOW hba_file' 2> /dev/null | tr -d '[:space:]')
    [[ -n "${hba_file}" && -f "${hba_file}" ]] || return 0
    grep -Eq "^host[[:space:]]+${pg_db}[[:space:]]" "${hba_file}" && return 0
    local tmp
    tmp=$(mktemp) || return 1
    {
        echo "# Added by xmb: allow password logins for the panel database."
        echo "host    ${pg_db}    all    127.0.0.1/32    md5"
        echo "host    ${pg_db}    all    ::1/128         md5"
        cat "${hba_file}"
    } > "${tmp}" || {
        rm -f "${tmp}"
        return 1
    }
    cat "${tmp}" > "${hba_file}" || {
        rm -f "${tmp}"
        return 1
    }
    rm -f "${tmp}"
    sudo -u postgres psql -tAc 'SELECT pg_reload_conf()' > /dev/null 2>&1 || true
}

install_postgres_local() {
    local pg_user pg_pass
    pg_pass=$(gen_random_string 24)
    local pg_db="xui"
    local pg_host="127.0.0.1"
    local pg_port="5432"

    apt-get update >&2 && apt-get install -y -q postgresql >&2 || return 1
    systemctl enable --now postgresql >&2 || return 1

    # Wait briefly for the server to accept connections.
    local i
    for i in 1 2 3 4 5; do
        sudo -u postgres psql -tAc 'SELECT 1' > /dev/null 2>&1 && break
        sleep 1
    done

    local existing_owner=""
    existing_owner=$(sudo -u postgres psql -tAc \
        "SELECT pg_catalog.pg_get_userbyid(datdba) FROM pg_database WHERE datname='${pg_db}'" 2> /dev/null \
        | tr -d '[:space:]')
    if [[ -n "${existing_owner}" && "${existing_owner}" != "postgres" ]]; then
        pg_user="${existing_owner}"
    else
        pg_user=$(gen_random_string 8)
    fi

    # Idempotent role/db creation. Identifiers are double-quoted because a
    # random username may start with a digit, which Postgres rejects unquoted.
    sudo -u postgres psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='${pg_user}'" 2> /dev/null \
        | grep -q 1 \
        || sudo -u postgres psql -c "CREATE USER \"${pg_user}\" WITH PASSWORD '${pg_pass}';" >&2 || return 1

    sudo -u postgres psql -tAc "SELECT 1 FROM pg_database WHERE datname='${pg_db}'" 2> /dev/null \
        | grep -q 1 \
        || sudo -u postgres psql -c "CREATE DATABASE \"${pg_db}\" OWNER \"${pg_user}\";" >&2 || return 1

    sudo -u postgres psql -c "ALTER USER \"${pg_user}\" WITH PASSWORD '${pg_pass}';" >&2 || return 1

    pg_ensure_hba_password_auth "${pg_db}" \
        || echo -e "${yellow}Warning: could not update pg_hba.conf; PostgreSQL may reject the panel's TCP login (ident auth).${plain}" >&2

    local pg_pass_enc
    pg_pass_enc=$(printf '%s' "${pg_pass}" | sed -e 's/%/%25/g' -e 's/:/%3A/g' -e 's/@/%40/g' -e 's|/|%2F|g' -e 's/?/%3F/g' -e 's/#/%23/g')

    if [[ -n "${PG_CRED_FILE:-}" ]]; then
        local prev_umask
        prev_umask=$(umask)
        umask 077
        if ! cat > "${PG_CRED_FILE}" << EOF; then
PG_USER=${pg_user}
PG_PASS=${pg_pass}
PG_HOST=${pg_host}
PG_PORT=${pg_port}
PG_DB=${pg_db}
EOF
            umask "${prev_umask}"
            echo -e "${red}Failed to write PostgreSQL credentials to ${PG_CRED_FILE}${plain}" >&2
            return 1
        fi
        umask "${prev_umask}"
    fi

    echo "postgres://${pg_user}:${pg_pass_enc}@${pg_host}:${pg_port}/${pg_db}?sslmode=disable"
    return 0
}

ensure_pg_client() {
    if command -v pg_dump > /dev/null 2>&1 && command -v pg_restore > /dev/null 2>&1; then
        return 0
    fi
    echo -e "${yellow}Installing PostgreSQL client tools (pg_dump/pg_restore) for in-panel backup...${plain}" >&2
    apt-get update >&2 && apt-get install -y -q postgresql-client >&2 || return 1
    command -v pg_dump > /dev/null 2>&1 && command -v pg_restore > /dev/null 2>&1
}

install_acme() {
    echo -e "${green}Installing acme.sh for SSL certificate management...${plain}"
    cd ~ || return 1
    curl -s https://get.acme.sh | sh > /dev/null 2>&1
    if [ $? -ne 0 ]; then
        echo -e "${red}Failed to install acme.sh${plain}"
        return 1
    else
        echo -e "${green}acme.sh installed successfully${plain}"
    fi
    return 0
}

setup_ssl_certificate() {
    local domain="$1"
    local server_ip="$2"
    local existing_port="$3"
    local existing_webBasePath="$4"
    local acme_home="${HOME:-}"
    [[ -n "$acme_home" ]] || acme_home=~
    [[ -n "$acme_home" && "$acme_home" != "~" ]] || acme_home="/root"
    local acme_bin="${acme_home}/.acme.sh/acme.sh"

    echo -e "${green}Setting up SSL certificate...${plain}"

    # Check if acme.sh is installed
    if ! command -v "$acme_bin" &> /dev/null; then
        install_acme
        if [ $? -ne 0 ]; then
            echo -e "${yellow}Failed to install acme.sh, skipping SSL setup${plain}"
            return 1
        fi
    fi

    # Create certificate directory
    local certPath="/root/cert/${domain}"
    mkdir -p "$certPath"

    # Issue certificate
    echo -e "${green}Issuing SSL certificate for ${domain}...${plain}"
    echo -e "${yellow}Note: Port 80 must be open and accessible from the internet${plain}"

    "$acme_bin" --set-default-ca --server letsencrypt --force > /dev/null 2>&1
    local listen_flag
    listen_flag="$(acme_listen_flag)"
    local -a acme_listen_args=()
    [[ -n "${listen_flag}" ]] && acme_listen_args=("${listen_flag}")
    "$acme_bin" --issue -d "${domain}" "${acme_listen_args[@]}" --standalone --httpport 80 --force

    if [ $? -ne 0 ]; then
        echo -e "${yellow}Failed to issue certificate for ${domain}${plain}"
        echo -e "${yellow}Please ensure port 80 is open and try again later with: xmb${plain}"
        rm -rf "${acme_home}/.acme.sh/${domain}" "${acme_home}/.acme.sh/${domain}_ecc" 2> /dev/null
        rm -rf "$certPath" 2> /dev/null
        return 1
    fi

    # Install certificate
    "$acme_bin" --installcert --force -d "${domain}" \
        --key-file "${certPath}/privkey.pem" \
        --fullchain-file "${certPath}/fullchain.pem" \
        --reloadcmd "systemctl restart xmb" > /dev/null 2>&1

    if [ $? -ne 0 ]; then
        echo -e "${yellow}Failed to install certificate${plain}"
        return 1
    fi

    # Enable auto-renew
    "$acme_bin" --upgrade --auto-upgrade > /dev/null 2>&1
    # Secure permissions: private key readable only by owner
    chmod 600 "${certPath}/privkey.pem" 2> /dev/null
    chmod 644 "${certPath}/fullchain.pem" 2> /dev/null

    # Set certificate for panel
    local webCertFile="${certPath}/fullchain.pem"
    local webKeyFile="${certPath}/privkey.pem"

    if [[ -f "$webCertFile" && -f "$webKeyFile" ]]; then
        "${xmb_folder}/xmb" cert -webCert "$webCertFile" -webCertKey "$webKeyFile" > /dev/null 2>&1
        echo -e "${green}SSL certificate installed and configured successfully!${plain}"
        return 0
    else
        echo -e "${yellow}Certificate files not found${plain}"
        return 1
    fi
}

# Issue Let's Encrypt IP certificate with shortlived profile (~6 days validity)
# Requires acme.sh and port 80 open for HTTP-01 challenge
setup_ip_certificate() {
    local ipv4="$1"
    local ipv6="$2" # optional
    local acme_home="${HOME:-}"
    [[ -n "$acme_home" ]] || acme_home=~
    [[ -n "$acme_home" && "$acme_home" != "~" ]] || acme_home="/root"
    local acme_bin="${acme_home}/.acme.sh/acme.sh"

    echo -e "${green}Setting up Let's Encrypt IP certificate (shortlived profile)...${plain}"
    echo -e "${yellow}Note: IP certificates are valid for ~6 days and will auto-renew.${plain}"
    echo -e "${yellow}Default listener is port 80. If you choose another port, ensure external port 80 forwards to it.${plain}"

    # Check for acme.sh
    if ! command -v "$acme_bin" &> /dev/null; then
        install_acme
        if [ $? -ne 0 ]; then
            echo -e "${red}Failed to install acme.sh${plain}"
            return 1
        fi
    fi

    # Validate IP address
    if [[ -z "$ipv4" ]]; then
        echo -e "${red}IPv4 address is required${plain}"
        return 1
    fi

    if ! is_ipv4 "$ipv4"; then
        echo -e "${red}Invalid IPv4 address: $ipv4${plain}"
        return 1
    fi

    # Create certificate directory
    local certDir="/root/cert/ip"
    mkdir -p "$certDir"

    # Build domain arguments
    local -a domain_args=(-d "${ipv4}")
    if [[ -n "$ipv6" ]] && is_ipv6 "$ipv6"; then
        domain_args+=(-d "${ipv6}")
        echo -e "${green}Including IPv6 address: ${ipv6}${plain}"
    fi

    # Set reload command for auto-renewal (add || true so it doesn't fail during first install)
    local reloadCmd="systemctl restart xmb 2>/dev/null || rc-service xmb restart 2>/dev/null || true"

    # Choose port for HTTP-01 listener (default 80, prompt override)
    local WebPort=""
    prompt_or_default WebPort "Port to use for ACME HTTP-01 listener (default 80): " "80" XMB_ACME_HTTP_PORT
    WebPort="${WebPort:-80}"
    if ! [[ "${WebPort}" =~ ^[0-9]+$ ]] || ((WebPort < 1 || WebPort > 65535)); then
        echo -e "${red}Invalid port provided. Falling back to 80.${plain}"
        WebPort=80
    fi
    echo -e "${green}Using port ${WebPort} for standalone validation.${plain}"
    if [[ "${WebPort}" -ne 80 ]]; then
        echo -e "${yellow}Reminder: Let's Encrypt still connects on port 80; forward external port 80 to ${WebPort}.${plain}"
    fi

    # Ensure chosen port is available
    while true; do
        if is_port_in_use "${WebPort}"; then
            echo -e "${yellow}Port ${WebPort} is in use.${plain}"

            local alt_port=""
            if [[ "$NONINTERACTIVE" == "1" ]]; then
                echo -e "${red}Port ${WebPort} is busy; cannot proceed in non-interactive mode.${plain}"
                return 1
            fi
            read -rp "Enter another port for acme.sh standalone listener (leave empty to abort): " alt_port
            alt_port="${alt_port// /}"
            if [[ -z "${alt_port}" ]]; then
                echo -e "${red}Port ${WebPort} is busy; cannot proceed.${plain}"
                return 1
            fi
            if ! [[ "${alt_port}" =~ ^[0-9]+$ ]] || ((alt_port < 1 || alt_port > 65535)); then
                echo -e "${red}Invalid port provided.${plain}"
                return 1
            fi
            WebPort="${alt_port}"
            continue
        else
            echo -e "${green}Port ${WebPort} is free and ready for standalone validation.${plain}"
            break
        fi
    done

    # Issue certificate with shortlived profile
    echo -e "${green}Issuing IP certificate for ${ipv4}...${plain}"
    "$acme_bin" --set-default-ca --server letsencrypt --force > /dev/null 2>&1
    local acme_email
    acme_email="$(resolve_xmb_env ACME_EMAIL)"
    [[ -n "${acme_email}" ]] && "$acme_bin" --register-account -m "${acme_email}" > /dev/null 2>&1

    "$acme_bin" --issue \
        "${domain_args[@]}" \
        --standalone \
        --server letsencrypt \
        --certificate-profile shortlived \
        --days 6 \
        --httpport "${WebPort}" \
        --force

    if [ $? -ne 0 ]; then
        echo -e "${red}Failed to issue IP certificate${plain}"
        echo -e "${yellow}Please ensure port ${WebPort} is reachable (or forwarded from external port 80)${plain}"
        # Cleanup acme.sh data for both IPv4 and IPv6 if specified
        rm -rf "${acme_home}/.acme.sh/${ipv4}" "${acme_home}/.acme.sh/${ipv4}_ecc" 2> /dev/null
        [[ -n "$ipv6" ]] && rm -rf "${acme_home}/.acme.sh/${ipv6}" "${acme_home}/.acme.sh/${ipv6}_ecc" 2> /dev/null
        rm -rf "${certDir}" 2> /dev/null
        return 1
    fi

    echo -e "${green}Certificate issued successfully, installing...${plain}"

    # Install certificate
    # Note: acme.sh may report "Reload error" and exit non-zero if reloadcmd fails,
    # but the cert files are still installed. We check for files instead of exit code.
    "$acme_bin" --installcert --force -d "${ipv4}" \
        --key-file "${certDir}/privkey.pem" \
        --fullchain-file "${certDir}/fullchain.pem" \
        --reloadcmd "${reloadCmd}" 2>&1 || true

    # Verify certificate files exist (don't rely on exit code - reloadcmd failure causes non-zero)
    if [[ ! -f "${certDir}/fullchain.pem" || ! -f "${certDir}/privkey.pem" ]]; then
        echo -e "${red}Certificate files not found after installation${plain}"
        # Cleanup acme.sh data for both IPv4 and IPv6 if specified
        rm -rf "${acme_home}/.acme.sh/${ipv4}" "${acme_home}/.acme.sh/${ipv4}_ecc" 2> /dev/null
        [[ -n "$ipv6" ]] && rm -rf "${acme_home}/.acme.sh/${ipv6}" "${acme_home}/.acme.sh/${ipv6}_ecc" 2> /dev/null
        rm -rf "${certDir}" 2> /dev/null
        return 1
    fi

    echo -e "${green}Certificate files installed successfully${plain}"

    # Enable auto-upgrade for acme.sh (ensures cron job runs)
    "$acme_bin" --upgrade --auto-upgrade > /dev/null 2>&1

    # Secure permissions: private key readable only by owner
    chmod 600 "${certDir}/privkey.pem" 2> /dev/null
    chmod 644 "${certDir}/fullchain.pem" 2> /dev/null

    # Configure panel to use the certificate
    echo -e "${green}Setting certificate paths for the panel...${plain}"
    "${xmb_folder}/xmb" cert -webCert "${certDir}/fullchain.pem" -webCertKey "${certDir}/privkey.pem"

    if [ $? -ne 0 ]; then
        echo -e "${yellow}Warning: Could not set certificate paths automatically${plain}"
        echo -e "${yellow}Certificate files are at:${plain}"
        echo -e "  Cert: ${certDir}/fullchain.pem"
        echo -e "  Key:  ${certDir}/privkey.pem"
    else
        echo -e "${green}Certificate paths configured successfully${plain}"
    fi

    echo -e "${green}IP certificate installed and configured successfully!${plain}"
    echo -e "${green}Certificate valid for ~6 days, auto-renews via acme.sh cron job.${plain}"
    echo -e "${yellow}acme.sh will automatically renew and reload xmb before expiry.${plain}"
    return 0
}

# Comprehensive manual SSL certificate issuance via acme.sh
ssl_cert_issue() {
    local existing_webBasePath
    existing_webBasePath=$("${xmb_folder}/xmb" setting -show true | grep 'webBasePath:' | awk -F': ' '{print $2}' | tr -d '[:space:]' | sed 's#^/##')
    local existing_port
    existing_port=$("${xmb_folder}/xmb" setting -show true | grep 'port:' | awk -F': ' '{print $2}' | tr -d '[:space:]')
    local acme_home="${HOME:-}"
    [[ -n "$acme_home" ]] || acme_home=~
    [[ -n "$acme_home" && "$acme_home" != "~" ]] || acme_home="/root"
    local acme_bin="${acme_home}/.acme.sh/acme.sh"

    # check for acme.sh first
    if ! command -v "$acme_bin" &> /dev/null; then
        echo "acme.sh could not be found. Installing now..."
        cd "$acme_home" || return 1
        curl -s https://get.acme.sh | sh
        if [ $? -ne 0 ]; then
            echo -e "${red}Failed to install acme.sh${plain}"
            return 1
        else
            echo -e "${green}acme.sh installed successfully${plain}"
        fi
    fi

    # get the domain here, and we need to verify it
    local domain=""
    if [[ "$NONINTERACTIVE" == "1" ]]; then
        local domain_env
        domain_env="$(resolve_xmb_env DOMAIN)"
        domain="${domain_env// /}"
        if [[ -z "$domain" ]] || ! is_domain "$domain"; then
            echo -e "${red}XMB_SSL_MODE=domain requires a valid XMB_DOMAIN (or XUI_DOMAIN) (got: '${domain_env}').${plain}"
            return 1
        fi
    else
        while true; do
            read -rp "Please enter your domain name: " domain
            domain="${domain// /}" # Trim whitespace

            if [[ -z "$domain" ]]; then
                echo -e "${red}Domain name cannot be empty. Please try again.${plain}"
                continue
            fi

            if ! is_domain "$domain"; then
                echo -e "${red}Invalid domain format: ${domain}. Please enter a valid domain name.${plain}"
                continue
            fi

            break
        done
    fi
    echo -e "${green}Your domain is: ${domain}, checking it...${plain}"
    SSL_ISSUED_DOMAIN="${domain}"

    # detect existing certificate and reuse it only if its files are actually
    # present and non-empty. acme.sh stores ECC certs under ${domain}_ecc and RSA
    # certs under ${domain}; a failed issuance can leave a domain entry in --list
    # with no usable cert files, which must not be reused (it produces a 0-byte
    # fullchain.pem). Broken partial state is cleaned up so issuance can proceed.
    local cert_exists=0
    if "$acme_bin" --list 2> /dev/null | awk '{print $1}' | grep -Fxq "${domain}"; then
        local acmeCertDir=""
        if [[ -s "${acme_home}/.acme.sh/${domain}_ecc/fullchain.cer" && -s "${acme_home}/.acme.sh/${domain}_ecc/${domain}.key" ]]; then
            acmeCertDir="${acme_home}/.acme.sh/${domain}_ecc"
        elif [[ -s "${acme_home}/.acme.sh/${domain}/fullchain.cer" && -s "${acme_home}/.acme.sh/${domain}/${domain}.key" ]]; then
            acmeCertDir="${acme_home}/.acme.sh/${domain}"
        fi
        if [[ -n "${acmeCertDir}" ]]; then
            cert_exists=1
            local certInfo
            certInfo=$("$acme_bin" --list 2> /dev/null | grep -F "${domain}")
            echo -e "${yellow}Existing certificate found for ${domain}, will reuse it.${plain}"
            [[ -n "${certInfo}" ]] && echo "$certInfo"
        else
            echo -e "${yellow}Found incomplete acme.sh state for ${domain} (no valid certificate files); cleaning it up and re-issuing.${plain}"
            rm -rf "${acme_home}/.acme.sh/${domain}" "${acme_home}/.acme.sh/${domain}_ecc"
        fi
    fi
    if [[ ${cert_exists} -eq 0 ]]; then
        echo -e "${green}Your domain is ready for issuing certificates now...${plain}"
    fi

    # create a directory for the certificate
    local certPath="/root/cert/${domain}"
    if [ ! -d "$certPath" ]; then
        mkdir -p "$certPath"
    else
        rm -rf "$certPath"
        mkdir -p "$certPath"
    fi

    # get the port number for the standalone server
    local WebPort=80
    prompt_or_default WebPort "Please choose which port to use (default is 80): " "80" XMB_ACME_HTTP_PORT
    if [[ -z "${WebPort}" ]]; then
        WebPort=80
    elif [[ ! "${WebPort}" =~ ^[1-9][0-9]*$ || "${WebPort}" -gt 65535 ]]; then
        echo -e "${yellow}Your input ${WebPort} is invalid, will use default port 80.${plain}"
        WebPort=80
    fi
    echo -e "${green}Will use port: ${WebPort} to issue certificates. Please make sure this port is open.${plain}"

    # Stop panel temporarily
    echo -e "${yellow}Stopping panel temporarily...${plain}"
    systemctl stop xmb 2> /dev/null || rc-service xmb stop 2> /dev/null

    if [[ ${cert_exists} -eq 0 ]]; then
        # issue the certificate
        "$acme_bin" --set-default-ca --server letsencrypt --force
        local acme_email
        acme_email="$(resolve_xmb_env ACME_EMAIL)"
        [[ -n "${acme_email}" ]] && "$acme_bin" --register-account -m "${acme_email}" > /dev/null 2>&1
        local listen_flag
        listen_flag="$(acme_listen_flag)"
        local -a acme_listen_args=()
        [[ -n "${listen_flag}" ]] && acme_listen_args=("${listen_flag}")
        "$acme_bin" --issue -d "${domain}" "${acme_listen_args[@]}" --standalone --httpport "${WebPort}" --force
        if [ $? -ne 0 ]; then
            echo -e "${red}Issuing certificate failed, please check logs.${plain}"
            rm -rf "${acme_home}/.acme.sh/${domain}" "${acme_home}/.acme.sh/${domain}_ecc"
            systemctl start xmb 2> /dev/null || rc-service xmb start 2> /dev/null
            return 1
        else
            echo -e "${green}Issuing certificate succeeded, installing certificates...${plain}"
        fi
    else
        echo -e "${green}Using existing certificate, installing certificates...${plain}"
    fi

    # Setup reload command
    reloadCmd="systemctl restart xmb || rc-service xmb restart"
    echo -e "${green}Default --reloadcmd for ACME is: ${yellow}systemctl restart xmb || rc-service xmb restart${plain}"
    echo -e "${green}This command will run on every certificate issue and renew.${plain}"
    if [[ "$NONINTERACTIVE" == "1" ]]; then
        setReloadcmd="n"
    else
        read -rp "Would you like to modify --reloadcmd for ACME? (y/n): " setReloadcmd
    fi
    if [[ "$setReloadcmd" == "y" || "$setReloadcmd" == "Y" ]]; then
        echo -e "\n${green}\t1.${plain} Preset: systemctl reload nginx ; systemctl restart xmb"
        echo -e "${green}\t2.${plain} Input your own command"
        echo -e "${green}\t0.${plain} Keep default reloadcmd"
        read -rp "Choose an option: " choice
        case "$choice" in
            1)
                echo -e "${green}Reloadcmd is: systemctl reload nginx ; systemctl restart xmb${plain}"
                reloadCmd="systemctl reload nginx ; systemctl restart xmb"
                ;;
            2)
                echo -e "${yellow}It's recommended to put xmb restart at the end${plain}"
                read -rp "Please enter your custom reloadcmd: " reloadCmd
                echo -e "${green}Reloadcmd is: ${reloadCmd}${plain}"
                ;;
            *)
                echo -e "${green}Keeping default reloadcmd${plain}"
                ;;
        esac
    fi

    # install the certificate
    local installOutput=""
    installOutput=$("$acme_bin" --installcert --force -d "${domain}" \
        --key-file "${certPath}/privkey.pem" \
        --fullchain-file "${certPath}/fullchain.pem" --reloadcmd "${reloadCmd}" 2>&1)
    local installRc=$?
    echo "${installOutput}"

    local installWroteFiles=0
    if echo "${installOutput}" | grep -q "Installing key to:" && echo "${installOutput}" | grep -q "Installing full chain to:"; then
        installWroteFiles=1
    fi

    if [[ -f "${certPath}/privkey.pem" && -f "${certPath}/fullchain.pem" && (${installRc} -eq 0 || ${installWroteFiles} -eq 1) ]]; then
        echo -e "${green}Installing certificate succeeded, enabling auto renew...${plain}"
    else
        echo -e "${red}Installing certificate failed, exiting.${plain}"
        if [[ ${cert_exists} -eq 0 ]]; then
            rm -rf "${acme_home}/.acme.sh/${domain}" "${acme_home}/.acme.sh/${domain}_ecc"
        fi
        systemctl start xmb 2> /dev/null || rc-service xmb start 2> /dev/null
        return 1
    fi

    # enable auto-renew
    "$acme_bin" --upgrade --auto-upgrade
    if [ $? -ne 0 ]; then
        echo -e "${yellow}Auto renew setup had issues, certificate details:${plain}"
        ls -lah "${certPath}/"
        # Secure permissions: private key readable only by owner
        chmod 600 "${certPath}/privkey.pem" 2> /dev/null
        chmod 644 "${certPath}/fullchain.pem" 2> /dev/null
    else
        echo -e "${green}Auto renew succeeded, certificate details:${plain}"
        ls -lah "${certPath}/"
        # Secure permissions: private key readable only by owner
        chmod 600 "${certPath}/privkey.pem" 2> /dev/null
        chmod 644 "${certPath}/fullchain.pem" 2> /dev/null
    fi

    # start panel
    systemctl start xmb 2> /dev/null || rc-service xmb start 2> /dev/null

    # Prompt user to set panel paths after successful certificate installation
    if [[ "$NONINTERACTIVE" == "1" ]]; then
        setPanel="y"
    else
        read -rp "Would you like to set this certificate for the panel? (y/n): " setPanel
    fi
    if [[ "$setPanel" == "y" || "$setPanel" == "Y" ]]; then
        local webCertFile="${certPath}/fullchain.pem"
        local webKeyFile="${certPath}/privkey.pem"

        if [[ -f "$webCertFile" && -f "$webKeyFile" ]]; then
            "${xmb_folder}/xmb" cert -webCert "$webCertFile" -webCertKey "$webKeyFile"
            echo -e "${green}Certificate paths set for the panel${plain}"
            echo -e "${green}Certificate File: $webCertFile${plain}"
            echo -e "${green}Private Key File: $webKeyFile${plain}"
            echo ""
            echo -e "${green}Access URL: https://${domain}:${existing_port}/${existing_webBasePath}${plain}"
            echo -e "${yellow}Panel will restart to apply SSL certificate...${plain}"
            systemctl restart xmb 2> /dev/null || rc-service xmb restart 2> /dev/null
        else
            echo -e "${red}Error: Certificate or private key file not found for domain: $domain.${plain}"
        fi
    else
        echo -e "${yellow}Skipping panel path setting.${plain}"
    fi

    return 0
}

# Reusable interactive SSL setup (domain or IP)
# Sets global `SSL_HOST` to the chosen domain/IP for Access URL usage
prompt_and_setup_ssl() {
    local panel_port="$1"
    local web_base_path="$2"
    local server_ip="$3"

    local ssl_choice=""
    SSL_SCHEME="https"

    echo -e "${yellow}Choose SSL certificate setup method:${plain}"
    echo -e "${green}1.${plain} Let's Encrypt for Domain (90-day validity, auto-renews)"
    echo -e "${green}2.${plain} Let's Encrypt for IP Address (6-day validity, auto-renews)"
    echo -e "${green}3.${plain} Custom SSL Certificate (Path to existing files)"
    echo -e "${green}4.${plain} Skip SSL (advanced — behind reverse proxy / SSH tunnel only)"
    echo -e "${blue}Note:${plain} Options 1 & 2 require port 80 open. Option 3 requires manual paths."
    echo -e "${blue}Note:${plain} Option 4 serves the panel over plain HTTP — only safe behind nginx/Caddy or an SSH tunnel."
    if [[ "$NONINTERACTIVE" == "1" ]]; then
        local ssl_mode
        ssl_mode="$(resolve_xmb_env SSL_MODE none)"
        case "${ssl_mode}" in
            domain) ssl_choice="1" ;;
            ip) ssl_choice="2" ;;
            none | "") ssl_choice="4" ;;
            *)
                echo -e "${yellow}Unknown XMB_SSL_MODE='${ssl_mode}', defaulting to none (HTTP).${plain}"
                ssl_choice="4"
                ;;
        esac
    else
        read -rp "Choose an option (default 2 for IP): " ssl_choice
        ssl_choice="${ssl_choice// /}" # Trim whitespace

        # Default to 2 (IP cert) if input is empty or invalid (not 1, 3 or 4)
        if [[ "$ssl_choice" != "1" && "$ssl_choice" != "3" && "$ssl_choice" != "4" ]]; then
            ssl_choice="2"
        fi
    fi

    case "$ssl_choice" in
        1)
            # User chose Let's Encrypt domain option
            echo -e "${green}Using Let's Encrypt for domain certificate...${plain}"
            if ssl_cert_issue; then
                local cert_domain="${SSL_ISSUED_DOMAIN}"
                if [[ -z "${cert_domain}" ]]; then
                    cert_domain=$(~/.acme.sh/acme.sh --list 2> /dev/null | tail -1 | awk '{print $1}')
                fi

                if [[ -n "${cert_domain}" ]]; then
                    SSL_HOST="${cert_domain}"
                    echo -e "${green}✓ SSL certificate configured successfully with domain: ${cert_domain}${plain}"
                else
                    echo -e "${yellow}SSL setup may have completed, but domain extraction failed${plain}"
                    SSL_HOST="${server_ip}"
                fi
            else
                echo -e "${red}SSL certificate setup failed for domain mode.${plain}"
                SSL_HOST="${server_ip}"
            fi
            ;;
        2)
            # User chose Let's Encrypt IP certificate option
            echo -e "${green}Using Let's Encrypt for IP certificate (shortlived profile)...${plain}"

            # Confirm the auto-detected IP before issuing for it: with asymmetric
            # routing / multi-WAN the echo services can return a transit address.
            if [[ "$NONINTERACTIVE" != "1" ]]; then
                local ip_confirm=""
                read -rp "Is ${server_ip} the correct incoming public IPv4 address for this server? [Default y]: " ip_confirm
                if [[ -n "$ip_confirm" && "$ip_confirm" != "y" && "$ip_confirm" != "Y" ]]; then
                    server_ip=""
                    while [[ -z "$server_ip" ]]; do
                        read -rp "Please enter your server's public IPv4 address: " server_ip
                        server_ip="${server_ip// /}"
                        if [[ ! "$server_ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
                            echo -e "${red}Invalid IPv4 address. Please try again.${plain}"
                            server_ip=""
                        fi
                    done
                fi
            fi

            # Ask for optional IPv6
            local ipv6_addr=""
            prompt_or_default ipv6_addr "Do you have an IPv6 address to include? (leave empty to skip): " "" XMB_SSL_IPV6
            ipv6_addr="${ipv6_addr// /}" # Trim whitespace

            # Stop panel if running (port 80 needed)
            systemctl stop xmb > /dev/null 2>&1

            setup_ip_certificate "${server_ip}" "${ipv6_addr}"
            if [ $? -eq 0 ]; then
                SSL_HOST="${server_ip}"
                echo -e "${green}✓ Let's Encrypt IP certificate configured successfully${plain}"
            else
                echo -e "${red}✗ IP certificate setup failed. Please check port 80 is open.${plain}"
                SSL_HOST="${server_ip}"
            fi
            ;;
        3)
            # User chose Custom Paths (User Provided) option
            echo -e "${green}Using custom existing certificate...${plain}"
            local custom_cert=""
            local custom_key=""
            local custom_domain=""

            # 3.1 Request Domain to compose Panel URL later
            read -rp "Please enter domain name certificate issued for: " custom_domain
            custom_domain="${custom_domain// /}" # Remove spaces

            # 3.2 Loop for Certificate Path
            while true; do
                read -rp "Input certificate path (keywords: .crt / fullchain): " custom_cert
                # Strip quotes if present
                custom_cert=$(echo "$custom_cert" | tr -d '"' | tr -d "'")

                if [[ -f "$custom_cert" && -r "$custom_cert" && -s "$custom_cert" ]]; then
                    break
                elif [[ ! -f "$custom_cert" ]]; then
                    echo -e "${red}Error: File does not exist! Try again.${plain}"
                elif [[ ! -r "$custom_cert" ]]; then
                    echo -e "${red}Error: File exists but is not readable (check permissions)!${plain}"
                else
                    echo -e "${red}Error: File is empty!${plain}"
                fi
            done

            # 3.3 Loop for Private Key Path
            while true; do
                read -rp "Input private key path (keywords: .key / privatekey): " custom_key
                # Strip quotes if present
                custom_key=$(echo "$custom_key" | tr -d '"' | tr -d "'")

                if [[ -f "$custom_key" && -r "$custom_key" && -s "$custom_key" ]]; then
                    break
                elif [[ ! -f "$custom_key" ]]; then
                    echo -e "${red}Error: File does not exist! Try again.${plain}"
                elif [[ ! -r "$custom_key" ]]; then
                    echo -e "${red}Error: File exists but is not readable (check permissions)!${plain}"
                else
                    echo -e "${red}Error: File is empty!${plain}"
                fi
            done

            # 3.4 Apply Settings via xmb binary
            ${xmb_folder}/xmb cert -webCert "$custom_cert" -webCertKey "$custom_key" > /dev/null 2>&1

            # Set SSL_HOST for composing Panel URL
            if [[ -n "$custom_domain" ]]; then
                SSL_HOST="$custom_domain"
            else
                SSL_HOST="${server_ip}"
            fi

            echo -e "${green}✓ Custom certificate paths applied.${plain}"
            echo -e "${yellow}Note: You are responsible for renewing these files externally.${plain}"

            systemctl restart xmb > /dev/null 2>&1 || rc-service xmb restart > /dev/null 2>&1
            ;;
        4)
            echo ""
            echo -e "${red}⚠ Panel will be installed WITHOUT SSL/TLS.${plain}"
            echo -e "${yellow}Login credentials and cookies will travel as plain HTTP.${plain}"
            echo -e "${yellow}Only safe when:${plain}"
            echo -e "${yellow}  • A reverse proxy (nginx, Caddy, Traefik) terminates TLS for you, or${plain}"
            echo -e "${yellow}  • You access the panel exclusively via SSH tunnel${plain}"
            echo ""

            SSL_SCHEME="http"
            SSL_HOST="${server_ip}"

            local bind_local=""
            if [[ "$NONINTERACTIVE" == "1" ]]; then
                # Cloud images must stay reachable on their public interface.
                bind_local="n"
            else
                read -rp "Bind the panel to 127.0.0.1 only? (recommended — forces SSH tunnel / reverse-proxy access) [y/N]: " bind_local
            fi
            if [[ "$bind_local" == "y" || "$bind_local" == "Y" ]]; then
                ${xmb_folder}/xmb setting -listenIP "127.0.0.1" > /dev/null 2>&1
                SSL_HOST="127.0.0.1"
                echo -e "${green}✓ Panel bound to 127.0.0.1 only. It is now unreachable from the public internet.${plain}"
                echo ""
                echo -e "${green}SSH Port Forwarding — open the panel from your local machine via:${plain}"
                echo -e "  Standard SSH command:"
                echo -e "  ${yellow}ssh -L 2222:127.0.0.1:${panel_port} root@${server_ip}${plain}"
                echo -e "  If using an SSH key:"
                echo -e "  ${yellow}ssh -i <sshkeypath> -L 2222:127.0.0.1:${panel_port} root@${server_ip}${plain}"
                echo -e "  Then open in your browser:"
                echo -e "  ${yellow}http://localhost:2222/${web_base_path}${plain}"
                echo ""
                echo -e "${yellow}Alternative: point a reverse proxy (nginx/Caddy) at 127.0.0.1:${panel_port} and let it terminate TLS.${plain}"
            else
                echo -e "${yellow}Panel will listen on all interfaces over plain HTTP. Make sure something else is terminating TLS in front of it.${plain}"
            fi

            systemctl restart xmb > /dev/null 2>&1 || rc-service xmb restart > /dev/null 2>&1
            echo -e "${green}✓ SSL setup skipped.${plain}"
            ;;
        *)
            echo -e "${red}Invalid option. Skipping SSL setup.${plain}"
            SSL_HOST="${server_ip}"
            ;;
    esac
}

config_after_install() {
    local settings existing_webBasePath
    if ! settings=$("${xmb_folder}/xmb" setting -show true) ||
        ! existing_webBasePath=$(printf '%s\n' "$settings" | awk '
            /^get .* failed, error info:/ { failed = 1 }
            /^hasDefaultCredential: (true|false)$/ { credentials++ }
            /^port: [0-9]+$/ { ports++ }
            /^webBasePath:/ { paths++; sub(/^webBasePath: ?/, ""); path = $0 }
            END {
                if (failed || credentials != 1 || ports != 1 || paths != 1 || (path != "" && path !~ /^\//)) exit 1
                print path
            }'); then
        echo "Unable to read panel settings; existing settings were left unchanged." >&2
        return 1
    fi
    existing_webBasePath=${existing_webBasePath#/}
    local existing_hasDefaultCredential=$(printf '%s\n' "$settings" | awk '/^hasDefaultCredential: / {print $2}')
    local existing_port=$(printf '%s\n' "$settings" | awk '/^port: / {print $2}')
    # Properly detect empty cert by checking if cert: line exists and has content after it
    local existing_cert=$(${xmb_folder}/xmb setting -getCert true | grep 'cert:' | awk -F': ' '{print $2}' | tr -d '[:space:]')
    local URL_lists=(
        "https://api4.ipify.org"
        "https://ipv4.icanhazip.com"
        "https://v4.api.ipinfo.io/ip"
        "https://ipv4.myexternalip.com/raw"
        "https://4.ident.me"
        "https://check-host.net/ip"
    )
    local server_ip=""
    for ip_address in "${URL_lists[@]}"; do
        local response=$(curl -s -w "\n%{http_code}" --max-time 3 "${ip_address}" 2> /dev/null)
        local http_code=$(echo "$response" | tail -n1)
        local ip_result=$(echo "$response" | head -n-1 | tr -d '[:space:]"')
        if [[ "${http_code}" == "200" && "${ip_result}" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
            server_ip="${ip_result}"
            break
        fi
    done

    if [[ -z "$server_ip" ]]; then
        if [[ "$NONINTERACTIVE" == "1" ]]; then
            # Panel binds 0.0.0.0 regardless; the IP is only used to compose the
            # displayed access URL. Fall back to XMB_SERVER_IP / XUI_SERVER_IP or leave blank.
            server_ip="$(resolve_xmb_env SERVER_IP)"
        else
            echo -e "${yellow}Could not auto-detect server IP from any provider.${plain}"
            while [[ -z "$server_ip" ]]; do
                read -rp "Please enter your server's public IPv4 address: " server_ip
                server_ip="${server_ip// /}"
                if [[ ! "$server_ip" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
                    echo -e "${red}Invalid IPv4 address. Please try again.${plain}"
                    server_ip=""
                fi
            done
        fi
    fi

    if [[ -z "$existing_webBasePath" ]]; then
        if [[ "$existing_hasDefaultCredential" == "true" ]]; then
            local config_webBasePath config_username config_password
            config_webBasePath="$(resolve_xmb_env WEB_BASE_PATH)"
            [[ -n "$config_webBasePath" ]] || config_webBasePath="$(gen_random_string 18)"
            config_username="$(resolve_xmb_env USERNAME)"
            [[ -n "$config_username" ]] || config_username="$(gen_random_string 10)"
            config_password="$(resolve_xmb_env PASSWORD)"
            [[ -n "$config_password" ]] || config_password="$(gen_random_string 10)"
            local config_port=""

            local db_label="SQLite (/etc/xmb/xmb.db)"
            echo ""
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${green}     Database Selection                    ${plain}"
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "  1) SQLite     (default — recommended for < 500 clients)"
            echo -e "  2) PostgreSQL (recommended for high client counts / many nodes)"
            if [[ "$NONINTERACTIVE" == "1" ]]; then
                local db_type_env
                db_type_env="$(resolve_xmb_env DB_TYPE sqlite | tr '[:upper:]' '[:lower:]')"
                case "$db_type_env" in
                    postgres | postgresql | pg) db_choice="2" ;;
                    *) db_choice="1" ;;
                esac
            else
                read -rp "Choose [1]: " db_choice
                db_choice="${db_choice:-1}"
            fi
            if [[ "$db_choice" == "2" ]]; then
                local xmb_env_file
                xmb_env_file=$(xmb_env_file_path)

                local xmb_dsn=""
                local pg_mode=""
                local pg_local_installed=0
                while [[ -z "$xmb_dsn" ]]; do
                    if [[ "$NONINTERACTIVE" == "1" ]]; then
                        local db_dsn_env
                        db_dsn_env="$(resolve_xmb_env DB_DSN)"
                        if [[ -n "${db_dsn_env}" ]]; then
                            xmb_dsn="${db_dsn_env}"
                            db_label="PostgreSQL (external)"
                            break
                        fi
                        echo -e "${yellow}Installing PostgreSQL locally (non-interactive)...${plain}"
                        local pg_cred_file
                        pg_cred_file=$(mktemp 2> /dev/null) || pg_cred_file=$(mktemp -t xmb-pg-creds.XXXXXXXX)
                        if [[ -n "${pg_cred_file}" ]] && xmb_dsn=$(PG_CRED_FILE="${pg_cred_file}" install_postgres_local); then
                            pg_local_installed=1
                            if [[ -r "${pg_cred_file}" ]]; then
                                # shellcheck disable=SC1090
                                source "${pg_cred_file}"
                            fi
                            rm -f "${pg_cred_file}"
                            db_label="PostgreSQL (${PG_USER}@${PG_HOST}:${PG_PORT}/${PG_DB})"
                            break
                        fi
                        rm -f "${pg_cred_file}"
                        echo -e "${red}PostgreSQL installation failed in non-interactive mode; aborting.${plain}"
                        echo -e "${yellow}Set XMB_DB_DSN (or XUI_DB_DSN) to use an existing server, or XMB_DB_TYPE=sqlite.${plain}"
                        exit 1
                    fi
                    echo ""
                    echo -e "  1) Install PostgreSQL locally and create a dedicated user/db (recommended)"
                    echo -e "  2) Use an existing PostgreSQL server (enter DSN)"
                    read -rp "Choose [1]: " pg_mode
                    pg_mode="${pg_mode:-1}"
                    if [[ "$pg_mode" == "2" ]]; then
                        while [[ -z "$xmb_dsn" ]]; do
                            read -rp "Enter PostgreSQL DSN (postgres://user:pass@host:port/dbname?sslmode=disable): " xmb_dsn
                            xmb_dsn="${xmb_dsn// /}"
                        done
                        db_label="PostgreSQL (external)"
                    else
                        echo -e "${yellow}Installing PostgreSQL — this may take a moment...${plain}"
                        local pg_cred_file
                        pg_cred_file=$(mktemp 2> /dev/null) || pg_cred_file=$(mktemp -t xmb-pg-creds.XXXXXXXX)
                        if [[ -z "${pg_cred_file}" ]]; then
                            echo -e "${red}Failed to create temporary credentials file.${plain}"
                            xmb_dsn=""
                            continue
                        fi
                        if xmb_dsn=$(PG_CRED_FILE="${pg_cred_file}" install_postgres_local); then
                            pg_local_installed=1
                            if [[ -r "${pg_cred_file}" ]]; then
                                # shellcheck disable=SC1090
                                source "${pg_cred_file}"
                            fi
                            rm -f "${pg_cred_file}"
                            db_label="PostgreSQL (${PG_USER}@${PG_HOST}:${PG_PORT}/${PG_DB})"
                        else
                            rm -f "${pg_cred_file}"
                            echo ""
                            echo -e "${red}PostgreSQL installation failed.${plain}"
                            echo -e "  1) Retry local install"
                            echo -e "  2) Enter an external DSN instead"
                            echo -e "  3) Abort install"
                            echo -e "  4) Fall back to SQLite"
                            read -rp "Choose [1]: " pg_fail
                            pg_fail="${pg_fail:-1}"
                            case "$pg_fail" in
                                2) pg_mode="2" ;;
                                3)
                                    echo -e "${red}Install aborted.${plain}"
                                    exit 1
                                    ;;
                                4)
                                    db_choice="1"
                                    xmb_dsn=""
                                    break
                                    ;;
                                *) xmb_dsn="" ;;
                            esac
                        fi
                    fi
                done
                if [[ -n "$xmb_dsn" ]]; then
                    write_postgres_env_file "$xmb_env_file" "$xmb_dsn"
                    export XMB_DB_TYPE=postgres
                    export XMB_DB_DSN="${xmb_dsn}"
                    export XUI_DB_TYPE=postgres
                    export XUI_DB_DSN="${xmb_dsn}"
                    ensure_pg_client || echo -e "${yellow}⚠ Could not install pg_dump/pg_restore. In-panel database backup/restore will be unavailable until you install the postgresql-client package.${plain}"
                fi
            fi

            if [[ "$NONINTERACTIVE" == "1" ]]; then
                local panel_port_env
                panel_port_env="$(resolve_xmb_env PANEL_PORT)"
                if [[ -n "${panel_port_env}" ]]; then
                    config_port="${panel_port_env}"
                    echo -e "${yellow}Your Panel Port is: ${config_port}${plain}"
                else
                    config_port=$(shuf -i 1024-62000 -n 1)
                    echo -e "${yellow}Generated random port: ${config_port}${plain}"
                fi
            else
                read -rp "Would you like to customize the Panel Port settings? (If not, a random port will be applied) [y/n]: " config_confirm
                if [[ "${config_confirm}" == "y" || "${config_confirm}" == "Y" ]]; then
                    read -rp "Please set up the panel port: " config_port
                    echo -e "${yellow}Your Panel Port is: ${config_port}${plain}"
                else
                    config_port=$(shuf -i 1024-62000 -n 1)
                    echo -e "${yellow}Generated random port: ${config_port}${plain}"
                fi
            fi

            ${xmb_folder}/xmb setting -username "${config_username}" -password "${config_password}" -port "${config_port}" -webBasePath "${config_webBasePath}"

            echo ""
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${green}     SSL Certificate Setup (RECOMMENDED)   ${plain}"
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${yellow}SSL is strongly recommended. Skip only if a reverse proxy${plain}"
            echo -e "${yellow}or SSH tunnel handles TLS for you.${plain}"
            echo -e "${yellow}Let's Encrypt now supports both domains and IP addresses!${plain}"
            echo ""

            prompt_and_setup_ssl "${config_port}" "${config_webBasePath}" "${server_ip}"

            # Retrieve the API token for display
            local config_apiToken=$(${xmb_folder}/xmb setting -getApiToken true | grep -Eo 'apiToken: .+' | awk '{print $2}')

            # Display final credentials and access information
            echo ""
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${green}     Panel Installation Complete!         ${plain}"
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${green}Username:    ${config_username}${plain}"
            echo -e "${green}Password:    ${config_password}${plain}"
            echo -e "${green}Port:        ${config_port}${plain}"
            echo -e "${green}WebBasePath: ${config_webBasePath}${plain}"
            echo -e "${green}Database:    ${db_label}${plain}"
            echo -e "${green}Access URL:  ${SSL_SCHEME}://${SSL_HOST}:${config_port}/${config_webBasePath}${plain}"
            echo -e "${green}API Token:   ${config_apiToken}${plain}"
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${yellow}⚠ IMPORTANT: Save these credentials securely!${plain}"
            if [[ "$SSL_SCHEME" == "https" ]]; then
                echo -e "${yellow}⚠ SSL Certificate: Enabled and configured${plain}"
            else
                echo -e "${yellow}⚠ SSL Certificate: Skipped — panel is HTTP-only. Use a reverse proxy or SSH tunnel.${plain}"
            fi

            if [[ "$db_choice" == "2" ]]; then
                echo ""
                echo -e "${green}PostgreSQL backup & restore is built into the panel:${plain}"
                echo -e "  ${blue}${SSL_SCHEME}://${SSL_HOST}:${config_port}/${config_webBasePath}${plain} → Backup & Restore"
                echo -e "${yellow}  Back Up downloads a pg_dump .dump file; Restore reloads it via pg_restore.${plain}"
            fi

            if [[ "$db_choice" == "2" && "$pg_local_installed" == "1" ]]; then
                echo ""
                echo -e "${green}═══════════════════════════════════════════${plain}"
                echo -e "${green}     PostgreSQL Credentials               ${plain}"
                echo -e "${green}═══════════════════════════════════════════${plain}"
                echo -e "${green}DB Name:    ${PG_DB}${plain}"
                echo -e "${green}Username:   ${PG_USER}${plain}"
                echo -e "${green}Password:   ${PG_PASS}${plain}"
                echo -e "${green}Host:       ${PG_HOST}${plain}"
                echo -e "${green}Port:       ${PG_PORT}${plain}"
                echo -e "${green}DSN:        ${xmb_dsn}${plain}"
                echo -e "${green}Env file:   ${xmb_env_file}${plain}"
                echo -e "${green}-------------------------------------------${plain}"
                echo -e "${green}Connect from this server:${plain}"
                echo -e "  ${blue}sudo -u postgres psql -d ${PG_DB}${plain}      (as the postgres superuser)"
                echo -e "  ${blue}PGPASSWORD='${PG_PASS}' psql -h ${PG_HOST} -p ${PG_PORT} -U ${PG_USER} -d ${PG_DB}${plain}"
                echo -e "${green}═══════════════════════════════════════════${plain}"
                echo -e "${yellow}⚠ The panel reads these credentials from ${xmb_env_file}.${plain}"
                echo -e "${yellow}⚠ Save the password — it is not stored anywhere else in plain text.${plain}"
                unset PG_USER PG_PASS PG_HOST PG_PORT PG_DB
            fi

            # Persist a machine-parseable credentials file for cloud-init / MOTD.
            : "${SSL_SCHEME:=https}"
            : "${SSL_HOST:=${server_ip}}"
            local db_type_out="sqlite"
            [[ "$db_choice" == "2" ]] && db_type_out="postgres"
            write_install_result "${config_username}" "${config_password}" "${config_port}" \
                "${config_webBasePath}" "${SSL_SCHEME}" "${SSL_HOST}" "${config_apiToken}" "${db_type_out}"
        else
            local config_webBasePath=$(gen_random_string 18)
            echo -e "${yellow}WebBasePath is missing or too short. Generating a new one...${plain}"
            ${xmb_folder}/xmb setting -webBasePath "${config_webBasePath}"
            echo -e "${green}New WebBasePath: ${config_webBasePath}${plain}"

            # If the panel is already installed but no certificate is configured, prompt for SSL now
            if [[ -z "${existing_cert}" ]]; then
                echo ""
                echo -e "${green}═══════════════════════════════════════════${plain}"
                echo -e "${green}     SSL Certificate Setup (RECOMMENDED)   ${plain}"
                echo -e "${green}═══════════════════════════════════════════${plain}"
                echo -e "${yellow}Let's Encrypt now supports both domains and IP addresses!${plain}"
                echo ""
                prompt_and_setup_ssl "${existing_port}" "${config_webBasePath}" "${server_ip}"
                echo -e "${green}Access URL:  ${SSL_SCHEME}://${SSL_HOST}:${existing_port}/${config_webBasePath}${plain}"
            else
                # If a cert already exists, just show the access URL
                echo -e "${green}Access URL: https://${server_ip}:${existing_port}/${config_webBasePath}${plain}"
            fi
        fi
    else
        if [[ "$existing_hasDefaultCredential" == "true" ]]; then
            local config_username config_password
            config_username="$(resolve_xmb_env USERNAME)"
            [[ -n "$config_username" ]] || config_username="$(gen_random_string 10)"
            config_password="$(resolve_xmb_env PASSWORD)"
            [[ -n "$config_password" ]] || config_password="$(gen_random_string 10)"

            echo -e "${yellow}Default credentials detected. Security update required...${plain}"
            ${xmb_folder}/xmb setting -username "${config_username}" -password "${config_password}"
            echo -e "Generated new random login credentials:"
            echo -e "###############################################"
            echo -e "${green}Username: ${config_username}${plain}"
            echo -e "${green}Password: ${config_password}${plain}"
            echo -e "###############################################"

            # Persist a machine-parseable credentials file for cloud-init / MOTD.
            local config_apiToken db_type_out
            config_apiToken=$(${xmb_folder}/xmb setting -getApiToken true | grep -Eo 'apiToken: .+' | awk '{print $2}')
            : "${SSL_SCHEME:=https}"
            : "${SSL_HOST:=${server_ip}}"
            db_type_out="$(resolve_xmb_env DB_TYPE sqlite)"
            write_install_result "${config_username}" "${config_password}" "${existing_port}" \
                "${existing_webBasePath}" "${SSL_SCHEME}" "${SSL_HOST}" "${config_apiToken}" "${db_type_out}"
        else
            echo -e "${green}Username, Password, and WebBasePath are properly set.${plain}"
        fi

        # Existing install: if no cert configured, prompt user for SSL setup
        # Properly detect empty cert by checking if cert: line exists and has content after it
        existing_cert=$(${xmb_folder}/xmb setting -getCert true | grep 'cert:' | awk -F': ' '{print $2}' | tr -d '[:space:]')
        if [[ -z "$existing_cert" ]]; then
            echo ""
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${green}     SSL Certificate Setup (RECOMMENDED)   ${plain}"
            echo -e "${green}═══════════════════════════════════════════${plain}"
            echo -e "${yellow}Let's Encrypt now supports both domains and IP addresses!${plain}"
            echo ""
            prompt_and_setup_ssl "${existing_port}" "${existing_webBasePath}" "${server_ip}"
            echo -e "${green}Access URL:  ${SSL_SCHEME}://${SSL_HOST}:${existing_port}/${existing_webBasePath}${plain}"
        else
            echo -e "${green}SSL certificate already configured. No action needed.${plain}"
        fi
    fi

    ${xmb_folder}/xmb migrate
}

xmb_env_file_path() {
    printf '/etc/default/xmb\n'
}

write_postgres_env_file() {
    local envfile="$1" dsn="$2" temp prev_umask
    if [[ -L "$envfile" ]]; then
        envfile=$(readlink -f -- "$envfile") || return 1
    fi
    install -d -m 755 "$(dirname "$envfile")" || return 1
    prev_umask=$(umask)
    umask 077
    temp=$(mktemp "${envfile}.XXXXXX") || {
        umask "$prev_umask"
        return 1
    }
    if [[ -e "$envfile" ]]; then
        awk '!/^[[:space:]]*(export[[:space:]]+)?(XMB|XUI)_DB_(TYPE|DSN)=/' "$envfile" > "$temp" || {
            rm -f -- "$temp"
            umask "$prev_umask"
            return 1
        }
    fi
    {
        echo "XMB_DB_TYPE=postgres"
        echo "XMB_DB_DSN=${dsn}"
        echo "XUI_DB_TYPE=postgres"
        echo "XUI_DB_DSN=${dsn}"
    } >> "$temp" || {
        rm -f -- "$temp"
        umask "$prev_umask"
        return 1
    }
    chmod 600 "$temp" && mv -f -- "$temp" "$envfile" || {
        rm -f -- "$temp"
        umask "$prev_umask"
        return 1
    }
    umask "$prev_umask"
}

sync_legacy_db_env_for_cli() {
    local db_type db_dsn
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

load_xmb_env() {
    local envfile="${1:-}"
    [[ -n "$envfile" ]] || envfile=$(xmb_env_file_path)
    if [[ -r "$envfile" ]]; then
        set -a
        # shellcheck disable=SC1090
        source "$envfile"
        set +a
    fi
    sync_legacy_db_env_for_cli
}

# Delegate only to releases that can honor and persist the administrator's choice.
setup_fail2ban() {
    if [[ ! -x /usr/bin/xmb ]] || ! grep -Fq 'setup_fail2ban_for_lifecycle()' /usr/bin/xmb; then
        echo -e "${yellow}This release does not support the persistent IP Limit setup policy. Skipping automatic setup.${plain}"
        return 0
    fi
    local rc=0
    if [[ ${XMB_ENABLE_FAIL2BAN+x} ]]; then
        XUI_ENABLE_FAIL2BAN="${XMB_ENABLE_FAIL2BAN}" /usr/bin/xmb setup-fail2ban "${1:-install}" || rc=$?
    else
        /usr/bin/xmb setup-fail2ban "${1:-install}" || rc=$?
    fi
    if [[ $rc -ne 0 ]]; then
        echo -e "${yellow}Fail2ban setup did not finish. Use the IP Limit menu to check its configuration.${plain}"
    fi
    return 0
}

# Lands a systemd unit file at ${xmb_service}/xmb.service via a temp file +
# atomic mv, so a failed cp/curl or an interrupted mv never leaves a
# truncated unit file at the live path -- systemd would then fail to parse
# it on the next daemon-reload/start. Same pattern already used for
# /usr/bin/xmb elsewhere in this script. source_is_url picks cp (from a
# file already extracted from the release tarball) vs curl (GitHub fallback).
_install_xmb_service_unit() {
    local source="$1"
    local source_is_url="$2"
    local dest="${xmb_service}/xmb.service"
    local temp_file="${dest}.tmp.$$"

    rm -f "$temp_file"
    if [[ "$source_is_url" == "true" ]]; then
        curl -fLRo "$temp_file" "$source" > /dev/null 2>&1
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

download_release() {
    curl --retry 5 --retry-delay 3 --connect-timeout 15 --max-time 600 "$@"
}

# Resolve the newest stable tag from GitHub's /releases/latest redirect. The
# rolling dev-latest pre-release is never reported as "latest" by GitHub.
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
            sed -e "s#/etc/x-ui#/etc/xmb#g" \
                -e "s#/var/log/x-ui#/var/log/xmb#g" \
                -e "s#/usr/local/x-ui#/usr/local/xmb#g" \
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

install_xmb() {

    # Existing installations use the same non-interactive, staged updater as the
    # web panel. Do not re-enter first-install certificate or credential setup.
    if [[ -x "${xmb_folder}/xmb" ]] || [[ "$xmb_folder" == "/usr/local/xmb" && -x "/usr/local/x-ui/x-ui" ]]; then
        local updater update_status
        updater=$(mktemp /tmp/xmb-update.XXXXXX) || exit 1
        if ! curl -fLsS --retry 5 --retry-delay 3 -o "$updater" "${xmb_raw}/main/update.sh"; then
            rm -f "$updater"
            echo "Cannot download the updater; existing installation was left untouched." >&2
            exit 1
        fi
        XMB_UPDATE_TAG="${1:-}" XUI_UPDATE_TAG="${1:-}" XMB_REPO="${xmb_repo}" XUI_REPO="${xmb_repo}" bash "$updater"
        update_status=$?
        rm -f "$updater"
        return "$update_status"
    fi
    if [[ "$xmb_folder" == "/usr/local/xmb" ]]; then
        migrate_legacy_xui "$xmb_folder"
    fi
    cd ${xmb_folder%/xmb}/
    local fail2ban_mode=install
    load_xmb_env

    # Without an explicit version, install the newest stable release. Pass
    # `dev` or `dev-latest` to opt into the rolling per-commit build.
    local requested_tag="${1:-}"
    if [[ -z "$requested_tag" || "$requested_tag" == "latest" ]]; then
        requested_tag=$(resolve_latest_stable_tag) || {
            echo -e "${red}Cannot resolve the latest stable release, please be sure that your server can access GitHub ${plain}"
            exit 1
        }
        echo -e "Latest stable release: ${requested_tag}"
    fi

    # Download resources
    tag_version=$requested_tag
    # The rolling dev channel ships under a fixed, non-semver tag that is
    # force-moved to the latest main commit on every push. Accept `dev` as a
    # convenient alias and skip the numeric floor check for it.
    if [[ "$tag_version" == "dev" || "$tag_version" == "dev-latest" ]]; then
        tag_version="dev-latest"
        echo -e "${yellow}Installing the rolling dev build (tag: dev-latest). This is a per-commit pre-release, not a stable version.${plain}"
    else
        tag_version_numeric=${tag_version#v}
        tag_version="v${tag_version_numeric}"
        min_version="1.0.0"

        if [[ "$(printf '%s\n' "$min_version" "$tag_version_numeric" | sort -V | head -n1)" != "$min_version" ]]; then
            echo -e "${red}Please use a newer version (at least v1.0.0). Exiting installation.${plain}"
            exit 1
        fi
    fi

    url="${xmb_github}/releases/download/${tag_version}/xmb-linux-$(arch).tar.gz"
    echo -e "Beginning to install xmb ${tag_version}"
    curl -fLR --retry 5 --retry-delay 3 --connect-timeout 15 --speed-limit 1 --speed-time 300 -o ${xmb_folder}-linux-$(arch).tar.gz ${url}
    if [[ $? -ne 0 ]]; then
        echo -e "${red}Download xmb ${tag_version} failed, please check if the version exists ${plain}"
        exit 1
    fi
    if [[ ! -s ${xmb_folder}-linux-$(arch).tar.gz ]]; then
        rm ${xmb_folder}-linux-$(arch).tar.gz -f
        echo -e "${red}Downloaded xmb release archive is empty${plain}"
        exit 1
    fi
    local archive="${xmb_folder}-linux-$(arch).tar.gz"
    local release_url="${xmb_github}/releases/download/${tag_version}/xmb-linux-$(arch).tar.gz"
    verify_release_archive "$archive" "$release_url" || {
        echo "Panel archive verification failed." >&2
        exit 1
    }
    local xmb_script_temp="/usr/bin/xmb-temp.$$"
    if ! tar -xOf "$archive" xmb/xmb.sh > "$xmb_script_temp" || [[ ! -s "$xmb_script_temp" ]]; then
        rm -f "$xmb_script_temp"
        echo "The archive does not contain its management script." >&2
        exit 1
    fi

    # Stop xmb service and remove old resources
    if [[ -e ${xmb_folder}/ ]]; then
        systemctl stop xmb
        rm ${xmb_folder}/ -rf
    fi

    # Extract resources and set permissions
    tar zxvf xmb-linux-$(arch).tar.gz
    if [[ $? -ne 0 ]]; then
        rm xmb-linux-$(arch).tar.gz -f
        rm -f "${xmb_script_temp}"
        echo -e "${red}Failed to extract the xmb release archive -- the previous installation has already been removed, so the panel will not start until this is fixed; try running the installer again${plain}"
        exit 1
    fi
    rm xmb-linux-$(arch).tar.gz -f

    cd xmb
    if [[ $? -ne 0 || ! -s xmb ]]; then
        rm -f "${xmb_script_temp}"
        echo -e "${red}Extracted xmb archive is missing the xmb binary -- the previous installation has already been removed, so the panel will not start until this is fixed; try running the installer again${plain}"
        exit 1
    fi
    chmod +x xmb
    chmod +x xmb.sh

    chmod +x xmb bin/xray-linux-amd64
    sha256sum bin/xray-linux-amd64 | awk '{print tolower($1) "  xray-linux-amd64"}' > bin/xray-bundled.sha256
    chmod 644 bin/xray-bundled.sha256
    rm -f -- bin/xray-manual.sha256

    # Update xmb cli and se set permission
    mv -f "${xmb_script_temp}" /usr/bin/xmb
    if [[ $? -ne 0 ]]; then
        rm -f "${xmb_script_temp}"
        echo -e "${red}Failed to install xmb.sh${plain}"
        exit 1
    fi
    chmod +x /usr/bin/xmb
    mkdir -p /var/log/xmb
    config_after_install
    setup_fail2ban "$fail2ban_mode"

    # Etckeeper compatibility
    if [ -d "/etc/.git" ]; then
        if [ -f "/etc/.gitignore" ]; then
            if ! grep -q "xmb/xmb.db" "/etc/.gitignore"; then
                echo "" >> "/etc/.gitignore"
                echo "xmb/xmb.db" >> "/etc/.gitignore"
                echo -e "${green}Added xmb.db to /etc/.gitignore for etckeeper${plain}"
            fi
        else
            echo "xmb/xmb.db" > "/etc/.gitignore"
            echo -e "${green}Created /etc/.gitignore and added xmb.db for etckeeper${plain}"
        fi
    fi

    service_installed=false

    if [ -f "xmb.service" ]; then
        echo -e "${green}Found xmb.service in extracted files, installing...${plain}"
        if _install_xmb_service_unit "xmb.service" "false"; then
            service_installed=true
        fi
    fi

    if [ "$service_installed" = false ] && [ -f "xmb.service.debian" ]; then
        echo -e "${green}Found xmb.service.debian in extracted files, installing...${plain}"
        if _install_xmb_service_unit "xmb.service.debian" "false"; then
            service_installed=true
        fi
    fi

    if [ "$service_installed" = false ]; then
        echo -e "${yellow}Service files not found in tar.gz, downloading from GitHub...${plain}"
        service_unit_url="${xmb_raw}/main/xmb.service.debian"
        if ! _install_xmb_service_unit "$service_unit_url" "true"; then
            echo -e "${red}Failed to install xmb.service from GitHub${plain}"
            exit 1
        fi
        service_installed=true
    fi

    if [ "$service_installed" = true ]; then
        echo -e "${green}Setting up systemd unit...${plain}"
        chown root:root ${xmb_service}/xmb.service > /dev/null 2>&1
        chmod 644 ${xmb_service}/xmb.service > /dev/null 2>&1
        systemctl daemon-reload
        systemctl enable xmb
        systemctl restart xmb
    else
        echo -e "${red}Failed to install xmb.service file${plain}"
        exit 1
    fi

    echo -e "${green}xmb ${tag_version}${plain} installation finished, it is running now..."
    echo -e ""
    echo -e "┌───────────────────────────────────────────────────────┐
│  ${blue}xmb control menu usages (subcommands):${plain}               │
│                                                       │
│  ${blue}xmb${plain}              - Admin Management Script           │
│  ${blue}xmb start${plain}        - Start                             │
│  ${blue}xmb stop${plain}         - Stop                              │
│  ${blue}xmb restart${plain}      - Restart                           │
│  ${blue}xmb status${plain}       - Current Status                    │
│  ${blue}xmb settings${plain}     - Current Settings                  │
│  ${blue}xmb enable${plain}       - Enable Autostart on OS Startup    │
│  ${blue}xmb disable${plain}      - Disable Autostart on OS Startup   │
│  ${blue}xmb log${plain}          - Check logs                        │
│  ${blue}xmb banlog${plain}       - Check Fail2ban ban logs           │
│  ${blue}xmb update${plain}       - Update                            │
│  ${blue}xmb legacy${plain}       - Legacy version                    │
│  ${blue}xmb install${plain}      - Install                           │
│  ${blue}xmb uninstall${plain}    - Uninstall                         │
└───────────────────────────────────────────────────────┘"
}

echo -e "${green}Running...${plain}"
install_base
install_xmb $1
