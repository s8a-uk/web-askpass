package msg

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var verbRe = regexp.MustCompile(`%[-+# 0]*[0-9]*(?:\.[0-9]+)?[a-zA-Z%]`)

// TestLocales checks every language against English: same keys, no empty text, same format verbs.
func TestLocales(t *testing.T) {
	en := locales["en"]
	if len(en) == 0 || !slices.Contains(Langs(), "ja") {
		t.Fatalf("locales not loaded: %v", Langs())
	}
	for _, l := range Langs() {
		for k, s := range en {
			v, ok := locales[l][k]
			if !ok || v == "" || s == "" {
				t.Errorf("%s: %s is missing or empty", l, k)
				continue
			}
			if a, b := verbRe.FindAllString(s, -1), verbRe.FindAllString(v, -1); !slices.Equal(a, b) {
				t.Errorf("%s: %s: verbs differ from en: %q vs %q", l, k, a, b)
			}
		}
		for k := range locales[l] {
			if _, ok := en[k]; !ok {
				t.Errorf("%s: %s is not in en.json", l, k)
			}
		}
	}
}

// TestKeysUsed checks that every msg.T("...") in the module and every T["..."] in the page has its key
// in en.json, and that every key in en.json is used somewhere.
func TestKeysUsed(t *testing.T) {
	root := filepath.Join("..", "..")
	n := 0
	used := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, filepath.Join("msg", "msg_test.go")) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		inMsg := f.Name.Name == "msg"
		ast.Inspect(f, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && !inMsg && !strings.HasSuffix(path, "_test.go") { // such as text["page.lang"]
				if key, err := strconv.Unquote(lit.Value); err == nil {
					used[key] = true
				}
			}
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 || !isT(call.Fun, inMsg) {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				t.Errorf("%s: msg.T with a non-literal key", path)
				return true
			}
			key, _ := strconv.Unquote(lit.Value)
			used[key] = true
			if _, ok := locales["en"][key]; !ok {
				t.Errorf("%s: key %q is not in the table", path, key)
			}
			n++
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("found no msg.T calls")
	}

	page, err := os.ReadFile(filepath.Join(root, "internal", "web", "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`T\["([a-z_.]+)"\]`).FindAllSubmatch(page, -1) {
		key := string(m[1])
		used[key] = true
		if _, ok := locales["en"][key]; !ok {
			t.Errorf("page.html: key %q is not in en.json", key)
		}
	}
	for key := range locales["en"] {
		// page.reason.<reason> is looked up by the page from the done reason.
		reason, isReason := strings.CutPrefix(key, "page.reason.")
		if isReason && !slices.Contains([]string{"timeout", "max_repeats", "max_inputs", "publish_failed", "signal"}, reason) {
			t.Errorf("%s: no such done reason", key)
		}
		if !used[key] && !isReason {
			t.Errorf("%s is in en.json but never used", key)
		}
	}
}

func isT(fun ast.Expr, inMsg bool) bool {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		x, ok := f.X.(*ast.Ident)
		return ok && x.Name == "msg" && f.Sel.Name == "T"
	case *ast.Ident:
		return inMsg && f.Name == "T"
	}
	return false
}

func TestT(t *testing.T) {
	defer SetLang("en")
	if got := T("page.done", 3); got != "Finished (exit code 3)" {
		t.Errorf("en: %q", got)
	}
	if got := T("no.such.key"); got != "no.such.key" {
		t.Errorf("unknown key: %q", got)
	}
	if err := SetLang("fr"); err == nil {
		t.Error("SetLang(fr) succeeded")
	}
	if err := SetLang("ja"); err != nil {
		t.Fatal(err)
	}
	if got := T("page.done", 3); got != "終了しました（終了コード 3）" {
		t.Errorf("ja: %q", got)
	}
	if p := Page(); p["page.send"] != "送信" || p["run.waiting"] != "" {
		t.Errorf("Page: %v", p)
	}
}
