package config

import (
	"fmt"
	"strings"
)

// validateMatchLabels rejects lists that would hide a backend's logs.
func validateMatchLabels(matchLabels map[string][]string) error {
	for name, values := range matchLabels {
		// Without values, no query would ever match.
		if len(values) == 0 {
			return fmt.Errorf("match_labels.%s needs at least one value", name)
		}
		// Values are exact, so a regex would match almost no query. Only clear
		// cases are rejected: c++ and a|b are valid label values.
		for _, value := range values {
			if strings.Contains(value, ".*") || strings.Contains(value, ".+") ||
				strings.HasPrefix(value, "^") || strings.HasSuffix(value, "$") {
				return fmt.Errorf("match_labels.%s: %q looks like a regular expression, list the exact values", name, value)
			}
		}
	}
	return nil
}
