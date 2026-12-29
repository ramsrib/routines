# Releasing routines

Releases are static binaries for macOS and Linux, published to
[GitHub Releases](https://github.com/ramsrib/routines/releases) as `.tar.gz`
archives with a `SHA256SUMS` file, and installed via
[Homebrew](https://github.com/ramsrib/homebrew-tap). The macOS binaries are
Developer ID signed and notarized by Apple.

```sh
make release                  # next patch after the last tag, released and the formula bumped
make release BUMP=minor       # or major
make release VERSION=v1.2.3   # exactly this version
make release-verify           # build, sign, notarize, package the next version; publish nothing
```

That one command (with `gh` 2.87 or later) runs the release on GitHub Actions and
follows it to the end; no
signing key is needed on the machine you run it from. It releases `origin/main`,
so it refuses while you have commits that are not pushed. Without a checkout,
`gh workflow run release -R ramsrib/routines` does the same (`-f bump=minor`,
`-f version=v1.2.3`, `-f verify=true`).

## What a release does

`.github/workflows/release.yml` runs `scripts/release.sh` on a GitHub-hosted Mac:

1. **Preflight.** The version is unused and follows the last tag
   (`FORCE_VERSION=1` skips one deliberately, from a Mac); the tree is clean and
   pushed, because a tag must name code others can fetch; the tests pass.
2. **Build.** `CGO_ENABLED=0` binaries for each target in `PLATFORMS`, with
   `-trimpath`: without it a binary embeds the build machine's absolute paths. The
   script fails if any `/Users/` path survives. Only a run that
   stops after packaging (`VERIFY=1`) may build fewer targets: the formula needs all
   four archives.
3. **Sign and notarize.** Both macOS binaries are signed as `com.ramsrib.routines`
   with the same requirement `scripts/install.sh` uses, so macOS treats a released
   binary and a locally signed one as the same program. A bare binary can't carry a
   stapled ticket, so macOS checks notarization online.
4. **Package.** One `.tar.gz` per platform (binary, README, LICENSE) and
   `SHA256SUMS`. `make release-verify` stops here and keeps them as a run artifact
   for 14 days.
5. **Publish.** Uploads everything to a draft release, then pushes the tag and
   publishes it, so nothing public is ever missing a file.
6. **Formula.** `scripts/bump-formula.sh` sets `Formula/routines.rb` in the tap to
   the new version and the sha256 of each archive as GitHub serves it, and pushes.

**A run that fails partway** is finished by running `make release` again. Before
the tag exists it starts over; after that it publishes the draft or bumps the
formula, whichever is missing. Releases are immutable once published, and `v*`
tags can't be moved or deleted (a tag ruleset): to fix a bad release, cut the
next patch version.

## Secrets

They live in the `release` environment, which only `main` may deploy to, so a
workflow on another branch can't read them. The workflow refuses to run until all
six are set.

| Secret | Value |
|---|---|
| `DEVELOPER_ID_P12` | the Developer ID Application identity (certificate and key) only, as `.p12`, base64 |
| `DEVELOPER_ID_P12_PASSWORD` | the `.p12`'s password |
| `NOTARY_KEY_P8` | the App Store Connect API key (`AuthKey_<id>.p8`) |
| `NOTARY_KEY_ID` / `NOTARY_ISSUER` | its Key ID / Issuer ID |
| `TAP_DEPLOY_KEY` | private half of the write deploy key "routines-release formula bump (CI)" on `ramsrib/homebrew-tap` |

**The Developer ID certificate expires 2027-02-01.** Binaries already released keep
working (their signatures are timestamped), but releases fail until it is renewed
and the two `DEVELOPER_ID_P12*` secrets are set again, with `--env release`. Then
run `make release-verify`.

## Releasing from a Mac

`make release-local` runs the same script here. It needs the Developer ID
certificate in the login keychain, `NOTARY_KEY_PATH`, `NOTARY_KEY_ID` and
`NOTARY_ISSUER` in the environment, `gh`, and a clean checkout of
`ramsrib/homebrew-tap` at `~/Projects/active/homebrew-tap` (or `TAP=`).
`DRAFT=1` creates a draft and leaves the formula alone.

## Versioning

Semantic versioning, `v`-prefixed. The version is compiled in via
`-X main.version=`, so `routines --version` reports exactly what shipped.
