package cli

// `aimesh clean` removes prior run artifacts for both domains. It sweeps the project .aimesh/
// directory and the OS temp directory that uninitialized trees write to. With no selector it only
// reports an inventory: a run directory holds that run's findings, decisions, patch and undo data,
// so the retention policy is the user's to choose.

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/cliflags"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// cleanComponents are the state components this command manages. They are listed rather than
// discovered, so a stray directory in the state root is never swept.
var cleanComponents = []string{"review", "explore"}

// cleanReport is the `--json` projection: every location considered, whether it existed, and every
// run in it with what happened to it.
type cleanReport struct {
	SchemaVersion int             `json:"schemaVersion"`
	DryRun        bool            `json:"dryRun"`
	Selector      string          `json:"selector"`
	Locations     []cleanLocation `json:"locations"`
	RemovedRuns   int             `json:"removedRuns"`
	FreedBytes    int64           `json:"freedBytes"`
	RemainingRuns int             `json:"remainingRuns"`
}

type cleanLocation struct {
	Root      string    `json:"root"`
	Component string    `json:"component"`
	Exists    bool      `json:"exists"`
	Runs      []cleanRt `json:"runs"`
}

type cleanRt struct {
	Name     string `json:"name"`
	Bytes    int64  `json:"bytes"`
	Modified string `json:"modified,omitempty"`
	Removed  bool   `json:"removed,omitempty"`
	Skipped  string `json:"skipped,omitempty"`
	Error    string `json:"error,omitempty"`
}

// runClean removes or inventories prior run directories.
func runClean(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	fs.SetOutput(errw)
	cliflags.Style(fs, "aimesh clean")
	all := fs.Bool("all", false, "remove every prior run in both locations (except any still within the in-progress grace period)")
	keep := fs.Int("keep", 0, "keep the N most recent runs per location and remove the rest")
	olderThan := fs.String("older-than", "", "remove runs last modified longer ago than this (a Go duration such as 168h, or a day count such as 7d)")
	dryRun := fs.Bool("dry-run", false, "report exactly what would be removed and remove nothing")
	asJSON := fs.Bool("json", false, "emit a machine-readable projection")
	if exit, stop := cliflags.ParseNoOperands(fs, args, out, "aimesh clean"); stop {
		return exit
	}

	if *keep < 0 {
		fmt.Fprintf(errw, "aimesh clean: invalid --keep %d (want a positive count)\n", *keep)
		return int(fault.Usage)
	}
	keepSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "keep" {
			keepSet = true
		}
	})
	if keepSet && *keep == 0 {
		fmt.Fprintln(errw, "aimesh clean: invalid --keep 0 (want a positive count; --all removes every run)")
		return int(fault.Usage)
	}
	sel := localstate.CleanSelector{All: *all, Keep: *keep}
	if strings.TrimSpace(*olderThan) != "" {
		d, err := parseCleanDuration(*olderThan)
		if err != nil {
			fmt.Fprintf(errw, "aimesh clean: %v\n", err)
			return int(fault.Usage)
		}
		sel.OlderThan = d
	}
	// Two selectors are ambiguous rather than combined, so they are refused.
	if n := selectorCount(sel); n > 1 {
		fmt.Fprintln(errw, "aimesh clean: name ONE of --all, --keep or --older-than — two selectors do not combine, and guessing which one wins would delete on a rule you did not write")
		return int(fault.Usage)
	}

	now := time.Now()
	rep := cleanReport{SchemaVersion: 1, DryRun: *dryRun, Selector: selectorLabel(sel)}
	failed := 0
	for _, component := range cleanComponents {
		for _, root := range localstate.CleanTargets(component) {
			loc, err := localstate.CleanRuns(root, component, sel, *dryRun, now)
			if err != nil {
				fmt.Fprintf(errw, "aimesh clean: %v\n", err)
				return int(fault.Internal)
			}
			// In a dry run the selected runs are the ones that would be removed.
			removed, freed := loc.Selected()
			total, _ := loc.Total()
			rep.RemovedRuns += removed
			rep.FreedBytes += freed
			rep.RemainingRuns += total - removed
			failed += loc.Failed()
			rep.Locations = append(rep.Locations, projectLocation(loc))
		}
	}

	code := int(fault.OK)
	if failed > 0 {
		code = int(fault.Internal)
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(errw, "aimesh clean:", err)
			return int(fault.Internal)
		}
		return code
	}
	printClean(out, rep, sel)
	if failed > 0 {
		fmt.Fprintf(errw, "aimesh clean: %d run(s) could not be removed\n", failed)
	}
	return code
}

