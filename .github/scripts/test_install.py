"""Offline installer regression tests; optionally exercise a real native package."""
import errno
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import platform
import re
import select
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
import urllib.request


ROOT = Path(__file__).resolve().parents[2]
REAL_PACKAGE = os.environ.get("AJX_INSTALL_TEST_PACKAGE")
TARGET = ("darwin" if sys.platform == "darwin" else "linux") + "-" + (
    "arm64" if platform.machine() in ("aarch64", "arm64") else "amd64"
)
COMMIT = "a" * 40
PATH_LINE = ('case ":$PATH:" in *:"$HOME/.local/bin":*) ;; '
             '*) export PATH="$HOME/.local/bin:$PATH" ;; esac # AJX installer')
# Each start file a person had records its own name, so a real shell can say
# which files it read. The Debian .bashrc stops early when not interactive.
MARK = 'AJX_TEST_READ="${AJX_TEST_READ:-} %s"\n'
SOURCE_BASHRC = 'if [ -n "${BASH_VERSION:-}" ] && [ -f "$HOME/.bashrc" ]; then . "$HOME/.bashrc"; fi\n'
ONLY_INTERACTIVE = 'case $- in *i*) ;; *) return ;; esac\n'
HOME_SHAPES = {
    "stock Debian or Ubuntu": {".profile": SOURCE_BASHRC, ".bashrc": ONLY_INTERACTIVE},
    "only .bash_login": {".bash_login": "", ".bashrc": ""},
    "own .bash_profile": {".bash_profile": "", ".profile": "", ".bashrc": ""},
    ".bash_profile and .bash_login": {".bash_profile": "", ".bash_login": "", ".bashrc": ""},
    "macOS-like": {".bash_profile": "", ".zprofile": "", ".zshrc": ""},
    "empty": {},
}
START_FILES = (".bashrc", ".bash_profile", ".bash_login", ".profile",
               ".zshenv", ".zprofile", ".zshrc", ".zlogin")
# Shell kind -> flags; the second tuple names the kinds that must find ajx.
SHELL_KINDS = {
    "bash": ({"login": ["--login", "-i"], "interactive": ["-i"], "bash -lc": ["-l"]},
             ("login", "interactive", "bash -lc")),
    "zsh": ({"login": ["-l", "-i"], "interactive": ["-i"], "zsh -lc": ["-l"]},
            ("login", "interactive")),
}
MUST_FIND_AJX = {shell: kinds[1] for shell, kinds in SHELL_KINDS.items()}
SHELL_PATHS = {"bash": "/bin/bash", "zsh": shutil.which("zsh", path="/bin:/usr/bin:/usr/local/bin")}
INSTALL_ONE_LINER = (
    "bash -o pipefail -c 'curl -fsSL "
    "https://github.com/royosherove/ajx/releases/latest/download/install.sh | bash'"
    ' && export PATH="$HOME/.local/bin:$PATH"'
)


class InstallTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ajx-install-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.home = self.root / "home with spaces"
        self.home.mkdir()
        self.package = self.root / "package"
        self.package.mkdir()
        self.fakebin = self.root / "fakebin"
        self.fakebin.mkdir()
        self.env = {
            "HOME": str(self.home), "PATH": str(self.fakebin) + ":/usr/bin:/bin",
            "SHELL": "/bin/zsh", "TMPDIR": str(self.root),
            "CI": "true", "NO_COLOR": "1", "AJX_DEMO_PACE": "0.01",
        }
        self.archive = self.package / f"ajx-{TARGET}.tar.gz"
        if REAL_PACKAGE:
            shutil.copytree(REAL_PACKAGE, self.package, dirs_exist_ok=True)
            manifest = json.loads((self.package / "build.json").read_text())
            self.commit, self.version = manifest["commit"], manifest["version"]
        else:
            self.commit = COMMIT
            self.version = "1.0.0"
            version = json.dumps({"implementation": "go", "build": COMMIT, "version": "1.0.0"})
            binary = "#!/bin/sh\nprintf '%s\\n' '" + version + "'\n"
            files = {
                "ajx": binary, "skill/bin/ajx": binary, "PACKAGE_FORMAT": "1\n",
                "BUILD_COMMIT": COMMIT + "\n", "skill/SKILL.md": "# AJX\n",
                "skill/references/briefing.md": "bundled reference\n",
            }
            with tarfile.open(self.archive, "w:gz") as archive:
                for name, content in files.items():
                    entry = tarfile.TarInfo(f"ajx-{TARGET}/{name}")
                    payload = content.encode()
                    entry.size = len(payload)
                    entry.mode = 0o755 if name.endswith("ajx") else 0o644
                    archive.addfile(entry, io.BytesIO(payload))
            self.checksum()

    def checksum(self):
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        (self.package / "SHA256SUMS").write_text(f"{digest}  {self.archive.name}\n")

    def replace_package_cli(self, script):
        with tarfile.open(self.archive, "r:gz") as archive:
            entries = [(entry, archive.extractfile(entry).read() if entry.isfile() else None)
                       for entry in archive.getmembers()]
        names = {f"ajx-{TARGET}/ajx", f"ajx-{TARGET}/skill/bin/ajx"}
        with tarfile.open(self.archive, "w:gz") as archive:
            for entry, payload in entries:
                if entry.name in names:
                    payload = script.encode()
                    entry.size = len(payload)
                archive.addfile(entry, io.BytesIO(payload) if payload is not None else None)
        self.checksum()

    def install(self, *args, online=False, ok=True, terminal=False):
        cmd = ["/bin/bash", str(ROOT / "install.sh")]
        if not online:
            cmd += ["--package-dir", str(self.package)]
        cmd += list(args)
        if terminal:
            result = self.run_with_terminal_stderr(cmd)
        else:
            result = subprocess.run(cmd, env=self.env, cwd=self.root,
                                    text=True, capture_output=True, timeout=40)
        if ok:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        return result

    def run_with_terminal_stderr(self, cmd):
        """Keep stdin/stdout nonterminal, as with a piped installer or --yes."""
        master, slave = os.openpty()
        chunks = []
        try:
            with tempfile.TemporaryFile() as output:
                process = subprocess.Popen(cmd, env=self.env, cwd=self.root,
                                           stdin=subprocess.DEVNULL, stdout=output,
                                           stderr=slave)
                os.close(slave)
                slave = None
                deadline = time.monotonic() + 40
                try:
                    while True:
                        remaining = deadline - time.monotonic()
                        if remaining <= 0 or not select.select([master], [], [], remaining)[0]:
                            raise subprocess.TimeoutExpired(cmd, 40)
                        try:
                            data = os.read(master, 65536)
                        except OSError as exc:
                            if exc.errno == errno.EIO:  # Linux signals PTY EOF this way.
                                break
                            raise
                        if not data:
                            break
                        chunks.append(data)
                    process.wait(timeout=max(0.1, deadline - time.monotonic()))
                finally:
                    if process.poll() is None:
                        process.kill()
                        process.wait()
                output.seek(0)
                return subprocess.CompletedProcess(
                    cmd, process.returncode, output.read().decode(), b"".join(chunks).decode())
        finally:
            if slave is not None:
                os.close(slave)
            os.close(master)

    def assert_not_installed(self):
        self.assertFalse((self.home / ".local/share/ajx").exists())
        self.assertFalse((self.home / ".local/bin/ajx").exists())

    def run_one_liner(self, command):
        return subprocess.run(
            ["/bin/bash", "-c", command], env=self.env, cwd=self.root,
            stdin=subprocess.DEVNULL, text=True, capture_output=True, timeout=40,
        )

    def replacement_from(self, result):
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("preserve existing files as backups", result.stderr)
        commands = [line for line in result.stderr.splitlines() if line.startswith("bash ")]
        self.assertEqual(len(commands), 1, result.stderr)
        return commands[0]

    def test_clean_install_and_update_preserve_user_config(self):
        rc = self.home / ".zshrc"
        rc.write_text("# keep my settings\n")
        installed = self.install()
        self.assertIn("Installing the AJX CLI + matching agent skills.", installed.stdout)
        self.assertIn("CLI + agent skills (3 locations)", installed.stdout)
        self.assertIn(f"░██    ░██  ░██████   ░██    ░██\nv{self.version}\n\n+", installed.stdout)
        self.assertEqual(installed.stdout.count("Installation complete"), 1)
        self.assertIn("░██    ░██  ░██████   ░██    ░██", installed.stdout)
        frame = [line for line in installed.stdout.splitlines()
                 if line.startswith("+") or line.startswith("|")]
        self.assertEqual(frame[0], frame[-1])
        self.assertTrue(all(len(line) == len(frame[0]) for line in frame))
        self.assertNotIn(self.commit, installed.stdout)
        self.assertNotIn("skill sha256", installed.stdout)
        binary = self.home / ".local/bin/ajx"
        self.assertIn(f"CLI: {binary.parent.resolve() / 'ajx'}", installed.stdout)
        self.assertFalse(any(str(binary) in line for line in frame))
        self.assertIn("New terminal sessions will have ajx on PATH.", installed.stdout)
        self.assertIn("Custom Kiro agents", installed.stdout)
        version = json.loads(subprocess.check_output(
            [str(binary), "version", "--json"], env=self.env, text=True))
        self.assertEqual(version["build"], self.commit)
        for host in (".agents", ".claude", ".kiro"):
            skill = self.home / host / "skills/ajx"
            self.assertTrue(skill.is_symlink())
            self.assertTrue((skill / "SKILL.md").is_file())
            self.assertTrue((skill / "references/briefing.md").is_file())
            self.assertEqual((skill / "bin/ajx").read_bytes(), binary.read_bytes())
        self.install()
        self.assertEqual(rc.read_text().count("# AJX installer"), 1)
        self.assertTrue(rc.read_text().startswith("# keep my settings\n"))
        shell = subprocess.check_output(
            ["/bin/bash", "-c", '. "$HOME/.zshrc"; command -v ajx'], env=self.env, text=True)
        self.assertEqual(shell.strip(), str(binary))
        self.assertFalse(list(self.home.rglob("*.ajx-backup-*")))

    def test_conflict_is_detected_before_installing(self):
        skill = self.home / ".agents/skills/ajx"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("my existing skill")
        result = self.install(ok=False)
        self.assertIn("--replace", result.stderr)
        self.assertEqual((skill / "SKILL.md").read_text(), "my existing skill")
        self.assert_not_installed()
        replacement = self.replacement_from(result)
        self.assertNotIn("curl", replacement)
        retried = self.run_one_liner(replacement)
        self.assertEqual(retried.returncode, 0, retried.stdout + retried.stderr)
        self.assertEqual(next(skill.parent.glob("ajx.ajx-backup-*/SKILL.md")).read_text(),
                         "my existing skill")

    def test_conflict_one_liner_can_be_copied_to_replace(self):
        skill = self.home / ".agents/skills/ajx"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("my existing skill")
        binary = self.home / ".local/bin/ajx"
        binary.parent.mkdir(parents=True)
        binary.write_text("old cli")
        self.fake_curl()
        failed = self.run_one_liner(INSTALL_ONE_LINER)
        replacement = self.replacement_from(failed)
        self.assertEqual(replacement, INSTALL_ONE_LINER.replace(
            "| bash'", "| bash -s -- --replace'"))
        self.assertEqual((skill / "SKILL.md").read_text(), "my existing skill")
        self.assertEqual(binary.read_text(), "old cli")
        self.assertFalse((self.home / ".local/share/ajx").exists())
        retried = self.run_one_liner(replacement)
        self.assertEqual(retried.returncode, 0, retried.stdout + retried.stderr)
        self.assertTrue(skill.is_symlink())
        self.assertTrue(binary.is_symlink())
        self.assertEqual(next(skill.parent.glob("ajx.ajx-backup-*/SKILL.md")).read_text(),
                         "my existing skill")
        self.assertEqual(next(binary.parent.glob("ajx.ajx-backup-*")).read_text(), "old cli")

    def test_conflict_retry_preserves_quoted_options(self):
        custom = self.home / "agent's $(touch SHOULD_NOT_EXIST)" / "ajx"
        custom.mkdir(parents=True)
        (custom / "SKILL.md").write_text("custom skill")
        self.fake_curl()
        failed = self.install("--version", f"v{self.version}", "--skill-dir", str(custom),
                              "--no-path", online=True, ok=False)
        replacement = self.replacement_from(failed)
        retried = self.run_one_liner(replacement)
        self.assertEqual(retried.returncode, 0, retried.stdout + retried.stderr)
        self.assertTrue(custom.is_symlink())
        self.assertEqual(next(custom.parent.glob("ajx.ajx-backup-*/SKILL.md")).read_text(),
                         "custom skill")
        self.assertFalse((self.home / ".agents").exists())
        self.assertFalse((self.home / ".zshrc").exists())
        self.assertFalse((self.root / "SHOULD_NOT_EXIST").exists())
        self.assertNotIn("export PATH", replacement)
        requests = (self.root / "requests").read_text().splitlines()
        self.assertFalse(any(url.endswith("/VERSION") for url in requests))
        self.assertTrue(all(f"/download/v{self.version}/" in url for url in requests
                            if not url.endswith("/install.sh")))

    def test_replace_backs_up_existing_directory_and_binary(self):
        skill = self.home / ".agents/skills/ajx"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("my existing skill")
        binary = self.home / ".local/bin/ajx"
        binary.parent.mkdir(parents=True)
        binary.write_text("old cli")
        self.install("--replace")
        self.assertEqual(next(skill.parent.glob("ajx.ajx-backup-*/SKILL.md")).read_text(),
                         "my existing skill")
        self.assertEqual(next(binary.parent.glob("ajx.ajx-backup-*")).read_text(), "old cli")
        self.assertTrue(skill.is_symlink())
        self.assertTrue(binary.is_symlink())

    def test_cli_only_does_not_require_a_skill_or_shell_setup(self):
        result = self.install("--no-skills", "--no-path")
        self.assertTrue((self.home / ".local/bin/ajx").exists())
        self.assertFalse((self.home / ".agents").exists())
        self.assertFalse((self.home / ".zshrc").exists())
        self.assertFalse((self.home / ".local/share/ajx/current").exists())
        self.assertIn("CLI only; agent skills not changed", result.stdout)
        self.assertNotIn("PATH", result.stdout)
        self.assertNotIn("agent session", result.stdout)
        self.assertNotIn("Agent prompt:", result.stdout)
        self.assertNotIn("Custom Kiro", result.stdout)

    def test_cli_only_upgrade_preserves_old_skills_including_legacy_custom_hosts(self):
        custom = self.home / "custom agent/ajx"
        self.install("--skill-dir", str(custom), "--no-path")
        root = self.home / ".local/share/ajx"
        binary = self.home / ".local/bin/ajx"
        old_skill_target = (root / "current").resolve()
        old_skill = (custom / "SKILL.md").read_bytes()
        # Recreate the pre-1.0.2 shared CLI/skill pointer.
        binary.unlink()
        binary.symlink_to(root.resolve() / "current/ajx")
        (root / "cli-current").unlink()
        result = self.install("--update", "--no-skills", "--no-path")
        self.assertIn("CLI only", result.stdout)
        self.assertEqual((root / "current").resolve(), old_skill_target)
        self.assertEqual((custom / "SKILL.md").read_bytes(), old_skill)
        self.assertNotEqual(binary.resolve().parent, old_skill_target)
        self.assertFalse((self.home / ".agents").exists())
        self.assertFalse(list(self.home.rglob("*.ajx-backup-*")))
        # A later full update advances the original custom skill location only.
        result = self.install("--update", "--no-path")
        self.assertIn("CLI + existing agent skills", result.stdout)
        self.assertEqual(result.stdout.count("Update complete"), 1)
        self.assertIn(f"Skill bundle: {root.resolve() / 'current/skill'}", result.stdout)
        self.assertNotIn("Try the demo:", result.stdout)
        self.assertNotIn("PATH", result.stdout)
        self.assertNotEqual((root / "current").resolve(), old_skill_target)
        self.assertEqual((custom / "bin/ajx").resolve(), (root / "current/skill/bin/ajx").resolve())
        self.assertFalse((self.home / ".agents").exists())

    def test_cli_only_upgrade_preserves_all_default_skill_pointers(self):
        self.install("--no-path")
        skills = [self.home / host / "skills/ajx" for host in (".agents", ".claude", ".kiro")]
        original = [p.resolve() for p in skills]
        for _ in range(2):
            self.install("--update", "--no-skills", "--no-path")
            self.assertEqual([p.resolve() for p in skills], original)
        self.install("--update", "--no-path")
        self.assertTrue(all(p.resolve() != before for p, before in zip(skills, original)))

    def test_custom_skill_directory(self):
        custom = self.home / "another host/skills/ajx"
        result = self.install("--skill-dir", str(custom), "--no-path")
        self.assertTrue((custom / "bin/ajx").is_file())
        self.assertFalse((self.home / ".agents").exists())
        self.assertIn(f"Skill: {custom.parent.resolve() / 'ajx'}", result.stdout)
        self.assertIn("fresh agent session", result.stdout)
        self.assertNotIn("PATH", result.stdout)
        self.assertNotIn("Custom Kiro", result.stdout)

    def assert_compact_summary(self, result, skill_status, *, cli_only=False):
        self.assertIn(f"░██    ░██  ░██████   ░██    ░██\nv{self.version}\n\n+", result.stdout)
        self.assertEqual(result.stdout.count("Update complete"), 1)
        self.assertIn("Agent skills  " + skill_status, result.stdout)
        self.assertIn("Details: ajx version --json", result.stdout)
        self.assertEqual("fresh agent session" in result.stdout, not cli_only)
        frame = [line for line in result.stdout.splitlines()
                 if line.startswith("+") or line.startswith("|")]
        self.assertTrue(frame)
        self.assertTrue(all(len(line) == 44 for line in frame))
        for detail in ("CLI:", "Skill:", "Skill bundle:", "PATH", "Custom Kiro",
                       "Try the demo:", self.commit, "\x1b["):
            self.assertNotIn(detail, result.stdout)

    def test_compact_summary_tracks_full_and_cli_only_updates(self):
        self.assert_compact_summary(
            self.install("--update", "--no-path", "--compact-summary"), "Installed")
        self.assert_compact_summary(
            self.install("--update", "--no-path", "--compact-summary"),
            "Updated; locations kept")
        self.assert_compact_summary(
            self.install("--update", "--no-path", "--compact-summary", "--no-skills"),
            "Left unchanged", cli_only=True)

    def test_compact_cli_only_summary_does_not_claim_unmanaged_skills_are_absent(self):
        skill = self.home / ".agents/skills/ajx"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("manual skill")
        self.assert_compact_summary(
            self.install("--update", "--no-path", "--compact-summary", "--no-skills"),
            "Not managed by AJX", cli_only=True)
        self.assertEqual((skill / "SKILL.md").read_text(), "manual skill")

    def test_no_summary_overrides_compact_regardless_of_argument_order(self):
        for flags in (("--compact-summary", "--no-summary"),
                      ("--no-summary", "--compact-summary")):
            with self.subTest(flags=flags):
                result = self.install("--update", "--no-path", *flags)
                self.assertIn("Installing the AJX CLI", result.stdout)
                for detail in ("░██", "Update complete", "Next:", "Details:"):
                    self.assertNotIn(detail, result.stdout)

    def test_no_summary_preserves_progress_backup_notices_and_errors(self):
        skill = self.home / ".agents/skills/ajx"
        skill.mkdir(parents=True)
        (skill / "SKILL.md").write_text("my existing skill")
        failed = self.install("--no-summary", "--no-path", ok=False)
        self.assertIn("Already exists:", failed.stderr)
        self.assertIn("--replace", failed.stderr)
        self.assert_not_installed()
        self.fake_curl()
        result = self.install("--no-summary", "--no-path", "--replace", online=True)
        self.assertIn("Installing the AJX CLI", result.stdout)
        self.assertIn(f"Downloading AJX v{self.version}", result.stdout)
        self.assertIn("Preserved previous installation:", result.stdout)
        self.assertEqual(next(skill.parent.glob("ajx.ajx-backup-*/SKILL.md")).read_text(),
                         "my existing skill")
        for suppressed in ("Installation complete", "Update complete", "CLI:", "Skill:",
                           "Next:", "Try the demo:", "Custom Kiro", "Details:",
                           "░██", self.commit):
            self.assertNotIn(suppressed, result.stdout)

    def test_no_summary_still_checks_the_installed_executable(self):
        version = json.dumps({"implementation": "go", "build": self.commit,
                              "version": self.version})
        self.replace_package_cli(
            "#!/bin/sh\n"
            'if [ "${2:-}" = "--json" ]; then\n'
            f"  printf '%s\\n' '{version}'\n"
            "else\n"
            "  echo 'synthetic installed CLI failure' >&2\n"
            "  exit 17\n"
            "fi\n")
        result = self.install("--no-summary", "--no-path", ok=False)
        self.assertEqual(result.returncode, 17)
        self.assertIn("synthetic installed CLI failure", result.stderr)
        self.assertTrue((self.home / ".local/bin/ajx").is_symlink())
        self.assertNotIn("Installation complete", result.stdout)

    def test_invalid_reported_version_fails_before_installation(self):
        version = json.dumps({"implementation": "go", "build": self.commit,
                              "version": "not-a-version"})
        self.replace_package_cli(f"#!/bin/sh\nprintf '%s\\n' '{version}'\n")
        result = self.install("--no-path", ok=False)
        self.assertIn("invalid version", result.stderr)
        self.assert_not_installed()

    def test_replace_cannot_move_the_home_or_install_root(self):
        (self.home / "home-link").symlink_to(self.home, target_is_directory=True)
        for dest in (self.home, self.home / ".local/share/ajx",
                     self.home / ".local/bin/ajx", self.home / "x/../ajx",
                     self.home / "home-link/.local/share/ajx"):
            with self.subTest(dest=dest):
                self.install("--replace", "--skill-dir", str(dest), ok=False)
                self.assertTrue(self.home.is_dir())
                self.assert_not_installed()

    def test_checksum_failure_changes_nothing(self):
        with self.archive.open("ab") as archive:
            archive.write(b"corrupt")
        self.assertIn("checksum mismatch", self.install(ok=False).stderr)
        self.assert_not_installed()

    def test_wrong_platform_changes_nothing(self):
        sums = self.package / "SHA256SUMS"
        sums.write_text(sums.read_text().replace(TARGET, "unsupported-platform"))
        self.assertIn("different platform", self.install(ok=False).stderr)
        self.assert_not_installed()

    def test_archive_traversal_and_links_are_rejected(self):
        for name, symlink in ((f"ajx-{TARGET}/../escaped", False),
                              (f"ajx-{TARGET}/link", True)):
            with self.subTest(name=name), tarfile.open(self.archive, "w:gz") as archive:
                entry = tarfile.TarInfo(name)
                if symlink:
                    entry.type = tarfile.SYMTYPE
                    entry.linkname = "../escaped"
                archive.addfile(entry)
            self.checksum()
            self.install(ok=False)
            self.assertFalse((self.root / "escaped").exists())
            self.assert_not_installed()

    def fake_curl(self, version=None, missing=False, commit=None, fail_file=None):
        # Serve public release assets through a fake curl, without credentials/network.
        commit = commit or self.commit
        version = version or f"v{self.version}"
        script = f"""#!{sys.executable}
import json, os, pathlib, shutil, sys, urllib.parse
a = sys.argv[1:]
url = next(x for x in a if x.startswith("https://"))
with open({str(self.root / 'requests')!r}, "a") as log:
    log.write(url + "\\n")
with open({str(self.root / 'curl-calls.jsonl')!r}, "a") as log:
    log.write(json.dumps({{"args": a, "stderr_tty": os.isatty(2)}}) + "\\n")
name = urllib.parse.urlparse(url).path.rsplit("/", 1)[-1]
if {missing!r} or name == {fail_file!r}:
    sys.stderr.write("curl: (22) synthetic download failure\\n")
    sys.exit(22)
if "--progress-bar" in a and "--silent" not in a:
    sys.stderr.write("\\r############ 50.0%\\r######################## 100.0%\\n")
if name == "install.sh":
    sys.stdout.write(pathlib.Path({str(ROOT / "install.sh")!r}).read_text())
    sys.exit(0)
dest = pathlib.Path(a[a.index("--output") + 1])
if name == "VERSION":
    dest.write_text({version!r} + "\\n")
elif name == "BUILD_COMMIT":
    dest.write_text({commit!r} + "\\n")
elif name in ("SHA256SUMS", "ajx-{TARGET}.tar.gz"):
    shutil.copyfile(pathlib.Path({str(self.package)!r}) / name, dest)
else:
    sys.exit(22)
"""
        curl = self.fakebin / "curl"
        curl.write_text(script)
        curl.chmod(0o755)

    def test_terminal_download_progress_only_for_archive(self):
        self.fake_curl()
        result = self.install("--no-path", "--no-summary", online=True, terminal=True)
        self.assertIn("50.0%", result.stderr)
        self.assertIn("100.0%", result.stderr)
        self.assertNotIn("50.0%", result.stdout)
        self.assertNotIn("Installation complete", result.stdout)
        self.assertIn("Download complete. Verifying package...", result.stdout)
        calls = [json.loads(line) for line in
                 (self.root / "curl-calls.jsonl").read_text().splitlines()]
        self.assertEqual(len(calls), 4)
        for call in calls:
            args = call["args"]
            archive = any(arg.endswith(".tar.gz") for arg in args)
            self.assertTrue(call["stderr_tty"])
            self.assertEqual("--progress-bar" in args, archive)
            self.assertEqual("--silent" in args, not archive)
            for flag in ("--fail", "--show-error", "--location", "--tlsv1.2"):
                self.assertIn(flag, args)
            self.assertEqual(args[args.index("--proto") + 1], "=https")
            self.assertEqual(args[args.index("--retry") + 1], "3")

    def test_redirected_download_has_plain_status_without_animation(self):
        self.fake_curl()
        result = self.install("--no-path", online=True)
        self.assertIn("Downloading AJX", result.stdout)
        self.assertIn("Download complete. Verifying package...", result.stdout)
        self.assertEqual(result.stderr, "")
        for line in (self.root / "curl-calls.jsonl").read_text().splitlines():
            call = json.loads(line)
            self.assertFalse(call["stderr_tty"])
            self.assertIn("--silent", call["args"])
            self.assertNotIn("--progress-bar", call["args"])

    def test_no_progress_suppresses_terminal_animation(self):
        self.fake_curl()
        result = self.install("--no-path", "--no-progress", online=True, terminal=True)
        self.assertIn("Downloading AJX", result.stdout)
        self.assertIn("Installation complete", result.stdout)
        self.assertEqual(result.stderr, "")
        for line in (self.root / "curl-calls.jsonl").read_text().splitlines():
            call = json.loads(line)
            self.assertTrue(call["stderr_tty"])
            self.assertNotIn("--progress-bar", call["args"])

    def test_archive_download_failure_keeps_error_and_changes_nothing(self):
        self.fake_curl(fail_file=self.archive.name)
        result = self.install("--no-progress", online=True, terminal=True, ok=False)
        self.assertIn("synthetic download failure", result.stderr)
        self.assertIn(f"Could not download {self.archive.name}", result.stderr)
        self.assertNotIn("Download complete", result.stdout)
        self.assertNotIn("Installation complete", result.stdout)
        self.assert_not_installed()

    def test_latest_release_download_without_github_login(self):
        with (self.package / "SHA256SUMS").open("a") as sums:
            sums.write("c" * 64 + "  another-platform.tar.gz\n")
        self.fake_curl()
        result = self.install(online=True)
        self.assertIn(f"\nv{self.version}\n\n+", result.stdout)
        self.assertTrue((self.home / ".local/bin/ajx").is_file())
        requests = (self.root / "requests").read_text().splitlines()
        self.assertTrue(requests[0].endswith("/latest/download/VERSION"))
        self.assertTrue(all(f"/download/v{self.version}/" in url for url in requests[1:]))

    def test_duplicate_checksum_is_rejected(self):
        sums = self.package / "SHA256SUMS"
        sums.write_text(sums.read_text() * 2)
        self.assertIn("duplicate checksum", self.install(ok=False).stderr)
        self.assert_not_installed()

    def test_pinned_release_does_not_follow_latest(self):
        self.fake_curl()
        self.install("--version", f"v{self.version}", online=True)
        self.assertNotIn("/latest/", (self.root / "requests").read_text())

    def test_invalid_version_and_wrong_commit_are_refused(self):
        self.fake_curl(version="../../bad")
        self.assertIn("Invalid release tag", self.install(online=True, ok=False).stderr)
        self.assert_not_installed()
        self.fake_curl(commit="b" * 40)
        self.assertIn("commit does not match", self.install(online=True, ok=False).stderr)
        self.assert_not_installed()

    def test_missing_release_has_actionable_error(self):
        self.fake_curl(missing=True)
        result = self.install(online=True, ok=False)
        self.assertIn("Could not find a stable AJX release", result.stderr)
        self.assert_not_installed()

    @unittest.skipUnless(REAL_PACKAGE, "real-package smoke test runs in native packaging CI")
    def test_installed_skill_runs_console_and_headless_demo(self):
        self.install("--no-path")
        binary = self.home / ".agents/skills/ajx/bin/ajx"
        trial = self.root / "demo"
        def cli(*args):
            result = subprocess.run([str(binary), *args], cwd=self.root, env=self.env,
                                    text=True, capture_output=True, timeout=60)
            self.assertEqual(result.returncode, 0, result.stderr)
            return result.stdout
        skill = binary.parent.parent
        for topic in ("briefing", "environments", "console"):
            document = json.loads(cli("docs", topic, "--json"))
            self.assertEqual(document["topic"], topic)
            self.assertEqual(document["content"],
                             (skill / "references" / f"{topic}.md").read_text())
            self.assertTrue(document["source"].startswith("embedded:"))
        try:
            output = cli("console", "demo", str(trial), "--no-open")
            url = re.search(r"http://127\.0\.0\.1:\d+\S*", output).group(0)
            with urllib.request.urlopen(url, timeout=10) as response:
                self.assertEqual(response.status, 200)
                self.assertIn(b"AJX", response.read())
            results = self.root / "results"
            cli("ci", str(trial), "--output", str(results), "--no-synthesis")
            self.assertEqual(json.loads((results / "ci-result.json").read_text())["decision"], "passed")
            self.assertTrue(list(results.rglob("report.html")))
            self.assertTrue(list(results.rglob("pretty-journey.html")))
        finally:
            if trial.exists():
                cli("console", "stop", str(trial))

    def packaged_skill(self, dest):
        """The skill as a package holds it: from the real package, or laid out by package_go.py with a
        stand-in for the native program."""
        if REAL_PACKAGE:
            with tarfile.open(self.archive, "r:gz") as archive:
                archive.extractall(self.root / "unpacked", filter="data")
            shutil.copytree(self.root / "unpacked" / f"ajx-{TARGET}" / "skill", dest)
            return
        spec = importlib.util.spec_from_file_location("package_go", ROOT / ".github/scripts/package_go.py")
        package_go = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(package_go)
        native = self.root / "native"
        native.write_bytes(b"\x7fELF\x00not python")
        native.chmod(0o755)
        package_go.skill_folder(dest, native)

    def test_the_packaged_python_launcher_starts_itself(self):
        """bin/ajx is the native program in a package. The Python launcher beside it must start its
        console, and the runs of that console, with itself; and its hints must name it."""
        for name in ("skill", "my skill"):
            with self.subTest(name=name):
                skill, trial = self.root / name, self.root / f"trial of {name}"
                self.packaged_skill(skill)
                launcher = skill / "bin/ajx-python"
                link = self.root / f"py link {name}"   # its name says nothing of ajx
                link.symlink_to(launcher)
                pids = []

                def cli(program, *args, ok=True):
                    result = subprocess.run([*program, *args], cwd=self.home, env=self.env,
                                            text=True, capture_output=True, timeout=120)
                    pids.extend(int(n) for n in re.findall(r"\(pid (\d+)\)", result.stdout))
                    if ok:
                        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    return result.stdout
                python, linked = [sys.executable, str(launcher)], [sys.executable, str(link)]
                try:
                    opened = cli(linked, "console", "demo", str(trial), "--no-open")
                    self.assertIn("ajx-python", opened)
                    self.assertNotIn("with: ajx ", opened)
                    listed = [python] + ([[str(skill / "bin/ajx")]] if REAL_PACKAGE else [])
                    for program in listed:
                        found = [c for c in json.loads(cli(program, "console", "list", "--json"))
                                 if Path(c["trial"]).parent == trial.resolve()]
                        self.assertEqual([c["pid"] for c in found], pids[:1])
                    plan = json.loads(cli(python, "console", "state", str(trial)))["plan"]["short"]
                    started = cli(python, "console", "start", str(trial), "--plan", plan, "--quote", "yes",
                                  "--accept-warnings")
                    self.assertIn("ajx-python run ", started.replace("'", ""))
                    deadline = time.monotonic() + 90
                    while "report ready" not in (state := cli(python, "console", "since", str(trial))):
                        self.assertLess(time.monotonic(), deadline, state)
                        time.sleep(1)
                finally:
                    stopper = [str(skill / "bin/ajx")] if REAL_PACKAGE else python
                    stopped = cli(stopper, "console", "stop", str(trial), ok=False)
                self.assertIn("console stopped", stopped)

    def make_home(self, files):
        for name, body in files.items():
            (self.home / name).write_text(MARK % name + body)

    def start_files(self):
        return {name: (self.home / name).read_bytes() for name in START_FILES
                if (self.home / name).is_file()}

    def shells_read(self):
        """Ask real shells which start files they read and where ajx is."""
        env = {"HOME": str(self.home), "PATH": "/usr/bin:/bin", "TERM": "dumb"}
        probe = 'printf "%s|%s\\n" "${AJX_TEST_READ:-}" "$(command -v ajx)"'
        seen = {}
        for shell, (kinds, _) in SHELL_KINDS.items():
            if not SHELL_PATHS[shell]:
                continue
            for kind, flags in kinds.items():
                result = subprocess.run(
                    [SHELL_PATHS[shell], *flags, "-c", probe], env=env, cwd=self.root,
                    stdin=subprocess.DEVNULL, text=True, capture_output=True, timeout=30)
                self.assertEqual(result.returncode, 0, result.stderr)
                read, _, ajx = result.stdout.splitlines()[-1].partition("|")
                seen[shell, kind] = (read.split(), ajx)
        return seen

    def changed_line(self, result):
        lines = [line for line in result.stdout.splitlines()
                 if line.startswith("Shell startup files changed: ")]
        self.assertLessEqual(len(lines), 1, result.stdout)
        return sorted(lines[0].split(": ", 1)[1].split(", ")) if lines else []

    def test_install_keeps_every_start_file_read_and_puts_ajx_on_path(self):
        binary = str(self.home / ".local/bin/ajx")
        for shape, files in HOME_SHAPES.items():
            for user_shell in ("bash", "zsh", "sh", "dash"):
                with self.subTest(home=shape, shell=user_shell):
                    shutil.rmtree(self.home)
                    self.home.mkdir()
                    self.make_home(files)
                    self.env["SHELL"] = "/bin/" + user_shell
                    before_files, before = self.start_files(), self.shells_read()
                    installed = self.install()
                    after_files, after = self.start_files(), self.shells_read()
                    for key, (read, ajx) in after.items():
                        self.assertEqual(read, before[key][0], f"{key} reads other files")
                        if key[0] == user_shell and key[1] in MUST_FIND_AJX.get(user_shell, ()):
                            self.assertEqual(ajx, binary, f"{key} does not find ajx")
                    # Bash reads only the first of these; a new one hides the rest.
                    for name in (".bash_profile", ".bash_login"):
                        self.assertEqual((self.home / name).exists(), name in files)
                    for name, body in before_files.items():
                        self.assertTrue(after_files[name].startswith(body), name)
                    for name, body in after_files.items():
                        self.assertNotEqual(body, ("\n" + PATH_LINE + "\n").encode(), name)
                    changed = sorted("~/" + name for name in after_files
                                     if after_files[name] != before_files.get(name))
                    self.assertTrue(changed)
                    self.assertEqual(self.changed_line(installed), changed)
                    self.assertIn("New terminal sessions will have ajx on PATH.",
                                  installed.stdout)
                    again = self.install()
                    self.assertEqual(self.start_files(), after_files)
                    self.assertEqual(self.changed_line(again), [])

    def test_no_path_touches_no_start_file(self):
        for user_shell in ("bash", "zsh", "sh"):
            with self.subTest(shell=user_shell):
                shutil.rmtree(self.home)
                self.home.mkdir()
                self.make_home(HOME_SHAPES["stock Debian or Ubuntu"])
                self.env["SHELL"] = "/bin/" + user_shell
                before = self.start_files()
                result = self.install("--no-path")
                self.assertEqual(self.start_files(), before)
                self.assertNotIn("PATH", result.stdout + result.stderr)

    def test_bash_profile_left_by_the_old_installer_is_removed(self):
        self.make_home(HOME_SHAPES["stock Debian or Ubuntu"])
        self.env["SHELL"] = "/bin/bash"
        before = self.shells_read()
        left = self.home / ".bash_profile"
        left.write_text("\n" + PATH_LINE + "\n")  # exactly what the old installer wrote
        self.assertEqual(self.shells_read()["bash", "login"][0], [])
        kept = self.start_files()
        for flags in (("--no-path",), ("--no-path", "--update", "--compact-summary"),
                      ("--no-path", "--update", "--no-summary")):  # as `ajx update` sends
            result = self.install(*flags)
            self.assertEqual(self.start_files(), kept)
            self.assertIn("~/.bash_profile holds only the PATH line", result.stderr)
        # The repair must not depend on the shell the person uses today.
        for user_shell in ("bash", "zsh", "fish"):
            with self.subTest(shell=user_shell):
                shutil.rmtree(self.home)
                self.home.mkdir()
                self.make_home(HOME_SHAPES["stock Debian or Ubuntu"])
                left.write_text("\n" + PATH_LINE + "\n")
                self.env["SHELL"] = "/bin/" + user_shell
                result = self.install()
                self.assertFalse(left.exists())
                self.assertIn("Removed ~/.bash_profile", result.stdout)
                after = self.shells_read()
                for kind in SHELL_KINDS["bash"][0]:
                    self.assertEqual(after["bash", kind][0], before["bash", kind][0])
                for kind in ("login", "bash -lc"):
                    self.assertEqual(after["bash", kind][1], str(self.home / ".local/bin/ajx"))
                files = self.start_files()
                self.install()
                self.assertEqual(self.start_files(), files)

    def test_old_bash_profile_over_two_hidden_files_gives_the_line_to_the_one_bash_reads(self):
        for user_shell in ("bash", "zsh"):
            with self.subTest(shell=user_shell):
                shutil.rmtree(self.home)
                self.home.mkdir()
                self.make_home({".bash_login": "", ".profile": "", ".bashrc": ""})
                self.env["SHELL"] = "/bin/" + user_shell
                profile = (self.home / ".profile").read_text()
                (self.home / ".bash_profile").write_text("\n" + PATH_LINE + "\n")
                self.install()
                self.assertFalse((self.home / ".bash_profile").exists())
                self.assertEqual((self.home / ".profile").read_text(), profile)
                for kind in ("login", "bash -lc"):
                    self.assertEqual(self.shells_read()["bash", kind],
                                     ([".bash_login"], str(self.home / ".local/bin/ajx")))

    def test_old_bash_profile_stays_when_the_other_login_file_is_a_link_to_it(self):
        for name in (".profile", ".bash_login"):
            for user_shell in ("bash", "zsh"):
                with self.subTest(link=name, shell=user_shell):
                    shutil.rmtree(self.home)
                    self.home.mkdir()
                    self.env["SHELL"] = "/bin/" + user_shell
                    left = self.home / ".bash_profile"
                    left.write_text("\n" + PATH_LINE + "\n")
                    (self.home / name).symlink_to(".bash_profile")
                    other = self.home / (".bash_login" if name == ".profile" else ".profile")
                    other.write_text(MARK % other.name)
                    for _ in range(2):
                        result = self.install()
                        self.assertNotIn("Removed", result.stdout)
                        self.assertEqual(left.read_text(), "\n" + PATH_LINE + "\n")
                        self.assertEqual(self.shells_read()["bash", "login"][1],
                                         str(self.home / ".local/bin/ajx"))

    def test_line_starts_on_its_own_line_and_other_shells_get_no_path_promise(self):
        self.env["SHELL"] = "/bin/bash"
        (self.home / ".bashrc").write_text("export MINE=1")  # no newline at the end
        self.install()
        self.assertEqual((self.home / ".bashrc").read_text(),
                         "export MINE=1\n" + PATH_LINE + "\n")
        self.env["SHELL"] = "/usr/bin/fish"
        result = self.install()
        self.assertIn("Shell PATH left unchanged", result.stdout)
        self.assertNotIn("New terminal sessions will have ajx on PATH.", result.stdout)

    def test_old_bash_profile_in_an_empty_home_settles_in_one_install(self):
        for user_shell in ("bash", "zsh", "sh"):
            with self.subTest(shell=user_shell):
                shutil.rmtree(self.home)
                self.home.mkdir()
                (self.home / ".bash_profile").write_text("\n" + PATH_LINE + "\n")
                self.env["SHELL"] = "/bin/" + user_shell
                self.install()
                files = self.start_files()
                self.install()
                self.assertEqual(self.start_files(), files)
                self.assertEqual(self.shells_read()["bash", "login"][1],
                                 str(self.home / ".local/bin/ajx"))

    def test_empty_bash_profile_of_the_person_is_used_and_never_removed(self):
        self.env["SHELL"] = "/bin/bash"
        (self.home / ".profile").write_text(MARK % ".profile")
        (self.home / ".bash_profile").write_text("")
        self.install()
        files = self.start_files()
        self.assertEqual(files[".bash_profile"], (PATH_LINE + "\n").encode())
        self.assertEqual(files[".profile"], (MARK % ".profile").encode())
        again = self.install()
        self.assertEqual(self.start_files(), files)
        self.assertNotIn("Removed", again.stdout)
        self.assertEqual(self.shells_read()["bash", "login"],
                         ([], str(self.home / ".local/bin/ajx")))

    def test_old_bash_profile_stays_when_the_file_it_hides_cannot_be_changed(self):
        if os.geteuid() == 0:
            self.skipTest("root can write a read-only file")
        self.env["SHELL"] = "/bin/bash"
        hidden = self.home / ".bash_login"
        hidden.write_text(MARK % ".bash_login")
        hidden.chmod(0o444)
        left = self.home / ".bash_profile"
        left.write_text("\n" + PATH_LINE + "\n")
        result = self.install()
        self.assertEqual(left.read_text(), "\n" + PATH_LINE + "\n")
        self.assertEqual(hidden.read_text(), MARK % ".bash_login")
        self.assertIn("could not change ~/.bash_login", result.stderr)
        self.assertIn("left in place", result.stderr)
        self.assertEqual(self.shells_read()["bash", "login"][1], str(self.home / ".local/bin/ajx"))

    def test_bash_profile_with_a_line_of_the_person_is_kept(self):
        self.env["SHELL"] = "/bin/bash"
        for name, body, hidden in (
                ("their own line", "\n" + PATH_LINE + "\nexport MINE=1\n", ".profile"),
                ("nothing hidden", "\n" + PATH_LINE + "\n", None),
                ("other bytes of the same size", "x" * (len(PATH_LINE) + 1) + "\n", ".profile"),
                ("NUL bytes", "\n" + PATH_LINE + "\n\0\0", ".profile"),
                ("a link", None, ".profile")):
            with self.subTest(name):
                shutil.rmtree(self.home)
                self.home.mkdir()
                if hidden:
                    (self.home / hidden).write_text(MARK % hidden)
                profile = self.home / ".bash_profile"
                if body is None:
                    body = "\n" + PATH_LINE + "\n"
                    (self.home / "dotfiles").mkdir()
                    (self.home / "dotfiles/bash_profile").write_text(body)
                    profile.symlink_to("dotfiles/bash_profile")
                else:
                    profile.write_text(body)
                # A Zsh install adds nothing to this file, so only the removal can change it.
                self.env["SHELL"] = "/bin/bash" if PATH_LINE in body else "/bin/zsh"
                result = self.install()
                self.assertEqual(profile.read_text(), body)
                self.assertEqual(profile.is_symlink(), name == "a link")
                self.assertNotIn("Removed", result.stdout)
                if hidden:
                    self.assertEqual((self.home / hidden).read_text(), MARK % hidden)

    def test_start_file_that_cannot_be_written_is_named_and_install_completes(self):
        if os.geteuid() == 0:
            self.skipTest("root can write a read-only file")
        self.env["SHELL"] = "/bin/bash"
        rc = self.home / ".bashrc"
        rc.write_text("# mine\n")
        rc.chmod(0o444)
        result = self.install()
        self.assertEqual(rc.read_text(), "# mine\n")
        self.assertIn("could not change ~/.bashrc", result.stderr)
        self.assertIn(PATH_LINE, result.stderr)
        self.assertEqual(self.changed_line(result), ["~/.profile"])
        self.assertNotIn("New terminal sessions will have ajx on PATH.", result.stdout)
        self.assertTrue((self.home / ".local/bin/ajx").exists())


if __name__ == "__main__":
    unittest.main()
