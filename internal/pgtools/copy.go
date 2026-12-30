package pgtools

import "strings"

// HasCopyFromStdin detects a COPY command that would make PostgreSQL wait for
// input on the connection. It ignores comments, quoted text, and COPY queries.
func HasCopyFromStdin(sql string, standardStrings bool) bool {
	var depth int
	atStart, copyCommand, afterFrom := true, false, false
	for sql != "" {
		var token string
		token, sql = nextSQLToken(sql, standardStrings)
		switch token {
		case "":
			continue
		case ";":
			depth, atStart, copyCommand, afterFrom = 0, true, false, false
			continue
		}
		if atStart {
			copyCommand = strings.EqualFold(token, "copy")
			atStart = false
			continue
		}
		if !copyCommand {
			continue
		}
		if afterFrom {
			if strings.EqualFold(token, "stdin") {
				return true
			}
			copyCommand = false
			continue
		}
		switch {
		case token == "(":
			depth++
		case token == ")":
			depth--
		case depth == 0 && strings.EqualFold(token, "from"):
			afterFrom = true
		case depth == 0 && strings.EqualFold(token, "to"):
			copyCommand = false
		}
	}
	return false
}

// nextSQLToken returns an empty token for whitespace and comments, and an
// opaque token for quoted strings and identifiers.
func nextSQLToken(sql string, standardStrings bool) (token, rest string) {
	switch {
	case strings.ContainsRune(" \t\r\n\f\v", rune(sql[0])):
		return "", sql[1:]
	case strings.HasPrefix(sql, "--"):
		if end := strings.IndexAny(sql, "\r\n"); end != -1 {
			return "", sql[end+1:]
		}
		return "", ""
	case strings.HasPrefix(sql, "/*"):
		return "", skipBlockComment(sql[2:])
	case sql[0] == '\'' || sql[0] == '"':
		return "quoted", skipQuotedSQL(sql, sql[0] == '\'' && !standardStrings)
	case len(sql) > 1 && (sql[0] == 'e' || sql[0] == 'E') && sql[1] == '\'':
		return "quoted", skipQuotedSQL(sql[1:], true)
	case sql[0] == '$':
		if end := dollarQuoteEnd(sql); end != 0 {
			_, rest, _ = strings.Cut(sql[end:], sql[:end])
			return "quoted", rest
		}
	case isSQLIdentifierStart(sql[0]):
		end := 1
		for end < len(sql) && (isSQLIdentifierPart(sql[end]) || sql[end] == '$') {
			end++
		}
		return sql[:end], sql[end:]
	}
	return sql[:1], sql[1:]
}

func skipBlockComment(sql string) string {
	depth := 1
	for len(sql) >= 2 {
		switch sql[:2] {
		case "/*":
			depth++
			sql = sql[2:]
		case "*/":
			depth--
			sql = sql[2:]
			if depth == 0 {
				return sql
			}
		default:
			sql = sql[1:]
		}
	}
	return ""
}

func skipQuotedSQL(sql string, backslashEscapes bool) string {
	quote := sql[0]
	for i := 1; i < len(sql); i++ {
		switch {
		case backslashEscapes && sql[i] == '\\':
			i++
		case sql[i] == quote:
			if i+1 < len(sql) && sql[i+1] == quote {
				i++
				continue
			}
			if quote == '\'' {
				// PostgreSQL joins single-quoted literals separated by a
				// newline and keeps the escaping mode of the first literal.
				if next := continuedString(sql[i+1:]); next != 0 {
					i += next
					continue
				}
			}
			return sql[i+1:]
		}
	}
	return ""
}

func continuedString(sql string) int {
	newline := false
	for i := 0; i < len(sql); i++ {
		switch sql[i] {
		case '\n', '\r':
			newline = true
		case ' ', '\t', '\f', '\v':
		case '-':
			if !strings.HasPrefix(sql[i:], "--") {
				return 0
			}
			end := strings.IndexAny(sql[i:], "\r\n")
			if end == -1 {
				return 0
			}
			i += end - 1
		case '\'':
			if newline {
				return i + 1
			}
			return 0
		default:
			return 0
		}
	}
	return 0
}

func dollarQuoteEnd(sql string) int {
	if len(sql) < 2 {
		return 0
	}
	end := 1
	if isSQLIdentifierStart(sql[end]) {
		end++
		for end < len(sql) && isSQLIdentifierPart(sql[end]) {
			end++
		}
	}
	if end < len(sql) && sql[end] == '$' {
		return end + 1
	}
	return 0
}

func isSQLIdentifierStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 128
}

func isSQLIdentifierPart(c byte) bool {
	return isSQLIdentifierStart(c) || c >= '0' && c <= '9'
}
