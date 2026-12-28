#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

FAILED=0

# Construct sensitive patterns indirectly so this script never self-matches.
PAT_GH_CLASSIC="gh""p_[A-Za-z0-9]{20,}"
PAT_GH_OAUTH="gh""o_[A-Za-z0-9]{20,}"
PAT_GH_FINE="github_""pat_[A-Za-z0-9_]{20,}"
PAT_GOOGLE_API="AI""za[0-9A-Za-z_-]{35}"
PAT_OPENAI="sk""-[A-Za-z0-9_-]{20,}"
PAT_AWS_KEY="AK""IA[0-9A-Z]{16}"
PAT_PRIVKEY="-----BEGIN [A-Z ]*""PRIVATE KEY-----"
PAT_JWT="ey""J[A-Za-z0-9_-]{20,}\."

PAT_LOCAL_1="/home/""dave"
PAT_LOCAL_2="/home/""agy"
PAT_HOST_1="dell""-server"
PAT_HOST_2="k3s""-beast"
PAT_HOST_3="rasp""berrypi"
PAT_PRIV_192="192\.168\."
PAT_DOMAIN_1="\.home""lab"

# Collect files to inspect (tracked + untracked non-ignored files).
mapfile -d '' FILES < <(git ls-files -z --cached --others --exclude-standard)

if (( ${#FILES[@]} > 0 )); then
  check_pattern() {
    local label="$1"
    local regex="$2"
    local matches
    matches="$(printf '%s\0' "${FILES[@]}" | xargs -0 grep -nIH -E -- "$regex" 2>/dev/null || true)"
    if [[ -n "$matches" ]]; then
      echo "FAIL [$label]:"
      echo "$matches"
      FAILED=1
    fi
  }

  check_pattern "GitHub classic token" "$PAT_GH_CLASSIC"
  check_pattern "GitHub OAuth token" "$PAT_GH_OAUTH"
  check_pattern "GitHub fine-grained token" "$PAT_GH_FINE"
  check_pattern "Google API key" "$PAT_GOOGLE_API"
  check_pattern "API secret key (sk-)" "$PAT_OPENAI"
  check_pattern "AWS access key" "$PAT_AWS_KEY"
  check_pattern "Private key block" "$PAT_PRIVKEY"
  check_pattern "Hardcoded JWT token" "$PAT_JWT"
  check_pattern "Local user path #1" "$PAT_LOCAL_1"
  check_pattern "Local user path #2" "$PAT_LOCAL_2"
  check_pattern "Internal hostname #1" "$PAT_HOST_1"
  check_pattern "Internal hostname #2" "$PAT_HOST_2"
  check_pattern "Internal hostname #3" "$PAT_HOST_3"
  check_pattern "Private LAN IPv4" "$PAT_PRIV_192"
  check_pattern "Internal domain" "$PAT_DOMAIN_1"
fi

# Verify git commit authors/emails if any commits exist (GitHub noreply / Dependabot bot only).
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

echo "Hygiene check PASSED (${#FILES[@]} files scanned)."
