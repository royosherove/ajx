package util

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// EnvRef is a reference to a variable of the caller's environment in a trial file.
var EnvRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// CodexHome is the folder of the Codex account that a trial names: codexHome of
// the auth profile, else the first of envs (CODEX_HOME of the profile's env, of
// the cell's and of [env]) that is there. "" when the trial names none: the
// account is then the person's own (OwnCodexHome). A variable without a value
// stays as text: a folder that is not there, never another account's.
func CodexHome(codexHome any, envs ...any) (string, error) {
	resolve := func(value any) string {
		home := EnvRef.ReplaceAllStringFunc(Str(value), func(m string) string {
			if value := os.Getenv(m[2 : len(m)-1]); strings.TrimSpace(value) != "" {
				return value
			}
			return m
		})
		if home == "~" || strings.HasPrefix(home, "~/") {
			home = Home() + home[1:]
		}
		return home
	}
	if codexHome != nil && Str(codexHome) != "" {
		home := resolve(codexHome)
		if home == "" || home[0] == '~' {
			return "", fmt.Errorf("codex_home %q names no folder: write a path, or one that starts with ~/", Str(codexHome))
		}
		return filepath.Abs(home)
	}
	for _, value := range envs {
		if value == nil {
			continue
		}
		if home := resolve(value); home != "" {
			return filepath.Abs(home)
		}
		return filepath.Join(Home(), ".codex"), nil // so codex reads an empty CODEX_HOME
	}
	return "", nil
}

// OwnCodexHome is the folder that the person's own codex uses.
func OwnCodexHome() string {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		if abs, err := filepath.Abs(home); err == nil {
			return abs
		}
	}
	return filepath.Join(Home(), ".codex")
}
