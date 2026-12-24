# Security

Please report a security problem privately, not in a public issue: open the
repository's **Security** tab and choose **Report a vulnerability**
(<https://github.com/ramsrib/routines/security/advisories/new>).

Say what you found, how to reproduce it, and which version you ran
(`routines --version`). You'll get a reply there; a fix ships in a new
release, and the advisory is published once it is out.

Only the latest release is supported.

## Verifying a download

Releases are built, signed and notarized by this repository's release
workflow, and cannot be changed once published. Each release's `SHA256SUMS`
lists every archive's checksum, and GitHub can check that a file you
downloaded is the one it published:

```sh
gh release verify-asset vX.Y.Z routines_X.Y.Z_darwin_arm64.tar.gz -R ramsrib/routines
```
