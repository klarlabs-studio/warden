package domain

import (
	"net/url"
	"strings"
)

// ForgeRepo names one repository on a forge: the host its API answers on,
// and the owner and name in that host's namespace.
type ForgeRepo struct {
	Host  string
	Owner string
	Name  string
}

// Slug is owner/name, the form the forge's API paths take.
func (r ForgeRepo) Slug() string { return r.Owner + "/" + r.Name }

// ParseForgeRepo maps a git remote URL to the forge repository it names
// (ADR 0015 §2.2). It accepts the forms a forge hands out, and nothing
// else:
//
//   - scp-like ssh: [user@]host:owner/name[.git]
//   - ssh://[user@]host[:port]/owner/name[.git]
//   - https://[userinfo@]host/owner/name[.git]
//
// The path must be exactly owner/name. A local path, file://, plain http,
// an https port, a query, or any other shape is refused (false): a status
// is posted to the repository this names, so a URL it cannot map
// unambiguously must not be guessed at. Userinfo is dropped and never part
// of the result, since an https remote can carry a token there.
func ParseForgeRepo(raw string) (ForgeRepo, bool) {
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return ForgeRepo{}, false
	}
	var host, path string
	switch {
	case strings.HasPrefix(raw, "ssh://"), strings.HasPrefix(raw, "https://"):
		u, err := url.Parse(raw)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
			return ForgeRepo{}, false
		}
		host = u.Hostname()
		if u.Port() != "" && u.Scheme == "https" {
			return ForgeRepo{}, false // gh addresses a host, not a port
		}
		path = strings.TrimPrefix(u.Path, "/")
	case strings.Contains(raw, "://"):
		return ForgeRepo{}, false // file://, http://, git://, ext::…
	default:
		// scp-like: everything before the first ':' is [user@]host, and there
		// must be no '/' before it (else git reads it as a local path).
		var ok bool
		host, path, ok = strings.Cut(raw, ":")
		if !ok || host == "" || strings.Contains(host, "/") {
			return ForgeRepo{}, false
		}
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		if strings.HasPrefix(path, "/") {
			return ForgeRepo{}, false
		}
	}
	if !validHost(host) {
		return ForgeRepo{}, false
	}
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || !validSegment(parts[0]) || !validSegment(parts[1]) {
		return ForgeRepo{}, false
	}
	return ForgeRepo{Host: strings.ToLower(host), Owner: parts[0], Name: parts[1]}, true
}

func validHost(h string) bool {
	return h != "" && !strings.HasPrefix(h, "-") && !strings.HasPrefix(h, ".") && onlyChars(h, ".-")
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.HasPrefix(s, "-") && onlyChars(s, ".-_")
}

// onlyChars reports whether s holds only ASCII letters, digits and extra.
func onlyChars(s, extra string) bool {
	for _, c := range s {
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && !strings.ContainsRune(extra, c) {
			return false
		}
	}
	return true
}
