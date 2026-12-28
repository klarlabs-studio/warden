package steps

import (
	"bytes"
	"regexp"
	"strings"
)

// keyWindow is how far behind a header its key text is looked for.
const keyWindow = 16 << 10

var (
	// keyMarkRe is where the text behind a header ends: at its footer or at the
	// next block.
	keyMarkRe = regexp.MustCompile(`-{4,5} ?(?:END|BEGIN) |PuTTY-User-Key-File-`)
	// keyBreakRe is a line break, also one written out in a string, a URL or HTML.
	keyBreakRe = regexp.MustCompile(`\r\n?|\n|\\+[nr]|(?i:\\+u000[ad]|\\+x0[ad]|%0[ad]|&#1[03];|&#x0?[ad];)`)
	// The signs of a key other than letters and digits are written out as well:
	// PHP writes "\/" in JSON, .NET "\u002B".
	keySlashRe = regexp.MustCompile(`\\+/|(?i:\\+u002f|\\+x2f|%2f|&#47;|&#x2f;)`)
	keyPlusRe  = regexp.MustCompile(`(?i:\\+u002b|\\+x2b|%2b|&#43;|&#x2b;)`)
	keyEndRe   = regexp.MustCompile(`(?i:\\+u003d|\\+x3d|%3d|&#61;|&#x3d;)`)
	// keyFieldRe is a line such as "Proc-Type: 4,ENCRYPTED" before the key text.
	keyFieldRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*: `)
	keyRunRe   = regexp.MustCompile(`[A-Za-z0-9+/=]+`)
	hexRe      = regexp.MustCompile(`^[0-9A-Fa-f]+$`)
)

// keyDecoration is what can stand around a line of a key: quotation marks,
// comment signs, list and patch marks.
const keyDecoration = " \t\"'`,;|>#*\\()[]{}<:.+-/"

const (
	// keyLong is a text that counts wherever it stands. Few paths are that long;
	// a commit id is, and is hex.
	keyLong = 40
	// keyShort is a text that counts on a line of its own. No key is shorter.
	keyShort = 16
)

// keyFollows reports whether key text stands behind the header of a private
// key. A header alone is often only mentioned. When it is not clear, the answer
// is yes: a mention that is reported costs a look, a key that is not is out.
func keyFollows(after []byte) bool {
	const maxLines = 10 // that are looked at when no footer says where it ends
	after = after[:min(len(after), keyWindow)]
	footer := false
	if m := keyMarkRe.FindIndex(after); m != nil {
		footer = bytes.Contains(after[m[0]:m[1]], []byte("END"))
		after = after[:m[0]]
	}
	plain := keySlashRe.ReplaceAllString(string(after), "/")
	plain = keyEndRe.ReplaceAllString(keyPlusRe.ReplaceAllString(plain, "+"), "=")
	looked := 0
	var narrow narrowKey
	for i, line := range keyBreakRe.Split(plain, -1) {
		text := strings.Trim(line, keyDecoration)
		if text == "" {
			narrow = narrowKey{}
			continue
		}
		looked++
		if looked > maxLines && !footer {
			return false
		}
		run := longest(keyRunRe.FindAllString(text, -1))
		if len(run) >= keyLong && !hexRe.MatchString(run) {
			return true
		}
		// Between a header and its footer, that much text without a space is a
		// key, in whatever spelling.
		if footer && !strings.ContainsAny(text, " \t") && lettersIn(text) >= keyLong {
			return true
		}
		switch {
		case keyFieldRe.MatchString(text):
			narrow = narrowKey{}
		case run == text:
			if len(run) >= keyShort || narrow.add(len(run)) {
				return true
			}
		case i == 0 && len(keyRunRe.FindString(text)) >= keyShort && strings.HasPrefix(text, keyRunRe.FindString(text)):
			return true // directly behind the header
		default:
			narrow = narrowKey{}
		}
	}
	return false
}

// narrowKey adds up the lines of a key that is wrapped narrowly: they have one
// width, and only the last is shorter. A list of words has not.
type narrowKey struct{ width, joined int }

func (k *narrowKey) add(length int) (enough bool) {
	// A "+" or "/" at the edge of a line can be a mark or belong to the key. It
	// was cut off.
	const cut = 2
	if length > k.width+cut {
		*k = narrowKey{}
	}
	k.joined += length
	enough = k.joined >= keyLong
	if length < k.width-cut {
		*k = narrowKey{} // the last line
		return enough
	}
	k.width = max(k.width, length)
	return enough
}

func lettersIn(text string) int {
	n := 0
	for _, run := range keyRunRe.FindAllString(text, -1) {
		n += len(run)
	}
	return n
}

func longest(runs []string) string {
	out := ""
	for _, run := range runs {
		if len(run) > len(out) {
			out = run
		}
	}
	return out
}

// puttyKeyFollows is keyFollows for PuTTY's file, which holds the public key
// first. That one is no secret.
func puttyKeyFollows(after []byte) bool {
	after = after[:min(len(after), keyWindow)]
	if m := keyMarkRe.FindIndex(after); m != nil {
		after = after[:m[0]]
	}
	_, private, ok := bytes.Cut(after, []byte("Private-Lines:"))
	return ok && keyFollows(private)
}

// keyText tells one private key from another: the header alone, with which from
// begins, is the same for all. It is the beginning of the key, up to its end,
// and long enough to reach past the lines before the key text.
func keyText(from []byte, header int) string {
	const enough = 2048
	if m := keyMarkRe.FindIndex(from[header:]); m != nil {
		from = from[:header+m[0]]
	}
	return string(from[:min(len(from), enough)])
}
