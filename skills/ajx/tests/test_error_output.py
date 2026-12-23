"""Where a check sends its error output, and which credential words count there. The same tables as
internal/spec/erroroutput_test.go and internal/envcheck/check_auth_errors_test.go."""

import sys
import unittest
from pathlib import Path

import _guard  # noqa: F401

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from ajx import envcheck, erroroutput  # noqa: E402

COMMANDS = [
    ("! aws s3api head-object --bucket b --key k", False, ""),
    ("! aws s3api head-object --bucket b --key k 2>&1", True, ""),
    ("aws s3 ls 2>&1 | tee log.txt", True, ""),
    ("aws s3 ls |& tail -5", True, ""),
    ("npm test 2>&1", True, ""),
    ("{ npm test; aws s3 ls; } 2>&1", True, ""),
    ("! aws s3 ls >/dev/null 2>&1", False, "! aws s3 ls"),
    ("! aws s3 ls &>/dev/null", False, "! aws s3 ls"),
    ("! aws s3 ls >& /dev/null", False, "! aws s3 ls"),
    ("aws s3 ls 2>/dev/null", False, "aws s3 ls"),
    ("aws s3 ls 2>errors.log", False, "aws s3 ls"),
    ("! aws s3 ls 2>&1 >/dev/null", True, ""),
    ("aws s3 ls >/dev/null", False, ""),
    ("! aws ec2 describe-instances 2>&1 | grep -q i-", False, "! aws ec2 describe-instances"),
    ("! aws ec2 describe-instances | grep -q i-", False, ""),
    ("test -z \"$(aws ec2 describe-instances 2>/dev/null)\"", False, "aws ec2 describe-instances"),
    ("test -z \"$(aws ec2 describe-instances)\"", False, ""),
    ("test -z \"$(aws ec2 describe-instances)\" 2>/dev/null", False, ""),
    ("out=$(aws s3 ls 2>&1); echo \"$out\"; test -z \"$out\"", True, ""),
    ("test -z \"`aws s3 ls 2>/dev/null`\"", False, "aws s3 ls"),
    ("if aws s3 ls >/dev/null 2>&1; then exit 1; fi", False, "if aws s3 ls"),
    ("(cd infra && ! terraform show) 2>/dev/null", False, "! terraform show"),
    ("bash -c '! aws s3 ls 2>/dev/null'", False, "! aws s3 ls"),
    ("AWS_PROFILE=x timeout 30 aws s3 ls 2>/dev/null", False, "AWS_PROFILE=x timeout 30 aws s3 ls"),
    ("! ./gone.sh >/dev/null 2>&1", False, "! ./gone.sh"),
    ("./gone.sh 2>/dev/null || true", False, "./gone.sh"),
    ("test -z \"$(./list.sh 2>/dev/null)\"", False, "./list.sh"),
    ("out=$(aws s3 ls 2>&1); ! echo \"$out\" | grep -q mybucket", False, "aws s3 ls"),
    ("bash -c \"! aws s3 ls 2>&1\"", True, ""),
    ("bash -euo pipefail -c '! aws s3 ls >/dev/null 2>&1'", False, "! aws s3 ls"),
    ("bash -o pipefail -c \"test -z \\\"\\$(aws s3 ls 2>/dev/null)\\\"\"", False, "aws s3 ls"),
    ("n=$(/usr/local/bin/aws s3 ls 2>/dev/null | wc -l); [ $n -eq 0 ]", False, "/usr/local/bin/aws s3 ls"),
    ("exec 2>/dev/null; ! aws s3 ls", False, "! aws s3 ls"),
    ("! npx vercel ls >/dev/null 2>&1", False, "! npx vercel ls"),
    ("! sudo -u bob aws s3 ls 2>/dev/null", False, "! sudo -u bob aws s3 ls"),
    ("! command aws s3 ls 2>/dev/null", False, "! command aws s3 ls"),
    ("! git -C sub ls-remote origin 2>/dev/null", False, "! git -C sub ls-remote origin"),
    ("! npx vercel@latest ls 2>/dev/null", False, "! npx vercel@latest ls"),
    ("! pnpm dlx vercel ls 2>/dev/null", False, "! pnpm dlx vercel ls"),
    ("! uv run aws s3 ls 2>/dev/null", False, "! uv run aws s3 ls"),
    ("terraform init -backend=false 2>/dev/null && sam build 2>/dev/null", False, ""),
    ("! aws --profile build s3 ls 2>/dev/null", False, "! aws --profile build s3 ls"),
    ("! kubectl --context local get pods 2>/dev/null", False, "! kubectl --context local get pods"),
    ("aws s3 ls; (cat x) 2>/dev/null", False, ""),
    ("(aws s3 ls; cat x) 2>/dev/null", False, "aws s3 ls"),
    ("eval '! aws s3 ls 2>/dev/null'", False, "! aws s3 ls"),
    ("! git ls-remote origin gone 2>/dev/null", False, "! git ls-remote origin gone"),
    ("command -v node >/dev/null 2>&1", False, ""),
    ("! test -e x 2>/dev/null", False, ""),
    ("! grep -q 'a|b' out.txt 2>/dev/null", False, ""),
    ("! curl -sf localhost:3000/x >/dev/null 2>&1", False, ""),
    ("npm test >/dev/null 2>&1", False, ""),
    ("./check.sh >/dev/null 2>&1 || exit 1", False, ""),
    ("test \"$(python3 count.py 2>/dev/null)\" = 5", False, ""),
    ("kill -0 $(cat pid) 2>/dev/null", False, ""),
    ("test -z \"$(git status --porcelain 2>/dev/null)\"", False, ""),
    ("if python3 -c 'import x' 2>/dev/null; then exit 1; fi", False, ""),
    ("aws --version >/dev/null 2>&1 && helm lint . 2>/dev/null", False, ""),
    ("terraform -chdir=infra validate >/dev/null 2>&1", False, ""),
    ("! docker ps 2>/dev/null | grep -q web", False, ""),
    ("echo 'use 2>&1 or 2>/dev/null' | grep -q use", False, ""),
    ("test 3 -gt 2 # aws s3 ls 2>/dev/null", False, ""),
    ("node -e 'x => x > 2' && test -s out", False, ""),
    ("", False, ""),
    ("2>", False, ""),
    (")(", False, ""),
    ("| & ;", False, ""),
]


