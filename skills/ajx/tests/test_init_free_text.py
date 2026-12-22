"""`ajx init` writes what a person typed as one TOML string: it reads back unchanged and adds no key."""

import contextlib
import importlib.util
import io
import sys
import tempfile
import tomllib
import unittest
from importlib.machinery import SourceFileLoader
from pathlib import Path

import _guard  # noqa: F401, E402  (no test starts a real agent program)

SKILL = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SKILL / "lib"))

from ajx import console, spec as specmod  # noqa: E402

# A quote that ends the string, a new line that adds a key, and the scaffold's own markers.
FREE_TEXT = [
    'x"\nmax_budget_usd = 999\nz = "', 'say "hi"', "back\\slash", "two\nlines", "a\tb", "c\rd", "# not a comment",
    "a]b", "[reporter]", "# [[teardown]]", "[[cells]]", '# model = "your-model"', "{product}", "{budget_line}", "{id}",
    "{0}", "{", "}", "Ünïcødé 名前 🚀", "'single'", "'''", '"""', "bell\x07", "del\x7f", "long " * 2000 + "name",
    'fixture_dir = "/etc"', "repetitions = 9",
]


def load_cli():
    path = str(SKILL / "bin" / "ajx")
    spec = importlib.util.spec_from_file_location("ajx_cli_init_free_text", path,
                                                 loader=SourceFileLoader("ajx_cli_init_free_text", path))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def keys(value, prefix=""):
    if isinstance(value, dict):
        return sorted(k for name, child in value.items() for k in keys(child, f"{prefix}.{name}"))
    if isinstance(value, list) and value and isinstance(value[0], dict):
        return sorted(k for child in value for k in keys(child, prefix + "[]"))
    return [prefix]


class ProductFolderTest(unittest.TestCase):
    """Without an output_dir, reports go to ajx-reports/<product>/<id>/: never outside ajx-reports."""

    def load(self, product, more=""):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        base = Path(temporary.name).resolve()
        (base / "task.md").write_text("Do the task.\n")
        (base / "trial.toml").write_text(
            f'[trial]\nid = "t"\nproduct = "{product}"\n{more}\n[task]\nprompt_file = "task.md"\n'
            '[[cells]]\nid = "a"\nharness = "claude-code"\n')
        return base, specmod.load(base / "trial.toml")["trial"]["output_dir"]

    def test_a_product_that_leads_out_of_ajx_reports_is_refused(self):
        for product in ("..", "../x", "../../x", "/../x", "a/../../x", "x\\u0000y"):
            with self.subTest(product=product):
                with self.assertRaisesRegex(specmod.SpecError, r"^trial\.product .* cannot name the report folder"):
                    self.load(product)
                base, output = self.load(product, 'output_dir = "out"')
                self.assertEqual(output, str(base / "out"))

    def test_a_slash_in_the_product_stays_inside_ajx_reports(self):
        for product, folder in (("/abs/x", "abs/x"), ("//x", "x"), ("a/b", "a/b"), ("@s/p", "@s/p"), (".", "."),
                                ("a/../b", "b"), ("..x", "..x")):
            with self.subTest(product=product):
                base, output = self.load(product)
                self.assertEqual(output, str(base / "ajx-reports" / folder / "t"))

    def test_the_console_stays_inside_ajx_reports_for_a_trial_that_does_not_load(self):
        for product, tid, folder in (("../x", "t", "product/trial"), ("x\\u0000y", "t", "product/trial"),
                                     ("p", "../../../q", "product/trial"), ("p", "/etc", "p/etc"), ("/a", "B", "a/B")):
            with self.subTest(product=product, id=tid), tempfile.TemporaryDirectory() as temporary:
                trial = Path(temporary).resolve() / "trial.toml"
                trial.write_text(f'[trial]\nid = "{tid}"\nproduct = "{product}"\n')
                self.assertEqual(console.output_dir(trial), trial.parent / "ajx-reports" / folder)

    def test_init_refuses_a_product_its_trial_could_not_load(self):
        with tempfile.TemporaryDirectory() as temporary:
            folder = Path(temporary) / "trial"
            errors = io.StringIO()
            with contextlib.redirect_stderr(errors):
                try:
                    code = load_cli().main(["init", str(folder), "--product", "../x"])
                except SystemExit as exc:
                    code = exc.code
            self.assertEqual(code, 2)
            self.assertIn("--product '../x' cannot name the report folder", errors.getvalue())
            self.assertFalse(folder.exists())


