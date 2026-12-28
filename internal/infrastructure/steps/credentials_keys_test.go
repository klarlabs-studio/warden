package steps

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.klarlabs.de/warden/internal/domain"
)

// keyExample is one kind of private key, put together from pieces so that no
// file of the repository holds one.
type keyExample struct {
	id, header, before, footer string // before: lines between header and key text
}

// keyExamples are the kinds the programs that write them use.
func keyExamples() map[string]keyExample {
	const private = "PRIVATE" + " KEY"
	pem := func(name, before string) keyExample {
		return keyExample{"private-key", dashes + "BEGIN " + name + dashes, before, dashes + "END " + name + dashes}
	}
	out := map[string]keyExample{
		"PKCS#8":            pem(private, ""),
		"PKCS#8, encrypted": pem("ENCRYPTED "+private, ""),
		"RSA":               pem("RSA "+private, ""),
		"RSA, encrypted":    pem("RSA "+private, "Proc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,"+strings.Repeat("8C9A64F1", 4)+"\n\n"),
		"EC":                pem("EC "+private, ""),
		"DSA":               pem("DSA "+private, ""),
		"OpenSSH":           pem("OPENSSH "+private, ""),
		"PGP":               pem("PGP "+private+" BLOCK", "\n"),
		"PGP with headers":  pem("PGP "+private+" BLOCK", "Version: GnuPG v2\nComment: mine\n\n"),
		"cosign":            pem("ENCRYPTED SIGSTORE "+private, ""),
		"cosign, older":     pem("ENCRYPTED COSIGN "+private, ""),
		"SSH2": {"private-key", "---- BEGIN SSH2 ENCRYPTED " + private + " ----",
			"Comment: \"mine\"\n", "---- END SSH2 ENCRYPTED " + private + " ----"},
		"PuTTY": {"putty-private-key", "PuTTY-User-Key-" + "File-3: ssh-ed25519",
			"Encryption: none\nComment: mine\nPublic-Lines: 1\n" + keyLines(1, 60) + "\nPrivate-Lines: 1\n", "Private-MAC: " + strings.Repeat("0a", 32)},
	}
	for _, name := range []string{"ED25519", "X448", "SM2", "ML-DSA-65", "SLH-DSA-SHA2-128s", "TSS2"} {
		out[name] = pem(name+" "+private, "")
	}
	return out
}

// keyLines is n lines of text as in a key, always the same for one n and width.
func keyLines(n, width int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	random := rand.New(rand.NewSource(int64(1000*n + width)))
	lines := make([]string, n)
	for i := range lines {
		b := make([]byte, width)
		for j := range b {
			b[j] = letters[random.Intn(len(letters))]
		}
		lines[i] = string(b)
	}
	return strings.Join(lines, "\n")
}

// keyForms are the ways a key stands in a file.
func keyForms(k keyExample) map[string]string {
	text := keyLines(3, 64)
	whole := k.header + "\n" + k.before + text + "\n" + k.footer + "\n"
	each := func(before, after string) string {
		return before + strings.ReplaceAll(strings.TrimSuffix(whole, "\n"), "\n", after+"\n"+before) + after + "\n"
	}
	escaped := func(by string) string { return strings.ReplaceAll(whole, "\n", by) }
	return map[string]string{
		"as it is":             whole,
		"one line":             "KEY=\"" + escaped(`\n`) + "\"\n",
		"one line, twice":      "KEY=\"" + escaped(`\\n`) + "\"\n",
		"one line, CR LF":      "KEY=\"" + escaped(`\r\n`) + "\"\n",
		"one line, spaces":     "KEY=\"" + escaped(" ") + "\"\n",
		"one line, for a URL":  "KEY=" + escaped("%0A") + "\n",
		"JSON":                 `{"a": "b", "key": "` + escaped(`\n`) + `", "c": "d"}` + "\n",
		"YAML block":           "key: |\n" + each("    ", ""),
		"Windows":              strings.ReplaceAll(whole, "\n", "\r\n"),
		"old Mac":              strings.ReplaceAll(whole, "\n", "\r"),
		"blank lines between":  strings.ReplaceAll(whole, "\n", "\n\n"),
		"comment #":            each("# ", ""),
		"comment //":           each("\t// ", ""),
		"comment *":            each(" * ", ""),
		"quoted lines":         each(`  "`, `\n" +`),
		"list of lines":        each(`  '`, `',`),
		"added in a patch":     each("+", ""),
		"removed in a patch":   each("-", ""),
		"quoted mail":          each("> ", ""),
		"narrow":               k.header + "\n" + k.before + strings.Join(chunks(text, 8), "\n") + "\n" + k.footer + "\n",
		"narrow, with + and /": k.header + "\n" + k.before + strings.Repeat("Ab3dEf7/\n+x4Zk9Lm\n/Qw2Rt5+\nP0oI8uY6\n", 4) + k.footer + "\n",
		"no footer":            k.header + "\n" + k.before + text + "\n",
		"cut off, one line":    k.header + "\n" + k.before + keyLines(1, 64),
		"cut off, a part":      k.header + "\n" + k.before + keyLines(1, 20),
		"a remark before it":   k.header + "\n" + k.before + "(from the old server)\n" + text + "\n" + k.footer + "\n",
		"inside a placeholder": "{{ `" + escaped(`\n`) + "` }}\n",
		"inside a default":     "KEY=${KEY:-" + escaped(`\n`) + "}\n",
		"inside a command":     "KEY=$(printf '" + escaped(`\n`) + "')\n",
	}
}

