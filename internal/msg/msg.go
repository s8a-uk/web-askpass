// Package msg holds every user-facing text. Each language is one file,
// locales/<code>.json, embedded in the binary; English (en) is the reference.
// To add a language, add locales/<code>.json with the same keys as en.json.
package msg

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync/atomic"
)

//go:embed locales/*.json
var localeFS embed.FS

// locales maps a language code to its texts. Keys starting with "page." are for the input page (see Page).
var locales = load()

// cur is the current language's texts. Set at startup by SetLang; atomic, so tests may switch it safely.
var cur atomic.Pointer[map[string]string]

func init() {
	en := locales["en"]
	cur.Store(&en)
}

func load() map[string]map[string]string {
	files, err := localeFS.ReadDir("locales")
	if err != nil {
		panic(err)
	}
	m := map[string]map[string]string{}
	for _, f := range files {
		b, err := localeFS.ReadFile("locales/" + f.Name())
		if err != nil {
			panic(err)
		}
		t := map[string]string{}
		if err := json.Unmarshal(b, &t); err != nil {
			panic(fmt.Sprintf("msg: locales/%s: %v", f.Name(), err)) // embedded file: a bug, caught by the tests
		}
		m[strings.TrimSuffix(f.Name(), path.Ext(f.Name()))] = t
	}
	return m
}

// Langs returns the available language codes, sorted.
func Langs() []string {
	l := make([]string, 0, len(locales))
	for k := range locales {
		l = append(l, k)
	}
	slices.Sort(l)
	return l
}

// SetLang selects the language by its code, such as "en" or "ja".
func SetLang(s string) error {
	t, ok := locales[s]
	if !ok {
		return errors.New(T("config.lang_value", s, strings.Join(Langs(), ", ")))
	}
	cur.Store(&t)
	return nil
}

// T returns the text for key in the current language, formatted with args.
// A key missing from the language falls back to English; an unknown key is returned as is.
func T(key string, args ...any) string {
	s := get(key)
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

// Page returns the "page." texts in the current language, keyed by the full key.
func Page() map[string]string {
	m := map[string]string{}
	for k := range locales["en"] {
		if strings.HasPrefix(k, "page.") {
			m[k] = get(k)
		}
	}
	return m
}

func get(key string) string {
	if s, ok := (*cur.Load())[key]; ok {
		return s
	}
	if s, ok := locales["en"][key]; ok {
		return s
	}
	return key
}
