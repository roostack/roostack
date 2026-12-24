package web

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every page the attention rules link to is one Roostack serves. The links
// are read from the rules' code, with "x" for a name or an ID put in as it
// runs, since no one lab needs all of them at once.
func TestAttentionLinksAreServed(t *testing.T) {
	h := newHarness(t, "")
	mux := h.server.routes()
	links := attentionLinks(t)
	for _, want := range []string{"/account/two-factor", "/services/x/move", "/settings/servers/x/remote-access"} {
		if links[want] == "" {
			t.Errorf("%s isn't among the links found: %v", want, links)
		}
	}
	for link, at := range links {
		page, _, _ := strings.Cut(link, "#")
		if _, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, page, nil)); pattern == "" {
			t.Errorf("%s links to %s, which isn't a page", at, link)
		}
	}
}

// attentionLinks are the addresses in internal/attention's code (strings
// starting with a slash, joined to what follows them), each with where it is.
func attentionLinks(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("../attention/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no rules found: ", err)
	}
	// joined is a string expression's value, "x" for what isn't written out.
	var joined func(e ast.Expr) string
	joined = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BinaryExpr:
			return joined(e.X) + joined(e.Y)
		case *ast.BasicLit:
			if s, err := strconv.Unquote(e.Value); err == nil && e.Kind == token.STRING {
				return s
			}
		}
		return "x"
	}
	links := map[string]string{}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			switch e.(type) {
			case *ast.BinaryExpr, *ast.BasicLit:
			default:
				return true
			}
			if s := joined(e); len(s) > 1 && strings.HasPrefix(s, "/") {
				links[s] = fset.Position(e.Pos()).String()
				return false // its parts aren't links of their own
			}
			return true
		})
	}
	return links
}
