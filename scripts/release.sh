#!/usr/bin/env bash
#
# release.sh — cross-compile, sign, notarize, package, and publish a release.
#
#   make release                       # on GitHub Actions (.github/workflows/release.yml)
#   make release-local BUMP=patch      # the same script, from a Mac
#
# Steps:
#   1. Preflight: version is well-formed, unused, and follows the last tag;
#      the working tree is clean and pushed (a tag must name code others can get);
#      the tests pass.
#   2. Cross-compile a static, reproducible binary per platform. -trimpath is
#      not cosmetic: without it the binary embeds the build machine's absolute
#      paths (/Users/<name>/...), which then ship to every downloader.
#   3. Sign the macOS binaries with the Developer ID and have Apple notarize them.
#      A bare binary can't carry a stapled ticket; macOS looks it up online.
#   4. Package each as a .tar.gz, plus a SHA256SUMS file.
#   5. Upload everything to a draft GitHub release, then tag and publish it, so
#      nothing public is ever missing a file.
#   6. Point the Homebrew formula at it (scripts/bump-formula.sh).
# A run that stopped in 5 or 6 is finished by running it again.
#
# Env knobs: BUMP=patch|minor|major or VERSION=v1.2.3 · VERIFY=1 (stop after
#            packaging: nothing tagged or published) · DRAFT=1 · FORCE_VERSION=1 ·
#            TAP (tap checkout, default ~/Projects/active/homebrew-tap) ·
#            CODESIGN_IDENTITY (default: the first Developer ID Application) ·
#            NOTARY_KEY_PATH, NOTARY_KEY_ID, NOTARY_ISSUER (App Store Connect key)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

BINARY="${BINARY:?set BINARY, e.g. BINARY=routines}"
VERSION="${VERSION:-}"
BUMP="${BUMP:-}"
export TAP="${TAP:-$HOME/Projects/active/homebrew-tap}"
SIGN_ID="com.ramsrib.routines"   # as in scripts/install.sh
# Space-separated os/arch pairs. macOS-only tools override this.
PLATFORMS="${PLATFORMS:-darwin/arm64 darwin/amd64 linux/amd64 linux/arm64}"
OUT="$ROOT/dist"

# The formula names an archive for each of these, and a published release can't
# gain one later. A verify run may build fewer.
if [[ -z "${VERIFY:-}" ]]; then
  for platform in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
    [[ " $PLATFORMS " == *" $platform "* ]] \
      || { echo "error: a release needs every platform; PLATFORMS lacks $platform (VERIFY=1 builds a subset)" >&2; exit 1; }
  done
fi

command -v gh >/dev/null || { echo "error: gh CLI required" >&2; exit 1; }

# Every release is signed and notarized, so find out now what is missing.
[[ "$(uname -s)" == Darwin ]] || { echo "error: signing needs macOS" >&2; exit 1; }
IDENTITY="${CODESIGN_IDENTITY:-$(security find-identity -v -p codesigning \
  | awk '/"Developer ID Application:/ && !id { id = $2 } END { print id }')}"
[[ -n "$IDENTITY" ]] || { echo "error: no Developer ID Application identity in the keychain" >&2; exit 1; }
NOTARY_KEY_PATH="${NOTARY_KEY_PATH:-}"
NOTARY_KEY_PATH="${NOTARY_KEY_PATH/#\~/$HOME}"
[[ -f "$NOTARY_KEY_PATH" && -n "${NOTARY_KEY_ID:-}" && -n "${NOTARY_ISSUER:-}" ]] \
  || { echo "error: set NOTARY_KEY_PATH, NOTARY_KEY_ID and NOTARY_ISSUER (RELEASE.md)" >&2; exit 1; }

# 1. preflight ---------------------------------------------------------------
# VERSION is typed by hand, and a tag is the permanent record of what shipped.
# Check the two mistakes that record cannot recover from: reusing a version, and
# skipping one (a gap in the tags is indistinguishable from a release whose
# artifacts went missing).
git fetch --tags --quiet origin
LAST_TAG="$(git tag -l 'v*' --sort=-v:refname | head -1)"

release_state() { # tag -> published, draft, or nothing; fails if GitHub can't say
  gh release list --limit 100 --json tagName,isDraft \
    --jq ".[] | select(.tagName == \"$1\") | if .isDraft then \"draft\" else \"published\" end"
}