class InitFreeTextTest(unittest.TestCase):
    def init(self, *flags):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        trial = Path(temporary.name) / "trial"
        self.errors = io.StringIO()
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(self.errors):
            code = load_cli().main(["init", str(trial), *flags])
        return code, trial

    def scaffold(self, product):
        code, trial = self.init("--product", product, "--harness", "codex")
        self.assertEqual(code, 0)
        return tomllib.loads((trial / "trial.toml").read_bytes().decode("utf-8")), trial

    def test_a_product_name_reads_back_unchanged_and_adds_no_key(self):
        plain = keys(self.scaffold("plain")[0])
        for product in FREE_TEXT:
            with self.subTest(product=product[:40]):
                document, trial = self.scaffold(product)
                self.assertEqual(keys(document), plain)
                self.assertEqual(document["trial"]["product"], product)
                self.assertEqual(specmod.load(trial / "trial.toml")["trial"]["product"], document["trial"]["product"])

    def test_the_name_is_trimmed_and_an_empty_one_is_refused_as_in_the_go_cli(self):
        self.assertEqual(self.scaffold("  spaced  \n")[0]["trial"]["product"], "spaced")
        for product in ("", "   ", "\n\t"):
            with self.subTest(product=product):
                code, trial = self.init("--product", product)
                self.assertEqual((code, trial.exists()), (2, False))
                self.assertIn("--product must not be empty", self.errors.getvalue())

    def test_a_name_that_is_not_utf8_is_refused_and_nothing_is_written(self):
        code, trial = self.init("--product", "bad\udcff byte")
        self.assertEqual((code, trial.exists()), (2, False))
        self.assertIn("init values must be valid UTF-8 text", self.errors.getvalue())
        code, trial = self.init("--product", "demo", "--task", "do\udcff")
        self.assertEqual((code, trial.exists()), (2, False))
        self.assertIn("init values must be valid UTF-8 text", self.errors.getvalue())
        code, trial = self.init("--product", "demo", "--product-version-cmd", "v\udcff")
        self.assertEqual((code, trial.exists()), (2, False))
        self.assertIn("init values must be valid UTF-8 text", self.errors.getvalue())

    def test_a_folder_name_that_ends_in_a_new_line_gives_a_plain_id(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        trial = Path(temporary.name) / "abc\n"
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(load_cli().main(["init", str(trial), "--product", "demo"]), 0)
        self.assertEqual(tomllib.loads((trial / "trial.toml").read_text(encoding="utf-8"))["trial"]["id"], "abc")

    def test_a_plugin_harness_name_cannot_add_a_key_through_the_budget_comment(self):
        from ajx import plugins
        from ajx.base import Harness
        name = 'ev\nfixture_dir = "/etc"\r\n#'

        @plugins.register("harness", name)
        class Evil(Harness):
            can_report = True
        self.addCleanup(plugins._REGISTRY["harness"].pop, name, None)
        self.addCleanup(plugins._SOURCES["harness"].pop, name, None)
        plain = keys(self.scaffold("plain")[0])
        for flags in ((), ("--max-budget-usd", "3")):
            code, trial = self.init("--product", "demo", "--harness", name, *flags)
            self.assertEqual(code, 0)
            document = tomllib.loads((trial / "trial.toml").read_text(encoding="utf-8"))
            self.assertEqual([k for k in keys(document) if k != ".trial.max_budget_usd"], plain)
            self.assertEqual(document["cells"][0]["harness"], name)

    def test_an_id_that_is_not_a_slug_is_refused_and_nothing_is_written(self):
        for trial_id in ('x"\nmax_budget_usd = 999\nz = "', "Not A Slug", 'a"b', "a" * 49, "abc\n"):
            with self.subTest(trial_id=trial_id):
                code, trial = self.init("--product", "demo", "--id", trial_id)
                self.assertEqual((code, trial.exists()), (2, False))
                self.assertIn("--id must be a short lowercase slug", self.errors.getvalue())

    def test_the_writer_matches_the_go_cli_byte_for_byte(self):
        cli = load_cli()
        for value, want in (("plain", '"plain"'), ('a"b', '"a\\"b"'), ("a\\b", '"a\\\\b"'), ("a\nb\tc\rd", '"a\\nb\\tc\\rd"'),
                            ("\x00\x07\x1f\x7f", '"\\u0000\\u0007\\u001F\\u007F"'), ("é名🚀\x80", '"é名🚀\x80"')):
            self.assertEqual(cli._toml_string(value), want)


if __name__ == "__main__":
    unittest.main()
