package main

import "testing"

func TestDispatchExitCodes(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"nope"}, 2},
		{[]string{"version"}, 0},
		{[]string{"help"}, 0},
		{[]string{"cloudflare"}, 2},
		{[]string{"cloudflare", "nope"}, 2},
		{[]string{"run"}, 125}, // no command
	} {
		if got := dispatch(c.args); got != c.code {
			t.Errorf("dispatch(%q) = %d, want %d", c.args, got, c.code)
		}
	}
}

func TestAppVersion(t *testing.T) {
	defer func(v string) { version = v }(version)
	for in, want := range map[string]string{"v0.1.0": "0.1.0", "0.1.0": "0.1.0"} {
		version = in
		if got := appVersion(); got != want {
			t.Errorf("appVersion() with %q = %q, want %q", in, got, want)
		}
	}
}
