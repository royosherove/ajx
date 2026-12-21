# Install AJX

AJX installs as a native CLI and a matching Agent Skills folder. You need macOS
or Linux on ARM64 or x86-64, Bash, `curl`, and standard shell tools.
No GitHub account, sign-in, Go compiler, Python, Git checkout, administrator
access, or model key is needed to install or try the simulated demo.

Prefer your agent to handle setup? Copy the
[README's starter prompt](../README.md#paste-this-into-your-agent).
It takes the agent through installation, loading the skill, and preparing a
first trial. You do not need to run the commands below first.

## One command

This installs **both the CLI and the complete agent skill**. There is no
separate `ajx install` command to run afterward. The installer prints
`CLI + agent skills` and lists the skill locations when it succeeds.

Run in Bash or Zsh:

```sh
bash -o pipefail -c 'curl -fsSL https://github.com/royosherove/ajx/releases/latest/download/install.sh | bash' && export PATH="$HOME/.local/bin:$PATH"
```

Then try:

```sh
ajx version
ajx console demo trials/console-demo
```

Start a fresh agent session for automatic skill discovery, or have your current
agent [read the installed skill directly](AGENT-QUICKSTART.md#3-read-the-installed-skill-and-continue-here).
Ask: “Use the AJX skill to review my project,” or follow the
[first brief](../README.md#2-give-your-agent-this-first-brief).
Actual trials also need an installed and authenticated worker and reporter CLI.
The installer does not install those CLIs or change their credentials.

## What gets installed

| Location | Purpose |
|---|---|
| `~/.local/bin/ajx` | Native CLI |
| `~/.local/share/ajx/versions/` | Versioned CLI, complete skill, licenses, and build metadata |
| `~/.local/share/ajx/cli-current` | Selected CLI version |
| `~/.local/share/ajx/current` | Selected skill bundle version |
| `~/.agents/skills/ajx` | Codex skill |
| `~/.claude/skills/ajx` | Claude Code skill |
| `~/.kiro/skills/ajx` | Kiro skill |

A full installation points the CLI and skill to the same release. A CLI-only
update advances the CLI while keeping the skill at its previous release. Each skill also
contains its own native `bin/ajx`, so an agent can invoke it without relying on
the terminal's `PATH`. Kiro custom agents need the
[resource entry](HARNESS-SUPPORT.md#install-and-invoke) in their configuration.

The installer adds one idempotent `PATH` line to your shell's startup files, and
its full summary names the files it changed (`Shell startup files changed: ...`):

| Your shell (`$SHELL`) | Files that get the line |
|---|---|
| Zsh | `~/.zshrc` |
| Bash | `~/.bashrc`, and the file Bash login shells already read: the first of `~/.bash_profile`, `~/.bash_login`, `~/.profile` that exists, or a new `~/.profile` when there is none |
| `sh` or `dash` | `~/.profile` |
| any other (fish, ...) | none for that shell; add `~/.local/bin` to `PATH` yourself |

It never creates `~/.bash_profile` or `~/.bash_login`, because Bash reads only
the first of those three files and a new one would hide your `~/.profile`. A
file that cannot be written is named with the line to add by hand, and the
installation still completes. The one-liner also updates the current Bash/Zsh
session. If another tool later creates `~/.bash_profile` in a home where the
line went to `~/.profile`, run the installer again to add the line there.

Installers up to v1.2.3 created `~/.bash_profile` for Bash users who had none,
so Bash login shells (ssh, tmux, a console) stopped reading `~/.profile` or
`~/.bash_login`. Run the one-liner again to repair it, from any shell: when
`~/.bash_profile` holds only the installer's own line and hides one of those
files, the installer adds the line to the hidden file, removes
`~/.bash_profile`, and says so. A `~/.bash_profile` with any other content, or
one that is a link, is never removed. `ajx update` changes no startup file; it
only prints a note when it sees that leftover file.

An already open desktop agent may need a new session, but its installed skill
can invoke the bundled binary directly.

## Update an existing installation

Run `ajx update`. AJX checks the latest stable public release without a GitHub
login and compares the CLI build, the installed skill's instructions, assets,
schemas, and examples, and the build of the `bin/ajx` inside the skill (the one
agents run). When an update is available, choose:

- **CLI + skill:** update both, retaining your existing managed skill locations.
- **CLI only:** update the executable and keep the skill, including its bundled
  executable, at the version you already have.
- **Cancel:** change nothing.

If you update only the CLI, agents keep running the older `bin/ajx` inside the
skill. `ajx update` says so, never reports "up to date" while that program is
older than the release (or another build of the same version), and continues
to offer the newer skill, also when the release changed only the program. Run it again whenever you are ready.
Previous managed versions remain on disk; start a fresh agent session after
updating the skill.

```sh
ajx update --check                 # show available updates; change nothing
ajx update --check --json          # the same check, for an agent or script
ajx update --with-skills           # update CLI + skill without prompting
ajx update --cli-only              # update just the executable
ajx update --with-skills --json    # update with a structured result for scripts
```

In a terminal, the package download shows a progress bar on stderr, including
a percentage when the server provides the file size. Redirected output uses
plain status lines without animation. The completion summary shows the installed
version and whether skills were updated or left unchanged.

With `--json`, stdout contains one JSON document; plain status and diagnostics
go to stderr, with no progress animation. Build and skill hashes remain available
in the JSON result and through `ajx version --json`. In `status`,
`skill_cli_update_available` is true when the program inside the skill is older
than the release or another build of the same version; `skill_cli_version` and
`skill_cli_build` name it, and `skill_update_available` is then true as well.
`status` describes the installation before the update.

`--yes` is shorthand for accepting CLI + skill. Non-interactive use requires
an explicit choice or `--check`; it never waits for input. AJX does not
downgrade a CLI that is newer than the stable release. `--replace` preserves
conflicting unmanaged files as backups before replacing them.

The command updates installations made by the one-liner. If `ajx update` is
unknown (releases before 1.0.2), or you copied a binary manually, use the
one-liner above once to get the managed installation.

## Updates, options, and existing installations

Rerun the one-liner to install the latest stable release. The installer resolves
that version once, selects its package for your platform, checks its SHA-256
checksum and source commit, and verifies the executable before changing the
installation. It never selects an unfinished build or a prerelease by default.
Release publication waits until all four native packages have passed CI.

To inspect the script or pass options, download it first:

```sh
curl -fsSL https://github.com/royosherove/ajx/releases/latest/download/install.sh \
  -o ajx-install.sh
less ajx-install.sh
bash ajx-install.sh --help
```

| Option | Use |
|---|---|
| `--skill-dir "$HOME/.agents/skills/ajx"` | Install only the Codex skill; repeat for more hosts or use another host's documented directory |
| `--no-skills` | Install only the CLI |
| `--update` | Refresh existing managed skill locations without adding new ones |
| `--no-path` | Leave shell startup files untouched; invoke `~/.local/bin/ajx` directly |
| `--compact-summary` | Show the concise summary used by `ajx update` |
| `--no-summary` | Omit either completion summary; keep progress and diagnostics |
| `--no-progress` | Hide the terminal download bar; keep plain status and errors |
| `--version v1.0.0` | Pin to a specific released version instead of selecting the newest |
| `--replace` | Move conflicting existing files/folders to adjacent `.ajx-backup-*` paths before installing |
| `--package-dir DIR` | Install from a trusted, already downloaded package; no network needed |

Custom skill destinations must be absolute paths ending in `/ajx`, outside
the CLI's installation directory.

Existing manual skills and binaries are not overwritten by default. Inspect
them and use `--replace` when you want to switch; backups preserve those files.
If the one-liner stops with `Already exists`, it prints a complete replacement
command you can copy. For the default installation, that command is:

```sh
bash -o pipefail -c 'curl -fsSL https://github.com/royosherove/ajx/releases/latest/download/install.sh | bash -s -- --replace' && export PATH="$HOME/.local/bin:$PATH"
```

Options go after `bash -s --`, inside the quotes. The suggested command preserves
any options you supplied, including pinned versions and custom skill directories.
Full updates refresh the managed CLI and skill together; `--no-skills` keeps
the skill unchanged. Previous version directories remain
under `versions/`. No old installations or backups are deleted automatically.

Downloads are **versioned GitHub Releases** and do not expire with CI artifact
retention. They are public and require no GitHub login. Binaries are not signed
or notarized. Checksums detect damaged downloads; the public repository,
release and HTTPS connection are the source of trust.
See [manual download instructions](GO-CLI.md#download-and-install).

## Manual and offline installation

Download the `.tar.gz` for your platform and `SHA256SUMS` from the same
[release](https://github.com/royosherove/ajx/releases). Put them in one directory.
For example, on Apple silicon:

```sh
grep '  ajx-darwin-arm64.tar.gz$' SHA256SUMS | shasum -a 256 -c -
tar -xzf ajx-darwin-arm64.tar.gz
bash ajx-darwin-arm64/install.sh --package-dir .
export PATH="$HOME/.local/bin:$PATH"
```

Use `sha256sum -c -` on Linux and substitute its package name in both commands. The
installer verifies the archive again. Only install downloaded artifacts from a
source you trust. Do not combine a binary from one build with a skill from another.

## Work from a source checkout

For development, install Git and Python 3.11+, clone the desired revision,
and link its complete skill directory:

```sh
git clone https://github.com/royosherove/ajx.git
cd ajx
mkdir -p "$HOME/.agents/skills"
ln -s "$PWD/skills/ajx" "$HOME/.agents/skills/ajx"
export PATH="$PWD/skills/ajx/bin:$PATH"
ajx --version
```

Use `.claude/skills` or `.kiro/skills` for those hosts. If the destination already
exists, inspect it first; do not overwrite a working installation blindly.
To build the native executable instead, see [the Go CLI](GO-CLI.md#build-from-source).

Python plugins require the Python runtime. In a native installation, the
original Python launcher is retained as `bin/ajx-python` inside the skill:

```sh
python3 "$HOME/.agents/skills/ajx/bin/ajx-python" --version
```
