// Package config merges options, ASKPW_* environment variables, the config file and defaults.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/s8a-uk/web-askpass/internal/msg"
)

// Config is the merged settings: defaults, config file, environment, then options.
type Config struct {
	Lang                         string
	Label, Prompt                string
	AllowEcho, NoOutput, Verbose bool
	InputTimeout, OutputIdle     time.Duration
	CloseGrace, UnpublishAfter   time.Duration
	MaxRepeats, MaxInputs        int
	Bind                         string
	Port                         int
	PublicURL, Publish           string // PublicURL has no trailing "/"; empty only when Port is 0 and it was not set
	Cloudflared                  string
	PublishTimeout               time.Duration
	NotifyCmd                    string // resolved and checked to be executable
	NotifyTimeout                time.Duration
	Cloudflare                   Cloudflare
	Access                       Access
	Dir                          string // directory of the config file (also of tunnel-token)
	Path                         string // the config file, or where "cloudflare up" creates it
}

type Cloudflare struct {
	TunnelName string
}

type Access struct {
	TeamDomain, Aud string
	Emails          []string
}

const (
	etcPath = "/etc/askpw/config.toml"
	maxFile = 1 << 20
)

// key is one setting: TOML table and name, option, and where it is stored.
type key struct {
	table, name string
	flag        string // option name for table keys; top-level keys use name with "-"
	run, cf     bool   // the subcommands that have the option
	upOnly      bool   // of the cloudflare actions, only up has the option
	usage       string
	ptr         func(*Config) any
	check       func(any) error
}

var keys = []key{
	{name: "lang", run: true, cf: true, usage: "language of messages and the page: " + strings.Join(msg.Langs(), ", "), ptr: func(c *Config) any { return &c.Lang }, check: func(v any) error {
		return cond(oneOf(v, msg.Langs()...), msg.T("config.lang", strings.Join(msg.Langs(), ", ")))
	}},
	{name: "label", run: true, usage: "name shown on the page and in notifications (default: the command name)", ptr: func(c *Config) any { return &c.Label }},
	{name: "prompt", run: true, usage: "regular expression (RE2) that detects a prompt", ptr: func(c *Config) any { return &c.Prompt }, check: checkRegexp},
	{name: "allow_echo", run: true, usage: "also answer prompts with echo on", ptr: func(c *Config) any { return &c.AllowEcho }},
	{name: "no_output", run: true, usage: "do not copy the command's output to stdout", ptr: func(c *Config) any { return &c.NoOutput }},
	{name: "input_timeout", run: true, usage: "how long to wait for one input", ptr: func(c *Config) any { return &c.InputTimeout }, check: positive("input_timeout")},
	{name: "max_repeats", run: true, usage: "how many times to ask the same prompt in a row", ptr: func(c *Config) any { return &c.MaxRepeats }, check: func(v any) error { return cond(v.(int) >= 1, msg.T("config.max_repeats")) }},
	{name: "max_inputs", run: true, usage: "how many different prompts to answer; the command is stopped at the next one (0: no limit)", ptr: func(c *Config) any { return &c.MaxInputs }, check: func(v any) error { return cond(v.(int) >= 0, msg.T("config.not_negative", "max_inputs")) }},
	{name: "output_idle", run: true, usage: "how long the output must stop before checking for a prompt", ptr: func(c *Config) any { return &c.OutputIdle }, check: positive("output_idle")},
	{name: "close_grace", run: true, usage: "how long to wait for the page to see the end before closing it", ptr: func(c *Config) any { return &c.CloseGrace }, check: func(v any) error { return cond(v.(time.Duration) >= 0, msg.T("config.not_negative", "close_grace")) }},
	{name: "unpublish_after", run: true, usage: "close the page and the tunnel when no prompt comes this long after an answer; they reopen at the next prompt (0: keep them open)", ptr: func(c *Config) any { return &c.UnpublishAfter }, check: func(v any) error {
		return cond(v.(time.Duration) >= 0, msg.T("config.not_negative", "unpublish_after"))
	}},
	{name: "bind", run: true, usage: "IP address to listen on", ptr: func(c *Config) any { return &c.Bind }, check: func(v any) error {
		return cond(net.ParseIP(v.(string)) != nil || v == "localhost", msg.T("config.bind", v))
	}},
	{name: "port", run: true, cf: true, upOnly: true, usage: "port to listen on (0: any free port, publish none only)", ptr: func(c *Config) any { return &c.Port }, check: func(v any) error { return cond(v.(int) >= 0 && v.(int) <= 65535, msg.T("config.port")) }},
	{name: "public_url", run: true, usage: "start of the page URL (default http://localhost:<port>)", ptr: func(c *Config) any { return &c.PublicURL }, check: func(v any) error { return checkURL(v.(string), false) }},
	{name: "publish", run: true, usage: "how to publish the page: none or cloudflared", ptr: func(c *Config) any { return &c.Publish }, check: func(v any) error { return cond(oneOf(v, "none", "cloudflared"), msg.T("config.publish")) }},
	{name: "cloudflared", run: true, usage: "path of cloudflared", ptr: func(c *Config) any { return &c.Cloudflared }},
	{name: "publish_timeout", run: true, usage: "how long to wait for the tunnel to connect", ptr: func(c *Config) any { return &c.PublishTimeout }, check: positive("publish_timeout")},
	{name: "notify_cmd", run: true, usage: "path of an executable that gets each event as JSON on stdin", ptr: func(c *Config) any { return &c.NotifyCmd }},
	{name: "notify_timeout", run: true, usage: "time limit of one notification", ptr: func(c *Config) any { return &c.NotifyTimeout }, check: positive("notify_timeout")},
	{name: "verbose", run: true, usage: "also log HTTP requests and other details", ptr: func(c *Config) any { return &c.Verbose }},
	{table: "cloudflare", name: "tunnel_name", flag: "tunnel-name", cf: true, usage: "tunnel name (default askpw-<host name>)", ptr: func(c *Config) any { return &c.Cloudflare.TunnelName }},
	{table: "access", name: "team_domain", ptr: func(c *Config) any { return &c.Access.TeamDomain }, check: checkHost},
	{table: "access", name: "aud", ptr: func(c *Config) any { return &c.Access.Aud }},
	{table: "access", name: "emails", flag: "access-email", cf: true, upOnly: true, usage: "email address allowed by Access (repeatable)", ptr: func(c *Config) any { return &c.Access.Emails }, check: func(v any) error {
		for _, e := range v.([]string) {
			if e == "" {
				return errors.New(msg.T("config.empty_email"))
			}
		}
		return nil
	}},
}

