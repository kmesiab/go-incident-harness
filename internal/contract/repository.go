package contract

import (
	"errors"
	"net/url"
	"path"
	"strings"
)

// ValidateRepositorySource applies the same source and revision rules to YAML
// configuration and direct worker calls. Names are validated by the caller.
func ValidateRepositorySource(r Repository) error {
	u, err := url.Parse(r.URL)
	if err != nil || !(u.Scheme == "https" && u.Hostname() != "" || u.Scheme == "file" && u.Host == "" && strings.HasPrefix(u.Path, "/") && path.Clean(u.Path) == u.Path && !strings.ContainsAny(u.Path, "\x00\r\n")) || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(r.URL, "\x00\r\n") {
		return errors.New("repository URL requires credential-free HTTPS or an absolute file URL inside the worker image")
	}
	if strings.HasPrefix(r.Revision, "-") || strings.ContainsAny(r.Revision, "\x00 \t\r\n") {
		return errors.New("invalid repository revision")
	}
	return nil
}
