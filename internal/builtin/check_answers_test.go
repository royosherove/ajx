package builtin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/royosherove/ajx/internal/plugin"
	"github.com/royosherove/ajx/internal/util"
)

func TestFileAndOutputLinesAreReadAlike(t *testing.T) {
	for _, c := range []struct {
		text, pattern string
		want          bool
	}{
		{"id,item,quantity\r\n1,pen,3\r\n", "^id,item,quantity$", true},
		{"a\r\nid,item\r\n", "^id,item$", true},
		{"a\rb\rc", "^b$", true},
		{"\ufeffid,item\r\n1,pen\r\n", "^id,item$", true},
		{"\ufeffid\n", "^\ufeffid$", true},
		{"\ufeffid\n", `^\x{FEFF}id$`, true},
		{"\ufeff\ufeffid\n", "^id$", false},
		{"a\n\ufeffid\n", "^id$", false},
		{"\ufeff", "^$", true},
		{"a\xffb\r\n", "^a.b$", true},
		{strings.Repeat("x", 3_000_000) + "end\r\nlast", "end$", true},
		{"id,item\n", "^item$", false},
		{"id,total\r\n7,42\r\n", `^7,[^\r\n]+$`, true},
		{"path=C:\\reports\r\n", `^path=C:\\reports$`, true},
		{"a\r\nb\r\n", `a\r?\nb$`, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "out.csv"), []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx := &plugin.Ctx{Workspace: dir}
		file := runCheck(t, "file_exists", M{"path": "out.csv", "contains": c.pattern}, ctx)
		shell := runCheck(t, "shell", M{"run": "cat out.csv", "expect_stdout": c.pattern, "timeout": int64(30)}, ctx)
		if file["passed"] != c.want || shell["passed"] != c.want {
			t.Errorf("%.40q with %q: file %v, output %v, want %v", c.text, c.pattern, file["passed"], shell["passed"], c.want)
		}
	}
}

func TestAFileCanBeAskedForItsLineEnds(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"dos": "a\r\nb\r\nend", "unix": "a\nb\nend"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		pattern   string
		dos, unix bool
	}{{`a\r\nb`, true, false}, {"b\r\n", true, false}, {`[^\r]\nend`, false, true}, {`^b[^\r\n]*$`, true, true}, {`^b[^\r]*$`, true, true}, {`\A[^\r]*\z`, false, true}} {
		for name, want := range map[string]bool{"dos": c.dos, "unix": c.unix} {
			if res := runCheck(t, "file_exists", M{"path": name, "contains": c.pattern}, &plugin.Ctx{Workspace: dir}); res["passed"] != want {
				t.Errorf("%s with %q: %v", name, c.pattern, res["passed"])
			}
		}
	}
}

func TestALongFileIsLookedAtUpToTheLimit(t *testing.T) {
	old := fileLimit
	fileLimit = 3_000_000
	t.Cleanup(func() { fileLimit = old })
	dir := t.TempDir()
	for name, lines := range map[string]int{"a.log": 1_400_000, "b.log": 1_600_000} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x\n", lines)+"\nthe end"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ path, pattern, detail string }{
		{"a.log", "^the end$", "1 match(es): ['a.log']"}, {"*.log", "^the end$", "1 match(es): ['a.log']"},
		{"b.log", "^the end$", "0 match(es): []; only the first 3 MB were looked at of ['b.log']"}, {"a.log", "absent", "0 match(es): []"},
	} {
		if res := runCheck(t, "file_exists", M{"path": c.path, "contains": c.pattern}, &plugin.Ctx{Workspace: dir}); res["detail"] != c.detail {
			t.Errorf("%s with %q: %v", c.path, c.pattern, res["detail"])
		}
	}
}

