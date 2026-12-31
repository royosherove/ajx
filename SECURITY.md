# Security and privacy

AJX is an early development project. Fixes target the current `main` branch.

Report a vulnerability through the repository's **Security → Report a
vulnerability** option when available. If it is unavailable, open a minimal
issue requesting a private reporting channel. Do not include credentials,
exploit details, real transcripts, personal information, or customer data in a
public issue.

Include the affected revision, operating system, harness version, expected and
actual behavior, and a synthetic reproduction in the private report.

## Running trials

AJX launches agent CLIs and executes setup, verification, and teardown commands.
Workers may run with tool approvals bypassed. Context isolation does not restrict
filesystem, network, or account permissions. Review the trial and use disposable
workspaces and credentials with limited permissions.

Model credentials and task credentials can resolve differently. Run `ajx doctor`
and confirm the account the worker's tool shell will use. For explicit
environments, doctor checks backend prerequisites; declare an environment-local
preflight to verify the task identity during preparation. Teardown attempts do
not guarantee that every resource was removed; investigate failed cleanup and
check the account after a cloud trial.

## Who can read a workspace

A workspace holds copies of your starting files with the modes they have, and
`trial.workspace_root` is `/tmp` when you set nothing. Where other users of the
machine can get to that folder, AJX makes each workspace inside one more folder
that only you can enter. It closes the copy in the reports always, also when the
reports lie in a folder that is closed now. They cannot read
the files, also with `--keep-workspace`, and also when a folder above that is closed
now is opened later. The copies that `validate` and `doctor`
make lie in closed folders as well. Containers that have the workspace mounted are
not affected, whatever user they run as, but for the last case below.

The workspace then lies one folder deeper, so `../x` does not lead to files that
you keep in `workspace_root`, nor `../../x` to those beside it. `validate`,
`doctor` and `run` say so when there are files in `workspace_root` itself. Close
that folder, or one above it, to others, and the workspaces lie directly in it, as
long as there are files in it. There they share that folder: what an attempt makes
beside its workspace the next one meets. `validate`, `doctor` and `run` say so, and
a check carries a note when something came there while another attempt ran. In a
closed folder without files of yours each workspace has a folder of its own around
it too, and `../x` is nowhere but there, also for a `[[setup]]`.

A workspace that lies directly in a closed folder is open itself while the attempt
runs: do not open that folder then. When the command ends and the workspace stays
there, AJX closes it, so a container of another user that still has it mounted is
refused from then on. After a `kill -9` it stays open until the next `ajx run`. A later
run opens it again. When others can get to it by then, it stays closed, unless the
worker, a check or a cleanup runs there again: then it is open until that command
ends, and AJX warns.

It stays open, or open to some, in these cases:

- A `runner.prefix` that plainly works as another user (`sudo -u x`, `su x`,
  `ssh x@host`, `docker exec`), or an `[adapters.x]` command or another command of
  the trial with `sudo -u x` or `su x`. That user must get in, and every other one
  then can too, if they know the random path, or while owed checks or a cleanup run
  in the saved workspace. `validate`, `doctor` and `run` say so before a worker
  starts.
- A `workspace_root` that you gave to a group, and that others cannot enter: your
  choice counts, for that group and nobody else. An output folder that you gave to a
  group lets it read the reports, but not the saved workspaces: `validate`, `doctor`
  and `run` say so, with the command that lets the group into one.
  AJX reads the modes, not access lists (`setfacl`). When others can enter a
  `workspace_root` too, the group can still enter the workspaces in it when it has the
  setgid bit (`chmod g+s`).
- A saved workspace that a container gave to another user (`chown`), where AJX may
  not change it. The run says so, with the command that closes it.
- An attempt that an older AJX made: a workspace of it that stays under
  `workspace_root` is open until the next `ajx run` ends. A saved one that it left
  open stays open: `chmod 700 <run folder>/workspace` closes it.
- A saved workspace while checks that a stop (Ctrl-C) cut are made in it: a container
  of another user can need its modes. AJX closes the folder of that run before the
  workspace goes into it, and until the checks are made, so nobody else reads
  anything. Until then others cannot open the report of that attempt either, and
  `ajx status` of that output folder tells them so instead of an answer.
- A saved workspace while you ask the checks of a finished attempt again, or repeat
  a cleanup, and one of these commands names `docker`, `podman`, `nerdctl` or
  `devcontainer`, or nobody else can get to the output folder. AJX closes the folder of that run meanwhile, but a user who
  prepared for it (who held the saved folder open since before) can read it then,
  and files in its subfolders also later. In other commands the workspace stays
  closed, so a container of another user that only a script of yours starts is
  refused there.

When something that AJX cannot see works as another user, such as a script that
calls `sudo -u`, a database or web server that reads files of the workspace
or of a saved one in your reports, or a container of another user that has all of `workspace_root`, or the
folder around a workspace, mounted, it is refused ("Permission denied"). Set `workspace_root` to a folder
that only you and that user's group can enter, or open the workspace yourself with
`[[setup]] run = "chmod a+x .."`. The second holds while the attempt runs. It does
not hold for checks that are owed after a stop, which run in the saved workspace: a
script that works as another user is refused there, and its check fails. A container
is not, but for one case: only a script of yours names it, others can get to the output
folder, and an `ajx run` ended since the stop without making the checks. Then run
`chmod 755 <run folder>/workspace` before the next `ajx run`, which closes it again.

The other files of a run (logs, reports, the event stream) have the ordinary modes
of new files. Keep the output folder where others cannot enter.

## Copies of your own files

While `ajx run` works, it keeps a copy of the starting files, `.env` and the like included, in
`~/.local/state/ajx/kept`, and afterwards only of those that an attempt changed or removed. The
folder is closed to other users and is never part of a report. See "What an attempt changed in
your own folder" in `skills/ajx/references/artifacts.md`.

## Handling output

The agent keeps a log of its own outside of AJX, for example Claude Code in
`~/.claude/projects` and Codex in `~/.codex/sessions`. It holds what the agent read and
printed, and AJX does not clean it. To take a secret out of reports, take it out of every
file that has it, and out of that log. "To take a secret out" in
`skills/ajx/references/artifacts.md` has the command that names them.

Reports, raw event streams, identity output, archived workspaces, and session
transcripts may contain sensitive information. AJX redacts selected credential
values and keeps nothing of the agent's home and configuration folder but the
transcript a report is made from, but arbitrary command output and
task files are not guaranteed to be sanitized. A password inside an address or a
connection string that you give to AJX, also under `[env]` with any name, is hidden alone too, but not when it is an
everyday word such as `postgres`, or the user's or the database's name: that would
blank ordinary output. Docker repeats a line of an `--env-file` that it does not take, value and all: AJX takes it out
of what it makes and of what the trial's commands print, but when a `wrapper` starts docker, that line stays in the
raw output of the worker (`execute.raw.jsonl`, `execute.stderr.txt`). The full list is in
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md#plugin-model). AJX has git leave out the output
folders it makes; see [Git and the output folder](skills/ajx/references/artifacts.md#git-and-the-output-folder).
Keep output private and review it before sharing. Agent and reporter providers receive the prompts and evidence
needed for their work.

The repository's committed fixtures are synthetic. Gitleaks runs in CI and can
run locally before commits. It scans files and Git history without checking
credential validity against a provider.