func (k *key) flagName() string {
	if k.flag != "" {
		return k.flag
	}
	return strings.ReplaceAll(k.name, "_", "-")
}

func (k *key) envName() string {
	n := k.name
	if k.table != "" {
		n = k.table + "_" + n
	}
	return "ASKPW_" + strings.ToUpper(n)
}

// fromText parses an option or environment value.
func (k *key) fromText(s string) (any, error) {
	switch k.ptr(&Config{}).(type) {
	case *int:
		i, err := strconv.Atoi(s)
		if err != nil {
			return nil, errors.New(msg.T("config.bad_int", s))
		}
		return i, nil
	case *bool:
		if s != "true" && s != "false" {
			return nil, errors.New(msg.T("config.bad_bool", s))
		}
		return s == "true", nil
	case *time.Duration:
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, errors.New(msg.T("config.bad_duration", s))
		}
		return d, nil
	case *[]string:
		var l []string
		for _, e := range strings.Split(s, ",") {
			if e = strings.TrimSpace(e); e != "" {
				l = append(l, e)
			}
		}
		return l, nil
	}
	return s, nil
}

// defaultText is " (default <value>)" for the -h output, or "" if the default is empty or false.
func defaultText(k *key) string {
	d := defaults()
	switch p := k.ptr(&d).(type) {
	case *string:
		if *p != "" {
			return fmt.Sprintf(" (default %q)", *p)
		}
	case *int:
		return fmt.Sprintf(" (default %d)", *p)
	case *time.Duration:
		return fmt.Sprintf(" (default %s)", p)
	}
	return ""
}

