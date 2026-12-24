package schema

import (
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type identifierGlobMatcher struct {
	patterns []string
}

func newIdentifierGlobMatcher(patterns []string) identifierGlobMatcher {
	cleaned := make([]string, 0, len(patterns))
	for _, raw := range patterns {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return identifierGlobMatcher{patterns: cleaned}
}

func (m identifierGlobMatcher) empty() bool {
	return len(m.patterns) == 0
}

func (m identifierGlobMatcher) matches(schemaName, objectName string) bool {
	for _, pattern := range m.patterns {
		if matchIdentifierGlob(pattern, schemaName, objectName) {
			return true
		}
	}
	return false
}

// matchIdentifierGlob matches a simple `*`-glob pattern against a database
// object identified by (schemaName, objectName).
//
//   - "*" matches every object in every schema.
//   - A pattern containing "." matches against "schema.name" (both unquoted and
//     quoted via pgtools.Identifier).
//   - A pattern without "." defaults to the "public" schema.
func matchIdentifierGlob(pattern, schemaName, objectName string) bool {
	if pattern == "*" {
		return true
	}
	rawKey := schemaName + "." + objectName
	identKey := pgtools.Identifier(schemaName, objectName)
	hasWildcard := strings.ContainsRune(pattern, '*')

	if strings.ContainsRune(pattern, '.') {
		if matchStarGlob(pattern, rawKey) || matchStarGlob(pattern, identKey) {
			return true
		}
		if !hasWildcard {
			pSchema, pName := pgtools.ParseTableName(pattern)
			if pName != "" && pgtools.Identifier(pSchema, pName) == identKey {
				return true
			}
		}
		return false
	}

	qualifiedPattern := DefaultSchema + "." + pattern
	if matchStarGlob(qualifiedPattern, rawKey) || matchStarGlob(qualifiedPattern, identKey) {
		return true
	}
	if !hasWildcard && pgtools.Identifier(DefaultSchema, pattern) == identKey {
		return true
	}
	return false
}

// matchStarGlob reports whether s matches pattern where '*' matches zero or
// more arbitrary characters.
func matchStarGlob(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pattern) && pattern[pi] == s[si] {
			pi++
			si++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
