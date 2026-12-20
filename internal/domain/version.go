package domain

import (
	"strconv"
	"strings"
)

// SpanRecordingSince is the first warden release that recorded a push span in
// the provenance note (CoversFrom, added for #86 and shipped in v0.19.0).
//
// It is the dividing line for reading a gap. warden validates ONE tree per run,
// so the intermediate commits of a multi-commit push get no note of their own
// and never did — the span is what vouches for them. Before this version there
// was no span to write, so a gap next to such a note is genuinely ambiguous: an
// intermediate commit of a gated push and a real bypass look identical, and no
// amount of later analysis can separate them because the distinguishing
// information was never recorded.
//
// After it, the absence of a covering span IS evidence, and a gap can honestly
// be called a bypass.
const SpanRecordingSince = "0.19.0"

// PredatesSpanRecording reports whether a warden version string is older than
// the release that began recording push spans.
//
// An unparseable or empty version is treated as PREDATING it. Notes written by
// an unknown warden cannot be assumed to carry a span, and the fail-safe
// direction here is to under-claim: reporting a commit as unattributable when it
// might have been a bypass is a smaller error than reporting it as a bypass when
// it might have been a perfectly gated push.
func PredatesSpanRecording(version string) bool {
	return compareVersions(strings.TrimPrefix(strings.TrimSpace(version), "v"), SpanRecordingSince) < 0
}

// IsNewer reports whether version a is strictly newer than b.
//
// Used to decide whether a hook shim's recorded pin should be rewritten to the
// running binary. The direction matters: rewriting FORWARD records a fact that
// is already true, since a warden on PATH runs regardless of what the shim
// pinned. Rewriting BACKWARD would be a different act -- it would quietly make
// a downgrade permanent for anyone whose checkout falls back to downloading the
// pinned version, turning "someone ran an old binary once" into "this
// repository is pinned to an old binary".
//
// An unparseable or empty a sorts below everything, so it is never newer; an
// unparseable b is treated as older, which makes an unpinned shim eligible for
// its first pin.
func IsNewer(a, b string) bool {
	return compareVersions(
		strings.TrimPrefix(strings.TrimSpace(a), "v"),
		strings.TrimPrefix(strings.TrimSpace(b), "v"),
	) > 0
}

// compareVersions compares dotted numeric versions, returning -1, 0 or 1. A
// segment that does not parse sorts as 0, and a version with no parseable
// leading segment sorts below everything — see PredatesSpanRecording for why
// that direction is the safe one.
func compareVersions(a, b string) int {
	as, bs := splitVersion(a), splitVersion(b)
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x = as[i]
		}
		if i < len(bs) {
			y = bs[i]
		}
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

// splitVersion turns "0.19.0" into [0 19 0], stopping at the first pre-release
// or build suffix so "0.19.0-rc1" compares as 0.19.0 rather than as nothing.
func splitVersion(v string) []int {
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return []int{-1} // sorts below any real version
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return append(out, -1)
		}
		out = append(out, n)
	}
	return out
}

// IsReleaseVersion reports whether v names a release: a plain
// MAJOR.MINOR.PATCH, with or without a leading "v", and nothing after it. A
// pseudo-version (v0.48.3-0.2026…-abcdef), a prerelease, build metadata such
// as +dirty, and "dev+<rev>" are not: no release exists for a shim to
// download and verify, so a hook must never be pinned to one (#468).
//
// Whitespace is not trimmed (#470): a version is written into the shim and
// a download URL as it is given, so " v1.2.3" is not v1.2.3. Each number must
// fit an int, or it cannot be ordered against another release.
func IsReleaseVersion(v string) bool {
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" || (len(p) > 1 && p[0] == '0') {
			return false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return false
			}
		}
		if _, err := strconv.Atoi(p); err != nil {
			return false // overflows: no order against another release
		}
	}
	return true
}

// UnstampedVersion is what a warden built from a source tree that was never
// stamped reports. It parses as a release but names none: no hook may pin it.
const UnstampedVersion = "0.9.0"

// IsPinnableRelease reports whether a hook may pin v: a release, and not the
// unstamped literal.
func IsPinnableRelease(v string) bool {
	return v != UnstampedVersion && IsReleaseVersion(v)
}
