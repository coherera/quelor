# Security Policy

## Reporting a vulnerability

Email **security@aramai.net**. Please do not open a public issue for a
vulnerability. Include the affected version, a description, and steps to
reproduce. We acknowledge reports within 2 business days. For high-severity issues our
target is a fix or mitigation within 30 days; lower severities are handled
within 90 days of triage.

## Supported versions

The latest minor release receives security fixes while Quelor is pre-1.0.

## Verify a download

Releases from v0.3.0 on are signed. The release workflow signs `checksums.txt`
with [cosign](https://docs.sigstore.dev/cosign/system_config/installation/)
(version 3 or later). That file lists the SHA-256 of every archive and of its
SBOM (`<archive>.sbom.json`). To check a download on Linux:

```bash
TAG=v0.3.0
FILE=quelor_linux_amd64.tar.gz
BASE="https://github.com/coherera/quelor/releases/download/$TAG"
curl -fsSLO "$BASE/$FILE"
curl -fsSLO "$BASE/checksums.txt"
curl -fsSLO "$BASE/checksums.txt.sigstore.json"

cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/coherera/quelor/.github/workflows/release.yml@refs/tags/$TAG" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com &&
  sha256sum --check --ignore-missing checksums.txt
```

You must see `Verified OK` from cosign, then `OK` for your file. If the first
check fails, the second does not run. On macOS, set `FILE` to a `darwin` archive
and use `shasum -a 256` in place of `sha256sum`. The GitHub Action checks the SHA-256 of the binary it downloads but
does not check the signature.

## Scope notes

* `quelord` authenticates holders with a shared or per-holder token. Run it
  behind TLS; treat tokens as secrets and never commit them.
* `GET /healthz` and `GET /metrics` are unauthenticated. `/healthz` reports
  the version string; `/metrics` reports counters and gauges. Bind `quelord`
  to a trusted interface or restrict both paths at your proxy.
* The decision trace may contain envelope contents. Protect trace files (they
  are created with mode 0600).
* Quelor never holds your downstream credentials. The GitHub Action reads
  `GITHUB_TOKEN` only to call GitHub's `/rate_limit` endpoint.
