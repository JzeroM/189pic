package syncer

import "strings"

// NormalizeIncludeRules canonicalises the job's include rules: rules are
// separated by ASCII semicolons, surrounding spaces and empty items are
// dropped, and duplicate keywords are removed while preserving order.
// Matching is case-sensitive, so "libitv" and "LibITV" stay distinct.
func NormalizeIncludeRules(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	seen := make(map[string]bool)
	var out []string
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return strings.Join(out, ";")
}

// MatchInclude reports whether a file name satisfies the job's include rules.
// An empty rule set matches everything. Multiple keywords are OR-ed: a name is
// included as soon as it contains any one keyword (case-sensitive substring
// match on the file name only, never on parent directories).
func MatchInclude(name, rules string) bool {
	hasRule := false
	for _, part := range strings.Split(rules, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		hasRule = true
		if strings.Contains(name, part) {
			return true
		}
	}
	return !hasRule
}
