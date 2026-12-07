package config

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestParseTOML(t *testing.T) {
	src := `# comment
a = "x\"y\\z\b\t\n\f\r\u00e9\U0001F600" # trailing comment
b = 'C:\path\(re)'
n = -42
p = +7
z = 0
t = true
f = false
e = []
l = [ "a", 'b', ]

[ access ]
emails = ["me@example.com"]
key-with_dash = "ok"
`
	got, err := parseTOML("c.toml", []byte(strings.ReplaceAll(src, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	want := tomlTables{
		"": {Keys: map[string]tomlEntry{
			"a": {"x\"y\\z\b\t\n\f\ré\U0001F600", 2},
			"b": {`C:\path\(re)`, 3},
			"n": {int64(-42), 4},
			"p": {int64(7), 5},
			"z": {int64(0), 6},
			"t": {true, 7},
			"f": {false, 8},
			"e": {[]string{}, 9},
			"l": {[]string{"a", "b"}, 10},
		}},
		"access": {Line: 12, Keys: map[string]tomlEntry{
			"emails":        {[]string{"me@example.com"}, 13},
			"key-with_dash": {"ok", 14},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestParseTOMLErrors(t *testing.T) {
	tests := []struct {
		src  string
		line int
		want string // part of the English message
	}{
		{"[a.b]", 1, "nested tables"},
		{"\n[[a]]", 2, "arrays of tables"},
		{"x = {a = 1}", 1, "inline tables"},
		{"x = 1979-05-27", 1, "dates"},
		{"x = 07:32:00", 1, "dates"},
		{`x = """a"""`, 1, "multi-line strings"},
		{"x = '''a'''", 1, "multi-line strings"},
		{"x = 1.5", 1, "floating"},
		{"x = 1e3", 1, "floating"},
		{"x = inf", 1, "floating"},
		{"x = 0x1F", 1, "decimal"},
		{"x = 0xBEEF", 1, "decimal"},
		{"x = -nan", 1, "floating"},
		{"x = 1_000", 1, "decimal"},
		{"x = 007", 1, "decimal"},
		{"x = 99999999999999999999", 1, "out of range"},
		{"x = [\n\"a\"]", 1, "one line"},
		{"x = [\"a\",", 1, "one line"},
		{"x = [1, 2]", 1, "strings"},
		{`x = [["a"]]`, 1, "strings"},
		{`x = [,]`, 1, "invalid array"},
		{`x = ["a" "b"]`, 1, "invalid array"},
		{"a = 1\n\na = 2", 3, "twice"},
		{"[a]\n[a]", 2, "twice"},
		{"[a]\n\n\n[]", 4, "table header"},
		{"[a", 1, "table header"},
		{"[a] x", 1, "after the value"},
		{`x = "a" b`, 1, "after the value"},
		{"x = true1", 1, "invalid value"},
		{"x = yes", 1, "invalid value"},
		{"x =", 1, "missing value"},
		{"x = # c", 1, "missing value"},
		{"x", 1, `"="`},
		{"x y = 1", 1, `"="`},
		{"a.b = 1", 1, "dotted"},
		{`"a" = 1`, 1, "quoted"},
		{"= 1", 1, "invalid key"},
		{`x = "abc`, 1, "unterminated"},
		{`x = 'abc`, 1, "unterminated"},
		{`x = "\q"`, 1, "escape"},
		{`x = "\x41"`, 1, "escape"},
		{`x = "\uD800"`, 1, "escape"},
		{`x = "\u12"`, 1, "escape"},
		{"ok = 1\nx = \"\xff\"", 2, "UTF-8"},
		{"x = \"a\x01\"", 1, "control"},
	}
	for _, tt := range tests {
		_, err := parseTOML("c.toml", []byte(tt.src))
		if err == nil {
			t.Errorf("%q: no error", tt.src)
			continue
		}
		prefix := "c.toml:" + strconv.Itoa(tt.line) + ": "
		if !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q: got %q, want %q...%q", tt.src, err, prefix, tt.want)
		}
	}
}

func TestQuoteRoundTrip(t *testing.T) {
	for _, s := range []string{"", `a"b\c`, "tab\tnl\nesc\x1b", "日本語", "#not comment"} {
		got, err := parseTOML("q", []byte("x = "+quote(s)))
		if err != nil || got[""].Keys["x"].Value != s {
			t.Errorf("%q: got %v, %v", s, got, err)
		}
	}
}