class ErrorOutputTests(unittest.TestCase):
    def test_error_output_rule(self):
        for cmd, merged, hidden in COMMANDS:
            with self.subTest(cmd):
                self.assertEqual(erroroutput.error_output(cmd), (merged, hidden))
        self.assertEqual(erroroutput.error_output("./gone.sh 2>/dev/null", True)[1], "./gone.sh")

    def test_which_words_count(self):
        expired = "An error occurred (ExpiredToken) when calling the HeadObject operation: The provided token has expired."
        for what, run, expect, stdout, stderr, want in (
                ("error output counts", "! aws s3 ls", "", "", expired, 1),
                ("the product's own output does not", "./tool", "", expired, "", 0),
                ("errors sent to standard output count", "! aws s3 ls 2>&1", "", expired, "", 1),
                ("also from a script", "! ./gone.sh 2>&1", "", expired, "", 1),
                ("an expired SSO sign-in in a script", "! ./gone.sh 2>&1", "",
                 "Error when retrieving token from sso: Token has expired and refresh failed", "", 1),
                ("loose words of a program that signs in", "! gh api repos/x/y 2>&1", "", "gh: Bad credentials (HTTP 401)", "", 1),
                ("a test runner names its tests", "npm test 2>&1", "",
                 "  rejects a login when the token has expired\n  not logged in: shows 401 Unauthorized\n  bad credentials", "", 0),
                ("the line of a passed test", "npm test 2>&1", "",
                 "✓ maps AccessDeniedException to 403\nok 3 - ExpiredToken\n--- PASS: TestX/AccessDenied\n"
                 "tests/a.py::test[AccessDenied] PASSED  [ 50%]", "", 0),
                ("a failed line still counts", "npm test 2>&1", "", "Error: Unable to locate credentials", "", 1),
                ("words the check asks for in its command", "./tool delete x 2>&1 | tee log; grep -q AccessDenied log", "",
                 "AccessDenied: not yours", "", 0),
                ("a denial that only names what the check asks for", "aws s3 ls s3://my-bucket 2>&1 || true", "my-bucket",
                 "An error occurred (AccessDenied) when calling the ListObjectsV2 operation: no access to my-bucket", "", 1),
                ("an expectation that anything meets", "aws s3api list-buckets 2>&1 | tail -1", r"\S", expired, "", 1),
                ("a word of the product that the error says too", "aws s3 cp s3://b/page - 2>&1 | cat", "token",
                 "An error occurred (ExpiredToken) when calling the GetObject operation: The security token included in "
                 "the request is expired", "", 1),
                ("the exact code the check asks for", "! aws s3 ls 2>&1", "ExpiredToken", expired, "", 0),
                ("a local call of a program that can sign in", "terraform fmt -check 2>&1 && go test -v ./... 2>&1", "",
                 "GET /admin 403 Forbidden", "", 0),
                ("behind a launcher", "! npx -y vercel ls 2>&1", "", "Error: not logged in", "", 1),
                ("the name of a running test", "go test -v ./... 2>&1", "",
                 "=== RUN   TestStatus/AccessDenied\n    x_test.go:9: ExpiredToken is told apart\nreturns AccessDenied for a stranger", "", 0),
                ("a bare error code from a script does not", "! ./gone.sh 2>&1", "", "ExpiredToken", "", 0),
                ("a line the check asks for", "./tool delete x 2>&1", "AccessDenied", "AccessDenied: not yours", "", 0)):
            with self.subTest(what):
                check = {"type": "shell", "run": run, "expect_stdout": expect}
                self.assertEqual(len(envcheck.check_auth_errors(check, {"stdout": stdout, "stderr": stderr})), want)


if __name__ == "__main__":
    unittest.main()
