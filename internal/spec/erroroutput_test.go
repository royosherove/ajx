package spec

import "testing"

// The same table as the Python CLI's test_error_output_rule.
func TestErrorOutput(t *testing.T) {
	for _, c := range []struct {
		cmd    string
		merged bool
		hidden string
	}{
		{"! aws s3api head-object --bucket b --key k", false, ""},
		{"! aws s3api head-object --bucket b --key k 2>&1", true, ""},
		{"aws s3 ls 2>&1 | tee log.txt", true, ""},
		{"aws s3 ls |& tail -5", true, ""},
		{"npm test 2>&1", true, ""},
		{"{ npm test; aws s3 ls; } 2>&1", true, ""},
		{"! aws s3 ls >/dev/null 2>&1", false, "! aws s3 ls"},
		{"! aws s3 ls &>/dev/null", false, "! aws s3 ls"},
		{"! aws s3 ls >& /dev/null", false, "! aws s3 ls"},
		{"aws s3 ls 2>/dev/null", false, "aws s3 ls"},
		{"aws s3 ls 2>errors.log", false, "aws s3 ls"},
		{"! aws s3 ls 2>&1 >/dev/null", true, ""},
		{"aws s3 ls >/dev/null", false, ""},
		{"! aws ec2 describe-instances 2>&1 | grep -q i-", false, "! aws ec2 describe-instances"},
		{"! aws ec2 describe-instances | grep -q i-", false, ""},
		{"test -z \"$(aws ec2 describe-instances 2>/dev/null)\"", false, "aws ec2 describe-instances"},
		{"test -z \"$(aws ec2 describe-instances)\"", false, ""},
		{"test -z \"$(aws ec2 describe-instances)\" 2>/dev/null", false, ""},
		{"out=$(aws s3 ls 2>&1); echo \"$out\"; test -z \"$out\"", true, ""},
		{"test -z \"`aws s3 ls 2>/dev/null`\"", false, "aws s3 ls"},
		{"if aws s3 ls >/dev/null 2>&1; then exit 1; fi", false, "if aws s3 ls"},
		{"(cd infra && ! terraform show) 2>/dev/null", false, "! terraform show"},
		{"bash -c '! aws s3 ls 2>/dev/null'", false, "! aws s3 ls"},
		{"AWS_PROFILE=x timeout 30 aws s3 ls 2>/dev/null", false, "AWS_PROFILE=x timeout 30 aws s3 ls"},
		{"! ./gone.sh >/dev/null 2>&1", false, "! ./gone.sh"},
		{"./gone.sh 2>/dev/null || true", false, "./gone.sh"},
		{"test -z \"$(./list.sh 2>/dev/null)\"", false, "./list.sh"},
		{"out=$(aws s3 ls 2>&1); ! echo \"$out\" | grep -q mybucket", false, "aws s3 ls"},
		{"bash -c \"! aws s3 ls 2>&1\"", true, ""},
		{"bash -euo pipefail -c '! aws s3 ls >/dev/null 2>&1'", false, "! aws s3 ls"},
		{"bash -o pipefail -c \"test -z \\\"\\$(aws s3 ls 2>/dev/null)\\\"\"", false, "aws s3 ls"},
		{"n=$(/usr/local/bin/aws s3 ls 2>/dev/null | wc -l); [ $n -eq 0 ]", false, "/usr/local/bin/aws s3 ls"},
		{"exec 2>/dev/null; ! aws s3 ls", false, "! aws s3 ls"},
		{"! npx vercel ls >/dev/null 2>&1", false, "! npx vercel ls"},
		{"! sudo -u bob aws s3 ls 2>/dev/null", false, "! sudo -u bob aws s3 ls"},
		{"! command aws s3 ls 2>/dev/null", false, "! command aws s3 ls"},
		{"! git -C sub ls-remote origin 2>/dev/null", false, "! git -C sub ls-remote origin"},
		{"! npx vercel@latest ls 2>/dev/null", false, "! npx vercel@latest ls"},
		{"! pnpm dlx vercel ls 2>/dev/null", false, "! pnpm dlx vercel ls"},
		{"! uv run aws s3 ls 2>/dev/null", false, "! uv run aws s3 ls"},
		{"terraform init -backend=false 2>/dev/null && sam build 2>/dev/null", false, ""},
		{"! aws --profile build s3 ls 2>/dev/null", false, "! aws --profile build s3 ls"},
		{"! kubectl --context local get pods 2>/dev/null", false, "! kubectl --context local get pods"},
		{"aws s3 ls; (cat x) 2>/dev/null", false, ""},
		{"(aws s3 ls; cat x) 2>/dev/null", false, "aws s3 ls"},
		{"eval '! aws s3 ls 2>/dev/null'", false, "! aws s3 ls"},
		{"! git ls-remote origin gone 2>/dev/null", false, "! git ls-remote origin gone"},
		// Nothing to warn about: local programs, or a failure that fails the check.
		{"command -v node >/dev/null 2>&1", false, ""},
		{"! test -e x 2>/dev/null", false, ""},
		{"! grep -q 'a|b' out.txt 2>/dev/null", false, ""},
		{"! curl -sf localhost:3000/x >/dev/null 2>&1", false, ""},
		{"npm test >/dev/null 2>&1", false, ""},
		{"./check.sh >/dev/null 2>&1 || exit 1", false, ""},
		{"test \"$(python3 count.py 2>/dev/null)\" = 5", false, ""},
		{"kill -0 $(cat pid) 2>/dev/null", false, ""},
		{"test -z \"$(git status --porcelain 2>/dev/null)\"", false, ""},
		{"if python3 -c 'import x' 2>/dev/null; then exit 1; fi", false, ""},
		{"aws --version >/dev/null 2>&1 && helm lint . 2>/dev/null", false, ""},
		{"terraform -chdir=infra validate >/dev/null 2>&1", false, ""},
		{"! docker ps 2>/dev/null | grep -q web", false, ""},
		{"echo 'use 2>&1 or 2>/dev/null' | grep -q use", false, ""},
		{"test 3 -gt 2 # aws s3 ls 2>/dev/null", false, ""},
		{"node -e 'x => x > 2' && test -s out", false, ""},
		{"", false, ""}, {"2>", false, ""}, {")(", false, ""}, {"| & ;", false, ""},
	} {
		if merged, hidden := ErrorOutput(c.cmd, false); merged != c.merged || hidden != c.hidden {
			t.Errorf("%s\n got %v %q, want %v %q", c.cmd, merged, hidden, c.merged, c.hidden)
		}
	}
	if _, hidden := ErrorOutput("./gone.sh 2>/dev/null", true); hidden != "./gone.sh" {
		t.Errorf("a check that expects a failure: %q", hidden)
	}
}
