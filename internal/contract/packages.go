package contract

import (
	"errors"
	"regexp"
)

// Package identifiers are literal names for the selected native package manager,
// never options, version expressions, repository URLs or shell.
var packageName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9+._-]{0,126}[A-Za-z0-9+._])?$`)

// ValidatePackages is shared by the YAML loader and worker boundary.
func ValidatePackages(packages []string) error {
	seen := map[string]bool{}
	for _, name := range packages {
		if !packageName.MatchString(name) || seen[name] {
			return errors.New("invalid or duplicate environment.packages package name")
		}
		seen[name] = true
	}
	return nil
}
