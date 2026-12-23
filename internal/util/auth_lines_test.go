package util

import (
	"context"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAuthScanFindsWhatTheLinesHoldHoweverTheyAreWritten(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	words := []string{"An error occurred (AccessDenied) when calling X", "Error: ExpiredToken", "403 Forbidden", "ok", "",
		"delete: s3://b/k.json", "\x1b[31mAccessDenied\x1b[0m: no", "token refreshed", "é (ExpiredToken) é", strings.Repeat("z", 300) + " AADSTS700016"}
	for range 300 {
		var text strings.Builder
		for range rng.Intn(30) {
			text.WriteString(words[rng.Intn(len(words))] + []string{"\n", "\r\n", "\r"}[rng.Intn(3)])
		}
		text.WriteString(words[rng.Intn(len(words))])
		scan, rest := &AuthScan{}, []byte(text.String())
		for len(rest) > 0 {
			n := 1 + rng.Intn(len(rest))
			_, _ = scan.Write(rest[:n])
			rest = rest[n:]
		}
		got, want := scan.Lines(), AuthErrorLinesN(1000, text.String())
		if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\n got %q\nwant %q", text.String(), got, want)
		}
	}
}

// Every pattern has a word that is looked for first.
func TestAuthWordsCoverThePatterns(t *testing.T) {
	for _, line := range []string{"NoCredentials", "NoCredentialProviders", "CredentialsProviderError", "ExpiredTokenException",
		"InvalidClientTokenId", "UnrecognizedClientException", "InvalidAccessKeyId", "SignatureDoesNotMatch", "AuthFailure",
		"InvalidIdentityToken", "ExpiredAuthenticationToken", "InvalidAuthenticationToken", "UNAUTHENTICATED", "ENEEDAUTH",
		"Unable to locate credentials", "The config profile (x) could not be found", "Could not load credentials from any providers",
		"no valid credential sources found", "unable to resolve AWS account to use", "failed to refresh cached credentials",
		"The security token included in the request is invalid", "token has expired", "credentials expired", "SSO session x is invalid",
		"Reauthentication required", "You do not currently have an active account", "run: aws sso login", "run aws configure",
		"please run: gcloud auth", "Please run 'az login'", "run gh auth login", "use npm login", "no credentials found",
		"could not find default credentials", "You must be logged in to the server", "npm ERR! code E401", "npm error code E401",
		"Bad credentials", "AADSTS700016", "AccessDenied", "AccessDeniedException", "UnauthorizedOperation", "AuthorizationError",
		"AuthorizationFailed", "PERMISSION_DENIED", "is not authorized to perform", "not logged in", "not signed in",
		"authentication failed", "Authentication required", "401 Unauthorized", "403 Forbidden", "HTTP 401", "HTTP 403"} {
		scan := &AuthScan{}
		_, _ = scan.Write([]byte(line))
		if len(AuthErrorLines(line)) != 1 || len(scan.Lines()) != 1 {
			t.Errorf("%q: line %q, scan %q", line, AuthErrorLines(line), scan.Lines())
		}
	}
}

func TestAuthScanKeepsLittleOfALongLine(t *testing.T) {
	scan := &AuthScan{}
	block := []byte(strings.Repeat("x", 9973))
	for i := range 500 {
		if i == 200 {
			_, _ = scan.Write([]byte(" (AccessDenied) "))
		}
		_, _ = scan.Write(block)
	}
	if cap(scan.rest) > 1<<18 || len(scan.Lines()) == 0 || len(scan.Lines()) > 2 {
		t.Fatalf("%d bytes kept, found %d", cap(scan.rest), len(scan.Lines()))
	}
}

