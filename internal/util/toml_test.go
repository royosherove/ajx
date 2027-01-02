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

// What is typed without quotes can be a password: the error names the place.
func TestATOMLErrorNeverRepeatsAValue(t *testing.T) {
	for _, value := range []string{"tigermoonriver", "740681241586834497869073", "0607598386756", "0xtigermoon", "4489-44-52T99:99:99", "4.397298150.7", "1e817410409016",
		"+0x607598386", "12_607598386_", "0b60759838", "true\"tiger", "60tiger", `"tigermoon\uZZ11"`, `"tigermoon\U00zz"`, `"tigermoon\x1z"`, `"tigermoon\q"`, `"tigermoon" 5`, `"tigermoon`} {
		_, err := DecodeTOML("[env]\nDB_PASSWORD = "+value+"\n", &M{})
		if err == nil {
			t.Errorf("%s: no error", value)
			continue
		}
		for i := 0; i+4 <= len(value); i++ {
			if strings.Contains(err.Error(), value[i:i+4]) {
				t.Errorf("%s: %v", value, err)
				break
			}
		}
	}
	if _, err := DecodeTOML("a = 1\na = 2\n", &M{}); err == nil || !strings.Contains(err.Error(), "Key 'a' has already been defined.") {
		t.Error(err)
	}
}
