package cascade

import (
	"regexp"
	"strings"
)

var dated = regexp.MustCompile(`^-(\d{8}|\d{4}-\d{2}-\d{2})$`)

// SameModel reports whether a provider or harness named the configured
// model. The provider may return the dated name of that model.
func SameModel(want, got string) bool {
	rest, same := strings.CutPrefix(got, want)
	return same && (rest == "" || dated.MatchString(rest))
}
