package spec

import (
	"os"
	"strings"

	"github.com/royosherove/ajx/internal/util"
)

// An older Go CLI kept the carriage returns of a trial file with Windows line
// ends inside multi-line strings and recorded them: in matrix-plan.json, and
// in digests. Load keeps that reading beside today's, only to compare with
// such records; nothing runs from it. Python's _older_text makes the same one.

// Older is the trial as an older Go CLI read it; nil when that is no different.
func Older(sp M) M { return util.Map(sp["_older"]) }

// AsToday is a recorded value with each text that an older Go CLI read
// differently as it is read today.
func AsToday(sp M, saved any) any {
	texts := map[string]string{}
	if older := Older(sp); older != nil {
		pairTexts(older, sp, texts)
	}
	if len(texts) == 0 {
		return saved
	}
	return mapTexts(saved, texts)
}

func pairTexts(old, now any, texts map[string]string) {
	switch o := old.(type) {
	case string:
		if n, ok := now.(string); ok && n != o {
			texts[o] = n
		}
		return
	case M:
		if n, ok := now.(M); ok {
			for k, v := range o {
				pairTexts(v, n[k], texts)
			}
		}
		return
	}
	o, n := util.List(old), util.List(now)
	for i := 0; i < len(o) && i < len(n); i++ {
		pairTexts(o[i], n[i], texts)
	}
}

func mapTexts(v any, texts map[string]string) any {
	switch t := v.(type) {
	case string:
		if now, ok := texts[t]; ok {
			return now
		}
		return t
	case M:
		out := M{}
		for k, x := range t {
			out[k] = mapTexts(x, texts)
		}
		return out
	}
	if l := util.List(v); l != nil {
		out := make([]any, len(l))
		for i, x := range l {
			out[i] = mapTexts(x, texts)
		}
		return out
	}
	return v
}

// Load parses and validates a trial file.
func Load(path string, o LoadOpts) (M, error) {
	sp, err := load(path, o, util.TOMLText)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(util.S(sp["path"]))
	if err != nil || !strings.Contains(string(data), "\r\n") {
		return sp, nil
	}
	older, err := load(path, o, func(text string) string { return text })
	if err != nil {
		return sp, nil // the older CLI refused the file, so it recorded nothing
	}
	texts := map[string]string{}
	if pairTexts(older, sp, texts); len(texts) > 0 {
		sp["_older"] = older
	}
	return sp, nil
}