func chunks(s string, n int) []string {
	s = strings.ReplaceAll(s, "\n", "")
	var out []string
	for len(s) > n {
		out, s = append(out, s[:n]), s[n:]
	}
	return append(out, s)
}

func hasKey(content string) bool {
	return slices.ContainsFunc(secretsIn([]byte(content)), func(s secret) bool { return strings.HasSuffix(s.pattern.id, "private-key") })
}

func TestKeys_EveryKindInEveryForm(t *testing.T) {
	for kind, k := range keyExamples() {
		for form, content := range keyForms(k) {
			found := secretsIn([]byte("first\n" + content))
			if len(found) != 1 || found[0].pattern.id != k.id || found[0].line < 2 {
				t.Errorf("%s, %s: %d findings", kind, form, len(found))
			}
		}
	}
}

// A short key is one line, and "/", "+" and "=" are often written out in it.
func TestKeys_WrittenOutSigns(t *testing.T) {
	letters := strings.NewReplacer("/", "a", "+", "b").Replace(keyLines(1, 57))
	key := letters[:15] + "/" + letters[15:30] + "+" + letters[30:44] + "/" + letters[44:] + "=="
	for name, by := range map[string][4]string{ // break, slash, plus, equals sign
		"PHP":           {`\n`, `\/`, "+", "="},
		"PHP, twice":    {`\\n`, `\\\/`, "+", "="},
		".NET":          {`\n`, "/", `\u002B`, "="},
		"all by number": {`\u000a`, `\u002f`, `\u002b`, `\u003d`},
		"in hex":        {`\x0A`, `\x2F`, `\x2B`, `\x3D`},
		"URL":           {"%0D%0A", "%2F", "%2B", "%3D"},
		"HTML":          {"&#10;", "&#47;", "&#43;", "&#61;"},
		"HTML, hex":     {"&#xA;", "&#x2F;", "&#x2B;", "&#x3D;"},
	} {
		body := strings.NewReplacer("/", by[1], "+", by[2], "=", by[3]).Replace(key)
		for _, kind := range []string{"PKCS#8", "OpenSSH", "PGP"} {
			k := keyExamples()[kind]
			for _, footer := range []string{by[0] + k.footer, ""} {
				if !hasKey(`{"key": "` + k.header + by[0] + body + footer + `"}` + "\n") {
					t.Errorf("%s, %s, footer %v: not found", name, kind, footer != "")
				}
			}
		}
	}
	k := keyExamples()["PKCS#8"]
	if !hasKey(k.header + "\n" + strings.ReplaceAll(key, "/", "{slash}") + "\n" + k.footer + "\n") {
		t.Error("an unknown spelling between header and footer hides a key")
	}
}

// A header that only gets mentioned is no key.
func TestKeys_AQuotedHeaderIsNone(t *testing.T) {
	for kind, k := range keyExamples() {
		for form, content := range map[string]string{
			"in a sentence":         "- finds `" + k.header + "` in docs/architecture/decisions and says so\n",
			"in a sentence, footer": "Between `" + k.header + "` and `" + k.footer + "` stands the key.\n",
			"in a changelog": "- The rule for `" + k.header + "` got a test (#602).\n  See 3914c341f0866bcc5d0e26c7cd8485eacff28b21 for the details.\n\n" +
				"## 1.2.0\n\n- Another change, in internal/infrastructure/steps.\n",
			"alone in a code block": "```\n" + k.header + "\n```\n\n## Installation\n\nRun it.\n",
			"dots":                  k.header + "\n...\n" + k.footer + "\n",
			"dots on one line":      `"` + k.header + `\n...\n` + k.footer + `"` + "\n",
			"to fill in":            k.header + "\n<your key here>\n" + k.footer + "\n",
			"nothing between":       k.header + "\n" + k.footer + "\n",
			"end of the file":       "x = " + k.header,
			"end, line break":       k.header + "\n",
			"in code":               "\tif strings.HasPrefix(s, \"" + k.header + "\") {\n\t\treturn true\n\t}\n",
			"in a list of words":    "{\n \"pattern\": \"" + k.header + "\",\n \"literals\": [\n  \"BEGIN\",\n  \"username\",\n  \"password\",\n  \"PRIVATE\"\n ],\n \"metadata\": {}\n}\n",
			"several in a row":      strings.Repeat("\t\""+k.header+"\",\n", 3) + "}\n",
		} {
			if hasKey(content) {
				t.Errorf("%s, %s: reported", kind, form)
			}
		}
	}
	// PuTTY's file holds the public key first, and that is no secret.
	if k := keyExamples()["PuTTY"]; hasKey(k.header + "\nComment: mine\nPublic-Lines: 1\n" + keyLines(1, 60) + "\n") {
		t.Error("PuTTY's public part alone is reported")
	}
}