// The Python suite has the same table (test_check_answers.py).
var hidesCases = map[string]int{
	"aws x || { echo gone; }":                    1,
	"aws x\n[ $? -ne 0 ]":                        1,
	"case \"$(aws x)\" in \"\") exit 0;; esac":   1,
	"out=$(aws x); test -z \"$out\"":             1,
	"npm test\n[ $? -eq 0 ]":                     0,
	"v=$(cat v); test -n \"$v\" && npm test":     0,
	"npm test":                                   0,
	"npm test && npm run e2e 2>&1":               0,
	"\nset -e\ncd app\nnpm test\n":               0,
	"cd .; npm test":                             0,
	"npm test || exit 1":                         0,
	"cd \"$(pwd)\" && npm test":                  0,
	"U=\"http://x/?a=1&b=2\" npm test":           0,
	"sleep 1 & npm test":                         0,
	"grep -qE \"a|b\" f":                         0,
	"FOO=1\nnpm test":                            0,
	"npm test > log 2>&1":                        0,
	"npm \\\n test":                              0,
	"./server & ./test.sh":                       0,
	"npm ci\nnpm test":                           0,
	"set -eo pipefail\nnpm test | tee test.log":  0,
	"npm test; exit $?":                          0,
	"npm test || { echo failed; exit 1; }":       0,
	"if ! npm test; then exit 1; fi":             0,
	"if ! npm test; then echo bad; exit 1; fi":   0,
	"npm test\nstatus=$?\nexit $status":          0,
	"export X=$(echo 1); npm test":               0,
	"npm test > out.txt\ntest -f out.txt":        0,
	"npm test || (echo bad; exit 1)":             0,
	"test \"$(wc -l < o)\" -eq 3 && npm test":    0,
	"pytest -q \"$D\" -k \"a|b\"":                0,
	"go test ./... # all; ! the tests":           0,
	"set -e\nnpm test\necho ok":                  0,
	"if npm test; then echo ok; else exit 1; fi": 0,
	"for f in t/*.sh; do sh $f || exit 1; done":  0,
	"npm test | tee log":                         0,
	"! aws x | grep -q y":                        1,
	"! aws x":                                    1,
	"aws x; true":                                1,
	"aws x\ntrue":                                1,
	"aws x || true":                              1,
	"test -z $(aws x)":                           1,
	"[ -z \"$(aws x)\" ]":                        1,
	"aws x | grep -c y":                          1,
	"test -z `aws x`":                            1,
	"if ! aws x; then exit 0; fi":                1,
	"(! aws x)":                                  1,
	"aws s3 ls \"s3://$B\" || echo \"gone\"":     1,
	"aws s3 ls \"s3://$B\" \"$R\" | wc -l":       1,
	"set -e\nif aws s3 ls s3://b; then\n  echo still there\n  exit 1\nfi": 1,
	"aws s3 rb s3://b; echo done":                                         1,
	"aws s3 ls s3://b && exit 1; echo gone":                               1,
	"sh -c 'aws s3 ls s3://b || true'":                                    1,
	"bash -c \"! aws x\"":                                                 1,
	"test \"$(aws s3 ls \"s3://$B\")\" = \"\"":                            1,
}

func TestRunShellSeesAnAuthErrorFarFromTheEnd(t *testing.T) {
	for _, c := range []struct{ to, stream string }{{"", "stdout"}, {" >&2", "stderr"}} {
		res := RunShell(context.Background(), `(echo "An error occurred (AccessDenied): no"; i=0; while [ $i -lt 9000 ]; do echo "delete: s3://b/$i"; i=$((i+1)); done)`+c.to,
			t.TempDir(), time.Minute, ShellOpts{})
		if other := AuthErrorsOf(Copy(res), map[string]string{"stdout": "stderr", "stderr": "stdout"}[c.stream]); len(other) != 0 {
			t.Errorf("%s: in the other output: %q", c.stream, other)
		}
		got := AuthErrorsOf(res, "stdout", "stderr")
		if len(got) != 1 || got[0] != "An error occurred (AccessDenied): no" || res[AuthSeen] != nil || strings.Contains(S(res[c.stream]), "AccessDenied") {
			t.Errorf("%s: %q, left %v", c.stream, got, res[AuthSeen])
		}
	}
	tests := M{"stderr": "test_401 (T) returns 401 Unauthorized ... ok\n  ✓ says 403 Forbidden (3 ms)\nPASS AccessDenied\nExpiredToken\n"}
	if got := CheckAuthErrorsOf(tests, "x"); len(got) != 1 || got[0] != "ExpiredToken" {
		t.Errorf("a test suite: %q", got)
	}
	for command, want := range hidesCases {
		if got := CheckAuthErrorsOf(M{"exit_code": int64(0), "stderr": "long after", AuthSeen: M{"stderr": []any{"ExpiredToken"}}}, command); len(got) != want {
			t.Errorf("an early error of %q: %q", command, got)
		}
	}
	if got := AuthErrorsOf(M{"stderr": "x\nBad credentials"}, "stderr"); len(got) != 1 {
		t.Errorf("a plugin's own result: %q", got)
	}
}

// What is kept of a line goes into a record: a value ajx knows is taken out of
// it before the line is clipped or cut into pieces.
func TestAuthScanHidesKnownValues(t *testing.T) {
	value := "zq7-" + strings.Repeat("Rw", 20) + "-end"
	NoteSecret("MY_TOKEN", value, 1)
	NoteSecret("TWO_LINES", "RwRw-one\nRwRw-two", 1)
	NoteSecret("LONG_TOKEN", strings.Repeat("RwRw-long", 110), 1)
	for _, line := range []string{
		"AccessDenied for " + value,
		"AccessDenied " + strings.Repeat("x", 210) + value, // the clip at 240 falls into the value
		strings.Repeat("y", authWindow-authOverlap-10) + value + " AccessDenied " + strings.Repeat("z", authOverlap), // a piece begins inside it
		"AccessDenied RwRw-one\nRwRw-two",
		"AccessDenied zq7-RwRw\x1b[31m" + value[8:],                               // a colour inside it
		"AccessDenied " + strings.Repeat(strings.Repeat("RwRw-long", 110)+" ", 9), // a piece ends inside a copy
		"AccessDenied " + value[:len(value)-3],                                    // cut by the end of the output
	} {
		scan := &AuthScan{}
		_, _ = scan.Write([]byte(line + "\n"))
		got := strings.Join(scan.Lines(), "\n")
		if !strings.Contains(got, "<redacted>") || strings.Contains(got, "RwRw") {
			t.Errorf("%.40q...: %q", line, got)
		}
	}
}
