package util

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const tsLayout = "2006-01-02T15:04:05.000Z"

// Now is the current UTC time as ISO-8601 with milliseconds and a Z suffix.
func Now() string { return time.Now().UTC().Format(tsLayout) }

// FormatTS formats t like Now.
func FormatTS(t time.Time) string { return t.UTC().Format(tsLayout) }

var tsLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04Z07:00",
	"2006-01-02T15:04",
	"2006-01-02",
}

// ParseTS parses ISO-8601 timestamps the way Python's datetime.fromisoformat
// does after replacing Z with +00:00. Values without an offset are local time.
func ParseTS(value string) (time.Time, error) {
	v := strings.TrimSpace(value)
	if v == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	for i, layout := range tsLayouts {
		var t time.Time
		var err error
		if strings.Contains(layout, "Z07") || i == 0 {
			t, err = time.Parse(layout, v)
		} else {
			t, err = time.ParseInLocation(layout, v, time.Local)
		}
		if err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid isoformat string: %q", value)
}

// SecondsBetween returns b-a in seconds rounded to 3 decimals; nil when either
// is empty or unparsable.
func SecondsBetween(a, b string) *float64 {
	if a == "" || b == "" {
		return nil
	}
	ta, err1 := ParseTS(a)
	tb, err2 := ParseTS(b)
	if err1 != nil || err2 != nil {
		return nil
	}
	v := Round(tb.Sub(ta).Seconds(), 3)
	return &v
}

// Round is Python's round(f, places) for floats: the exact binary value is
// rounded, ties to even. Scaling by a power of ten first would move values
// such as 0.0025 across the tie.
func Round(f float64, places int) float64 {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return f
	}
	if places < 0 {
		// FormatFloat reads a negative precision as "shortest", not as tens.
		if places < -maxDecimalExponent {
			// Half of the unit is above every float64, so all of them round to zero.
			return math.Copysign(0, f)
		}
		return roundToPowerOfTen(f, -places)
	}
	r, err := strconv.ParseFloat(strconv.FormatFloat(f, 'f', places, 64), 64)
	if err != nil {
		return f
	}
	return r
}

// maxDecimalExponent is the decimal exponent of the largest float64 (1.8e308).
const maxDecimalExponent = 308

// roundToPowerOfTen rounds f to a multiple of 10^exponent, ties to even. It
// works on the exact value: a float64 division drops low bits above 2^52.
func roundToPowerOfTen(f float64, exponent int) float64 {
	unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exponent)), nil)
	units := new(big.Rat).SetFloat64(f)
	units.Quo(units, new(big.Rat).SetInt(unit))

	whole, rest := new(big.Int).DivMod(units.Num(), units.Denom(), new(big.Int))
	twiceRest := rest.Lsh(rest, 1)
	if c := twiceRest.Cmp(units.Denom()); c > 0 || (c == 0 && whole.Bit(0) == 1) {
		whole.Add(whole, big.NewInt(1))
	}
	if whole.Sign() == 0 {
		return math.Copysign(0, f)
	}
	// shortcut: a result above the largest float64 becomes infinity; Python raises OverflowError.
	rounded, _ := new(big.Float).SetInt(whole.Mul(whole, unit)).Float64()
	return rounded
}

// Sha256Bytes is the hex SHA-256 of data.
func Sha256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Sha256File is the hex SHA-256 of a file's bytes.
func Sha256File(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return Sha256Bytes(data), nil
}

var placeholder = regexp.MustCompile(`\{([a-z_]+)\}`)

// Fill replaces {name} placeholders present in values; every other brace is
// left untouched (unlike fmt or str.format).
func Fill(template string, values map[string]string) string {
	return placeholder.ReplaceAllStringFunc(template, func(m string) string {
		key := m[1 : len(m)-1]
		if v, ok := values[key]; ok {
			return v
		}
		return m
	})
}

// FillAll fills every item.
func FillAll(items []string, values map[string]string) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = Fill(it, values)
	}
	return out
}

// Environ returns the caller's environment as a map.
func Environ() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// Dropped reports whether key matches drop (exact names, or prefixes ending in '*').
func Dropped(key string, drop []string) bool {
	for _, d := range drop {
		if strings.HasSuffix(d, "*") {
			if strings.HasPrefix(key, d[:len(d)-1]) {
				return true
			}
		} else if key == d {
			return true
		}
	}
	return false
}

// ChildEnv inherits the caller's environment minus `drop` (names or 'PREFIX*'),
// then applies extra (Python util.child_env).
func ChildEnv(extra map[string]string, drop []string) map[string]string {
	env := map[string]string{}
	for k, v := range Environ() {
		if !Dropped(k, drop) {
			env[k] = v
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// EnvList converts an env map to the KEY=VALUE list exec.Cmd expects, sorted.
func EnvList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for _, k := range SortedKeys(env) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// MergeEnv returns a new map: base overlaid by each of overlays in order.
func MergeEnv(base map[string]string, overlays ...map[string]string) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for _, o := range overlays {
		for k, v := range o {
			out[k] = v
		}
	}
	return out
}

// Uniq returns the sorted distinct strings.
func Uniq(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		if !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	sort.Strings(out)
	return out
}

// Home is the user's home directory ("" when unknown).
func Home() string {
	h, _ := os.UserHomeDir()
	return h
}

// ShortPath shows a path relative to the working directory when inside it,
// with ~ for the home directory otherwise.
func ShortPath(p string) string {
	if wd, err := os.Getwd(); err == nil {
		if rel, ok := strings.CutPrefix(p, wd+string(os.PathSeparator)); ok {
			return rel
		}
		if p == wd {
			return "."
		}
	}
	if h := Home(); h != "" {
		if rel, ok := strings.CutPrefix(p, h+string(os.PathSeparator)); ok {
			return "~/" + rel
		}
	}
	return p
}

// LinkNames are all names under which path leads to its place now: path itself,
// and the path after each link on the way. Someone can remove or change one of
// the links later; the others then still lead there.
func LinkNames(path string) []string {
	var names []string
	done, rest := "/", strings.Split(path, "/")
	note := func() {
		if slices.Contains(rest, "..") { // no plain name yet: what comes before can be a link
			return
		}
		if name := filepath.Join(append([]string{done}, rest...)...); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	note()
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		if part == ".." {
			done = filepath.Dir(done)
			note()
			continue
		}
		next := filepath.Join(done, part)
		target, err := os.Readlink(next)
		if err != nil || links == 40 { // no link, or links that lead in a circle
			done = next
			continue
		}
		links++
		if filepath.IsAbs(target) {
			done = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
		note()
	}
	return names
}

// FileID is the device and the inode number of the file or folder at path, as
// text; "" when it is not there. A copy never has those of its original.
func FileID(path string) (dev, ino string) {
	info, err := os.Stat(path)
	if err != nil {
		return "", ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ""
	}
	return fmt.Sprint(st.Dev), fmt.Sprint(st.Ino)
}
