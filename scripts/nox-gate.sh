#!/usr/bin/env bash
# Security gate: scan with the pinned nox and fail on what CI fails on (nox
# ci-gate): net-new critical/high findings, which .nox/baseline.json does not
# list, and a scan that is not complete. Run by warden's pre-push hook; merges
# go through warden, so this is the security check on the path to main.
#
# The nox version is pinned, and the archive is checked against a committed
# sha256 before it runs, every time. It must match the nox-version that
# .github/workflows/ci.yml passes to the shared go-ci workflow, because
# fingerprints differ between nox releases: a baseline written by one version
# looks entirely net-new to another.
#
#   NOX_GATE_WRITE_BASELINE=1 scripts/nox-gate.sh   # re-baseline to current findings
set -euo pipefail

NOX_VERSION=1.75.2
# From nox's checksums.txt for v1.75.2 (linux_amd64 matches the
# nox-sha256 in .github/workflows/ci.yml).
case "$(uname -s)/$(uname -m)" in
  Darwin/arm64)        plat=darwin_arm64; want=2bce09eb6b04b9d9394cd8a38ab2de27ab18ce19cebaf277c63fb61128aceb60 ;;
  Darwin/x86_64)       plat=darwin_amd64; want=d662a89b8b85e4d50648dc339c8cfefdc39f9fd2249b08b6f0237c72eeb7b73c ;;
  Linux/x86_64)        plat=linux_amd64;  want=b36355d94e7d898280844f66b6987a5c1317b9f4d8c3db5fc806aaf0653955cf ;;
  Linux/aarch64|Linux/arm64) plat=linux_arm64; want=05c8a453ec178abf2ee2ab46cf1f1572805c2ac5bec36a0c1d2ca7273c3e70d8 ;;
  *) echo "nox-gate: unsupported platform $(uname -s)/$(uname -m)" >&2; exit 1 ;;
esac

sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

cache="${XDG_CACHE_HOME:-$HOME/.cache}/mnemos/nox/${NOX_VERSION}"
archive="${cache}/nox_${NOX_VERSION}_${plat}.tar.gz"
mkdir -p "$cache"
if [ ! -f "$archive" ] || [ "$(sha256 "$archive")" != "$want" ]; then
  url="https://github.com/nox-hq/nox/releases/download/v${NOX_VERSION}/nox_${NOX_VERSION}_${plat}.tar.gz"
  if ! curl -fsSL --retry 5 --retry-all-errors -o "${archive}.part" "$url"; then
    echo "nox-gate: could not download ${url}, after 5 retries; nothing was scanned" >&2
    exit 1
  fi
  mv "${archive}.part" "$archive"
fi
got="$(sha256 "$archive")"
if [ "$got" != "$want" ]; then
  echo "nox-gate: nox ${NOX_VERSION} archive sha256 ${got}, want ${want}; refusing to run it" >&2
  rm -f "$archive"
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
tar -xzf "$archive" -C "$work" nox

# nox exits non-zero on any unsuppressed finding at any severity; ci-gate below, not
# that exit code, decides what blocks.
"$work/nox" scan . -format json -output "$work/out" >/dev/null 2>&1 || true
[ -s "$work/out/findings.json" ] || { echo "nox-gate: scan produced no findings.json" >&2; exit 1; }

if [ "${NOX_GATE_WRITE_BASELINE:-}" = "1" ]; then
  go run ./tools/noxbaseline -findings "$work/out/findings.json"
  echo "nox-gate: baseline rewritten; cover any new entry in .nox/waivers.yaml"
else
  # nox's own gate decides, as in the shared go-ci workflow. It also fails when
  # an analyzer did not run or a nox:ignore comment covers nothing any more, and
  # counts each finding, also where several share a fingerprint.
  "$work/nox" ci-gate --input "$work/out/findings.json" --baseline .nox/baseline.json
fi