// Words that mark a made-up token say nothing here: they would stand in the
// header or in a line that is quickly taken out, with the real key behind it.
func TestKeys_NoWordHidesAKey(t *testing.T) {
	for _, word := range []string{"EXAMPLE", "DUMMY", "PLACEHOLDER"} {
		name := word + " PRIVATE" + " KEY"
		if !hasKey(dashes + "BEGIN " + name + dashes + "\n" + word + "\n" + keyLines(2, 64) + "\n" + dashes + "END " + name + dashes + "\n") {
			t.Errorf("%s hides a key", word)
		}
	}
}

// Another key in place of an old one is new, whatever stands before its text.
func TestKeys_TwoAreToldApart(t *testing.T) {
	for kind, k := range keyExamples() {
		one := secretsIn([]byte(k.header + "\n" + k.before + keyLines(4, 64) + "\n" + k.footer + "\n"))
		two := secretsIn([]byte(k.header + "\n" + k.before + keyLines(5, 64) + "\n" + k.footer + "\n"))
		again := secretsIn([]byte("\n\n" + k.header + "\n" + k.before + keyLines(4, 64) + "\n" + k.footer + "\n"))
		if len(one) != 1 || len(two) != 1 || len(again) != 1 {
			t.Errorf("%s: %d, %d, %d findings", kind, len(one), len(two), len(again))
			continue
		}
		if one[0].text == two[0].text || one[0].text != again[0].text {
			t.Errorf("%s: two keys look the same, or one looks like two", kind)
		}
	}
}

// Keys as the programs write them, made in a temporary folder.
func TestKeys_FromTheirPrograms(t *testing.T) {
	dir := t.TempDir()
	// gpg's agent needs a short path for its socket.
	home := dir
	if short, err := os.MkdirTemp("/tmp", "k"); err == nil {
		home = short
		t.Cleanup(func() { _ = os.RemoveAll(short) })
	}
	made := 0
	for _, m := range []struct{ name, program, script string }{
		{"OpenSSH", "ssh-keygen", `ssh-keygen -q -t ed25519 -N "" -C t -f key`},
		{"OpenSSH, encrypted", "ssh-keygen", `ssh-keygen -q -t ed25519 -N secret -C t -f key`},
		{"RSA", "ssh-keygen", `ssh-keygen -q -t rsa -b 2048 -m PEM -N "" -C t -f key`},
		{"PKCS#8", "openssl", `openssl ecparam -name prime256v1 -genkey -noout | openssl pkcs8 -topk8 -nocrypt -out key`},
		{"PKCS#8, encrypted", "openssl", `openssl ecparam -name prime256v1 -genkey -noout | openssl pkcs8 -topk8 -passout pass:secret -out key`},
		{"EC", "openssl", `openssl ecparam -name prime256v1 -genkey -out key`},
		{"PGP", "gpg", `gpg --homedir "$H" --batch --quiet --passphrase "" --quick-gen-key t@localhost ed25519 sign never && gpg --homedir "$H" --batch --armor --export-secret-keys > key; gpgconf --homedir "$H" --kill all`},
		{"cosign", "cosign", `COSIGN_PASSWORD= cosign generate-key-pair --output-key-prefix c && mv c.key key`},
		{"PuTTY", "puttygen", `puttygen -q -t ed25519 --new-passphrase /dev/null -o key`},
		{"age", "age-keygen", `age-keygen -o key`},
	} {
		if _, err := exec.LookPath(m.program); err != nil {
			t.Logf("%s: no %s here", m.name, m.program)
			continue
		}
		key := filepath.Join(dir, "key")
		_ = os.Remove(key)
		cmd := exec.Command("sh", "-c", m.script)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "H="+home)
		out, err := cmd.CombinedOutput()
		content, readErr := os.ReadFile(key)
		if readErr != nil || len(content) == 0 {
			t.Logf("%s: %s made no key here: %v %s", m.name, m.program, err, out)
			continue
		}
		made++
		if found := secretsIn(content); len(found) != 1 {
			t.Errorf("%s: %d findings in a real key", m.name, len(found))
		}
	}
	t.Logf("%d kinds made", made)
}

// In the final files and in a commit of the push alike.
func TestKeys_InThePush(t *testing.T) {
	for _, kind := range []string{"RSA, encrypted", "PGP", "SSH2", "PuTTY"} {
		h := newHistory(t)
		k := keyExamples()[kind]
		h.commit("a quoted header", "docs.md", "It begins with `"+k.header+"`.\n")
		h.passes()
		c := h.commit("add", "k.txt", "x\n"+keyForms(k)["as it is"])
		h.commit("remove", "k.txt", "")
		res := h.check()
		if res.Status != domain.StepFail || len(res.Findings) != 1 || res.Findings[0].Line != 2 || !strings.Contains(res.Findings[0].Message, c[:12]) {
			t.Errorf("%s: %+v", kind, res)
		}
	}
}