// fromTOML converts a value read by parseTOML.
func (k *key) fromTOML(v tomlValue) (any, error) {
	switch k.ptr(&Config{}).(type) {
	case *string:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, errors.New(msg.T("config.want_string", k.name))
	case *int:
		if i, ok := v.(int64); ok {
			return int(i), nil
		}
		return nil, errors.New(msg.T("config.want_int", k.name))
	case *bool:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, errors.New(msg.T("config.want_bool", k.name))
	case *time.Duration:
		if s, ok := v.(string); ok {
			if d, err := time.ParseDuration(s); err == nil {
				return d, nil
			}
		}
		return nil, errors.New(msg.T("config.want_duration", k.name))
	case *[]string:
		if l, ok := v.([]string); ok {
			return l, nil
		}
		return nil, errors.New(msg.T("config.want_strings", k.name))
	}
	panic("config: unsupported type")
}

func (k *key) validate(v any) error {
	if k.check == nil {
		return nil
	}
	return k.check(v)
}

func (k *key) set(c *Config, v any) { reflect.ValueOf(k.ptr(c)).Elem().Set(reflect.ValueOf(v)) }

// cond returns text as an error unless ok. Callers pass msg.T with a literal key so msg_test can check it.
func cond(ok bool, text string) error {
	if ok {
		return nil
	}
	return errors.New(text)
}

func oneOf(v any, allowed ...string) bool { return slices.Contains(allowed, v.(string)) }

func positive(name string) func(any) error {
	return func(v any) error { return cond(v.(time.Duration) > 0, msg.T("config.positive", name)) }
}

func checkRegexp(v any) error {
	if _, err := regexp.Compile(v.(string)); err != nil {
		return errors.New(msg.T("config.prompt", err))
	}
	return nil
}

// checkURL checks public_url. With cf it must be https://<hostname> only.
// checkHost is the check of team_domain: empty, or a bare host name.
func checkHost(v any) error {
	return cond(v == "" || isHost(v.(string)), msg.T("config.host", "team_domain", "myteam.cloudflareaccess.com", v))
}

