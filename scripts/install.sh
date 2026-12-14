#!/usr/bin/env bash
# install.sh SRC DEST: install the built binary, keeping a macOS privacy grant.
#
# macOS ties a Full Disk Access (or other privacy) grant to the binary's code
# signature. A plain Go build is ad-hoc signed with the identifier `a.out` and a
# hash that changes every build, so installing one over a binary signed with a
# real identity silently drops the grant, and jobs that need it start failing.
#
# So on macOS this script:
#   - signs SRC when an identity is available: ROUTINES_CODESIGN_IDENTITY (name or
#     SHA-1), else the first "Developer ID Application" / "Apple Development"
#     identity in ROUTINES_CODESIGN_KEYCHAIN (when set and unlocked). Identifier
#     ROUTINES_CODESIGN_ID (default com.ramsrib.routines); the designated
#     requirement names that identifier and the certificate's team, so any later
#     build signed by the same team keeps the grant.
#   - refuses to replace a certificate-signed DEST with an unsigned (ad-hoc) build,
#     unless FORCE=1.
#   - installs by rename, so a running copy keeps its file (overwriting the pages
#     of a running signed binary gets it killed).
# Elsewhere it is a plain install.
set -euo pipefail

src=${1:?usage: install.sh SRC DEST}
dest=${2:?usage: install.sh SRC DEST}
ident=${ROUTINES_CODESIGN_ID:-com.ramsrib.routines}

mkdir -p "$(dirname "$dest")"
tmp=$(mktemp "$dest.new.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cp "$src" "$tmp"
chmod 0755 "$tmp"

team_of() {  # the team that signed $1, empty for ad-hoc or unsigned
  local signature
  signature=$(codesign -d --verbose=2 "$1" 2>&1) || return 0
  printf '%s\n' "$signature" | sed -nE 's/^TeamIdentifier=([A-Z0-9]{10})$/\1/p'
}

if [ "$(uname -s)" = Darwin ]; then
  identity=${ROUTINES_CODESIGN_IDENTITY:-}
  kc=${ROUTINES_CODESIGN_KEYCHAIN:-}
  if [ -z "$identity" ] && [ -n "$kc" ] && security show-keychain-info "$kc" </dev/null >/dev/null 2>&1; then
    ids=$(security find-identity -v -p codesigning "$kc" 2>/dev/null || true)
    for kind in "Developer ID Application" "Apple Development"; do
      identity=$(printf '%s\n' "$ids" | awk -v k="\"$kind:" 'index($0, k) { print $2; exit }')
      [ -n "$identity" ] && break
    done
  fi

  signed_team=""
  if [ -n "$identity" ]; then
    kc_args=()
    [ -n "$kc" ] && kc_args=(--keychain "$kc")
    if codesign --force --sign "$identity" ${kc_args[@]+"${kc_args[@]}"} --identifier "$ident" \
         --timestamp=none "$tmp" 2>/dev/null; then
      signed_team=$(team_of "$tmp")
    fi
    if [ -n "$signed_team" ]; then
      req="identifier \"$ident\" and anchor apple generic and certificate leaf[subject.OU] = \"$signed_team\""
      codesign --force --sign "$identity" ${kc_args[@]+"${kc_args[@]}"} --identifier "$ident" \
        --timestamp=none -r="designated => $req" "$tmp" 2>/dev/null
      codesign --verify --strict -R="$req" "$tmp"
    else
      echo "install.sh: signing with $identity failed (keychain locked?)" >&2
    fi
  fi

  if [ -z "$signed_team" ] && [ "${FORCE:-}" != 1 ] && [ -e "$dest" ] &&
       dest_signature=$(codesign -d --verbose=4 "$dest" 2>&1) && grep -q '^Authority=' <<<"$dest_signature"; then
    echo "install.sh: refusing to replace certificate-signed $dest with an unsigned (ad-hoc) build." >&2
    echo "  Installing it would drop its Full Disk Access grant." >&2
    echo "  Sign it: set ROUTINES_CODESIGN_IDENTITY, or ROUTINES_CODESIGN_KEYCHAIN to an unlocked" >&2
    echo "  keychain with a Developer ID / Apple Development identity." >&2
    echo "  Or FORCE=1 to install unsigned anyway." >&2
    exit 1
  fi
  if [ -z "$signed_team" ]; then
    echo "install.sh: installed unsigned: a privacy grant (Full Disk Access) won't survive the next build" >&2
  fi
fi

mv -f "$tmp" "$dest"
trap - EXIT
echo "installed $dest"