func projectLocation(loc localstate.CleanLocation) cleanLocation {
	o := cleanLocation{Root: loc.Root, Component: loc.Component, Exists: loc.Exists, Runs: []cleanRt{}}
	for _, r := range loc.Runs {
		row := cleanRt{Name: r.Name, Bytes: r.Bytes, Removed: r.Removed, Skipped: r.Skipped, Error: r.Error}
		if !r.Modified.IsZero() {
			row.Modified = r.Modified.UTC().Format(time.RFC3339)
		}
		o.Runs = append(o.Runs, row)
	}
	return o
}

func selectorCount(s localstate.CleanSelector) int {
	n := 0
	for _, set := range []bool{s.All, s.Keep > 0, s.OlderThan > 0} {
		if set {
			n++
		}
	}
	return n
}

func selectorLabel(s localstate.CleanSelector) string {
	switch {
	case s.All:
		return "all"
	case s.Keep > 0:
		return "keep " + strconv.Itoa(s.Keep)
	case s.OlderThan > 0:
		return "older than " + s.OlderThan.String()
	default:
		return "" // inventory
	}
}

// maxCleanDays is the largest day count a time.Duration can hold.
const maxCleanDays = int64(math.MaxInt64 / int64(24*time.Hour))

// parseCleanDuration accepts a positive Go duration or a positive day count such as 7d.
func parseCleanDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseInt(days, 10, 64)
		if err != nil || n <= 0 || n > maxCleanDays {
			return 0, fmt.Errorf("invalid --older-than %q (want a day count like 7d, or a Go duration like 168h)", raw)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid --older-than %q (want a day count like 7d, or a Go duration like 168h)", raw)
	}
	return d, nil
}

// printClean renders the human report. Without a selector it lists the inventory and the ways to
// select runs for removal.
func printClean(w io.Writer, rep cleanReport, sel localstate.CleanSelector) {
	for _, loc := range rep.Locations {
		if !loc.Exists {
			fmt.Fprintf(w, "%s (%s): no runs directory\n", loc.Root, loc.Component)
			continue
		}
		count, bytes := 0, int64(0)
		for _, r := range loc.Runs {
			if r.Skipped == localstate.SkipNotADirectory {
				continue
			}
			count++
			bytes += r.Bytes
		}
		fmt.Fprintf(w, "%s (%s): %d run(s), %s\n", loc.Root, loc.Component, count, humanBytes(bytes))
		for _, r := range loc.Runs {
			switch {
			case r.Removed:
				fmt.Fprintf(w, "  removed  %-28s %s\n", r.Name, humanBytes(r.Bytes))
			case rep.DryRun && r.Skipped == "":
				fmt.Fprintf(w, "  WOULD REMOVE %-24s %s\n", r.Name, humanBytes(r.Bytes))
			case r.Skipped == localstate.SkipInProgress:
				fmt.Fprintf(w, "  kept     %-28s %s — modified within the last %s, so it may be a run in progress\n",
					r.Name, humanBytes(r.Bytes), localstate.CleanGrace)
			case r.Skipped == localstate.SkipActive:
				fmt.Fprintf(w, "  kept     %-28s %s — marked as a run in progress and modified within the last %s\n",
					r.Name, humanBytes(r.Bytes), localstate.ActiveRunGrace)
			case r.Skipped == localstate.SkipRemoveFailed:
				fmt.Fprintf(w, "  FAILED   %-28s %s — could not be removed: %s\n", r.Name, humanBytes(r.Bytes), r.Error)
			case r.Skipped == localstate.SkipNotADirectory:
				fmt.Fprintf(w, "  ignored  %-28s (not a run directory)\n", r.Name)
			}
		}
	}
	if !sel.Selective() {
		fmt.Fprintln(w, "\nNothing was removed: no selector was given, and this command does not choose a retention")
		fmt.Fprintln(w, "policy for you — a run directory holds that run's findings, decisions, patch and, for an")
		fmt.Fprintln(w, "apply, its undo. Select with one of:")
		fmt.Fprintln(w, "  --keep <n>          keep the n most recent runs per location")
		fmt.Fprintln(w, "  --older-than 7d     remove runs older than a day count or a Go duration")
		fmt.Fprintln(w, "  --all               remove every prior run")
		fmt.Fprintln(w, "Add --dry-run to any of them to see exactly what would go.")
		return
	}
	verb := "Removed"
	if rep.DryRun {
		verb = "Would remove"
	}
	fmt.Fprintf(w, "\n%s %d run(s), %s. %d remaining.\n", verb, rep.RemovedRuns, humanBytes(rep.FreedBytes), rep.RemainingRuns)
	fmt.Fprintln(w, "Run artifacts hold verbatim copies of everything the models were shown, so this frees disk")
	fmt.Fprintln(w, "and removes those copies. It cannot be undone.")
}

// humanBytes renders a size the way a person reads one.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for size := n / unit; size >= unit && exp < 3; size /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}
