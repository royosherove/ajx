package runner

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// util.Hide hides what this process knows. An attempt that began with a key, and goes
// on in a terminal without it, can have it in its files, and a check or a [[teardown]]
// can print it. So the attempt keeps a mark of each value that it was given, made with
// .ajx-console/settings.key, and while one of them is not found here, what its commands
// print is not written down. They run all the same, and their verdict counts. The value,
// its length and a digest that a guess can be tested with are kept nowhere. given.py is
// the same code.

// onlyHere makes the marks where there is no key: only this process can read them again.
var onlyHere = rand.Text()

var toldOlder sync.Once

// marks is how a value is marked, and a sign of the key.
func (r *Run) marks(create bool) (mark func(string) string, sign string) {
	salt, sign := r.salt(create)
	if sign == "" {
		salt, sign = onlyHere, spec.KeyedDigest(onlyHere, "key")
	}
	return func(value string) string { return spec.KeyedDigest(salt, value)[:16] }, sign
}

// addGiven comes before a command or the worker starts: it marks what it can get.
func (r *Run) addGiven() {
	given, ok := r.State["given"].(M)
	if !ok {
		given = M{}
		r.State["given"] = given
		toldOlder.Do(func() {
			r.Log(fmt.Sprintf("[%s] WARNING an older ajx began this attempt and did not note which keys and passwords it was given. If one of them is not "+
				"in this terminal, ajx cannot hide it in what the checks and the cleanup print: look at verify.json and teardown.json before you share "+
				"them. This is so for each attempt that an older ajx began", r.RunID))
		})
	}
	values := util.Given()
	if len(values) == 0 {
		return
	}
	mark, sign := r.marks(true)
	have, more := util.Copy(util.MapOr(given[sign])), false
	for value, name := range values {
		if _, there := have[mark(value)]; !there {
			have[mark(value)], more = name, true
		}
	}
	if more {
		given[sign] = have
		_ = r.save() // the end of the stage says that it failed
	}
}

// goneValues names the variables whose value the attempt was given and this process
// does not have. One that the shell has under any name is hidden from now on.
func (r *Run) goneValues() []string {
	given := util.MapOr(r.State["given"])
	if len(given) == 0 {
		return nil
	}
	mark, sign := r.marks(false)
	mine, here := util.MapOr(given[sign]), map[string]bool{}
	for _, value := range util.Environ() {
		m := mark(value)
		if name, there := mine[m]; there {
			util.Give(util.S(name), value, 1)
		}
		here[m] = true
	}
	for value := range util.Given() {
		here[mark(value)] = true
	}
	var names []string
	for key, marks := range given {
		for m, name := range util.MapOr(marks) {
			if key != sign || !here[m] {
				names = append(names, util.S(util.Or(name, "a variable")))
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func whyNotKept(names []string) string {
	return fmt.Sprintf("not kept: this attempt was given a value of %s that ajx does not find here, so it cannot hide it in this text", strings.Join(names, ", "))
}

var (
	signInError  = regexp.MustCompile("(?:" + strings.Join(append(slices.Clone(util.CredentialPatterns), util.PermissionPatterns...), ")|(?:") + ")")
	inBrackets   = regexp.MustCompile(`\(.+\)`)
	aboutSession = regexp.MustCompile(`(?i)(session)\b.*\b(expired|invalid)`)
)

// errorWords is what says that a sign-in failed, without the rest of the line: the verdict needs it.
func errorWords(line, why string) string {
	words := inBrackets.ReplaceAllString(aboutSession.ReplaceAllString(signInError.FindString(line), "$1 ... $2"), "(...)")
	return fmt.Sprintf("%s (the rest is %s)", words, why)
}

// keepBack takes out of a command's result, and of its sign-in errors, what they
// printed when a value is gone. own: ajx made the other texts of the result; else
// they are a check plugin's, and can repeat what it read.
func (r *Run) keepBack(res M, errs []string, own bool) []string {
	names := r.goneValues()
	if len(names) == 0 {
		return errs
	}
	why, held := whyNotKept(names), false
	for key, value := range res {
		if own && key != "stdout" && key != "stderr" || !own && util.Contains([]string{"type", "cmd", "location", "started_at", "stopped_at", "no_program", "note"}, key) || !util.Truthy(value) {
			continue
		}
		switch value.(type) {
		case bool, int, int64, float64, json.Number:
			continue
		}
		res[key], held = why, true
	}
	if held && !r.toldGone {
		r.toldGone = true
		_, sign := r.marks(false)
		key := ""
		for each := range util.MapOr(r.State["given"]) {
			if each != sign {
				key = ", with the .ajx-console/settings.key that was beside the trial file"
			}
		}
		r.Log(fmt.Sprintf("[%s] what its checks and its cleanup print is %s. Their verdicts count as always. To have the text in the reports, go on in "+
			"a terminal that has that value%s. Or run the command yourself in the workspace", r.RunID, why, key))
	}
	out := []string{}
	for _, line := range errs {
		out = append(out, errorWords(line, why))
	}
	return out
}
