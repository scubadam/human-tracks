#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

FAILED=0
CUSTOM_RULE_COUNT=0

# Load optional local PII pattern overrides without eval/source.
# Environment variables (e.g. from CI secrets) always take precedence.
load_env_file() {
  local file="$1"
  [[ -f "$file" ]] || return 0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    [[ -z "$line" || "$line" =~ ^[[:space:]]*# ]] && continue
    [[ "$line" == *=* ]] || continue
    local key="${line%%=*}"
    local val="${line#*=}"
    key="${key#"${key%%[![:space:]]*}"}"
    key="${key%"${key##*[![:space:]]}"}"
    case "$key" in
      PII_USERS|PII_HOSTS|PII_IPS)
        if [[ -z "${!key:-}" ]]; then
          if [[ "$val" =~ ^\".*\"$ || "$val" =~ ^\'.*\'$ ]]; then
            val="${val:1:${#val}-2}"
          fi
          printf -v "$key" '%s' "$val"
          export "${key?}"
        fi
        ;;
    esac
  done < "$file"
}

load_env_file "${REPO_ROOT}/.pii-patterns.local"
load_env_file "${PII_GUARD_ENV_FILE:-${HOME}/.config/pii-guard/patterns.env}"

# Construct sensitive patterns indirectly so this script never self-matches.
PAT_GH_CLASSIC="gh""p_[A-Za-z0-9]{20,}"
PAT_GH_OAUTH="gh""o_[A-Za-z0-9]{20,}"
PAT_GH_FINE="github_""pat_[A-Za-z0-9_]{20,}"
PAT_GOOGLE_API="AI""za[0-9A-Za-z_-]{35}"
PAT_OPENAI="sk""-[A-Za-z0-9_-]{20,}"
PAT_AWS_KEY="AK""IA[0-9A-Z]{16}"
PAT_PRIVKEY="-----BEGIN [A-Z ]*""PRIVATE KEY-----"
PAT_JWT="ey""J[A-Za-z0-9_-]{20,}\."

PAT_UNIX_HOME="(^|[^A-Za-z0-9._-])/""(home|Users)/[A-Za-z0-9._-]+"
EXCLUDE_GENERIC_HOMES="(/""home/|/""Users/)(nonroot|runner|vscode|devcontainer|git)([^A-Za-z0-9._-]|$)"
PAT_WIN_HOME="[A-Za-z]:\\\\""Users\\\\[A-Za-z0-9._-]+"
PAT_PRIV_192="(^|[^0-9.])192\.""168\.[0-9]{1,3}\.[0-9]{1,3}([^0-9.]|$)"
PAT_TAILSCALE="[A-Za-z0-9-]+\.tail[A-Za-z0-9-]*\.""ts\.net"

escape_ere() {
  printf '%s' "$1" | sed 's/[][\.^$*+?(){}|\\]/\\&/g'
}

# Collect files to inspect (tracked + untracked non-ignored files).
mapfile -d '' FILES < <(git ls-files -z --cached --others --exclude-standard)

if (( ${#FILES[@]} > 0 )); then
  check_pattern() {
    local label="$1"
    local regex="$2"
    local exclude_re="${3:-}"
    local matches
    matches="$(printf '%s\0' "${FILES[@]}" | xargs -0 grep -nIH -E -- "$regex" 2>/dev/null || true)"
    if [[ -n "$exclude_re" && -n "$matches" ]]; then
      matches="$(printf '%s\n' "$matches" | grep -Ev -- "$exclude_re" || true)"
    fi
    if [[ -n "$matches" ]]; then
      echo "FAIL [$label]:"
      echo "$matches"
      FAILED=1
    fi
  }

  # Layer 1: Zero-knowledge structural credential, path, and private-network checks.
  check_pattern "GitHub classic token" "$PAT_GH_CLASSIC"
  check_pattern "GitHub OAuth token" "$PAT_GH_OAUTH"
  check_pattern "GitHub fine-grained token" "$PAT_GH_FINE"
  check_pattern "Google API key" "$PAT_GOOGLE_API"
  check_pattern "API secret key (sk-)" "$PAT_OPENAI"
  check_pattern "AWS access key" "$PAT_AWS_KEY"
  check_pattern "Private key block" "$PAT_PRIVKEY"
  check_pattern "Hardcoded JWT token" "$PAT_JWT"
  check_pattern "User home directory path" "$PAT_UNIX_HOME" "$EXCLUDE_GENERIC_HOMES"
  check_pattern "Windows user home path" "$PAT_WIN_HOME"
  check_pattern "Private LAN IPv4 (192.168.x.x)" "$PAT_PRIV_192"
  check_pattern "Tailscale tailnet domain" "$PAT_TAILSCALE"

  # Layer 2: Secret-driven comma-separated PII lists (never echoed in output).
  check_secret_list() {
    local category="$1"
    local raw_list="$2"
    local mode="$3" # token | ip
    [[ -n "$raw_list" ]] || return 0

    local idx=0
    local item escaped regex matches
    local -a grep_args=(-nIH -E)
    if [[ "$mode" == "token" ]]; then
      grep_args=(-nIH -i -E)
    fi

    local -a items=()
    IFS=',' read -r -a items <<< "$raw_list"
    for item in "${items[@]}"; do
      item="${item#"${item%%[![:space:]]*}"}"
      item="${item%"${item##*[![:space:]]}"}"
      [[ -z "$item" ]] && continue
      idx=$((idx + 1))
      CUSTOM_RULE_COUNT=$((CUSTOM_RULE_COUNT + 1))

      if [[ "${GITHUB_ACTIONS:-}" == "true" ]]; then
        printf '::add-mask::%s\n' "$item"
      fi

      escaped="$(escape_ere "$item")"
      if [[ "$mode" == "ip" ]]; then
        if [[ "$item" == *. ]]; then
          regex="(^|[^0-9.])${escaped}[0-9]{1,3}([^0-9]|$)"
        else
          regex="(^|[^0-9.])${escaped}([^0-9.]|$)"
        fi
      else
        regex="(^|[^A-Za-z0-9])${escaped}([^A-Za-z0-9]|$)"
      fi

      matches="$(printf '%s\0' "${FILES[@]}" | xargs -0 grep "${grep_args[@]}" -- "$regex" 2>/dev/null || true)"
      if [[ -n "$matches" ]]; then
        echo "FAIL [${category} secret pattern #${idx}]:"
        echo "$matches" | awk -F: '{print "  " $1 ":" $2}'
        FAILED=1
      fi
    done
  }

  check_secret_list "PII_USERS" "${PII_USERS:-}" "token"
  check_secret_list "PII_HOSTS" "${PII_HOSTS:-}" "token"
  check_secret_list "PII_IPS" "${PII_IPS:-}" "ip"
fi

# Layer 3: Verify git commit authors/emails (GitHub noreply / Dependabot bot only).
if git rev-parse --verify HEAD >/dev/null 2>&1; then
  ALLOWED_EMAIL_RE='^(([0-9]+\+)?[A-Za-z0-9_.-]+(\[bot\])?@users\.noreply\.github\.com|noreply@github\.com)$'
  while IFS= read -r email; do
    if [[ -n "$email" && ! "$email" =~ $ALLOWED_EMAIL_RE ]]; then
      echo "FAIL [Commit email policy]: unexpected commit email '$email' (must be GitHub noreply)"
      FAILED=1
    fi
  done < <(git log --format='%ae%n%ce' | sort -u)
fi

if (( FAILED != 0 )); then
  echo "Hygiene check FAILED."
  exit 1
fi

echo "Hygiene check PASSED (${#FILES[@]} files scanned, ${CUSTOM_RULE_COUNT} custom PII secret patterns enforced)."