# The tag is pushed once the draft holds every file, so a last tag that isn't
# published, or that the formula doesn't point at, is a release to finish first.
if [[ -n "$LAST_TAG" && -z "${VERIFY:-}" ]] && [[ -z "$VERSION" || "$VERSION" == "$LAST_TAG" ]]; then
  state="$(release_state "$LAST_TAG")"
  formula_version="$(./scripts/bump-formula.sh --current)"
  if [[ -z "$state" ]]; then
    echo "error: tag $LAST_TAG has no GitHub release. Release it by hand from that tag, or delete the tag" >&2
    exit 1
  elif [[ "$state" == draft || "$formula_version" != "${LAST_TAG#v}" ]]; then
    [[ -z "${DRAFT:-}" ]] \
      || { echo "error: $LAST_TAG is unfinished (release: $state, formula: $formula_version); finish it first, by running this without DRAFT" >&2; exit 1; }
    echo "==> finishing $LAST_TAG (release: $state, formula: $formula_version)"
    if [[ "$state" == draft ]]; then
      # The tag may never have left this checkout, and GitHub would then create its own.
      git push --quiet origin "refs/tags/$LAST_TAG"
      gh release edit "$LAST_TAG" --draft=false
    fi
    ./scripts/bump-formula.sh "$LAST_TAG"
    echo "✓ finished $LAST_TAG"
    exit 0
  fi
fi

# BUMP picks the next version after the last tag.
if [[ -z "$VERSION" ]]; then
  [[ "$BUMP" =~ ^(patch|minor|major)$ ]] \
    || { echo "error: set BUMP=patch|minor|major or VERSION=v1.2.3" >&2; exit 1; }
  IFS=. read -r lm ln lp <<< "${LAST_TAG:-v0.0.0}"; lm="${lm#v}"
  case "$BUMP" in
    patch) VERSION="v$lm.$ln.$((lp + 1))" ;;
    minor) VERSION="v$lm.$((ln + 1)).0" ;;
    major) VERSION="v$((lm + 1)).0.0" ;;
  esac
