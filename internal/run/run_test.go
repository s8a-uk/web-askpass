package run

import (
	"regexp"
	"testing"
)

// The prompt pattern is matched against the last line only, as the README says.
func TestPromptMatchesLastLine(t *testing.T) {
	re := regexp.MustCompile(`^OTP:`)
	for tail, want := range map[string]bool{
		"connecting...\r\nOTP: ":      true,  // ^ is the start of the last line
		"OTP: \r\nwaiting for server": false, // an earlier line does not count
	} {
		if got := re.MatchString(lastLine(string(stripANSI([]byte(tail))))); got != want {
			t.Errorf("%q: got %v, want %v", tail, got, want)
		}
	}
}

func TestPromptCounter(t *testing.T) {
	var c promptCounter
	for _, s := range []struct {
		prompt       string
		count, kinds int
	}{
		{"Password:", 1, 1},
		{"Password:", 2, 1}, // asked again: a repeat, not a new kind
		{"PIN:", 1, 2},
		{"Password:", 1, 3}, // alternating prompts count as new kinds, so max_inputs still stops a loop
	} {
		c.see(s.prompt)
		if c.count != s.count || c.kinds != s.kinds {
			t.Fatalf("after %q: count %d kinds %d, want %d %d", s.prompt, c.count, c.kinds, s.count, s.kinds)
		}
	}
}
