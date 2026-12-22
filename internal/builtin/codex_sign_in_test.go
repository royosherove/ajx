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
