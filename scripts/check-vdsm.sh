#!/usr/bin/env bash
# Runs the live checks against the Virtual DSM named in .env.
#
#   scripts/check-vdsm.sh                 all checks, about 4 minutes
#   scripts/check-vdsm.sh SNMP            only the checks whose name matches
#   scripts/check-vdsm.sh --list          the checks there are
#   ENV_FILE=/path/.env scripts/check-vdsm.sh
#
# It stops before any write unless the DSM is a Virtual DSM with the pinned
# certificate. The checks create and delete objects named tfacc-*, and change
# SNMP and Security Advisor settings and put them back. SNMP ends up off, but
# DSM keeps the test's SNMP credentials. Without SYNOLOGY_ACC_WRITE_SETTINGS=1
# in .env, the settings are left alone.
set -euo pipefail

die() { echo "error: $*" >&2; exit 1; }

cd "$(dirname "${BASH_SOURCE[0]}")/.."
pkg=./synology/provider/

case "${1:-}" in
  -h | --help) sed -n '2,13p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
  --list) grep -oE '^func TestAccLive_\w+' synology/provider/live_acc_test.go | sed 's/^func TestAccLive_//'; exit 0 ;;
esac
filter="${1:-}"
[[ "$filter" =~ ^[A-Za-z0-9_|]*$ ]] || die "the filter is part of a check's name: see --list"

for tool in go terraform; do
  command -v "$tool" >/dev/null || die "$tool is not installed"
done

# In a git worktree, .env is usually only in the main checkout.
env_file="${ENV_FILE:-.env}"
if [[ -z "${ENV_FILE:-}" && ! -f .env ]]; then
  env_file="$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")/.env"
fi
[[ -f "$env_file" ]] || die "no .env found: see 'Acceptance Tests' in README.md, or set ENV_FILE"

# Only .env decides which DSM is used, not what the shell happens to have.
for name in $(compgen -e | grep '^SYNOLOGY_' || true); do unset "$name"; done
while IFS= read -r line || [[ -n "$line" ]]; do
  line="${line%$'\r'}"
  if [[ "$line" =~ ^[[:space:]]*(export[[:space:]]+)?(SYNOLOGY_[A-Z0-9_]+)=(.*)$ ]]; then
    name="${BASH_REMATCH[2]}" value="${BASH_REMATCH[3]}"
    if [[ "$value" =~ ^\"(.*)\"[[:space:]]*$ || "$value" =~ ^\'(.*)\'[[:space:]]*$ ]]; then
      value="${BASH_REMATCH[1]}"
    fi
    export "$name=$value"
  fi
done <"$env_file"

for name in SYNOLOGY_HOST SYNOLOGY_USER SYNOLOGY_PASSWORD; do
  [[ -n "${!name:-}" ]] || die "$name is not set in $env_file"
done
[[ "${SYNOLOGY_ACC_EXTERNAL:-}" == 1 ]] || die "SYNOLOGY_ACC_EXTERNAL=1 is not set in $env_file"
export TF_ACC=1

run() { go test "$pkg" -run "$1" -count=1 -v -timeout 20m; }

echo "This runs by itself: there is nothing to answer or type. Ctrl+C stops it."
echo
echo "== Step 1 of 3: confirming that $SYNOLOGY_HOST is a Virtual DSM"
run '^TestAccCheckVirtualDSM$' || die "not confirmed: nothing was changed"

echo
echo "== Step 2 of 3: running the checks (all of them take about 4 minutes)"
matching="$(go test "$pkg" -list '^TestAccLive_' | grep -E "^TestAccLive_.*(${filter})" || true)"
[[ -n "$matching" ]] || die "no check matches '$filter': see --list"
status=0
run "^($(paste -sd'|' - <<<"$matching"))\$" || status=1

echo
echo "== Step 3 of 3: looking for leftover test objects"
run '^TestAccCheckLeftovers$' || status=1

echo
if [[ $status == 0 ]]; then
  echo "All checks passed, and nothing was left behind."
else
  echo "Some checks failed: see FAIL above." >&2
fi
exit $status
