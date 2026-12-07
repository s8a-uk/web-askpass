package config

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

// tomlValue is one of string, int64, bool or []string.
type tomlValue any

// tomlTables maps a table name ("" for the top level) to the table.
type tomlTables map[string]tomlTable

// tomlTable is the keys of one table and the line of its header (0 for the top level).
type tomlTable struct {
	Line int
	Keys map[string]tomlEntry
}

// tomlEntry is a value and the line it was read from.
type tomlEntry struct {
	Value tomlValue
	Line  int
}

var (
	intRe     = regexp.MustCompile(`^[+-]?(0|[1-9][0-9]*)$`)
	dateRe    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}|^[0-9]{2}:[0-9]{2}`)
	baseRe    = regexp.MustCompile(`^[+-]?0[xob]`)
	specialRe = regexp.MustCompile(`^[+-]?(inf|nan)$`)
	numRe     = regexp.MustCompile(`^[+-]?[0-9]`)
)

// parseTOML reads the subset of TOML the config file uses.
// It returns the first error as "<name>:<line>: <reason>".
func parseTOML(name string, data []byte) (tomlTables, error) {
	tables := tomlTables{"": {Keys: map[string]tomlEntry{}}}
	cur := ""
	for i, line := range strings.Split(string(data), "\n") {
		n := i + 1
		fail := func(text string) error { return fmt.Errorf("%s:%d: %s", name, n, text) }
		line = strings.TrimSuffix(line, "\r")
		if !utf8.ValidString(line) {
			return nil, fail(msg.T("toml.invalid_utf8"))
		}
		if strings.ContainsFunc(line, func(r rune) bool { return r < 0x20 && r != '\t' || r == 0x7f }) {
			return nil, fail(msg.T("toml.control_char"))
		}
		s := trimWS(line)
		switch {
		case s == "" || s[0] == '#':
			continue
		case strings.HasPrefix(s, "[["):
			return nil, fail(msg.T("toml.array_of_tables"))
		case s[0] == '[':
			end := strings.IndexByte(s, ']')
			if end < 0 {
				return nil, fail(msg.T("toml.bad_table"))
			}
			t := trimWS(s[1:end])
			if strings.Contains(t, ".") {
				return nil, fail(msg.T("toml.nested_table"))
			}
			if !isBareKey(t) {
				return nil, fail(msg.T("toml.bad_table"))
			}
			if rest := trimWS(s[end+1:]); rest != "" && rest[0] != '#' {
				return nil, fail(msg.T("toml.trailing"))
			}
			if _, ok := tables[t]; ok {
				return nil, fail(msg.T("toml.dup_table", t))
			}
			tables[t] = tomlTable{Line: n, Keys: map[string]tomlEntry{}}
			cur = t
			continue
		}
		if s[0] == '"' || s[0] == '\'' {
			return nil, fail(msg.T("toml.quoted_key"))
		}
		k := 0
		for k < len(s) && isKeyChar(s[k]) {
			k++
		}
		key, rest := s[:k], trimWS(s[k:])
		if strings.HasPrefix(rest, ".") {
			return nil, fail(msg.T("toml.dotted_key"))
		}
		if key == "" {
			return nil, fail(msg.T("toml.bad_key"))
		}
		if !strings.HasPrefix(rest, "=") {
			return nil, fail(msg.T("toml.no_equals"))
		}
		v, rest, err := parseValue(trimWS(rest[1:]))
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", name, n, err)
		}
		if rest = trimWS(rest); rest != "" && rest[0] != '#' {
			return nil, fail(msg.T("toml.trailing"))
		}
		if _, ok := tables[cur].Keys[key]; ok {
			return nil, fail(msg.T("toml.dup_key", key))
		}
		tables[cur].Keys[key] = tomlEntry{Value: v, Line: n}
	}
	return tables, nil
}

// parseValue reads one value from the start of s and returns the rest.
func parseValue(s string) (tomlValue, string, error) {
	switch {
	case s == "" || s[0] == '#':
		return nil, "", errors.New(msg.T("toml.no_value"))
	case s[0] == '"' || s[0] == '\'':
		return parseString(s)
	case s[0] == '{':
		return nil, "", errors.New(msg.T("toml.inline_table"))
	case s[0] == '[':
		return parseArray(s[1:])
	}
	end := strings.IndexAny(s, " \t,]#")
	if end < 0 {
		end = len(s)
	}
	tok := s[:end]
	switch {
	case tok == "true" || tok == "false":
		return tok == "true", s[end:], nil
	case intRe.MatchString(tok):
		i, err := strconv.ParseInt(tok, 10, 64)
		if err != nil {
			return nil, "", errors.New(msg.T("toml.int_range"))
		}
		return i, s[end:], nil
	case dateRe.MatchString(tok):
		return nil, "", errors.New(msg.T("toml.datetime"))
	case baseRe.MatchString(tok):
		return nil, "", errors.New(msg.T("toml.int_format"))
	case specialRe.MatchString(tok) || numRe.MatchString(tok) && strings.ContainsAny(tok, ".eE"):
		return nil, "", errors.New(msg.T("toml.float"))
	case numRe.MatchString(tok):
		return nil, "", errors.New(msg.T("toml.int_format"))
	}
	return nil, "", errors.New(msg.T("toml.bad_value"))
}

func parseArray(s string) (tomlValue, string, error) {
	arr := []string{}
	for {
		s = trimWS(s)
		switch {
		case s == "" || s[0] == '#':
			return nil, "", errors.New(msg.T("toml.multiline_array"))
		case s[0] == ']':
			return arr, s[1:], nil
		case s[0] != '"' && s[0] != '\'':
			if s[0] == ',' {
				return nil, "", errors.New(msg.T("toml.bad_array"))
			}
			return nil, "", errors.New(msg.T("toml.array_type"))
		}
		v, rest, err := parseString(s)
		if err != nil {
			return nil, "", err
		}
		arr = append(arr, v.(string))
		s = trimWS(rest)
		switch {
		case strings.HasPrefix(s, ","):
			s = s[1:]
		case strings.HasPrefix(s, "]"):
		case s == "" || s[0] == '#':
			return nil, "", errors.New(msg.T("toml.multiline_array"))
		default:
			return nil, "", errors.New(msg.T("toml.bad_array"))
		}
	}
}

// parseString reads a basic ("...") or literal ('...') string at the start of s.
func parseString(s string) (tomlValue, string, error) {
	q := s[0]
	if strings.HasPrefix(s, strings.Repeat(string(q), 3)) {
		return nil, "", errors.New(msg.T("toml.multiline_string"))
	}
	if q == '\'' {
		end := strings.IndexByte(s[1:], '\'')
		if end < 0 {
			return nil, "", errors.New(msg.T("toml.unterminated"))
		}
		return s[1 : 1+end], s[2+end:], nil
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			return b.String(), s[i+1:], nil
		case '\\':
			if i+1 >= len(s) {
				return nil, "", errors.New(msg.T("toml.unterminated"))
			}
			i++
			switch s[i] {
			case '"', '\\':
				b.WriteByte(s[i])
			case 'b':
				b.WriteByte('\b')
			case 't':
				b.WriteByte('\t')
			case 'n':
				b.WriteByte('\n')
			case 'f':
				b.WriteByte('\f')
			case 'r':
				b.WriteByte('\r')
			case 'u', 'U':
				n := 4
				if s[i] == 'U' {
					n = 8
				}
				if i+n >= len(s) {
					return nil, "", errors.New(msg.T("toml.bad_escape"))
				}
				r, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
				if err != nil || !utf8.ValidRune(rune(r)) {
					return nil, "", errors.New(msg.T("toml.bad_escape"))
				}
				b.WriteRune(rune(r))
				i += n
			default:
				return nil, "", errors.New(msg.T("toml.bad_escape"))
			}
		default:
			b.WriteByte(c)
		}
	}
	return nil, "", errors.New(msg.T("toml.unterminated"))
}

func isKeyChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func isBareKey(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isKeyChar(s[i]) {
			return false
		}
	}
	return s != ""
}

// trimWS trims TOML whitespace (space and tab only).
func trimWS(s string) string { return strings.Trim(s, " \t") }

// quote writes s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
