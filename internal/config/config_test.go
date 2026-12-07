package config

import (
	"bytes"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// setup isolates Find from the real home and writes the config file (if any) with mode 600.
func setup(t *testing.T, toml string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "askpw", "config.toml")
	if toml != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestLoadDefaults(t *testing.T) {
	path := setup(t, "")
	c, rest, err := Load("run", []string{"--", "/usr/bin/restic", "backup"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := defaults()
	want.Label = "restic"
	want.PublicURL = "http://localhost:2525"
	want.Path, want.Dir = path, filepath.Dir(path)
	if !reflect.DeepEqual(c, want) {
		t.Errorf("got  %+v\nwant %+v", c, want)
	}
	if !reflect.DeepEqual(rest, []string{"/usr/bin/restic", "backup"}) {
		t.Errorf("rest %q", rest)
	}
}

func TestLoadPriority(t *testing.T) {
	file := "input_timeout = \"1m\"\nlabel = \"file\"\n[access]\nemails = [\"f@x\"]\n"
	tests := []struct {
		name    string
		env     []string
		args    []string
		timeout time.Duration
		label   string
	}{
		{"file", nil, nil, time.Minute, "file"},
		{"env", []string{"ASKPW_INPUT_TIMEOUT=2m"}, nil, 2 * time.Minute, "file"},
		{"option", []string{"ASKPW_INPUT_TIMEOUT=2m", "ASKPW_LABEL=env"}, []string{"--input-timeout", "3m"}, 3 * time.Minute, "env"},
		{"single dash", nil, []string{"-label=opt"}, time.Minute, "opt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t, file)
			c, _, err := Load("run", append(tt.args, "--", "cmd"), tt.env)
			if err != nil {
				t.Fatal(err)
			}
			if c.InputTimeout != tt.timeout || c.Label != tt.label {
				t.Errorf("timeout %v label %q", c.InputTimeout, c.Label)
			}
		})
	}

	setup(t, file)
	c, _, err := Load("run", []string{"--allow-echo", "--port=0", "--", "cmd"}, []string{"ASKPW_ACCESS_EMAILS=a@x, b@x", "ASKPW_NO_OUTPUT=true"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.AllowEcho || !c.NoOutput || c.Port != 0 || c.PublicURL != "" || !reflect.DeepEqual(c.Access.Emails, []string{"a@x", "b@x"}) {
		t.Errorf("%+v", c)
	}
}

func TestLoadFileErrors(t *testing.T) {
	tests := []struct {
		toml string
		want string // after "<path>:"
	}{
		{"lang = \"en\"\n[foo]\n", "2: unknown table [foo]"},
		{"[access]\nteam_domain = \"t.cloudflareaccess.com\"\nfoo = 1\n", "3: unknown key \"foo\""},
		{"emails = [\"a\"]", "1: unknown key \"emails\""},
		{"port = \"2525\"", "1: port must be an integer"},
		{"input_timeout = 300", "1: input_timeout must be a duration"},
		{"input_timeout = \"300\"", "1: input_timeout must be a duration"},
		{"allow_echo = \"yes\"", "1: allow_echo must be true or false"},
		{"[access]\nemails = \"a\"", "2: emails must be an array"},
		{"\nport = 70000", "2: port must be between"},
		{"lang = \"fr\"", "1: lang must be"},
		{"publish = \"ngrok\"", "1: publish must be"},
		{"max_repeats = 0", "1: max_repeats"},
		{"output_idle = \"0s\"", "1: output_idle must be greater"},
		{"close_grace = \"-1s\"", "1: close_grace must not be negative"},
		{"max_inputs = -1", "1: max_inputs must not be negative"},
		{"unpublish_after = \"-1s\"", "1: unpublish_after must not be negative"},
		{"[access]\nteam_domain = \"https://t.cloudflareaccess.com\"", "2: team_domain must be a bare host name"},
		{"[access]\nteam_domain = \"t.cloudflareaccess.com/\"", "2: team_domain must be a bare host name"},
		{"prompt = '('", "1: prompt is not a valid"},
		{"public_url = \"ftp://x\"", "1: public_url must"},
		{"public_url = \"http://x/?a=1\"", "1: public_url must"},
		{"x = 1\ny = 2\n[z]", "1: unknown key \"x\""}, // the first line wins
		{"port = 1.5", "1: floating"},
	}
	for _, tt := range tests {
		path := setup(t, tt.toml)
		_, _, err := Load("run", []string{"--", "cmd"}, nil)
		if err == nil || !strings.HasPrefix(err.Error(), path+":"+tt.want) {
			t.Errorf("%q: got %v, want %s", tt.toml, err, tt.want)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	cfOK := "publish = \"cloudflared\"\npublic_url = \"https://ask.example.com\"\n[access]\nteam_domain = \"t.cloudflareaccess.com\"\naud = \"a\"\nemails = [\"me@x\"]\n"
	tests := []struct {
		name, toml string
		env, args  []string
		want       string // part of the error; "" means no error
	}{
		{"env int", "", []string{"ASKPW_PORT=x"}, nil, "ASKPW_PORT: not an integer"},
		{"env bool", "", []string{"ASKPW_VERBOSE=1"}, nil, "ASKPW_VERBOSE: must be true or false"},
		{"env range", "", []string{"ASKPW_MAX_REPEATS=0"}, nil, "ASKPW_MAX_REPEATS: max_repeats"},
		{"option duration", "", nil, []string{"--input-timeout", "300"}, "not a duration"},
		{"option unknown", "", nil, []string{"--tunnel-name", "x"}, "not defined"},
		{"no command", "", nil, nil, "no command"},
		{"explicit missing", "", nil, []string{"--config", "/nonexistent.toml"}, "config file not found"},
		{"cloudflared ok", cfOK, nil, nil, ""},
		{"cloudflared trailing slash", strings.Replace(cfOK, ".com\"", ".com/\"", 1), nil, nil, ""},
		{"cloudflared missing aud", strings.Replace(cfOK, "aud = \"a\"\n", "", 1), nil, nil, "needs team_domain, aud and emails"},
		{"cloudflared empty emails", cfOK, []string{"ASKPW_ACCESS_EMAILS="}, nil, "needs team_domain"},
		{"cloudflared http", cfOK, nil, []string{"--public-url", "http://ask.example.com"}, "https://<hostname> only"},
		{"cloudflared path", cfOK, nil, []string{"--public-url", "https://ask.example.com/x"}, "https://<hostname> only"},
		{"cloudflared port", cfOK, nil, []string{"--public-url", "https://ask.example.com:8443"}, "https://<hostname> only"},
		{"cloudflared port 0", cfOK, nil, []string{"--port", "0"}, "port 0"},
		{"cloudflared no url", "publish = \"cloudflared\"", nil, nil, "hostname is unknown"},
		{"notify missing", "", nil, []string{"--notify-cmd", "/nonexistent/notify"}, "cannot be run"},
		{"public_url semicolon", "", nil, []string{"--public-url", "http://x/a;b"}, "public_url must"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t, tt.toml)
			args := tt.args
			if tt.name != "no command" {
				args = append(args, "--", "cmd")
			}
			_, _, err := Load("run", args, tt.env)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("got %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLoadNotifyCmd(t *testing.T) {
	setup(t, "")
	dir := t.TempDir()
	noexec := filepath.Join(dir, "no exec")
	exe := filepath.Join(dir, "notify me")
	os.WriteFile(noexec, []byte("#!/bin/sh\n"), 0o600)
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700)
	if _, _, err := Load("run", []string{"--notify-cmd", noexec, "--", "cmd"}, nil); err == nil {
		t.Error("not executable: no error")
	}
	c, _, err := Load("run", []string{"--", "cmd"}, []string{"ASKPW_NOTIFY_CMD=" + exe})
	if err != nil || c.NotifyCmd != exe {
		t.Errorf("got %q, %v", c.NotifyCmd, err)
	}
	os.Chmod(exe, 0o720) // others could replace what askpw runs
	if _, _, err := Load("run", []string{"--notify-cmd", exe, "--", "cmd"}, nil); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Errorf("group-writable: got %v", err)
	}
}

func TestLoadUnsafeConfigFile(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo.toml")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big.toml")
	os.WriteFile(big, bytes.Repeat([]byte("# x\n"), maxFile/4+1), 0o600)
	for path, want := range map[string]string{fifo: "regular file", dir: "regular file", big: "too large"} {
		done := make(chan error, 1)
		go func() { _, _, err := Load("run", []string{"--config", path, "--", "cmd"}, nil); done <- err }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want %q", filepath.Base(path), err, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: Load hangs", filepath.Base(path))
		}
	}
}

// status and down do not use the port, so a port 0 for "askpw run" does not stop them.
func TestLoadCloudflarePortZero(t *testing.T) {
	setup(t, "port = 0\npublic_url = \"https://ask.example.com\"\n")
	for _, sub := range []string{"cloudflare status", "cloudflare down"} {
		if _, _, err := Load(sub, nil, nil); err != nil {
			t.Errorf("%s: %v", sub, err)
		}
	}
	if _, _, err := Load("cloudflare up", []string{"--access-email", "me@example.com"}, nil); err == nil {
		t.Error("up with port 0: no error")
	}
	if _, _, err := Load("cloudflare up", []string{"--access-email", ""}, nil); err == nil || !strings.Contains(err.Error(), "empty address") {
		t.Errorf("empty --access-email: got %v", err)
	}
}

func TestLoadLanguage(t *testing.T) {
	setup(t, "lang = \"ja\"\nport = \"x\"\n")
	defer Load("run", []string{"--lang", "en", "--", "cmd"}, nil) // back to English for other tests
	_, _, err := Load("run", []string{"--", "cmd"}, []string{"ASKPW_LANG=ja"})
	if err == nil || !strings.Contains(err.Error(), "整数で書いて") {
		t.Errorf("got %v", err)
	}
}

func TestLoadPermission(t *testing.T) {
	path := setup(t, "lang = \"en\"\n")
	if err := os.Chmod(path, 0o620); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load("run", []string{"--", "cmd"}, nil); err == nil || !strings.Contains(err.Error(), "not writable by others") {
		t.Errorf("got %v", err)
	}
	os.Chmod(path, 0o644)
	if _, _, err := Load("run", []string{"--", "cmd"}, nil); err != nil {
		t.Error(err)
	}
}

func TestLoadCloudflare(t *testing.T) {
	setup(t, "public_url = \"https://old.example.com\"\nport = 3000\n[access]\nemails = [\"f@x\"]\n")
	c, _, err := Load("cloudflare up", []string{"--hostname", "ask.example.com", "--access-email", "a@x", "--access-email", "b@x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if c.PublicURL != "https://ask.example.com" || c.Port != 3000 || c.Cloudflare.TunnelName != "askpw-"+host ||
		!reflect.DeepEqual(c.Access.Emails, []string{"a@x", "b@x"}) {
		t.Errorf("%+v", c)
	}

	setup(t, "")
	if _, _, err := Load("cloudflare up", nil, nil); err == nil || !strings.Contains(err.Error(), "hostname is unknown") {
		t.Errorf("no hostname: %v", err)
	}
	if _, _, err := Load("cloudflare up", []string{"--hostname", "a.example.com", "extra"}, nil); err == nil {
		t.Error("extra args: no error")
	}
	if _, _, err := Load("cloudflare up", []string{"--hostname", "a.example.com", "--input-timeout", "1m"}, nil); err == nil {
		t.Error("run option: no error")
	}
	// The file does not exist yet: cloudflare up creates it there.
	dir := t.TempDir()
	c, _, err = Load("cloudflare up", []string{"--config", dir + "/x.toml", "--hostname", "a.example.com"}, nil)
	if err != nil || c.Path != dir+"/x.toml" || c.Dir != dir {
		t.Errorf("%+v %v", c, err)
	}
	// Only up may name a file that does not exist; up-only options are refused by status and down.
	for _, c := range []struct {
		sub  string
		args []string
		err  string
	}{
		{"cloudflare status", []string{"--config", dir + "/x.toml", "--hostname", "a.example.com"}, "not found"},
		{"cloudflare down", []string{"--config", dir + "/x.toml"}, "not found"},
		{"cloudflare down", []string{"--hostname", "a.example.com", "--access-email", "a@x"}, "not defined"},
		{"cloudflare up", []string{"--hostname", "https://a.example.com"}, "bare host name"},
		{"cloudflare up", []string{"--hostname", "a.example.com/x"}, "bare host name"},
	} {
		if _, _, err := Load(c.sub, c.args, nil); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s %q: %v", c.sub, c.args, err)
		}
	}
	// Host names are lower-cased: Cloudflare and the JWT use lower case.
	c, _, err = Load("cloudflare up", []string{"--hostname", "Ask.Example.com"}, []string{"ASKPW_ACCESS_TEAM_DOMAIN=MyTeam.cloudflareaccess.com"})
	if err != nil || c.PublicURL != "https://ask.example.com" || c.Access.TeamDomain != "myteam.cloudflareaccess.com" {
		t.Errorf("%+v %v", c, err)
	}
}

func TestDiffLinesAndFromFile(t *testing.T) {
	path := setup(t, "publish = \"cloudflared\"\npublic_url = \"https://Ask.example.com/\"\nport = 2525\n[access]\nteam_domain = \"t.example.com\"\naud = \"old\"\nemails = [\"a@x\"]\n")
	want, err := FromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want.PublicURL, want.Access.Aud = "https://ask.example.com", "new"
	if got := DiffLines(want); got != "[access]\naud = \"new\"" {
		t.Errorf("DiffLines:\n%s", got)
	}
}

func TestLoadHelp(t *testing.T) {
	setup(t, "")
	if _, _, err := Load("run", []string{"-h"}, nil); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("got %v", err)
	}
}

func TestFind(t *testing.T) {
	path := setup(t, "")
	if p, ok := findFile(""); p != path || ok {
		t.Errorf("none: %q %v", p, ok)
	}
	if p, ok := findFile("/nonexistent.toml"); p != "/nonexistent.toml" || ok {
		t.Errorf("explicit: %q %v", p, ok)
	}
	path = setup(t, "x = 1")
	if p, ok := findFile(""); p != path || !ok {
		t.Errorf("user: %q %v", p, ok)
	}
}

func TestWriteNew(t *testing.T) {
	path := setup(t, "")
	c, _, err := Load("cloudflare up", []string{"--hostname", "ask.example.com", "--access-email", `odd"name\@x`, "--tunnel-name", "askpw-nas"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Access.TeamDomain, c.Access.Aud = "team.cloudflareaccess.com", "aud123"
	if err := WriteNew(path, c); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, %v", p, st.Mode(), err)
		}
	}
	r, _, err := Load("run", []string{"--", "cmd"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Publish != "cloudflared" || r.PublicURL != c.PublicURL || r.Port != c.Port || r.Cloudflare != c.Cloudflare ||
		!reflect.DeepEqual(r.Access, c.Access) {
		t.Errorf("read back %+v", r)
	}

	before, _ := os.ReadFile(path)
	if err := WriteNew(path, defaults()); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second write: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("overwritten")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".config-*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestLangArg(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--lang", "ja", "--", "x"}, "ja"},
		{[]string{"-lang=ja"}, "ja"},
		{[]string{"--input-timeout", "5m", "--", "--lang", "ja"}, ""},
		{[]string{"--lang"}, ""},
	} {
		if got := langArg(c.args); got != c.want {
			t.Errorf("langArg(%q) = %q, want %q", c.args, got, c.want)
		}
	}
}
