#!/usr/bin/env bash
# Fails when a stable package's exported API changes incompatibly since the
# newest release tag. The promise is in docs/stability.md; the stable packages
# are listed in .github/api-stable.txt. Needs apidiff on PATH
# (go install golang.org/x/exp/cmd/apidiff@<version>), the tags fetched, and
# a Go new enough for both the tag and the branch. Run it from the repository root.
#
#   .github/api-compat.sh [BASE-TAG]
#
# apidiff exits 0 even when it lists incompatible changes, so this reads its output.
set -euo pipefail

module=github.com/TheLoomLabs/zoidberg
base=${1:-$(git tag --list 'v*' --sort=-v:refname | grep -v -- '-' | head -n 1)}
if [ -z "$base" ]; then
  echo "api-compat: no release tag to compare with (are the tags fetched?)" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'git worktree remove --force "$work/base" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
git worktree add --detach --quiet "$work/base" "$base"

# The Unreleased section of docs/upgrading.md: where a deliberate break is said.
unreleased=$(awk '/^## /{on=($0=="## Unreleased")} on' docs/upgrading.md)

broken=()
while read -r pkg; do
  [ -z "$pkg" ] && continue
  [ -d "$work/base/$pkg" ] || continue # a package the base release doesn't have yet
  (cd "$work/base" && apidiff -w "$work/old.exp" "$module/$pkg")
  apidiff -w "$work/new.exp" "$module/$pkg"
  while read -r line; do
    case "$line" in
    "- "*) broken+=("$pkg ${line#- }") ;;
    esac
  done < <(apidiff -incompatible "$work/old.exp" "$work/new.exp")
done < .github/api-stable.txt

if [ ${#broken[@]} -eq 0 ]; then
  echo "api-compat: no incompatible change to a stable package since $base"
  exit 0
fi

fail=0
for entry in "${broken[@]}"; do
  pkg=${entry%% *}
  change=${entry#* }
  symbol=${change%%:*}  # Name, Type.Method, Type.Field or (*Type).Method
  symbol=${symbol//[()*]/} # a pointer method is (*Type).Method to apidiff and Type.Method to go doc and to people
  if ! doc=$(cd "$work/base" && go doc "./$pkg" "$symbol" 2>&1); then
    echo "api-compat: $pkg.$symbol: $change" >&2
    echo "  Could not read the doc comment of $symbol at $base (go doc said: $doc), so the check cannot tell whether it was deprecated. Fix the check or its name for this symbol." >&2
    fail=1
    continue
  fi
  named="$pkg.$symbol"
  if grep -q 'Deprecated:' <<<"$doc"; then
    if grep -E '^(- )?\*\*Breaking:\*\*' <<<"$unreleased" | grep -qwF "$named"; then
      echo "api-compat: $named: $change; it was deprecated in $base and docs/upgrading.md says it breaks: ok"
      continue
    fi
    echo "api-compat: $named: $change" >&2
    echo "  It was deprecated in $base. Say that this release removes it: add a line to the Unreleased section of docs/upgrading.md that starts **Breaking:** and names $named." >&2
  elif grep -E '^(- )?\*\*Breaking, no deprecation:\*\*' <<<"$unreleased" | grep -qwF "$named"; then
    echo "api-compat: $named: $change; docs/upgrading.md says it breaks without deprecation: ok"
    continue
  else
    echo "api-compat: $named: $change" >&2
    echo "  This breaks the stable API of $pkg (docs/stability.md), and $symbol was not marked Deprecated: in $base." >&2
    echo "  Keep the old name (an alias or a wrapper that calls the new one), or deprecate it in this release and remove it in the next." >&2
    echo "  If the break is intended and skips the deprecation, the maintainer says so: a line in the Unreleased section of docs/upgrading.md that starts **Breaking, no deprecation:**, names $named and says why." >&2
  fi
  fail=1
done
exit $fail