// isHost reports whether s is a bare DNS host name (letters, digits, "-" and "."; no scheme, port or path).
func isHost(s string) bool {
	if !strings.Contains(s, ".") || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		if !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func checkURL(s string, cf bool) error {
	u, err := url.Parse(s)
	ok := err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(s, "?#;") // ";" would cut the cookie's Path
	if !cf {
		return cond(ok, msg.T("config.public_url", s))
	}
	return cond(ok && u.Scheme == "https" && u.Port() == "" && (u.Path == "" || u.Path == "/"), msg.T("config.public_url_cf", s))
}

const defaultPrompt = `(?i)(password|passphrase|passcode|verification code|pin)[^\n]*[:：]\s*$`

func defaults() Config {
	return Config{
		Lang:           "en",
		Prompt:         defaultPrompt,
		InputTimeout:   5 * time.Minute,
		MaxRepeats:     3,
		OutputIdle:     300 * time.Millisecond,
		CloseGrace:     5 * time.Second,
		UnpublishAfter: time.Minute,
		Bind:           "127.0.0.1",
		Port:           2525,
		Publish:        "none",
		Cloudflared:    "cloudflared",
		PublishTimeout: 30 * time.Second,
		NotifyTimeout:  10 * time.Second,
	}
}

// Load merges, for sub "run" or "cloudflare up|status|down", options > environment > config file > defaults,
// and checks the result. It returns the arguments left after the options (the command for run).
// It also selects the msg language. On -h it prints the options to stdout and returns flag.ErrHelp.
func Load(sub string, args []string, environ []string) (Config, []string, error) {
	action, cf := strings.CutPrefix(sub, "cloudflare ")
	if sub != "run" && !(cf && (action == "up" || action == "status" || action == "down")) {
		return Config{}, nil, fmt.Errorf("config: unknown subcommand %q", sub)
	}
	env := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}

	fs := flag.NewFlagSet("askpw "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var explicit, hostname string
	fs.StringVar(&explicit, "config", "", "config file (env ASKPW_CONFIG)")
	if cf {
		fs.StringVar(&hostname, "hostname", "", "public host name (default: the host of public_url)")
	}
	opts := map[*key]any{}
	for i := range keys {
		k := &keys[i]
		if !cf && !k.run || cf && (!k.cf || k.upOnly && action != "up") {
			continue
		}
		fn := func(s string) error {
			v, err := k.fromText(s)
			if l, ok := v.([]string); ok && len(l) == 0 { // --access-email "" (an empty environment variable is unset)
				err = errors.New(msg.T("config.empty_email"))
			}
			if old, ok := opts[k].([]string); ok && err == nil {
				v = append(old, v.([]string)...) // repeated --access-email
			}
			if err == nil {
				err = k.validate(v)
			}
			if err == nil {
				opts[k] = v
			}
			return err
		}
		usage := k.usage + defaultText(k)
		if cf && k.upOnly {
			usage += " (up only)"
		}
		if _, ok := k.ptr(&Config{}).(*bool); ok {
			fs.BoolFunc(k.flagName(), usage, fn)
		} else {
			fs.Func(k.flagName(), usage, fn)
		}
	}
	// Option values are checked while parsing, so pick the language for those errors first.
	if msg.SetLang(langArg(args)) != nil && msg.SetLang(env["ASKPW_LANG"]) != nil {
		msg.SetLang("en")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			if cf {
				fmt.Println("usage: askpw cloudflare up|status|down [options]")
			} else {
				fmt.Println("usage: askpw run [options] -- command [args...]")
			}
			fs.SetOutput(os.Stdout)
			fs.PrintDefaults()
		}
		return Config{}, nil, err
	}
	rest := fs.Args()

	// Language for errors before the config file is read.
	if l, ok := opts[lookup("", "lang")]; ok {
		msg.SetLang(l.(string))
	} else if msg.SetLang(env["ASKPW_LANG"]) != nil {
		msg.SetLang("en")
	}

	envVals := map[*key]any{}
	for i := range keys {
		k := &keys[i]
		s, ok := env[k.envName()]
		if !ok {
			continue
		}
		v, err := k.fromText(s)
		if err == nil {
			err = k.validate(v)
		}
		if err != nil {
			return Config{}, nil, fmt.Errorf("%s: %w", k.envName(), err)
		}
		envVals[k] = v
	}

	if explicit == "" {
		explicit = env["ASKPW_CONFIG"]
	}
	c := defaults()
	path, exists := findFile(explicit)
	c.Path, c.Dir = path, filepath.Dir(path)
	if exists {
		t, err := readFile(path)
		if err == nil {
			err = applyFile(&c, path, t)
		}
		if err != nil {
			return Config{}, nil, err
		}
	} else if explicit != "" && action != "up" { // only cloudflare up creates it
		return Config{}, nil, errors.New(msg.T("config.not_found", path))
	}
	for i := range keys {
		if v, ok := envVals[&keys[i]]; ok {
			keys[i].set(&c, v)
		}
	}
	for i := range keys {
		if v, ok := opts[&keys[i]]; ok {
			keys[i].set(&c, v)
		}
	}
	msg.SetLang(c.Lang) // checked above

	if hostname != "" {
		if !isHost(hostname) {
			return Config{}, nil, errors.New(msg.T("config.host", "--hostname", "ask.example.com", hostname))
		}
		c.PublicURL = "https://" + hostname
	}
	if err := finish(&c, cf, action, rest); err != nil {
		return Config{}, nil, err
	}
	return c, rest, nil
}

// finish fills the defaults that depend on other values and checks the combination.
func finish(c *Config, cfCmd bool, action string, rest []string) error {
	// Host names are case-insensitive, but Cloudflare and the JWT give them in lower case.
	c.Access.TeamDomain = strings.ToLower(c.Access.TeamDomain)
	c.PublicURL = lowerHost(c.PublicURL)
	cf := cfCmd || c.Publish == "cloudflared"
	if c.Port == 0 && (action == "up" || !cfCmd && cf) { // status and down do not use the port
		return errors.New(msg.T("config.port_zero"))
	}
	if cf {
		if c.PublicURL == "" {
			return errors.New(msg.T("config.need_hostname"))
		}
		if err := checkURL(c.PublicURL, true); err != nil {
			return err
		}
	}
	if c.PublicURL == "" && c.Port != 0 {
		c.PublicURL = fmt.Sprintf("http://localhost:%d", c.Port)
	}
	c.PublicURL = strings.TrimSuffix(c.PublicURL, "/")

	if cfCmd {
		if len(rest) > 0 {
			return errors.New(msg.T("config.extra_args", rest))
		}
		if c.Cloudflare.TunnelName == "" {
			n, err := defaultTunnelName()
			if err != nil {
				return err
			}
			c.Cloudflare.TunnelName = n
		}
		return nil
	}

	if len(rest) == 0 {
		return errors.New(msg.T("config.no_command"))
	}
	if c.Label == "" {
		c.Label = filepath.Base(rest[0])
	}
	if c.Publish == "cloudflared" && (c.Access.TeamDomain == "" || c.Access.Aud == "" || len(c.Access.Emails) == 0) {
		return errors.New(msg.T("config.need_access"))
	}
	if c.Publish == "cloudflared" {
		// It runs with our privileges and gets the tunnel token, as notify_cmd. Not found is left to tunnel.Check.
		if p, err := exec.LookPath(c.Cloudflared); err == nil {
			err = unix.Access(p, unix.X_OK) // we may not run it although its mode has an x bit
			if err == nil {
				err = checkOwner(p)
			}
			if err != nil {
				return errors.New(msg.T("config.cloudflared", c.Cloudflared, err))
			}
			c.Cloudflared = p
		}
	}
	if c.NotifyCmd != "" {
		p, err := exec.LookPath(c.NotifyCmd)
		if err == nil {
			err = unix.Access(p, unix.X_OK)
		}
		if err == nil {
			err = checkOwner(p)
		}
		if err != nil {
			return errors.New(msg.T("config.notify_cmd", c.NotifyCmd, err))
		}
		c.NotifyCmd = p
	}
	return nil
}

