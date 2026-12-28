#!/usr/bin/env bash
# The nox check of CI's "Security (nox)" job, for warden's own gate
# (.warden.yaml), so that a push learns here what CI would say later.
#
# It runs exactly the nox release pinned below, whatever is on PATH: findings
# and fingerprints differ between releases. The archive is checked against its
# sha256 before every run, not only after a download. The scan exits 1 for any
# finding, so `nox ci-gate` decides, as in CI; any other failure stops here.
# --strict fails a missing baseline too, for which ci-gate only warns.
#
# The version and the linux/amd64 sum are also in ci.yml, provenance-main.yml
# and release.yml; scripts/nox_gate_test.go fails when they differ.
set -euo pipefail

version=1.75.2
stop() {
	echo "nox-gate: $*; nothing was checked" >&2
	exit 1
}
case "$(uname -s)/$(uname -m)" in
Darwin/arm64) plat=darwin_arm64 want=2bce09eb6b04b9d9394cd8a38ab2de27ab18ce19cebaf277c63fb61128aceb60 ;;
Darwin/x86_64) plat=darwin_amd64 want=d662a89b8b85e4d50648dc339c8cfefdc39f9fd2249b08b6f0237c72eeb7b73c ;;
Linux/x86_64) plat=linux_amd64 want=b36355d94e7d898280844f66b6987a5c1317b9f4d8c3db5fc806aaf0653955cf ;;
Linux/aarch64 | Linux/arm64) plat=linux_arm64 want=05c8a453ec178abf2ee2ab46cf1f1572805c2ac5bec36a0c1d2ca7273c3e70d8 ;;
*) stop "no nox release for $(uname -s)/$(uname -m)" ;;
esac

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

cd "$(dirname "${BASH_SOURCE[0]}")/.."
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Checked and unpacked from a copy of our own, so nothing can change the file
# in between; the download is moved into place, so a parallel run never reads
# half of one.
name="nox_${version}_${plat}.tar.gz"
cache="${XDG_CACHE_HOME:-$HOME/.cache}/warden-dev/nox"
if ! cp "$cache/$name" "$work/$name" 2>/dev/null || [ "$(sha256 "$work/$name")" != "$want" ]; then
	curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors -o "$work/$name" \
		"https://github.com/nox-hq/nox/releases/download/v${version}/$name" || stop "could not download $name"
	got="$(sha256 "$work/$name")"
	[ "$got" = "$want" ] || stop "$name has sha256 $got, want $want"
	mkdir -p "$cache"
	new="$(mktemp "$cache/$name.XXXXXX")"
	cp "$work/$name" "$new" && mv "$new" "$cache/$name"
fi
tar -xzf "$work/$name" -C "$work" nox

"$work/nox" version | head -n 1
scan=0
"$work/nox" scan . -format json -output "$work/out" >"$work/scan.log" 2>&1 || scan=$?
if [ "$scan" -gt 1 ] || [ ! -s "$work/out/findings.json" ]; then
	cat "$work/scan.log" >&2
	stop "the scan ended with exit $scan or wrote no findings.json"
fi
if ! "$work/nox" ci-gate --strict --input "$work/out/findings.json" --baseline .nox/baseline.json; then
	echo "nox-gate: failed. The scan said:" >&2
	cat "$work/scan.log" >&2
	exit 1
fi