func TestAPartInBracketsIsANameToo(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/file_names.json")
	var table struct {
		Cases []struct {
			Path, Said   string
			Files, Found []string
		}
	}
	if err != nil || json.Unmarshal(data, &table) != nil || len(table.Cases) == 0 {
		t.Fatal("no cases", err)
	}
	quoted := regexp.MustCompile(`'([^']*)'`)
	for _, c := range table.Cases {
		dir := t.TempDir()
		for _, name := range c.Files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		check := M{"type": "file_exists", "name": "page", "path": c.Path, "min_count": int64(max(len(c.Found), 1))}
		res := runCheck(t, "file_exists", check, &plugin.Ctx{Workspace: dir})
		detail, _, _ := strings.Cut(util.S(res["detail"]), LookedFor)
		found := []string{}
		for _, m := range quoted.FindAllStringSubmatch(detail, -1) {
			found = append(found, m[1])
		}
		slices.Sort(found)
		if res["passed"] != (len(c.Found) > 0) || !slices.Equal(found, c.Found) {
			t.Errorf("%s in %q: %v", c.Path, c.Files, res)
		}
		check["min_count"] = int64(1)
		said := ReadAsSet(M{"task": M{"fixture_dir": dir}}, check)
		if _, way, _ := strings.Cut(said, "write path = "); way != map[bool]string{true: "'" + c.Said + "'"}[c.Said != ""] || ReadAsSet(M{"task": M{}}, check) != "" {
			t.Errorf("%s in %q: %q", c.Path, c.Files, said)
		}
	}
	for path, want := range map[string]string{"app/[slug]/page.tsx": "0 match(es): []; looked for app/[slug]/page.tsx by this name, and with each [ ] as one character of those in it",
		"[0-9]*.txt": "0 match(es): []", "[Mm]akefile": "0 match(es): []", "*.[Cc][Ss][Vv]": "0 match(es): []"} {
		if res := runCheck(t, "file_exists", M{"path": path}, &plugin.Ctx{Workspace: t.TempDir()}); res["detail"] != want {
			t.Errorf("%s: %v", path, res)
		}
	}
}

func TestExpectBodyLooksAtTheWholeAnswerOfAnyStatus(t *testing.T) {
	big := strings.Repeat("0123456789abcde\n", 1<<16/16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/404":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case "/500":
			w.WriteHeader(500)
			_, _ = w.Write([]byte("oops: database"))
		case "/line":
			_, _ = w.Write([]byte("ok\n"))
		case "/late":
			_, _ = w.Write([]byte(big + big + "Order total 42"))
		case "/mark":
			_, _ = w.Write([]byte("\ufeff{\"ok\": true}"))
		case "/huge", "/just":
			for range bodyLimit / 1000 {
				_, _ = w.Write(make([]byte, 1000))
			}
			if r.URL.Path == "/huge" {
				_, _ = w.Write([]byte("Order total 42"))
			}
		case "/cut":
			w.Header().Set("Content-Length", "500000")
			_, _ = w.Write([]byte(big + big))
		case "/slow":
			_, _ = w.Write([]byte("begin " + big))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
		}
	}))
	defer server.Close()
	for _, c := range []struct {
		path, pattern string
		status        int64
		passed        bool
		detail        string
	}{
		{"/404", "not found", 404, true, "status=404"},
		{"/404", "absent", 404, false, "status=404; expect_body not found"},
		{"/404", "not found", 200, false, "status=404"},
		{"/500", "^oops: data", 500, true, "status=500"},
		{"/late", "Order total 42", 200, true, "status=200"},
		{"/late", "total 42$", 200, true, "status=200"},
		{"/late", "total 43", 200, false, "status=200; expect_body not found"},
		{"/mark", `^\{"ok"`, 200, true, "status=200"},
		{"/line", "^ok$", 200, true, "status=200"},
		{"/line", "^o$", 200, false, "status=200; expect_body not found"},
		{"/huge", "Order total", 200, false, "status=200; expect_body not found in the first 10 MB; the answer is longer, and the rest was not looked at"},
		{"/just", "Order total", 200, false, "status=200; expect_body not found"},
		{"/cut", "Order total", 200, false, "status=200; expect_body not found; the answer broke off"},
		{"/slow", "Order total", 200, false, "status=200; expect_body not found; the answer broke off: timed out"},
		{"/slow", "begin", 200, true, "status=200"},
	} {
		limit := int64(30)
		if c.path == "/slow" {
			limit = 3
		}
		res := runCheck(t, "http", M{"url": server.URL + c.path, "expect_status": c.status, "expect_body": c.pattern, "timeout": limit},
			&plugin.Ctx{EnvironmentProfile: M{}})
		detail, _ := res["detail"].(string)
		same := detail == c.detail || strings.HasSuffix(c.detail, "broke off") && strings.HasPrefix(detail, c.detail)
		if res["passed"] != c.passed || !same {
			t.Errorf("%s with %q: passed=%v %q", c.path, c.pattern, res["passed"], detail)
		}
	}
}