// readFile reads the config file after checking that only its owner (you or root) can write it.
func readFile(path string) (tomlTables, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a FIFO would block the open, before the check below
	if err != nil {
		return nil, errors.New(msg.T("config.read", err))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, errors.New(msg.T("config.read", err))
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New(msg.T("config.not_regular", path))
	}
	if !safeOwner(st) {
		return nil, errors.New(msg.T("config.perm", path))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, errors.New(msg.T("config.read", err))
	}
	if len(data) > maxFile {
		return nil, errors.New(msg.T("config.too_large", path))
	}
	return parseTOML(path, data)
}

// applyFile sets the values of the config file. It returns the error with the smallest line number.
func applyFile(c *Config, path string, t tomlTables) error {
	var line int
	var first error
	fail := func(l int, err error) {
		if first == nil || l < line {
			line, first = l, err
		}
	}
	for tname, tab := range t {
		if tname != "" && tname != "cloudflare" && tname != "access" {
			fail(tab.Line, errors.New(msg.T("config.unknown_table", tname)))
			continue
		}
		for kname, e := range tab.Keys {
			k := lookup(tname, kname)
			if k == nil {
				fail(e.Line, errors.New(msg.T("config.unknown_key", kname)))
				continue
			}
			v, err := k.fromTOML(e.Value)
			if err == nil {
				err = k.validate(v)
			}
			if err != nil {
				fail(e.Line, err)
				continue
			}
			k.set(c, v)
		}
	}
	if first != nil {
		return fmt.Errorf("%s:%d: %w", path, line, first)
	}
	return nil
}

func lookup(table, name string) *key {
	for i := range keys {
		if keys[i].table == table && keys[i].name == name {
			return &keys[i]
		}
	}
	return nil
}

// findFile returns the config file to read: explicit if given, else the first of
// $XDG_CONFIG_HOME/askpw/config.toml and /etc/askpw/config.toml that exists.
// If none exists, it returns where to create one (/etc/askpw for root).
func findFile(explicit string) (path string, exists bool) {
	if explicit != "" {
		return explicit, present(explicit)
	}
	user := ""
	if d, err := os.UserConfigDir(); err == nil {
		user = filepath.Join(d, "askpw", "config.toml")
		if present(user) {
			return user, true
		}
	}
	if present(etcPath) {
		return etcPath, true
	}
	if os.Geteuid() == 0 || user == "" {
		return etcPath, false
	}
	return user, false
}

