package envcheck

import "testing"

// The same table as the Python CLI's test_which_words_count.
func TestCheckAuthErrors(t *testing.T) {
	const expired = "An error occurred (ExpiredToken) when calling the HeadObject operation: The provided token has expired."
	for _, c := range []struct {
		what, run, expect, stdout, stderr string
		want                              int
	}{
		{"error output counts", "! aws s3 ls", "", "", expired, 1},
		{"the product's own output does not", "./tool", "", expired, "", 0},
		{"errors sent to standard output count", "! aws s3 ls 2>&1", "", expired, "", 1},
		{"also from a script", "! ./gone.sh 2>&1", "", expired, "", 1},
		{"a bare error code from a script does not", "! ./gone.sh 2>&1", "", "ExpiredToken", "", 0},
		{"an expired SSO sign-in in a script", "! ./gone.sh 2>&1", "", "Error when retrieving token from sso: Token has expired and refresh failed", "", 1},
		{"loose words of a program that signs in", "! gh api repos/x/y 2>&1", "", "gh: Bad credentials (HTTP 401)", "", 1},
		{"a test runner names its tests", "npm test 2>&1", "", "  rejects a login when the token has expired\n  not logged in: shows 401 Unauthorized\n  bad credentials", "", 0},
		{"the line of a passed test", "npm test 2>&1", "", "✓ maps AccessDeniedException to 403\nok 3 - ExpiredToken\n--- PASS: TestX/AccessDenied\ntests/a.py::test[AccessDenied] PASSED  [ 50%]", "", 0},
		{"a failed line still counts", "npm test 2>&1", "", "Error: Unable to locate credentials", "", 1},
		{"words the check asks for in its command", "./tool delete x 2>&1 | tee log; grep -q AccessDenied log", "", "AccessDenied: not yours", "", 0},
		{"a denial that only names what the check asks for", "aws s3 ls s3://my-bucket 2>&1 || true", "my-bucket", "An error occurred (AccessDenied) when calling the ListObjectsV2 operation: no access to my-bucket", "", 1},
		{"an expectation that anything meets", "aws s3api list-buckets 2>&1 | tail -1", `\S`, expired, "", 1},
		{"a word of the product that the error says too", "aws s3 cp s3://b/page - 2>&1 | cat", "token", "An error occurred (ExpiredToken) when calling the GetObject operation: The security token included in the request is expired", "", 1},
		{"the exact code the check asks for", "! aws s3 ls 2>&1", "ExpiredToken", expired, "", 0},
		{"a local call of a program that can sign in", "terraform fmt -check 2>&1 && go test -v ./... 2>&1", "", "GET /admin 403 Forbidden", "", 0},
		{"behind a launcher", "! npx -y vercel ls 2>&1", "", "Error: not logged in", "", 1},
		{"the name of a running test", "go test -v ./... 2>&1", "", "=== RUN   TestStatus/AccessDenied\n    x_test.go:9: ExpiredToken is told apart\nreturns AccessDenied for a stranger", "", 0},
		{"a line the check asks for", "./tool delete x 2>&1", "AccessDenied", "AccessDenied: not yours", "", 0},
	} {
		check := M{"type": "shell", "run": c.run, "expect_stdout": c.expect}
		if got := CheckAuthErrors(check, M{"stdout": c.stdout, "stderr": c.stderr}); len(got) != c.want {
			t.Errorf("%s: %q, want %d", c.what, got, c.want)
		}
	}
}
