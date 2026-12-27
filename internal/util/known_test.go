package util

import (
	"cmp"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// forgetSecrets gives a test an empty register of its own.
func forgetSecrets(t *testing.T) {
	clear := func() {
		known.Lock()
		known.values, known.sure, known.ready = nil, nil, false
		known.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// The table is that of skills/ajx/tests/test_known_values.py.
func TestHideEveryCommonForm(t *testing.T) {
	forgetSecrets(t)
	value := "CANARY.pa's/w#rd &7+\"z"
	NoteSecret("K", value, 1)
	quoted, _ := json.Marshal(value)
	for _, text := range []string{value, url.QueryEscape(value), url.PathEscape(value), string(quoted), html.EscapeString(value),
		hex.EncodeToString([]byte(value)), base64.StdEncoding.EncodeToString([]byte(value)),
		base64.RawURLEncoding.EncodeToString([]byte(value)), strings.ReplaceAll(value, "'", `'\''`)} {
		if got := Hide("a " + text + " b"); got != "a <redacted> b" && got != `a "<redacted>" b` {
			t.Errorf("Hide(%q) = %q", text, got)
		}
	}
	if got := Hide(base64.StdEncoding.EncodeToString([]byte("user:" + value))); got != "dXNlcj<redacted>" {
		t.Error(got)
	}
	NoteSecret("PIN", "4711ab", 1)
	NoteSecret("TINY", "c4n", 1)
	NoteSecret("FLAG", "1", 1)
	if got := Hide(`--pin 4711ab x4711ab 4711abc "pin":"4711ab" --t=c4n c4n exit=1 1`); got !=
		`--pin <redacted> x4711ab 4711abc "pin":"<redacted>" --t=<redacted> c4n exit=1 1` {
		t.Error(got)
	}
}

// The cases of skills/ajx/tests/fixtures/env-said.json, which the Python test reads too.
func TestHideALineOfAnEnvFileThatDockerRepeats(t *testing.T) {
	forgetSecrets(t)
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/env-said.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []struct {
			Name, Text, Want string
			Cut              bool
		}
	}
	if err := json.Unmarshal(data, &table); err != nil || len(table.Cases) < 20 {
		t.Fatal(err, len(table.Cases))
	}
	for _, value := range []string{"", "CANARY-0001"} { // with and without a value to hide
		NoteSecret("K", value, 1)
		for _, c := range table.Cases {
			hide := Hide
			if c.Cut {
				hide = func(text string) string { return HideTail(text, len(text)) }
			}
			got := hide(c.Text)
			if got != c.Want || hide(got) != got {
				t.Errorf("%s: %q", c.Name, got)
			}
		}
	}
	line := "docker: poorly formatted environment: no variable name on line '=" + strings.Repeat("GSECRET73", 300) + "'."
	for keep := 1; keep <= len(line); keep++ { // the sentence begins before what is kept
		if got := HideTail(line, keep); strings.Contains(got, "SECRET") {
			t.Fatalf("%d: %q", keep, got)
		}
	}
}

func TestHideTailOfAValueCutAtTheFront(t *testing.T) {
	forgetSecrets(t)
	long := "CANARY"
	for i := range 280 {
		long += fmt.Sprintf("%04x", i)
	}
	NoteSecret("K", long, 1)
	for _, text := range []string{strings.Repeat("try "+long+"\n", 60), strings.Repeat(base64.StdEncoding.EncodeToString([]byte(long)), 40)} {
		for _, cut := range []int{1, 3, 500, 1100} {
			if got := HideTail(text[cut:], 8000); len(got) > 8000 || regexp.MustCompile(`[0-9a-f]{12}|[A-Za-z0-9+/]{12}`).MatchString(got) {
				t.Errorf("cut %d: %.200q", cut, got)
			}
		}
	}
	NoteSecret("DEBUG", "true", 1)
	if got := HideTail(`117 is true`, 8000); got != `117 is true` {
		t.Error(got)
	}
}

// The same as in skills/ajx/tests/test_known_values.py: app 2>&1 | tail -c 2000
func TestAnOutputThatBeginsInsideAValueKeepsThreeCharactersAtMost(t *testing.T) {
	password := "Zq7made1" + "Up9Kd8xW"
	for value, secret := range map[string]string{password: password, "postgres://app:" + password + "@127.0.0.1:9/shop?pool=4": password, "postgres://app:garden" + "falcon@127.0.0.1:9/shop": "garden" + "falcon",
		"host=db user=app password=" + password + " sslmode=disable": password, "https://api.example.test/v1/items?key=" + password + "&page=1": password} {
		forgetSecrets(t)
		NoteSecret(map[bool]string{true: "DB_PASSWORD", false: "DATABASE_URL"}[value == secret], value, 1)
		_, behind, _ := strings.Cut(value, secret)
		for n := 1; n < len(secret)-3; n++ {
			for _, more := range []string{"\nError: no such table\n", " failed: 401", "\"\nok\n"} {
				if got := HideTail(secret[n:]+behind+more, 8000); got != "<redacted>"+more {
					t.Errorf("%d of %q: %q", n, secret, got)
				}
			}
		}
		if got := HideTail(behind+" refused\n", 8000); got != behind+" refused\n" {
			t.Error(got)
		}
	}
	for i, value := range []string{"correct-horse-battery", "summer2026", "newCheckoutFlow", "e2e-test-password", "mysecretpassword", "CorrectHorseBattery7", "gate-k3y"} {
		NoteSecret(fmt.Sprintf("PW_%d_PASSWORD", i), value, 1)
	}
	NoteSecret("API_KEY", "Zq7made1"+"fowlKd8xW"+"test", 1)
	for _, text := range []string{"2026-12-27 05:20 INFO ready\n", "battery low\n", "password: ***\n", "Flow started\n", "CheckoutFlow started\n", "horse-battery\n", "tests passed\n", "k3y\n"} { // everyday words
		if got := HideTail(text, 8000); got != text {
			t.Errorf("%q: %q", text, got)
		}
	}
	for _, text := range []string{"rrect-horse-battery x\n", "attery7 x\n", "test x\n", "-k3y x\n"} {
		if got := HideTail(text, 8000); got != "<redacted> x\n" {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestHideTailOfACurlTraceCutInsideAValue(t *testing.T) {
	forgetSecrets(t)
	long := "CANARY"
	for i := range 40 {
		long += fmt.Sprintf("%04x", i)
	}
	NoteSecret("K", long, 1)
	body, trace := "Authorization: Bearer "+long+" x", ""
	for i := 0; i < len(body); i += 64 {
		trace += fmt.Sprintf("%04x: %s\n", i, body[i:min(i+64, len(body))])
	}
	for cut := 30; cut < len(trace)-12; cut++ {
		if got := HideTail(trace[cut:], len(trace)-cut); !regexp.MustCompile(`^\n?[0-9a-f]{0,4}:? ?<redacted> x\n$`).MatchString(got) {
			t.Errorf("cut %d: %q", cut, got)
		}
	}
}

func TestNoteSecretLeavesRegionsAndPaths(t *testing.T) {
	forgetSecrets(t)
	dir := t.TempDir()
	NoteSecret("AWS_REGION", "us-north-77", 1)
	NoteSecret("CONFIG", dir, 1)
	NoteSecret("SESSION_PROFILE", "a-session-thing", 1)
	if got := Hide("us-north-77 " + dir + " a-session-thing"); got != "us-north-77 "+dir+" <redacted>" {
		t.Error(got)
	}
}

// A known value goes also from wrapped, columned and doubled base64 and hex, and
// harmless text stays. skills/ajx/tests/test_known_values.py reads the same cases.
func TestHideCodedSecrets(t *testing.T) {
	forgetSecrets(t)
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/coded-secrets.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Long, Short string
		Others      []string
		Cases       []struct{ Name, Text, Want string }
	}
	if err := json.Unmarshal(data, &table); err != nil || len(table.Cases) == 0 {
		t.Fatal(err, len(table.Cases))
	}
	NoteSecret("A_KEY", table.Long, 1)
	NoteSecret("PIN", table.Short, 1)
	for _, value := range table.Others {
		NoteSecret("B_KEY", value, 1)
	}
	NoteSecret("B_KEY", "-----BEGIN PRIVATE"+" KEY-----\nmade-up-0001-of-no-use\n-----END PRIVATE"+" KEY-----\n", 1)
	for _, c := range table.Cases {
		if got := Hide(c.Text); got != c.Want {
			t.Errorf("%s: %q, not %q", c.Name, got, c.Want)
		}
	}
}

// The secret part of a value goes alone too, and everyday words stay.
// skills/ajx/tests/test_known_values.py reads the same cases.
func TestHideTheSecretPartOfAValue(t *testing.T) {
	data, err := os.ReadFile("../../skills/ajx/tests/fixtures/secret-parts.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Variable, Value, Text, Want string }
	if err := json.Unmarshal([]byte(strings.NewReplacer("{A}", "Zq7made1Up9", "{B}", "Kd8made2Up7").Replace(string(data))), &cases); err != nil || len(cases) == 0 {
		t.Fatal(err, len(cases))
	}
	for _, c := range cases {
		forgetSecrets(t)
		NoteSecret(cmp.Or(c.Variable, "A_VALUE"), c.Value, 1)
		if got := Hide(c.Text); got != c.Want {
			t.Errorf("%s: %q, not %q", c.Name, got, c.Want)
		}
	}
}

func TestHideAPrivateKeyInJSON(t *testing.T) {
	wrap := func(text string, width int) string {
		return strings.TrimSuffix(regexp.MustCompile(fmt.Sprintf(".{1,%d}", width)).ReplaceAllString(text, "$0\n"), "\n")
	}
	body := ""
	for i := range 90 {
		body += fmt.Sprintf("M%03x", i)
	}
	lines := wrap(body, 64)
	key := "-----BEGIN PRIVATE" + " KEY-----\n" + lines + "\n-----END PRIVATE" + " KEY-----\n"
	doc, _ := json.Marshal(map[string]string{"type": "service_account", "private_key": key})
	for _, value := range []string{string(doc), base64.StdEncoding.EncodeToString(doc), "A=b\nTLS_KEY=\"" + key + "\"\n"} {
		forgetSecrets(t)
		NoteSecret("A_VALUE", value, 1)
		for _, text := range []string{key, strings.ReplaceAll(key, "\n", `\n`), lines[65:129], body, wrap(body, 40), wrap(body, 76)} {
			if got := Hide(text); regexp.MustCompile("M[0-9a-f]{3}").MatchString(got) {
				t.Errorf("%.20q: %.200q", value, got)
			}
		}
	}
}

func TestHideALineThatBeginsWithTheEndOfAnotherValue(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("DB_URL", "postgres://db.example.test/shop", 1)
	NoteSecret("DB_PASSWORD", "shop-Zq7made1Up9", 1)
	if got := HideLine("shop-Zq7made1Up9: 401 Unauthorized"); got != "<redacted>: 401 Unauthorized" {
		t.Error(got)
	}
	if got := HideCut("it was shop-Zq7made1Up9 of shop-Zq7m"); got != "it was <redacted> of <redacted>" {
		t.Error(got)
	}
}

// The same as in skills/ajx/tests/test_known_values.py.
func TestHideTailOfAValueCutAtTheEnd(t *testing.T) {
	for _, value := range []string{"shop-Zq7made1Up9", "Zq7mad3", "Zq7m!", "Zq7m'a$de1Up9", "my-secret-pw"} {
		forgetSecrets(t)
		NoteSecret("DB_PASSWORD", value, 1)
		NoteSecret("DATABASE_URL", "postgres://app:"+value+"@db.example.test/shop", 1)
		for n := 1; n < len(value); n++ {
			for _, before := range []string{"it was ", "connecting to postgres://app:"} {
				want := before + "<redacted>"
				if n < 4 {
					want = before + value[:n]
				}
				if strings.Contains(before, "//") {
					want = "connecting to <redacted>"
				}
				if got := HideTail(before+value[:n], 8000); got != want {
					t.Errorf("%q, %d: %q", value, n, got)
				}
			}
		}
	}
	NoteSecret("DB_DSN", "host=db port=5432 password=Kd8made2Up7", 1)
	for _, text := range []string{"web\npostgres", "it is my-secret\n", "Container my-sec1\n", "it is on localhost", "scheme=\"post\"", "it was sho"} {
		if got := HideTail(text, 8000); got != text {
			t.Errorf("%q: %q", text, got)
		}
	}
	NoteSecret("API_KEY", "shop-Zq7made1Up9", 1)
	for _, piece := range []string{"shop-Zq7m", "shop-Zq7made1U", "Kd8made2-b"} { // grep ended the line
		NoteSecret("OTHER_KEY", "Kd8made2-b7Up", 1)
		if got := HideTail("it is "+piece+"\n", 8000); got != "it is <redacted>\n" {
			t.Error(got)
		}
	}
}

// The same as in skills/ajx/tests/test_known_values.py: timeout 5 app | sed ...; echo done
func TestAPieceOfAValueInTheMiddleOfAnOutputIsHidden(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("DATABASE_URL", "postgres://app:Zq7made1Up9Kd8@127.0.0.1:9/shop", 1)
	NoteSecret("API_KEY", "sk-proj-"+"Ab3xY"+"7Qm2"+"TzPw9", 1)
	NoteSecret("DB_PASSWORD", "it's7Qm'x", 1)
	NoteSecret("DATABASE_URL", "mysql://shopUser:Kd8made2Up7Zq7@127.0.0.1:9/shop", 1)
	NoteSecret("API_URL", "https://api.example.test/v1beta2/items?key=Xw4Tn"+"8Lq2Rk6", 1)
	if got := HideLine("mysql://shopUser:Kd8m (stopped)"); got != "<redacted> (stopped)" {
		t.Error(got)
	}
	NoteSecret("DB_URL", "redis://shopUser:p7x%40Kd8%2FwV4q@127.0.0.1:9/0", 1)
	NoteSecret("DEV_URL", "amqp://shopUser:changeme@127.0.0.1:9/x", 1)
	NoteSecret("SIGNING_KEY", "JTWPWH413/"+"9Q8A/gy+7igSYoZCn8Q2OmVN3jinIY", 1)
	NoteSecret("GATE_URL", "https://gw.example.test/v1/8ya7lxlt3syepnkqmg9b/Zq7made1Up9Kd8xWv4Rt6Bn", 1)
	NoteSecret("SPACE_KEY", "o3COtSqfMlL"+" ZIPgRVOwKE8H1", 1)
	NoteSecret("BIG_URL", "MySQL://shopUser:Hj5Vc8Nm3Qz@127.0.0.1:9/shop", 1)
	NoteSecret("HOST_URL", "https://abc123xyz9.example.test/prod?key="+"Tq5Rw8"+"Lz3Nv7", 1)
	NoteSecret("WIN_DSN", "Data Source=WIN2019SRV01;Initial Catalog=shop;User ID=sa;Password="+"Rk3Hs8"+"Wd5Pz7", 1)
	NoteSecret("HOST_DSN", "Server=c9akciq32rgx.example.test;Database=shop;User Id=app;Password="+"Bf6Gk2"+"Mx9Dy4", 1)
	NoteSecret("APP_SECRET", "RTg1+OnQuFS+3+"+"GO7xYbQ2mTzPwLrVnKdHsJcFgA", 1)
	for name, value := range map[string]string{"PW_A": "correct-horse-battery", "PW_B": "tiger2026", "PW_C": "postgres-local-1", "PW_D": "localdevpassword", "PW_URL": "ftp://app:garden" + "falcon@127.0.0.1:9/x"} {
		NoteSecret(name+"_PASSWORD", value, 1)
	}
	for text, want := range map[string]string{"a correct-horse-bat\nx\n": "a <redacted>\nx\n", "a correct-horse-bat (stopped)": "a <redacted> (stopped)", "a tiger202\nx\n": "a <redacted>\nx\n", "a ftp://app:g\nx\n": "a <redacted>\nx\n",
		"a ftp://app:gard (stopped)": "a <redacted> (stopped)", "correct-horse\n": "", "postgres\nx\n": "", "postgres-local\n": "", "localdev | up\n": "", "tiger\n": "", "ftp://app:***@127.0.0.1:9/x\n": "",
		"Data Source=WIN2019SRV01;Initial Catalog=shop\n": "", "GET https://abc123xyz9.example.test/prod/orders 200\n": "", "Server=c9akciq32rgx.example.test;Database=shop\n": "", "GET https://gw.example.test/v1/8ya7lxlt\nx\n": "GET <redacted>\nx\n", "k o3COtSqf\nx\n": "k <redacted>\nx\n", "MySQL://shopUser:***@db": "", "401 redis://shopUser:***@db": "", "amqp://shopUser:***@db": "", "k JTWPWH413/9Q8A/gy\nx\n": "k <redacted>\nx\n",
		"k RTg1+OnQuFS+3\nx\n": "k <redacted>\nx\n", "redis://shopUser:p7x%40Kd (stopped)": "<redacted> (stopped)",
		"GET postgres://app:Zq7ma\nexit 124\n": "GET <redacted>\nexit 124\n", "GET postgres://app:Zq7mastop\nok\n": "GET <redacted>stop\nok\n",
		"key sk-proj-Ab3xY and more": "key <redacted> and more", "p='it'\\''s7Q'\r\nok\n": "p='<redacted>'\r\nok\n", "u=postgres%3A%2F%2Fapp%3AZq7ma\nok\n": "u=<redacted>\nok\n",
		"Engine(mysql://shopUser:***@127.0.0.1:9/shop)": "", "GET https://api.example.test/v1beta2/items 200": "", "mysql://shopUser:Kd8m (stopped)": "<redacted> (stopped)",
		"postgres\npostgres://app\nsk-proj\nok\n": "", "postgres://app:other@127.0.0.1:9/shop\n": "", "sk-proj-1 and sk-proj-other\n": "",
		"postgres://app:Zq7made1Up9Kd8@127.0.0.1:9/other\n": "postgres://app:<redacted>@127.0.0.1:9/other\n"} {
		if got := HideTail(text, 8000); got != cmp.Or(want, text) {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestAPieceOfASecretIsHiddenWhereverItStands(t *testing.T) { // echo "--- log"; tail -c 2000 app.log
	forgetSecrets(t)
	password := "Zq7made1" + "Up9Kd8xW"
	address := "postgres://app:" + password + "@127.0.0.1:9/shop"
	words := "redis://app:garden-" + "falcon-moon@127.0.0.1:9/0"
	for _, c := range [][3]string{{"DB_PASSWORD", password, password}, {"DATABASE_URL", address, password}, {"REDIS_URL", words, "garden-" + "falcon-moon"}} {
		forgetSecrets(t)
		NoteSecret(c[0], c[1], 1)
		at := strings.Index(c[1], c[2])
		for n := 1; n < len(c[2])-7; n++ {
			for _, beside := range [][2]string{{"--- log\n", "\nError: no table\n"}, {"log ends with: ", " (cut)\n"}, {"at x", "\n"}} {
				text, want := beside[0]+c[1][at+n:]+beside[1], beside[0]+"<redacted>"+beside[1]
				if tail, line := HideTail(text, 8000), HideLine(text); tail != want || line != want {
					t.Errorf("%q\n%q\n%q", text, tail, line)
				}
			}
		}
	}
	forgetSecrets(t)
	for _, v := range [][2]string{{"DB_PASSWORD", password}, {"DATABASE_URL", address}, {"REDIS_URL", words}, {"DEV_URL", "mysql://root:myroot@localhost:3306/app"}, {"MODEL", "openai/gpt-4o"}, {"ACCOUNT", "acme-prod-123456789012"},
		{"APP_KEY", "checkout-service-" + "k3y9Zq7m"}, {"BUILD_KEY", "test7Kq2x" + "Lm4Rt9"}} {
		NoteSecret(v[0], v[1], 1)
	}
	if got := HideTail("a "+password[3:12]+" b", 8000); got != "a <redacted> b" { // both ends are gone
		t.Error(got)
	}
	for _, value := range []string{"\"b1c799d2-2fff-" + "bca3-013e-b039b3a61c7a\"", "$Hj5Vc!" + "8Nm3Qz", "Rk3H\"s8" + "Wd5Pz7"} { // printed without its own signs
		NoteSecret("GATE_PASSWORD", value, 1)
		if got := HideTail("is "+strings.NewReplacer("$", "", "\"", "").Replace(value)+" ok\n", 8000); got != "is <redacted> ok\n" {
			t.Error(got)
		}
	}
	NoteSecret("WORDS_PASSWORD", `"harbor-lantern"`, 1)
	if got := HideTail("harbor-lantern\n", 8000); got != "<redacted>\n" { // all of it, so words count too
		t.Error(got)
	}
	NoteSecret("LONG_PASSWORD", strings.Repeat("aB3", 1000), 1)
	began := time.Now()
	if got := HideTail("x "+strings.Repeat("aB3", 2700)+" y\n", 8200); got != "x <redacted> y\n" || time.Since(began) > 3*time.Second {
		t.Error(got, time.Since(began))
	}
	NoteSecret("ENV_FILE", "DB_PASSWORD=Xw4Tn8"+"Lq2Rk6\nLICENCE=65635d1c-a54f-"+"01cc-5933-a5658436870d\n", 1) // a second secret, under a name that says nothing
	for _, text := range []string{"LICENCE=65635d1c-a54f-" + "01cc-\nError: x\n", "01cc-" + "5933-a5658436870d\nok\n"} {
		if got, want := HideTail(text, 8000), "<redacted>"+text[strings.Index(text, "\n"):]; got != want {
			t.Errorf("%q\n%q", text, got)
		}
	}
	NoteSecret("FEED_URL", "https://api.example.test/v1?page=1&amp;size=20&amp;sort=asc&amp;password=g6pD"+"96mjTw", 1)
	if got := HideTail("https://a\nError: x\n", 8000); got != "https://a\nError: x\n" { // shorter when its codes are read
		t.Error(got)
	}
	for _, v := range [][2]string{{"DB_SECRET", `{"username": "shop1user", "password": "` + "Tq5Rw8" + "Lz3Nv7Kc" + `", "host": "shop-prod.c9akciq32rv1.db.example.test", "dbname": "orders2db"}`}, // what stands beside a secret stays
		{"JDBC_URL", "jdbc:postgresql://main-prod.c8bkciq31rv7.db.example.test/shop?user=app&password=" + "Bf6Gk2" + "Mx9Dy4Ws"}, {"GIT_REMOTE", "https://git:" + "Wd5Pz7Rk3Hs8" + "@example.com/acme2/checkout2go.git"},
		{"SIGNING_KEY", "arn:aws:kms:eu-west-1:2109" + "87654321:key/65b38268"}} {
		NoteSecret(v[0], v[1], 1)
	}
	for _, text := range []string{"no host \"shop-prod.c9akciq32rv1.db.example.test\"\n", "shop1user is not in orders2db\n", "lookup main-prod.c8bkciq31rv7.db.example.test: no such host\n", "in 'https://git.example.test/acme2/checkout2go.git/'\n", "a arn:aws:kms:eu-west-1:9999" + "99999999:alias/x\n",
		"it is made1Up here\n", "at 127.0.0.1:9/shop now\n", "user app:***@127.0.0.1:9/shop\n", "root@localhost:3306/app\n", "mysql://root:***@localhost:3306/other\n", "use gpt-4o-mini or gpt-4o\n",
		"in acme-prod-logs and prod-123456789012-logs\n", "the checkout-service-2 and checkout-service\n", "run test\nok\n", "the garden-falcon\n"} {
		if got := HideTail(text, 8000); got != text {
			t.Errorf("%q\n%q", text, got)
		}
	}
}

func TestAWordInThePlaceOfAPasswordIsHiddenInAnyAddress(t *testing.T) { // createdb, a replica, `git remote -v`
	forgetSecrets(t)
	for _, v := range [][2]string{{"DATABASE_URL", "postgres://app:tiger" + "moon@db:5432/shop?sslmode=require"}, {"DEV_URL", "postgres://postgres:post" + "gres@localhost:5432/dev"}, {"CACHE_URL", "redis://:54" + "32@cache:6379/0"},
		{"CONN", "Server=db;User Id=app;Password=rab" + "bits;Encrypt=true"}, {"MINI_PASSWORD", "x" + "y"}, {"GO_DSN", "app:spar" + "row@tcp(db:3306)/shop"}, {"SITE_URL", "http://web:30" + "00@proxy:3128"}, {"MAIL_URL", "smtp://mailer:ad" + "min@example.com"}, {"RU_URL", "postgres://app:%D0%BC%D0%B8" + "%D1%80@db/x"}, {"MYSQL_ARGS", "-h db -u app -pbad" + "ger shop"}} {
		NoteSecret(v[0], v[1], 1)
	}
	for _, text := range []string{"to postgres://app:tigermoon@db:5432/postgres failed", "to postgres://app:tigermoon@db/shop", "x postgresql+psycopg2://web:tigermoon@10.0.0.9:6432/other y", "app:sparrow@tcp(db-2:3306)/other",
		`{"url":"postgres:\/\/app:tigermoon\u0040db-2\/shop"}`, "u=postgres%3A%2F%2Fapp%3Atigermoon%40replica%2Fshop", "postgres://app:\x1b[1mtiger\x1b[0mmoon@db/x", "redis://:5432@cache:6379/1", "postgres://postgres:postgres@localhost:5432/test_dev", "amqp://app:rabbits@mq/", "ftp://app:xy@files/", "redis://web:мир@replica/9", "mysql://app:badger@db/other"} {
		for name, got := range map[string]string{"tail": HideTail("a\n"+text+"\nb\n", 8000), "line": HideLine(text), "whole": Hide(text)} {
			if left := regexp.MustCompile(`tiger|moon|sparrow|:postgres@|:5432@|rabbits|:xy@|мир|badger`).FindString(got); left != "" || !strings.Contains(got, "<redacted>") {
				t.Errorf("%s: %q\n%q", name, text, got)
			}
		}
	}
	if got := HideTail("to postgres://app:tigermoon@db/other failed\n", 8000); got != "to postgres://app:<redacted>@db/other failed\n" {
		t.Error(got)
	}
	for _, text := range []string{"see postgres://app:tigermoon...\nnext\n"} { // shortened right behind it
		if got := HideTail("--- log\n"+text, 8000); strings.Contains(got, "tigermoon") {
			t.Errorf("%q\n%q", text, got)
		}
	}
	for _, text := range []string{"tigermoon is ready\n", "postgres@localhost:5432/dev\n", "docker run postgres:16 on localhost:5432", "http://localhost:5432/ and rabbits:5432 are up\n", "postgres:postgres is up\n", "xy: x@y\n", `[{"email":"admin@example.com"},{"http://a.test":"admin@example.org"}]` + "\n", "{\"m\":\"{\\\"http://a.test\\\":\\\"admin@example.org\\\"}\"}\n", "mailto:admin@example.com or admin@example.com\n", "FROM node:tigermoon@sha256:11\n", "GET http://web:3000/health 200\n"} {
		if got := HideTail(text, 8000); got != text {
			t.Errorf("%q\n%q", text, got)
		}
	}
	forgetSecrets(t)
	token := "ghp_" + strings.Repeat("a1B2c3", 6)
	for _, v := range [][3]string{{"https://" + token + ":x@example.com/api.git", "https://" + token + ":x@example.com/web.git", "a1B2|:x@"}, {"postgres://app:r00t:pw@db/shop", "postgres://web:r00t:pw@db2/x", "r00t|pw"}, {"db://app:%5C@db/shop", "db://app:%5C@db2/x", "%5C"}} { // a token as the user; a ":" in the password; a backslash
		NoteSecret("REPO_URL", v[0], 1)
		if got := HideTail("to "+v[1]+" (fetch)\n", 8000); regexp.MustCompile(v[2]).MatchString(got) {
			t.Error(got)
		}
	}
}

func TestAnEscapeNeverMakesAjxHideLess(t *testing.T) { // a window title, a link, `tput sc`, `tput sgr0`
	forgetSecrets(t)
	long := "Zq7made1" + "Up9Kd8xW"
	NoteSecret("DB_PASSWORD", long, 1)
	NoteSecret("PIN_PASSWORD", "Kd8!"+"w2x", 1)
	for _, escape := range []string{"\x1b]0;my app\x07", "\x1b]8;;http://x.example.test\x1b\\docs\x1b]8;;\x1b\\ ", "\x1b7", "\x1b(B", "\x1b", "\x1b[1m\x1b]2;x\x07"} {
		for _, secret := range []string{"Kd8!" + "w2x", long, long[5:], long[:8] + "\n" + long[8:]} {
			for _, text := range []string{escape + "app\nlog: " + secret + " no\n", "app " + escape + secret + escape + "\n"} {
				if got := HideTail(text, 8000); strings.Contains(got, "Kd8") || strings.Contains(got, "Zq7") || !strings.Contains(got, "<redacted>") {
					t.Errorf("%q\n%q", text, got)
				}
			}
		}
	}
	for text, want := range map[string]string{"\x1b]0;pin Kd8!" + "w2x\x07ok\n": "\x1b]0;pin <redacted>\x07ok\n", "Kd8!\x1b(B" + "w2x\n": "<redacted>\n", "\x1b]0;my app\x07ok \x1b7\n": "\x1b]0;my app\x07ok \x1b7\n"} {
		if got := HideTail(text, 8000); got != want {
			t.Errorf("%q\n%q", text, got)
		}
	}
}

func TestACommandThatIsStoppedInsideAValueKeepsNothingOfIt(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("DB_PASSWORD", "shop-Zq7made1Up9", 1)
	const piece = "printf 'it is shop-Zq7made'; printf 'it is shop-Zq7made' >&2; "
	// A shell of its own in the last: ($$) is the outer one, which can end before cat starts.
	for command, code := range map[string]any{piece + "exec sleep 60": nil, piece + "kill -9 $$": int64(-9), "sh -c " + ShellQuote(piece+"kill -9 $$") + " | cat; true": int64(0)} {
		res := RunShell(nil, command, t.TempDir(), time.Second, ShellOpts{})
		if out := S(res["stdout"]) + S(res["stderr"]); strings.Contains(out, "shop") || !strings.HasPrefix(out, "it is <redacted>") || code == nil && res["timed_out"] != true {
			t.Errorf("%s: %v", command, res)
		}
	}
}

func TestHideAPasswordWithAnAtSign(t *testing.T) {
	forgetSecrets(t)
	password, rest := "P@"+"made0004.Up-of-no-use", "db.example"+".org/acme/list.git"
	NoteSecret("A_URL", "db://app:"+password+"@"+rest, 1)
	encoded := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
	if got := Hide(encoded("it is " + password + " now")); got != "aXQgaXMg<redacted>gbm93" {
		t.Error(got)
	}
	if text := encoded("see https://" + rest + " now"); Hide(text) != text { // it is public
		t.Error(Hide(text))
	}
}

// A line that comes again is not hidden again: 100,000 of them take no minute.
func TestAuthScanLooksOnceAtALine(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("A_KEY", "CANARY-0001", 1)
	var scan AuthScan
	scan.Write([]byte(strings.Repeat("CANARY-0001: authentication failed\n", 3)))
	if len(scan.seen) != 1 || len(scan.Lines()) != 1 || scan.Lines()[0] != "<redacted>: authentication failed" {
		t.Error(scan.seen, scan.Lines())
	}
}

func TestAQuoteEndsAWordThatAValueBeginsWith(t *testing.T) {
	forgetSecrets(t)
	NoteSecret("DB_PASSWORD", "test-key-CANARY", 1)
	for text, want := range map[string]string{`auth = "test"`: `auth = "test"`, "auth = test": "auth = <redacted>", `[[ x == \t\e\s\t\-\k`: `[[ x == \<redacted>`,
		`[[ x == \t\e\s\t\-\k\`: `[[ x == \<redacted>`, `C:\src\test\`: `C:\src\test\`, "GET /?q=test&page": "GET /?q=test&page", `for user "test"`: `for user "test"`} {
		if got := HideLine(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestACutAtACodeLeavesNothing(t *testing.T) {
	for _, c := range [][3]string{{"Harbor!Copper42", `'\!'Copper42' z`, "<redacted>' z"}, {"Harbor!Copper42", `'Harbor'\!'`, "<redacted>"},
		{"Winter\u20acHarbor42", `xe2\x82\xacHarbor42' z`, "<redacted>' z"}, {"Winter<Harbor42", "amp;amp;lt;Harbor42 z", "<redacted> z"},
		{"Harbor\u00e9Copper42", `x Harbor\u00e9`, "x <redacted>"}, {"Harbor\u00e9Copper42", `x Harbor\u00`, "x <redacted>"},
		{"H5vX%268%26tpKHd%3D", "x H5vX%25268%2526tpKHd%253", "x <redacted>"}, {`Garden\Falcon70`, "cmRlblxcRmFsY29uNzAifQ== z", "<redacted>ifQ== z"},
		{`c4'08u6d!'duxcr0un!5%"9n`, "x=%c4%2708u6d%21%27duxcr0un", "x=%<redacted>"}, {`Q\n%41qw4Gh%25jCV`, "1qw4Gh%2525jCV z", "<redacted> z"}} {
		forgetSecrets(t)
		NoteSecret("DB_PASSWORD", c[0], 1)
		if got := HideLine(c[1]); got != c[2] {
			t.Errorf("%q: %q", c[1], got)
		}
	}
}
