# Contributing to AJX

Use Python 3.11 or newer on macOS or Linux. The runtime and offline tests use
only the Python standard library.

```sh
python3 -I -m unittest discover -s skills/ajx/tests -p 'test_*.py'
python3 skills/ajx/bin/ajx --help
```

Keep changes focused. Explain the problem, the resulting behavior, and how you
validated it in your pull request. Add regression tests when behavior changes.
Use the existing fake harness for lifecycle tests. Live trials require a
separate, explicit decision about credentials, permissions, and cost.

No test may start a real agent program: one that is signed in would make a
live, paid call. Both suites put a refusing stand-in for `aws` and for every
built-in harness's program first on `PATH`, and a run that reaches an agent's
stand-in fails. A new Go test package needs a `TestMain` that calls
`testenv.GuardMain`; a new Python test module imports `_guard`. A test that
needs such a program writes a fake of its own and puts it ahead on `PATH`.

A line of `ajx validate` or `ajx doctor` that says that an attempt can overwrite,
delete, empty, change or stop something of the person's is made with
`util.AsksFirst` (Go) and `asks.first` (Python): a console then starts nothing
before the person accepts it. A test asks for a group for each new line, in
`skills/ajx/tests/fixtures/asks_first.json`.

For console JavaScript changes, also run the component tests with Node.js:

```sh
node --test .github/scripts/test_console_ui.cjs
```

These tests exercise rendering logic with synthetic DOM elements; they do not
replace browser checks when changing layout, focus, or keyboard interaction.

The suite skips real-container checks unless `AJX_TEST_CONTAINER_IMAGE` names a
preloaded immutable Linux image ID or digest with Python and standard shell
utilities. CI resolves a synthetic test image and exercises those checks on
Linux. They use no agent/model credentials. Keep assertions about enforced
boundaries covered by these integration tests.

Preserve the separation between worker, narrator, and reporter; evidence IDs;
measured versus inferred results; credential cleanup; and the rule that a
resumed trial must not silently execute its task again. See
[the architecture](docs/ARCHITECTURE.md).

## Preventing accidental disclosure

Use synthetic fixtures. Do not commit real agent transcripts, customer content,
cloud identities, private endpoints, credentials, reports, or workstation
configuration. Keep local trials under the ignored `trials/` directory.
Review `git diff --cached` before each commit.

Install Gitleaks 8.30.1, then enable the repository's staged-content hook:

```sh
git config --local core.hooksPath .githooks
python3 -I .github/scripts/test_security.py
.githooks/pre-push </dev/null
```

If you already use Git hooks, integrate `.githooks/pre-commit` and
`.githooks/pre-push` into them instead of replacing your hooks configuration.
Keep `security-common.sh` beside both hook scripts if you copy them elsewhere.
Gitleaks must be on `PATH`, or you can
set `git config --local ajx.gitleaksPath /absolute/path/to/gitleaks`.
The commit hook scans staged blobs, including content that differs from the working
tree. The push hook scans reachable and outgoing history, commit author/message
metadata, and annotated tags before they leave the machine, including mistakes
committed before hook installation. When chaining pre-push hooks, replay Git's
standard input to each hook so each one receives the outgoing object identifiers.
Both fail if the scanner is missing. GitHub Actions also scans the complete
reachable history with the repository's `.gitleaks.toml` rules.

The additional rules detect personal email addresses, home paths, internal
hostnames, cloud account identifiers, and captured agent environment metadata.
Reserved example email domains, GitHub's no-reply attribution domain, and the
public `noreply@github.com` and `support@github.com` bot addresses are allowed.
Claude's public `noreply@anthropic.com` co-author attribution and the Charm
libraries' public contact address in their vendored upgrade guides are also
allowed. These exceptions do not allow other addresses at those domains.
Automated checks are a safeguard; review new fixtures and attachments manually
too. Do not add broad exclusions to silence a finding.

Use GitHub's no-reply email for commits if you do not want your personal email
in repository history, and select it as the author email when merging pull
requests. Pull request privacy checks scan the contribution history; runtime
checks exercise GitHub's temporary merge. Report vulnerabilities as described in
[SECURITY.md](SECURITY.md). Contributions are provided under the
[MIT license](LICENSE).
