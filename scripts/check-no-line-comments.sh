#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

awk_scanner='
function is_allowed_directive(trimmed) {
    if (trimmed ~ /^\/\/go:[A-Za-z0-9_]+/) return 1
    if (trimmed ~ /^\/\/ \+build([[:space:]]|$)/) return 1
    if (trimmed ~ /^\/\/export [A-Za-z_][A-Za-z0-9_]*/) return 1
    if (trimmed ~ /^\/\/line /) return 1
    if (trimmed ~ /^\/\/ Code generated .* DO NOT EDIT\.$/) return 1
    if (trimmed ~ /^\/\/\/ <reference /) return 1
    return 0
}

function has_disallowed_line_comment(line,    trimmed, n, i, ch, next_ch, state) {
    trimmed = line
    sub(/^[[:space:]]+/, "", trimmed)
    if (trimmed == "" || is_allowed_directive(trimmed)) {
        return 0
    }
    state = "code"
    n = length(line)
    for (i = 1; i <= n; i++) {
        ch = substr(line, i, 1)
        next_ch = (i < n) ? substr(line, i + 1, 1) : ""
        if (state == "code") {
            if (ch == "\"") {
                state = "dquote"
            } else if (ch == "\x27") {
                state = "squote"
            } else if (ch == "`") {
                state = "bquote"
            } else if (ch == "/" && next_ch == "*") {
                state = "block"
                i++
            } else if (ch == "/" && next_ch == "/") {
                if (i > 1 && substr(line, i - 1, 1) == ":") {
                    i++
                    continue
                }
                if (i > 1 && substr(line, i - 1, 1) == "\\") {
                    continue
                }
                return 1
            }
        } else if (state == "dquote") {
            if (ch == "\\") {
                i++
            } else if (ch == "\"") {
                state = "code"
            }
        } else if (state == "squote") {
            if (ch == "\\") {
                i++
            } else if (ch == "\x27") {
                state = "code"
            }
        } else if (state == "bquote") {
            if (ch == "`") {
                state = "code"
            }
        } else if (state == "block") {
            if (ch == "*" && next_ch == "/") {
                state = "code"
                i++
            }
        }
    }
    return 0
}
'

scan_explicit_files() {
    local status=0 file
    for file in "$@"; do
        [[ -f "$file" ]] || continue
        if ! awk "$awk_scanner"'
            {
                if (has_disallowed_line_comment($0)) {
                    printf "%s:%d: disallowed // line comment: %s\n", FILENAME, FNR, $0 > "/dev/stderr"
                    bad = 1
                }
            }
            END { exit(bad ? 1 : 0) }
        ' "$file"; then
            status=1
        fi
    done
    return "$status"
}

if [[ "${1:-}" == "--files" ]]; then
    shift
    scan_explicit_files "$@"
    exit $?
fi

diff_base="HEAD"
if [[ "${1:-}" == "--base" && -n "${2:-}" ]]; then
    diff_base="$2"
    shift 2
fi

violations=0

check_diff_stream() {
    awk "$awk_scanner"'
        /^\+\+\+ b\// {
            cur_file = substr($0, 7)
            skip_file = (cur_file ~ /^frontend\/src\/generated\// || cur_file ~ /\/node_modules\// || cur_file !~ /\.(go|ts|tsx|js)$/)
            next
        }
        /^@@ / {
            if (match($0, /\+[0-9]+/)) {
                cur_line = substr($0, RSTART + 1, RLENGTH - 1) + 0
            } else {
                cur_line = 0
            }
            next
        }
        /^\+/ {
            if ($0 ~ /^\+\+\+/) next
            if (!skip_file) {
                added = substr($0, 2)
                if (has_disallowed_line_comment(added)) {
                    printf "%s:%d: disallowed // line comment in added code: %s\n", cur_file, cur_line, added > "/dev/stderr"
                    bad = 1
                }
            }
            cur_line++
            next
        }
        /^ / {
            cur_line++
        }
        END { exit(bad ? 1 : 0) }
    '
}

if git rev-parse --verify "$diff_base" >/dev/null 2>&1; then
    if ! git diff -U0 "$diff_base" -- '*.go' '*.ts' '*.tsx' '*.js' | check_diff_stream; then
        violations=1
    fi
else
    if ! git diff --cached -U0 -- '*.go' '*.ts' '*.tsx' '*.js' | check_diff_stream; then
        violations=1
    fi
    if ! git diff -U0 -- '*.go' '*.ts' '*.tsx' '*.js' | check_diff_stream; then
        violations=1
    fi
fi

untracked_files=()
while IFS= read -r ufile; do
    [[ -n "$ufile" ]] || continue
    case "$ufile" in
        frontend/src/generated/* | */node_modules/*) continue ;;
    esac
    untracked_files+=("$ufile")
done < <(git ls-files --others --exclude-standard -- '*.go' '*.ts' '*.tsx' '*.js')

if [[ ${#untracked_files[@]} -gt 0 ]]; then
    if ! scan_explicit_files "${untracked_files[@]}"; then
        violations=1
    fi
fi

if [[ "$violations" -ne 0 ]]; then
    echo "check-no-line-comments: FAILED (remove added // line comments; compiler directives and URLs are allowed)." >&2
    exit 1
fi
