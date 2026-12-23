package wizard

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/huh/v2"
	"github.com/royosherove/ajx/internal/spec"
	"github.com/royosherove/ajx/internal/util"
)

// What the wizard does with a folder that already holds a trial.
const (
	keepTrial    = "keep"
	otherFolder  = "folder"
	replaceTrial = "replace"
)

// existing are the names of the files Write writes that dir already holds.
func existing(dir string) (names []string) {
	for _, name := range []string{"trial.toml", "task-prompt.md"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// Appeared are the files in o's folder that came or changed after the wizard
// asked: what is reviewed would not be what is there.
func Appeared(o Options) []string {
	if o.Force {
		return nil
	}
	dir, err := ResolvePath(o.Dir)
	if err != nil {
		return nil // Write says it
	}
	names := existing(dir)
	if text, err := os.ReadFile(filepath.Join(dir, "task-prompt.md")); o.KeepPrompt && err == nil && string(text) == o.Task {
		names = names[:len(names)-1]
	}
	return names
}

// attemptsOf reports whether dir holds attempts of a trial with o's product
// and id: a run refuses another plan beside them.
func attemptsOf(o Options, dir string) bool {
	id := o.ID
	if id == "" {
		id = TrialID(dir)
	}
	runs, err := os.ReadDir(filepath.Join(dir, "ajx-reports", strings.TrimSpace(o.Product), id, "runs"))
	return err == nil && len(runs) > 0
}

// Describe is the trial in dir in a few lines, as it would run.
func Describe(dir string) string {
	sp, err := spec.Load(filepath.Join(dir, "trial.toml"), spec.LoadOpts{SkipReadiness: true})
	if err != nil {
		return "Its trial.toml does not load: " + oneLine(err.Error(), 200)
	}
	var workers []string
	for _, c := range util.Maps(sp["cells"]) {
		workers = append(workers, util.S(c["harness"]))
	}
	trial := util.MapOr(sp["trial"])
	return strings.Join([]string{
		"product      " + util.S(trial["product"]),
		"task         " + oneLine(util.S(util.Get(sp, "task", "prompt_text")), 70),
		"worker       " + strings.Join(workers, ", "),
		"checks       " + strconv.Itoa(len(util.List(sp["verify"]))),
		"time limit   " + util.Str(trial["timeout_seconds"]) + "s",
	}, "\n")
}

// askExisting asks what to do when o's folder already holds a trial. Nothing
// there is replaced without that answer (or --force).
func askExisting(o *Options, x IO, run func(...huh.Field) error) error {
	accessible := x.Accessible || os.Getenv("ACCESSIBLE") != ""
	for {
		dir, err := ResolvePath(o.Dir)
		if err != nil {
			return err
		}
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			return spec.Errorf("%s is a file, not a folder", o.Dir)
		}
		there, attempts := existing(dir), attemptsOf(*o, dir)
		if len(there) == 0 && !attempts || o.Force && !attempts {
			return nil
		}
		title, about := o.Dir+" already holds a trial", ""
		choice := otherFolder
		var options []huh.Option[string]
		switch {
		case util.Contains(there, "trial.toml"):
			choice, about = keepTrial, Describe(dir)
			options = append(options, huh.NewOption("Keep that trial and go on with it (nothing is written)", keepTrial))
		case len(there) > 0:
			title = o.Dir + " already holds a task-prompt.md"
			if attempts {
				break
			}
			if text, err := os.ReadFile(filepath.Join(dir, there[0])); err == nil && utf8.Valid(text) && strings.TrimSpace(string(text)) != "" {
				choice, about = keepTrial, "task         "+oneLine(string(text), 70)
				options = append(options, huh.NewOption("Keep it as the task of the new trial", keepTrial))
			}
		default:
			title = o.Dir + " already holds attempts of an earlier trial"
		}
		options = append(options, huh.NewOption("Use another folder for the new trial", otherFolder))
		if attempts {
			about += "\nIt has recorded attempts. A run refuses a new plan beside them, so a new trial needs another folder."
		} else {
			options = append(options, huh.NewOption("Replace "+strings.Join(there, " and ")+" (what is there now is lost)", replaceTrial))
		}
		about = strings.TrimSpace(about)
		if len(options) > 1 {
			if accessible {
				// The line-based form prints titles only: say it all there.
				title += ". " + strings.ReplaceAll(about, "\n", "; ")
			}
			if err := run(huh.NewSelect[string]().Title(title).Description(about).Options(options...).Value(&choice)); err != nil {
				return err
			}
			title, about = "Another folder for the new trial", ""
		}
		switch choice {
		case replaceTrial:
			o.Force = true
			return nil
		case keepTrial:
			if util.Contains(there, "trial.toml") {
				o.KeepTrial = true
				return nil
			}
			text, err := os.ReadFile(filepath.Join(dir, there[0]))
			if err != nil {
				return err
			}
			o.Task, o.TaskFile, o.TaskVerbatim, o.KeepPrompt = string(text), filepath.Join(dir, there[0]), true, true
			return nil
		}
		o.Force = false // it was for the folder left behind
		if last := filepath.Base(filepath.Clean(o.Dir)); last == "." || last == ".." {
			o.Dir = dir
		}
		free := o.Dir
		for n := 2; ; n++ {
			free = strings.TrimRight(o.Dir, "/") + "-" + strconv.Itoa(n)
			if _, err := os.Lstat(free); err != nil {
				break
			}
		}
		if accessible {
			title = strings.Join(strings.Fields(title+". "+about+" Enter takes "+free), " ")
		}
		next := ""
		if err := run(huh.NewInput().Title(title).Description(strings.TrimSpace(about + "\nDefault: " + free)).Placeholder(free).Value(&next)); err != nil {
			return err
		}
		if o.Dir = strings.TrimSpace(next); o.Dir == "" {
			o.Dir = free
		}
	}
}
