package identity

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Tim-Butterfield/modelcall/shell"
)

// DevinAdapter is the adapter whose model identifier encodes the reasoning effort.
const DevinAdapter = "devin-cli"

// CheckDevinSeat validates a devin-cli seat's model and effort before any call, on every surface. A
// model with no space is a CLI slug that already encodes its effort, so a separate effort is refused
// rather than appended a second time; a display name (containing a space) must render with
// shell.RenderDevinModel. It returns a plain error for the caller to classify.
func CheckDevinSeat(model, effort string) error {
	m := strings.TrimSpace(model)
	if m == "" {
		return errors.New(`devin-cli needs a model: a display name such as "Claude Opus 4.8" or a CLI slug such as "claude-opus-4-8-medium"`)
	}
	if !strings.Contains(m, " ") {
		if strings.TrimSpace(effort) != "" {
			return fmt.Errorf(`devin-cli model %q is a CLI slug that already encodes its effort; omit effort, or name the display model (e.g. "Claude Opus 4.8") with a separate effort`, m)
		}
		return nil
	}
	_, err := shell.RenderDevinModel(m, effort)
	return err
}

// DevinSelector returns the `--model` selector the devin-cli recipe sends for a model and effort: a
// display name or any model given an effort renders through shell.RenderDevinModel, and a space-free
// model with no effort is a slug sent verbatim. Two seats with the same selector make the same call, so
// a panel's duplicate check compares selectors. ok is false when the pair does not render.
func DevinSelector(model, effort string) (selector string, ok bool) {
	m, e := strings.TrimSpace(model), strings.TrimSpace(effort)
	if !strings.Contains(m, " ") && e == "" {
		return m, m != ""
	}
	s, err := shell.RenderDevinModel(m, e)
	if err != nil {
		return "", false
	}
	return s, true
}