fi
[[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] \
  || { echo "error: VERSION must look like v1.2.3 (got '$VERSION')" >&2; exit 1; }

state="$(release_state "$VERSION")"
if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null || [[ "$state" == published ]]; then
  echo "error: $VERSION already exists — releases are immutable; cut the next version" >&2
  exit 1
fi

if [[ -n "$LAST_TAG" ]]; then
  IFS=. read -r lm ln lp <<< "${LAST_TAG#v}"
  EXPECTED=("v$lm.$ln.$((lp + 1))" "v$lm.$((ln + 1)).0" "v$((lm + 1)).0.0")
  if [[ ! " ${EXPECTED[*]} " =~ " $VERSION " && -z "${FORCE_VERSION:-}" ]]; then
    echo "error: $VERSION does not follow $LAST_TAG — expected one of: ${EXPECTED[*]}" >&2
    echo "       (FORCE_VERSION=1 to skip a version deliberately)" >&2
    exit 1
  fi
fi

[[ -z "$(git status --porcelain)" ]] \
  || { echo "error: working tree is dirty — commit or stash before releasing" >&2; exit 1; }
git fetch --quiet origin main
main="$(git rev-parse FETCH_HEAD)"
[[ "$(git rev-parse HEAD)" == "$main" ]] \
  || { echo "error: HEAD is not origin/main ($main) — a release is cut from the pushed tip of main" >&2; exit 1; }
echo "==> running the tests"
go vet ./...
go test ./...
echo "==> releasing $BINARY $VERSION (previous: ${LAST_TAG:-none})"

# 2. build -------------------------------------------------------------------
rm -rf "$OUT"; mkdir -p "$OUT"
LDFLAGS="-s -w -X main.version=${VERSION#v}"

for platform in $PLATFORMS; do
  GOOS="${platform%/*}"
  GOARCH="${platform#*/}"
  STAGE="$OUT/${BINARY}_${GOOS}_${GOARCH}"
  mkdir -p "$STAGE"

  echo "==> building $GOOS/$GOARCH"
  CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
    go build -trimpath -ldflags "$LDFLAGS" -o "$STAGE/$BINARY" .

  # The binary must not carry the build machine's paths to every downloader.
  text="$(strings "$STAGE/$BINARY")"
  if grep -q '/Users/' <<<"$text"; then
    echo "error: $platform embeds absolute /Users/ paths — is -trimpath being applied?" >&2
    exit 1
  fi
done

# 3. sign + notarize ---------------------------------------------------------
# The same identifier and requirement as `make install` (scripts/install.sh), so
# macOS treats a released binary and a locally signed one as the same program.
DARWIN=()
for stage in "$OUT/${BINARY}"_darwin_*; do
  [[ -d "$stage" ]] || continue
  echo "==> signing $(basename "$stage")"
  codesign --force --sign "$IDENTITY" --identifier "$SIGN_ID" --options runtime --timestamp "$stage/$BINARY"
  sig="$(codesign -dvv "$stage/$BINARY" 2>&1)"
  team="$(sed -nE 's/^TeamIdentifier=([A-Z0-9]{10})$/\1/p' <<<"$sig")"
  [[ -n "$team" ]] && grep -q '^Authority=Developer ID Application' <<<"$sig" \
    || { echo "error: $stage is not Developer ID signed" >&2; exit 1; }
  req="identifier \"$SIGN_ID\" and anchor apple generic and certificate leaf[subject.OU] = \"$team\""
  codesign --force --sign "$IDENTITY" --identifier "$SIGN_ID" --options runtime --timestamp \
    -r="designated => $req" "$stage/$BINARY"
  codesign --verify --strict -R="$req" "$stage/$BINARY"
  DARWIN+=("$stage")
done
if [[ ${#DARWIN[@]} -gt 0 ]]; then
  echo "==> notarizing ${#DARWIN[@]} macOS binaries"
  UPLOAD="$(mktemp -d)"
  trap 'rm -rf "$UPLOAD"' EXIT
  for stage in "${DARWIN[@]}"; do
    mkdir "$UPLOAD/$(basename "$stage")"
    cp "$stage/$BINARY" "$UPLOAD/$(basename "$stage")/"
  done
  ditto -c -k "$UPLOAD" "$OUT/notarize-upload.zip"
  xcrun notarytool submit "$OUT/notarize-upload.zip" --key "$NOTARY_KEY_PATH" \
    --key-id "$NOTARY_KEY_ID" --issuer "$NOTARY_ISSUER" --wait | tee "$UPLOAD/notary.log"
  grep -q 'status: Accepted' "$UPLOAD/notary.log" || { echo "error: notarization was not accepted" >&2; exit 1; }
  rm -f "$OUT/notarize-upload.zip"
  for stage in "${DARWIN[@]}"; do
    # Apple can take a moment to serve a new ticket.
    for try in 1 2 3 4 5 6; do
      codesign --verify --check-notarization -R=notarized "$stage/$BINARY" && break
      [[ $try -lt 6 ]] || { echo "error: $(basename "$stage") does not check out as notarized" >&2; exit 1; }
      sleep 10
    done
    echo "==> $(basename "$stage"): Developer ID signed and notarized"
  done
fi

# 4. package + checksums -----------------------------------------------------
for platform in $PLATFORMS; do
  target="${platform%/*}_${platform#*/}"
  STAGE="$OUT/${BINARY}_$target"
  cp README.md LICENSE "$STAGE/"
  tar -czf "$OUT/${BINARY}_${VERSION#v}_$target.tar.gz" -C "$STAGE" .
  rm -rf "$STAGE"
done
( cd "$OUT" && shasum -a 256 ./*.tar.gz | sed 's|\./||' > SHA256SUMS )
echo "==> artifacts"
( cd "$OUT" && ls -1 ./*.tar.gz | sed 's|\./|    |' )

if [[ -n "${VERIFY:-}" ]]; then
  echo "✓ verified $BINARY $VERSION: built, signed, notarized, packaged; nothing tagged or published"
  exit 0
fi

# 5. draft, tag, publish -------------------------------------------------------
# A draft with no tag is what a failed upload left behind.
[[ "$state" != draft ]] || gh release delete "$VERSION" --yes

echo "==> uploading $VERSION as a draft"
gh release create "$VERSION" "$OUT"/*.tar.gz "$OUT/SHA256SUMS" --draft \
  --target "$main" --title "$BINARY $VERSION" --generate-notes
if [[ -n "${DRAFT:-}" ]]; then
  echo "✓ $BINARY $VERSION is a draft. Publish it, then: ./scripts/bump-formula.sh $VERSION"
  exit 0
fi

echo "==> tagging and publishing $VERSION"
git tag -a "$VERSION" -m "$BINARY $VERSION"
git push --quiet origin "$VERSION"
gh release edit "$VERSION" --draft=false

# 6. formula -----------------------------------------------------------------
./scripts/bump-formula.sh "$VERSION"

echo "✓ released $BINARY $VERSION (formula bumped)"