// present reports whether path exists; an unreadable path counts, so reading it reports the error.
func present(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// setting is one line that "cloudflare up" writes, with whether have already has its value.
type setting struct {
	table, text string
	same        bool
}

// settings lists the lines "cloudflare up" writes for want, compared with have.
func settings(want, have Config) []setting {
	emails := make([]string, len(want.Access.Emails))
	for i, e := range want.Access.Emails {
		emails[i] = quote(e)
	}
	return []setting{
		{"", `publish = "cloudflared"`, have.Publish == "cloudflared"},
		{"", "public_url = " + quote(want.PublicURL), strings.TrimSuffix(lowerHost(have.PublicURL), "/") == want.PublicURL},
		{"", fmt.Sprintf("port = %d", want.Port), have.Port == want.Port},
		{"cloudflare", "tunnel_name = " + quote(want.Cloudflare.TunnelName), have.Cloudflare.TunnelName == want.Cloudflare.TunnelName},
		{"access", "team_domain = " + quote(want.Access.TeamDomain), strings.EqualFold(have.Access.TeamDomain, want.Access.TeamDomain)},
		{"access", "aud = " + quote(want.Access.Aud), have.Access.Aud == want.Access.Aud},
		{"access", "emails = [" + strings.Join(emails, ", ") + "]", SameEmails(have.Access.Emails, want.Access.Emails)},
	}
}

// SameEmails compares two lists of addresses as sets, ignoring case, as Access does.
func SameEmails(a, b []string) bool {
	norm := func(s []string) []string {
		r := make([]string, len(s))
		for i, e := range s {
			r[i] = strings.ToLower(e)
		}
		slices.Sort(r)
		return slices.Compact(r)
	}
	return slices.Equal(norm(a), norm(b))
}

// render writes the settings, with a table header before the first line of each table.
func render(ss []setting) string {
	var b strings.Builder
	table := ""
	for _, st := range ss {
		if st.table != table {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("[" + st.table + "]\n")
			table = st.table
		}
		b.WriteString(st.text + "\n")
	}
	return b.String()
}

// fileLines returns the settings "cloudflare up" writes.
func fileLines(cfg Config) string { return render(settings(cfg, Config{})) }

// FromFile returns the settings of the config file alone, over the defaults:
// no environment variables or options. A tunnel name it leaves out is the default name.
func FromFile(path string) (Config, error) {
	c := defaults()
	c.Path, c.Dir = path, filepath.Dir(path)
	t, err := readFile(path)
	if err == nil {
		err = applyFile(&c, path, t)
	}
	if err != nil {
		return Config{}, err
	}
	if c.Cloudflare.TunnelName == "" {
		if c.Cloudflare.TunnelName, err = defaultTunnelName(); err != nil {
			return Config{}, err
		}
	}
	return c, nil
}

// DiffLines returns the lines of want that the config file at want.Path does not have yet,
// with their table headers; "" if it has them all. If the file cannot be read, all lines.
func DiffLines(want Config) string {
	have, err := FromFile(want.Path)
	if err != nil {
		return fileLines(want)
	}
	var diff []setting
	for _, st := range settings(want, have) {
		if !st.same {
			diff = append(diff, st)
		}
	}
	return strings.TrimSuffix(render(diff), "\n")
}

// WriteNew creates path (mode 600, directory 700) with Lines. It never overwrites:
// if path exists, the error matches fs.ErrExist.
func WriteNew(path string, cfg Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*.toml") // mode 600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.WriteString(f, "# Created by \"askpw cloudflare up\".\n"+fileLines(cfg))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Link(f.Name(), path) // unlike rename, fails if path exists
}

// langArg returns the value of -lang/--lang in args before "--", or "".
func langArg(args []string) string {
	for i, a := range args {
		if a == "--" {
			break
		}
		for _, p := range []string{"-lang", "--lang"} {
			if a == p && i+1 < len(args) {
				return args[i+1]
			}
			if v, ok := strings.CutPrefix(a, p+"="); ok {
				return v
			}
		}
	}
	return ""
}

// safeOwner reports whether only you or root can change the file: owned by you or root,
// and not writable by the group or others. Writing it would run code as you (notify_cmd) or change settings.
func safeOwner(st os.FileInfo) bool {
	uid := st.Sys().(*syscall.Stat_t).Uid
	return (uid == uint32(os.Geteuid()) || uid == 0) && st.Mode().Perm()&0o022 == 0
}

// checkOwner checks path with safeOwner; it must be a regular file.
func checkOwner(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || !safeOwner(st) {
		return errors.New(msg.T("config.unsafe_file"))
	}
	return nil
}

// lowerHost lower-cases the host of a URL; anything that does not parse is left for checkURL.
func lowerHost(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return s
	}
	u.Host = strings.ToLower(u.Host)
	return u.String()
}

func defaultTunnelName() (string, error) {
	h, err := os.Hostname()
	if err != nil {
		return "", errors.New(msg.T("config.hostname", err))
	}
	return "askpw-" + h, nil
}
