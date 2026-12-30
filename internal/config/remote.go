package config

import (
	"net/url"
	"path/filepath"
	"strings"
)

// Origin returns the comparable identity of the repository's origin remote, or
// "" when it has none that names a host.
func (p Project) Origin() string {
	if p.CommonDir == "" {
		return ""
	}
	content, ok := readSmallFile(filepath.Join(p.CommonDir, "config"))
	if !ok {
		return ""
	}
	return NormalizeRemote(gitConfigValue(content, `remote "origin"`, "url"))
}

// NormalizeRemote reduces a git remote to "host/path", so the SSH and HTTPS
// forms of one repository compare equal. The result has no credentials. A local
// path, or a value it cannot parse, gives "".
func NormalizeRemote(remote string) string {
	remote = strings.TrimSpace(remote)
	var host, path string
	if strings.Contains(remote, "://") {
		parsed, err := url.Parse(remote)
		if err != nil || parsed.Scheme == "file" {
			return ""
		}
		host, path = parsed.Hostname(), parsed.Path
	} else {
		// The scp form is [user@]host:path. A slash before the colon, or a one
		// letter host, is a local path.
		before, after, ok := strings.Cut(remote, ":")
		if !ok || strings.ContainsAny(before, `/\`) {
			return ""
		}
		host, path = before[strings.LastIndex(before, "@")+1:], after
		if len(host) < 2 {
			return ""
		}
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host + "/" + path)
}
