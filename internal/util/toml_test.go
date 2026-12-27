package util

import (
	"strings"
	"testing"
)

// The decoder's memory grows with the square of the depth: a text that is too deep
// ends before it, in every form that nests.
func TestTOMLThatIsTooDeepIsRefusedBeforeItIsDecoded(t *testing.T) {
	const n = 100000
	for name, text := range map[string]string{
		"tables": "a = " + strings.Repeat("{a = ", n), "arrays": "a = " + strings.Repeat("[", n),
		"mixed": "a = " + strings.Repeat("[{\"b\" = ", n), "after a text": "a = '{'\nb = \"\\\"\"\n" + strings.Repeat("env_http_headers = {", n),
		"key": strings.Repeat("a.", n) + "a = 1", "header": "[" + strings.Repeat("\"a\" . ", n) + "a]", "keys in tables": "a = " + strings.Repeat("{"+strings.Repeat("a.", 99)+"a = ", 9),
		"after a quote at the end of a text": "a = [\"\"\"x\"\"\"\", " + strings.Repeat("{a = ", n) + "\"",
	} {
		if _, err := DecodeTOML(text, &M{}); err == nil || !strings.Contains(err.Error(), "nested more than the allowed 300 levels") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTOMLThatIsWideOrHasBracketsInItsTextsIsRead(t *testing.T) {
	open := strings.Repeat("{[", 1000)
	for _, text := range []string{
		"a = " + strings.Repeat("[", 299) + strings.Repeat("]", 299), "a = " + strings.Repeat("{a = ", 299) + "1" + strings.Repeat("}", 299),
		"a = \"\"\"\n" + open + "\\\"\"\"\"\nb = '''\n" + open + "''\n'''\nc = \"\\\"" + open + "\" # " + open + "\nd = '" + open + "'\n",
		strings.Repeat("[[c]]\nm = [\"\"\"say \"x\"\"\"\", \"[b\", '''it's 'x''''', '{']\n", 400),
		"a = [" + strings.Repeat("1.5, ", 5000) + "]\n" + strings.Repeat("[[t]]\nx = {y = [1.5]}\n", 1000),
	} {
		if _, err := DecodeTOML(text, &M{}); err != nil {
			t.Errorf("%.40q: %v", text, err)
		}
	}
}
