#!/usr/bin/env bash
# The nox check of CI's "Security (nox)" job, for warden's own gate
# (.warden.yaml), so that a push learns here what CI would say later.
#
# It runs exactly the nox release pinned below, whatever is on PATH: findings
# and fingerprints differ between releases. The archive is downloaded for every
# run (a second or two; the scan needs the network anyway) and checked against
# its sha256, so there is no cache to guard. The scan exits 1 for any finding,
# so `nox ci-gate` decides, as in CI; any other failure stops here.
# --strict fails a missing baseline too, for which ci-gate only warns.
#
# The version and the linux/amd64 sum are also in ci.yml, provenance-main.yml
# and release.yml; scripts/nox_gate_test.go fails when they differ.
set -euo pipefail

version=1.77.0
stop() {
	echo "nox-gate: $*; nothing was checked" >&2
	exit 1
}
case "$(uname -s)/$(uname -m)" in
Darwin/arm64) plat=darwin_arm64 want=3d87fcd99499690e15a824d0813419d53d60689632e86f63c9183c26652d09f9 ;;
Darwin/x86_64) plat=darwin_amd64 want=5ece7722cf7163b94abc56eb13457aef2f216ee1beeea2de329dca105ed04891 ;;
Linux/x86_64) plat=linux_amd64 want=369571813fc5ee661fcece5e6fce3136aca496771e536a5668db7c944035628d ;;
Linux/aarch64 | Linux/arm64) plat=linux_arm64 want=27e24bc07676826629ff23883f9016154f9dd6dffb80b834cd5dff3541bb1ad8 ;;
*) stop "no nox release for $(uname -s)/$(uname -m)" ;;
esac

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

unset CDPATH # it could send the relative cd below into another checkout
cd "$(dirname "${BASH_SOURCE[0]}")/.."
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

name="nox_${version}_${plat}.tar.gz"
curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors -o "$work/$name" \
	"https://github.com/nox-hq/nox/releases/download/v${version}/$name" || stop "could not download $name"
got="$(sha256 "$work/$name")"
[ "$got" = "$want" ] || stop "$name has sha256 $got, want $want"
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
