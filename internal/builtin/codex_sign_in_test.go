package builtin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/royosherove/ajx/internal/plugin"
)

// Whatever folder an agent put in place of ajx's, the clean-up never removes
// the person's own sign-in: not where it is named, nor where a link leads.
func TestCodexCleanupNeverRemovesTheOriginal(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(root, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"own", "real", "copy"} {
		must(os.Mkdir(at(dir), 0o755))
	}
	must(os.WriteFile(at("real/auth.json"), []byte("{}"), 0o600))
	must(os.Symlink(at("real/auth.json"), at("own/auth.json"))) // as a person with linked settings has it
	must(os.Symlink(at("real"), at("led")))
	must(os.Link(at("real/auth.json"), at("copy/auth.json"))) // an agent can make one: its name goes, the original stays
	auth := &CodexChatGPT{plugin.NewAuthBase(M{"codex_home": at("own")})}
	for _, dir := range []string{"own", "real", "led", "copy"} {
		must(auth.Cleanup(&plugin.Ctx{ConfigDir: at(dir)}))
	}
	for name, want := range map[string]bool{"own/auth.json": true, "real/auth.json": true, "copy/auth.json": false} {
		if _, err := os.Lstat(at(name)); (err == nil) != want {
			t.Errorf("%s: there %v, want %v", name, err == nil, want)
		}
	}
}

// The copy is a new file: nothing is written through what an agent left there.
func TestCodexCopyIsAlwaysANewFile(t *testing.T) {
	for _, link := range []func(string, string) error{os.Symlink, os.Link} {
		root := t.TempDir()
		at := func(name string) string { return filepath.Join(root, name) }
		for name, text := range map[string]string{"own/auth.json": "own", "precious": "precious"} {
			if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at(name), []byte(text), 0o640); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(at("config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := link(at("precious"), at("config/auth.json")); err != nil {
			t.Fatal(err)
		}
		auth := &CodexChatGPT{plugin.NewAuthBase(M{"codex_home": at("own")})}
		if err := auth.Prepare(&plugin.Ctx{ConfigDir: at("config")}); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"precious": "precious", "config/auth.json": "own", "own/auth.json": "own"} {
			if got, _ := os.ReadFile(at(name)); string(got) != want {
				t.Errorf("%s holds %q", name, got)
			}
		}
		if st, err := os.Stat(at("config/auth.json")); err != nil || st.Mode().Perm() != 0o640 {
			t.Errorf("mode %v %v", st, err)
		}
	}
}

// codex writes a new auth.json in place of the old one. The system may then
// give the old file's number to ajx's copy: that must not look like the original.
func TestCodexRenewedSignInDoesNotLendItsNumber(t *testing.T) {
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	if err := os.Mkdir(at("own"), 0o755); err != nil {
		t.Fatal(err)
	}
	auth := &CodexChatGPT{plugin.NewAuthBase(M{"codex_home": at("own")})}
	for i := 0; i < 30; i++ {
		ctx := &plugin.Ctx{ConfigDir: at("config" + string(rune('A'+i)))}
		for _, err := range []error{os.Mkdir(ctx.ConfigDir, 0o700), os.WriteFile(at("own/new"), []byte("{}"), 0o600),
			os.Rename(at("own/new"), at("own/auth.json")), auth.Prepare(ctx), auth.Cleanup(ctx)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Lstat(filepath.Join(ctx.ConfigDir, "auth.json")); err == nil {
			t.Fatalf("round %d: the copy stayed", i)
		}
	}
}

// TestWhoPaysStaysForAnAttempt: whether a sign-in was copied when the attempt
// began decides, not what lies in the person's folder later.
func TestWhoPaysStaysForAnAttempt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "own"))
	auth := &CodexChatGPT{plugin.NewAuthBase(M{})}
	for _, signedIn := range []bool{false, true} {
		if signedIn {
			_ = os.MkdirAll(filepath.Join(home, "own"), 0o700)
			_ = os.WriteFile(filepath.Join(home, "own", "auth.json"), []byte(`{"tokens":{"id_token":"x"}}`), 0o600)
		}
		for _, c := range []struct {
			state M
			want  bool
		}{{M{}, signedIn}, {M{"sign_in_copied": false}, false}, {M{"sign_in_copied": true}, true}} {
			if got := len(auth.Withhold(M{}, M{}, c.state)) > 0; got != c.want {
				t.Errorf("signed in now %v, %v: withheld %v, want %v", signedIn, c.state, got, c.want)
			}
		}
	}
}
