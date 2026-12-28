"""One Cargo build folder for all projects is told before the start (Go: internal/spec/shared_folder_test.go)."""
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import _guard  # noqa: F401  (no test starts a real agent program)

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "lib"))
from ajx import cargo_folder  # noqa: E402


class CargoFolder(unittest.TestCase):
    def test_one_folder_for_all_projects_is_told(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        root = os.path.realpath(folder.name)
        for name in ("app/apps/desktop/src-tauri/Cargo.toml", "web/node_modules/x/Cargo.toml", "app/.cargo/x", "ch/x"):
            Path(root, name).parent.mkdir(parents=True, exist_ok=True)
            Path(root, name).write_text("")
        shell, settings = {"CARGO_TARGET_DIR": f"{root}/all"}, f"{root}/ch/config.toml"
        for name, project, home, own, env, trial, says, cure in (
                ("nothing set", "app", "", "", {}, {}, "", ""),
                ("shell", "app", "", "", shell, {}, f"{root}/all (CARGO_TARGET_DIR)", "CARGO_TARGET_DIR"),
                ("no Rust", "web", "", "", shell, {}, "", ""),
                ("the cure", "app", "", "", shell, {"CARGO_TARGET_DIR": "target"}, "", ""),
                ("in the project", "app", "", "", {"CARGO_TARGET_DIR": f"{root}/app/target"}, {}, "", ""),
                ("settings", "app", "target-dir = 'all'", "", {}, {}, f"{root}/all (target-dir in {settings})", "CARGO_TARGET_DIR"),
                ("settings, the cure", "app", "target-dir = 'all'", "", {}, {"CARGO_TARGET_DIR": "target"}, "", ""),
                ("build-dir", "app", "build-dir = '/all'", "", {}, {"CARGO_TARGET_DIR": "target"}, f"/all (build-dir in {settings})", "CARGO_BUILD_BUILD_DIR"),
                ("build-dir for each place", "app", "target-dir = '/all'\nbuild-dir = '/all/{workspace-path-hash}'", "", {}, {}, "", ""),
                ("the project's own wins", "app", "target-dir = '/all'", "target-dir = 'out'", {}, {}, "", ""),
                ("broken settings", "app", "target-dir = ", "", {}, {}, "", "")):
            Path(settings).write_text(f"[build]\n{home}\n")
            Path(root, "app/.cargo/config.toml").write_text(f"[build]\n{own}\n")
            spec = {"path": f"{root}/t/trial.toml", "task": {"fixture_dir": f"{root}/{project}"}, "env": trial,
                    "trial": {"output_dir": f"{root}/t/out", "workspace_root": f"{root}/ws"}}
            none = dict.fromkeys(("CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR", "CARGO_BUILD_BUILD_DIR"), "")
            with self.subTest(name), mock.patch.dict(os.environ, {**none, "CARGO_HOME": f"{root}/ch", **env}):
                said = "\n".join(cargo_folder.warnings(spec, [({"id": "a"}, 1)]))
                self.assertIn(says, said)
                self.assertEqual(bool(said), bool(says))
                self.assertIn(f'write {cure} = "target" under [env]' if cure else "", said)


if __name__ == "__main__":
    unittest.main()
