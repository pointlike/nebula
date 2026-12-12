package postgres

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// DDL converts only the common storage types in shared schema declarations.
func DDL(sql string) string {
	var b strings.Builder
	var copied int
	for i, j := token(sql, 0); i < len(sql); i, j = token(sql, j) {
		var replacement string
		switch {
		case strings.EqualFold(sql[i:j], "INTEGER"):
			if end, ok := follows(sql, j, "PRIMARY", "KEY", "AUTOINCREMENT"); ok {
				j, replacement = end, "BIGSERIAL PRIMARY KEY"
			} else {
				replacement = "BIGINT"
			}
		case strings.EqualFold(sql[i:j], "BLOB"):
			replacement = "BYTEA"
		case strings.EqualFold(sql[i:j], "WITHOUT"):
			end, ok := follows(sql, j, "ROWID")
			if !ok {
				continue
			}
			j = end
		default:
			continue
		}
		b.WriteString(sql[copied:i])
		b.WriteString(replacement)
		copied = j
	}
	b.WriteString(sql[copied:])
	return b.String()
}

type param struct {
	ordinal int
	name    string
}

type plan struct {
	sql    string
	params []param // dense PostgreSQL index -> SQLite argument
}

// compile handles the store's static SQL, never user SQL. PostgreSQL rejects
// gaps in parameter numbering because unused parameters have no inferred type.
func compile(query string) (plan, error) {
	var q plan
	var b strings.Builder
	var next, copied, last int
	var ignore, returning bool
	ordinals := make(map[int]int)
	names := make(map[string]int)
	first := true
	for i, j := token(query, 0); i < len(query); i, j = token(query, j) {
		s := query[i:j]
		if s == ";" {
			first = true
			continue
		}
		if first {
			if ignore {
				return q, errors.New("postgres: INSERT OR IGNORE requires a single statement")
			}
			// A store must never end the driver's transaction (including in
			// a batch). Savepoints for grouped writes are inside the fence.
			switch strings.ToUpper(s) {
			case "SELECT", "WITH", "VALUES", "UPDATE", "DELETE", "CREATE", "ALTER", "DROP",
				"TRUNCATE", "SAVEPOINT", "RELEASE", "EXPLAIN", "SHOW", "ANALYZE", "LOCK":
			case "INSERT":
				if end, ok := follows(query, j, "OR", "IGNORE", "INTO"); ok && last == 0 {
					b.WriteString(query[:i])
					b.WriteString("INSERT INTO")
					ignore, j, copied = true, end, end
				}
			case "ROLLBACK":
				if _, ok := follows(query, j, "TO"); !ok {
					return q, errors.New("postgres: transaction control is reserved to the driver")
				}
			default:
				return q, errors.New("postgres: unsupported store statement")
			}
			first = false
		}
		if ignore && !returning && strings.EqualFold(s, "RETURNING") {
			b.WriteString(query[copied:i])
			b.WriteString("ON CONFLICT DO NOTHING ")
			copied, returning = i, true
		}
		last = j
		var p param
		switch {
		case s == "?":
			p.ordinal = next + 1
		case len(s) > 1 && (s[0] == '?' || s[0] == '$' && digit(s[1])):
			n, err := strconv.Atoi(s[1:])
			if err != nil || n <= 0 || n > 65535 {
				return q, errors.New("postgres: invalid parameter index")
			}
			p.ordinal = n
		case len(s) > 1 && s[0] == ':' && s[1] != ':':
			p.name = s[1:]
			p.ordinal = names[p.name]
			if p.ordinal == 0 {
				p.ordinal = next + 1
				names[p.name] = p.ordinal
			}
		default:
			continue
		}
		next = max(next, p.ordinal)
		n := ordinals[p.ordinal]
		if n == 0 {
			q.params = append(q.params, p)
			n = len(q.params)
			ordinals[p.ordinal] = n
		}
		if b.Len() == 0 {
			b.Grow(len(query) + 8)
		}
		b.WriteString(query[copied:i])
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(n))
		copied = j
	}
	if ignore && !returning {
		b.WriteString(query[copied:last])
		b.WriteString(" ON CONFLICT DO NOTHING")
		copied = last
	}
	if copied == 0 {
		q.sql = query
	} else {
		b.WriteString(query[copied:])
		q.sql = b.String()
	}
	return q, nil
}

func (q plan) bind(args []driver.NamedValue) ([]driver.NamedValue, error) {
	out := make([]driver.NamedValue, len(q.params))
	for i, p := range q.params {
		n := p.ordinal - 1
		if p.name != "" {
			n = 0
			for n < len(args) && args[n].Name != p.name {
				n++
			}
			if n == len(args) {
				return nil, fmt.Errorf("postgres: missing named argument %q", p.name)
			}
		}
		if n >= len(args) {
			return nil, fmt.Errorf("postgres: missing argument %d", p.ordinal)
		}
		v := args[n].Value
		// Shared schemas use integers for bools. Keep []byte (including
		// typed nil) intact for pq's binary parameter protocol.
		if flag, ok := v.(bool); ok {
			v = int64(0)
			if flag {
				v = int64(1)
			}
		}
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out, nil
}

func follows(sql string, off int, words ...string) (int, bool) {
	for _, w := range words {
		i, j := token(sql, off)
		if !strings.EqualFold(sql[i:j], w) {
			return off, false
		}
		off = j
	}
	return off, true
}

func digit(c byte) bool  { return '0' <= c && c <= '9' }
func letter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c >= 128 }

// token skips trivia and consumes quoted strings, identifiers and dollar
// bodies atomically. The returned offsets preserve all intervening SQL.
func token(s string, i int) (int, int) {
	for i < len(s) {
		switch {
		case strings.IndexByte(" \t\r\n\f\v", s[i]) >= 0:
			i++
		case strings.HasPrefix(s[i:], "--"):
			for i < len(s) && s[i] != '\n' && s[i] != '\r' {
				i++
			}
		case strings.HasPrefix(s[i:], "/*"):
			i += 2
			for depth := 1; depth > 0 && i < len(s); {
				switch {
				case strings.HasPrefix(s[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(s[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
		default:
			return i, tokenEnd(s, i)
		}
	}
	return i, i
}

func tokenEnd(s string, i int) int {
	c := s[i]
	j := i + 1
	escape := (c == 'e' || c == 'E') && j < len(s) && s[j] == '\''
	if escape {
		c = '\''
		j++
	}
	switch {
	case c == '\'' || c == '"':
		for j < len(s) {
			j++
			if s[j-1] == c {
				if j == len(s) || s[j] != c {
					break
				}
				j++
			} else if escape && s[j-1] == '\\' && j < len(s) {
				j++
			}
		}
	case c == '?' || c == '$' && j < len(s) && digit(s[j]):
		for j < len(s) && digit(s[j]) {
			j++
		}
	case c == '$':
		for j < len(s) && (letter(s[j]) || digit(s[j])) {
			j++
		}
		if j < len(s) && s[j] == '$' {
			tag := s[i : j+1]
			if k := strings.Index(s[j+1:], tag); k >= 0 {
				return j + 1 + k + len(tag)
			}
			return len(s)
		}
	case c == ':' && j < len(s) && s[j] == ':':
		j++
	case letter(c) || c == ':' && j < len(s) && letter(s[j]):
		for j < len(s) && (letter(s[j]) || digit(s[j]) || s[j] == '$') {
			j++
		}
	}
	return j
}
