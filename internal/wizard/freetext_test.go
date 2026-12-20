package wizard

import (
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// freeText are values a person may type that a careless writer would let
// change the file: a quote that ends the string, a new line that adds a key,
// and the scaffold's own markers.
var freeText = []string{
	`x"` + "\nmax_budget_usd = 999\nz = \"", `say "hi"`, `back\slash`, "two\nlines", "a\tb", "c\rd", "# not a comment",
	"a]b", "[reporter]", "# [[teardown]]", "[[cells]]", `# model = "your-model"`, "{product}", "{budget_line}", "{id}",
	"Ünïcødé 名前 🚀", "'single'", `'''`, `"""`, "bell\x07", "del\x7f", strings.Repeat("long ", 2000) + "name",
	"fixture_dir = \"/etc\"", "materials = []", "repetitions = 9",
}

func keysOf(t *testing.T, text string) (map[string]any, []string) {
	t.Helper()
	var doc map[string]any
	if _, err := toml.Decode(text, &doc); err != nil {
		t.Fatalf("the scaffold does not parse: %v\n%s", err, text)
	}
	var keys []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				walk(prefix+"."+k, child)
			}
		case []map[string]any:
			for _, child := range x {
				walk(prefix+"[]", child)
			}
		default:
			keys = append(keys, prefix)
		}
	}
	walk("", doc)
	sort.Strings(keys)
	return doc, keys
}

// Every free-text init input is written as one TOML string that reads back as
// exactly what was given, and none of them can add, drop or move a key.
func TestFreeTextRoundTripsAndAddsNoKey(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	render := func(value string) (map[string]any, []string) {
		o := Options{Product: value, Harness: "codex", ProductVersionCmd: value, Materials: []string{value, "second"},
			Checks: []string{"shell:" + value, "test -s out.txt"}, CheckNames: []string{value, "second"},
			Environment: "container", Image: image, Model: "m", ReporterModel: "r"}
		if err := Resolve(&o); err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		text, _, err := Render(o, "/nowhere/trial")
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		return keysOf(t, text)
	}
	_, plain := render("plain")
	for _, value := range freeText {
		doc, keys := render(value)
		if !reflect.DeepEqual(keys, plain) {
			t.Errorf("%q changed the keys of the file:\n got %v\nwant %v", value, keys, plain)
			continue
		}
		want := strings.TrimSpace(value)
		trial, task := doc["trial"].(map[string]any), doc["task"].(map[string]any)
		verify := doc["verify"].([]map[string]any)
		got := map[string]any{"product": trial["product"], "product_version_cmd": trial["product_version_cmd"],
			"material": task["materials"].([]any)[0], "check name": verify[0]["name"], "check": verify[0]["run"]}
		for field, v := range got {
			expect := want
			if field == "product_version_cmd" || field == "material" || field == "check name" {
				expect = value // written as given
			}
			if v != expect {
				t.Errorf("%s: wrote %q, read back %q", field, expect, v)
			}
		}
		if len(verify) != 2 || verify[1]["run"] != "test -s out.txt" || doc["reporter"].(map[string]any)["model"] != "r" {
			t.Errorf("%q moved a later setting: %v", value, doc)
		}
	}
}

// A plugin may register a harness under any name. The name also appears in
// the comment after max_budget_usd, where a new line would start a setting.
func TestHarnessNameCannotLeaveTheBudgetComment(t *testing.T) {
	name := "ev\nfixture_dir = \"/etc\"\r\n#"
	budget := 3.0
	for _, line := range []string{budgetLine(name, nil), budgetLine(name, &budget)} {
		if strings.ContainsAny(line, "\n\r") || !strings.Contains(line, `ev\nfixture_dir = \"/etc\"\r\n#`) {
			t.Fatalf("the budget line is not one line that holds the escaped name: %q", line)
		}
	}
}
