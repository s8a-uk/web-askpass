package run

import (
	"bytes"
	"regexp"
	"testing"
)

func feedAll(value string, chunks ...string) string {
	var f echoFilter
	if value != "" {
		f.Expect([]byte(value))
	}
	var out []byte
	for _, c := range chunks {
		out = append(out, f.Feed([]byte(c))...)
	}
	return string(out)
}

// How the echoed value is removed from the output.
func TestEchoFilter(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		chunks      []string
		want        string
	}{
		{"one chunk", "alice", []string{"alice\r\nnext"}, "\r\nnext"},
		{"split across chunks", "123456", []string{"12", "34", "56\r\n"}, "\r\n"},
		{"unrelated output", "alice", []string{"al", "pha\r\n"}, "alpha\r\n"},
		{"only once", "y", []string{"y\r\n", "yes\r\n"}, "\r\nyes\r\n"},
		{"nothing expected", "", []string{"alice"}, "alice"},
		{"value at the end of a chunk", "123456", []string{"OTP code: 123456", "\r\n"}, "OTP code: \r\n"},
		{"not echoed: given up at the newline", "y", []string{"\r\n", "yes\r\n"}, "\r\nyes\r\n"},
		{"held start, then a newline", "123456", []string{"12", "\r\n123456"}, "12\r\n123456"},
	} {
		if got := feedAll(tc.value, tc.chunks...); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestEchoFilterZeroesValue(t *testing.T) {
	v := []byte("secret")
	var f echoFilter
	f.Expect(v)
	f.Feed([]byte("secret\r\n"))
	if !bytes.Equal(v, make([]byte, 6)) {
		t.Errorf("value not zeroed: %q", v)
	}
}

func TestStripANSI(t *testing.T) {
	esc := "\x1b[1;33mPass"
	tail := keepTail(nil, []byte(esc[:3])) // the sequence is split across chunks
	tail = keepTail(tail, []byte(esc[3:]+"word:\x1b[0m \x1b]0;title\x07\x1b]8;;https://x\x1b\\\x1b[38:2::1:2:3m\x1b=\x1b(B"))
	if got := string(stripANSI(tail)); got != "Password: " {
		t.Errorf("got %q", got)
	}
}

func TestKeepTail(t *testing.T) {
	tail := keepTail(nil, bytes.Repeat([]byte("a"), tailSize))
	tail = keepTail(tail, []byte("bc"))
	if len(tail) != tailSize || string(tail[tailSize-2:]) != "bc" {
		t.Errorf("len %d, end %q", len(tail), tail[tailSize-2:])
	}
}

func TestLastLine(t *testing.T) {
	for in, want := range map[string]string{
		"Sorry, try again.\r\n[sudo] password for dev: ": "[sudo] password for dev:",
		"Passphrase:\r\n":          "Passphrase:",
		"status\rPassword: ":       "Password:",
		"":                         "",
		"  \r\n":                   "",
		"Pass\x07\x00word:\u009b ": "Password:", // control characters do not reach the page or the log
	} {
		if got := lastLine(in); got != want {
			t.Errorf("lastLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultPrompt(t *testing.T) {
	re := regexp.MustCompile(`(?i)(password|passphrase|passcode|verification code|pin)[^\n]*[:：]\s*$`)
	for in, want := range map[string]bool{
		"[sudo] password for dev: ":              true,
		"Enter passphrase for key '/k': ":        true,
		"PIN: ":                                  true,
		"Verification code:":                     true,
		"パスワード for PIN：":                         true,
		"Password: \r\n":                         true,
		"Password: ok\r\n":                       false,
		"Username: ":                             false,
		"Overwrite existing file? [y/N]: ":       false,
		"Enter PIN> ":                            false,
		"password changed\r\nnext line":          false,
		"Password:\r\nwrong password\r\nretry> ": false,
	} {
		if got := re.MatchString(in); got != want {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}
