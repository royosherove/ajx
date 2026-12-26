package cli

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// These make lines of validate and doctor and nearly nothing else: each of their sentences counts. Elsewhere those of functions
// with such a name, and every sentence about what happens to the person's own things.
var (
	lineMakers = regexp.MustCompile(`/spec/(?:compose_name|gitchecks|local_things|outsidelinks|ownserver|realthings|root_inside|waysback)\.go$|/envcheck/imageuser\.go$|/util/closed_folder\.go$`)
	lineMaking = regexp.MustCompile(`[wW]arning|Says|Notes?$|^olderChecks$|^workspaceInRepository$`)
	aSentence  = regexp.MustCompile("(?:[\\w`'(),.:-]+ ){7}")
	aHarm      = regexp.MustCompile(`(?i)\b(?:overwrit\w+|delet\w+|empt(?:y|ies)|remov\w+|stops?|ends?|kills?|replaces?|chang\w+|writes?|works? (?:on|in|with)|reach\w*|lands?|uses?)\b[^.;]{0,60}\byours?\b`)
	verbs      = regexp.MustCompile(`%(?:\[\d+\])?[+#]?[a-z]`)
)

const inNoGroup = `is in no group. Does it say that an attempt can overwrite, delete, empty, change or stop something of the person's? Then make it
with util.AsksFirst (Python: asks.first), so that no console starts before the person accepts it, and add it to "asks" in
skills/ajx/tests/fixtures/asks_first.json. If it does not, add it to "does_not_ask" there, with the reason.`

// Each line of validate and doctor says itself whether a console asks for the person's OK first. The Python test reads the same groups.
func TestEachLineIsInOneGroupAndHasTheMarkWhenItAsks(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/asks_first.json")
	if err != nil {
		t.Fatal(err)
	}
	var groups map[string]map[string]string
	if err := json.Unmarshal(data, &groups); err != nil {
		t.Fatal(err)
	}
	met := map[string]bool{}
	see := func(file string, at token.Position, named, marked bool, text string) {
		asks, other, found, cure := false, false, false, false
		for group, of := range groups {
			for words := range of {
				if strings.Contains(text, words) {
					found, asks, other, met[words] = found || group != "part", asks || group == "asks", other || group == "does_not_ask", true
					cure = cure || group == "part"
				}
			}
		}
		where := fmt.Sprintf("%s:%d", file, at.Line)
		found = found || cure && !aHarm.MatchString(text) // a known cure excuses no harm
		counts := len(text) >= 60 && aSentence.MatchString(text) && (named || lineMakers.MatchString(file) || strings.Contains(text, "WARNING ")) || aHarm.MatchString(text)
		if asks && !marked || marked && !asks && (counts && !found || other) {
			t.Errorf("%s the mark and the group differ: %q", where, text)
		} else if counts && !found {
			t.Errorf("%s %s %q", where, inNoGroup, text)
		}
	}
	files := token.NewFileSet()
	err = filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if dir := filepath.Base(filepath.Dir(path)); dir == "advice" || dir == "wizard" {
			return nil // how to write a trial
		}
		tree, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range tree.Decls {
			f, _ := decl.(*ast.FuncDecl)
			texts(decl, false, func(n ast.Node, marked bool, text string) {
				see(filepath.ToSlash(path), files.Position(n.Pos()), f != nil && lineMaking.MatchString(f.Name.Name), marked, text)
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for group, of := range groups {
		for words := range of {
			if !met[words] {
				t.Errorf("no text has the words %q of the group %s", words, group)
			}
		}
	}
}

// texts calls see for each text below node; a value in it is \x00.
func texts(node ast.Node, marked bool, see func(n ast.Node, marked bool, text string)) {
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if f, ok := n.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "AsksFirst" && !marked {
				texts(n, true, see)
				return false
			}
		case *ast.ImportSpec:
			return false
		case *ast.BinaryExpr, *ast.BasicLit:
			var rest []ast.Expr
			if text := joined(n.(ast.Expr), &rest); strings.Trim(text, "\x00") != "" {
				see(n, marked, text)
				for _, value := range rest {
					texts(value, marked, see)
				}
				return false
			}
		}
		return true
	})
}

// joined is the text of literals that + joins; rest gets the values between them.
func joined(e ast.Expr, rest *[]ast.Expr) string {
	switch e := e.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(e.Value); e.Kind == token.STRING && err == nil {
			return strings.ReplaceAll(verbs.ReplaceAllString(strings.ReplaceAll(text, "%%", "\x01"), "\x00"), "\x01", "%")
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return joined(e.X, rest) + joined(e.Y, rest)
		}
	}
	*rest = append(*rest, e)
	return "\x00"
}
