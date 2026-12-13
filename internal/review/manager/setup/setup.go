// Package setup configures reviewmesh: it writes the selected-scope config and shared adapter paths,
// runs the interactive setup wizard, guides doctor repairs, and provides read projections of the
// resolved config. It never writes secrets.
package setup

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	esetup "github.com/Tim-Butterfield/aimesh/internal/review/engine/setup"
	"github.com/Tim-Butterfield/aimesh/internal/review/utility/doctor"
	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/httpapi"
)

// Manager owns setup and repair. It writes only the config store, never secrets, and exposes read
// projections of the resolved config (see views.go).
type Manager struct {
	Adapters map[string]modelcall.Adapter
	Out      io.Writer
	// Cfg, Layers and ArtifactDir are the read state for the projections in views.go.
	Cfg         config.Config
	Layers      config.Layers
	ArtifactDir string
	// WriteScope selects the config layer mutations write to: empty or "user" for the user config,
	// "project" for this folder's project config. A project scope without a project config is blocked.
	WriteScope string
}

// Result reports what setup or repair did.
type Result struct {
	// ConfigWritten reports that a file was written: config.yaml, the shared adapters.yaml, or both.
	ConfigWritten bool
	// Path is the config file written, or the shared adapters.yaml when that was the only write.
	Path string
	// AdaptersPath is the shared adapters.yaml the setup wizard recorded binary paths in, when it did.
	AdaptersPath string
	Backup       string // path of the pre-write backup, when one was taken (model-key cleanup)
	Messages     []string
	// Conflict is set, and ConfigWritten stays false, when EditProfileLane's choice would overwrite a
	// different existing catalog entry and Replace was not passed.
	Conflict *SavedModelConflict
}

func (m *Manager) log(msg string) {
	if m.Out != nil {
		fmt.Fprintln(m.Out, msg)
	}
}

// engine returns the pure SetupEngine (stateless) the manager delegates planning to.
func (m *Manager) engine() *esetup.Engine { return esetup.New() }

// targetConfigPath returns the config file under baseDir to write: an existing discovered config if
// present, else config.yaml, so a new config.yaml never shadows an existing config.json.
func targetConfigPath(baseDir string) string {
	if p := config.DiscoverProjectConfig(baseDir); p != "" {
		return p
	}
	return config.ProjectConfigPath(baseDir)
}

// Setup creates the config file under baseDir unless a config already exists. With a non-nil ask it
// confirms first. The file holds only `schemaVersion`: the shipped seed supplies every default from
// the layer below, so a later release's defaults are never masked by a stale copy. It never writes
// secrets.
func (m *Manager) Setup(baseDir string, ask review.Prompter) (Result, error) {
	path := targetConfigPath(baseDir)

	m.log(fmt.Sprintf("Detected runnable adapters: %v", m.availableAdapters()))
	m.log(fmt.Sprintf("Real adapters (%s) need their own CLI installed and authenticated, or a hosted API's key; they are not configured by this step.", strings.Join(m.configurableNames(), ", ")))
	m.log("Note: aimesh never stores secrets in config — authentication stays with each adapter's CLI.")

	return m.writeConfigIfAbsent(path, config.ConfigPatch{}, ask, "default profile: default (unconfigured — configure its lanes or copy a ready-made profile)", esetup.SetupKindDefault)
}

// availableAdapters returns the sorted names of registered adapters that report available. It makes
// no model call.
func (m *Manager) availableAdapters() []string {
	avail := make([]string, 0, len(m.Adapters))
	for name, a := range m.Adapters {
		if ok, _ := a.Available(); ok {
			avail = append(avail, name)
		}
	}
	sort.Strings(avail)
	return avail
}

// SetupWizard runs interactive setup: it picks a profile to configure, records validated adapter
// binary paths, optionally chooses an adapter and catalog model for each lane and reviewer seat, shows
// a summary, and writes only after confirmation. An existing config is patched with unrelated fields
// preserved; a new one holds only the choices, so the shipped seed keeps supplying every default.
// defaultProfile is never changed. With a nil Prompter it prints guidance and returns
// a usage error.
func (m *Manager) SetupWizard(baseDir string, ask review.Prompter) (Result, error) {
	var res Result
	if ask == nil {
		m.log("Interactive setup needs a terminal. Run `aimesh review setup` for non-interactive defaults, or `aimesh review setup --adapter <name> --path <path>` to record an adapter binary path.")
		return res, fault.New(fault.Usage, "interactive setup requires a terminal (no prompter)")
	}
	path := targetConfigPath(baseDir)
	_, statErr := os.Stat(path)
	exists := statErr == nil

	m.log(fmt.Sprintf("Detected runnable adapters: %v", m.availableAdapters()))
	m.log("Authentication stays with each adapter's own CLI; aimesh never stores secrets.")

	// Strict-load an existing config so a malformed file is refused rather than overwritten.
	var cfg config.Config
	if exists {
		loaded, err := config.Load(path)
		if err != nil {
			return res, err
		}
		cfg = loaded
		m.log("Updating existing config at " + path + " (unrelated settings preserved).")
	} else {
		cfg = config.Default()
	}

	// 1. Choose the profile to configure. This never writes defaultProfile: the default profile is the
	// profile named `default`.
	profiles := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		// Never offer the hidden test profile.
		if config.IsHiddenProfile(name) {
			continue
		}
		profiles = append(profiles, name)
	}
	sort.Strings(profiles)
	chosenProfile := "default"
	if _, ok := cfg.Profiles[chosenProfile]; !ok && len(profiles) > 0 {
		chosenProfile = profiles[0]
	}
	if len(profiles) > 0 {
		if sel := ask.Choose("Which profile do you want to configure?", profiles); sel >= 0 && sel < len(profiles) {
			chosenProfile = profiles[sel]
		}
	}

	// 2. Record adapter binary paths, validating each first.
	paths := map[string]string{}
	cfgNames := m.configurableNames()
	for len(cfgNames) > 0 && ask.Confirm("Record a binary path for an adapter?") {
		sel := ask.Choose("Which adapter?", cfgNames)
		if sel < 0 || sel >= len(cfgNames) {
			m.log("  No adapter selected; skipping.")
			continue
		}
		name := cfgNames[sel]
		p := ask.AskPath("Full path to the " + name + " binary:")
		if err := validateBinaryPath(p); err != nil {
			m.log("  Rejected: " + err.Error() + " — not recorded.")
			continue
		}
		// Stored absolute: the check above resolved p against this directory, and a later run resolves a
		// saved path from wherever it runs.
		paths[name] = absPath(p)
		m.log("  Will set adapters." + name + ".path = " + paths[name])
	}
	pathNames := make([]string, 0, len(paths))
	for name := range paths {
		pathNames = append(pathNames, name)
	}
	sort.Strings(pathNames)

	// 3. Offer an adapter and model for each of the chosen profile's lanes and reviewer seats (see
	// chooseSeat). A catalog entry sets the model and its effort together.
	var laneChoices []esetup.LaneChoice
	var panel []config.Lane // the edited `reviewers` panel, when a seat changed
	var parts []string      // the lane-model summary
	if prof, ok := cfg.Profiles[chosenProfile]; ok {
		roles := make([]string, 0, len(prof.Lanes))
		for r := range prof.Lanes {
			roles = append(roles, r)
		}
		sort.Strings(roles)
		for _, role := range roles {
			adapter, model, ok := m.chooseSeat(cfg, ask, fmt.Sprintf("the %q lane", role), prof.Lanes[role])
			if !ok {
				continue
			}
			laneChoices = append(laneChoices, esetup.LaneChoice{Role: role, Adapter: adapter, Model: model})
			parts = append(parts, role+"→"+model)
			m.log("  Will set profiles." + chosenProfile + ".lanes." + role + " = " + adapter + " / " + model)
		}
		// A profile with the `reviewers` spelling keeps its panel there, not in lanes.reviewer. The panel
		// is written whole, since it is an ordered list.
		edited := false
		seats := append([]config.Lane(nil), prof.Reviewers...)
		for i, seat := range seats {
			label := fmt.Sprintf("reviewer seat %d of %d", i+1, len(seats))
			adapter, model, ok := m.chooseSeat(cfg, ask, label, seat)
			if !ok {
				continue
			}
			seats[i].Adapter, seats[i].Model = adapter, model
			edited = true
			parts = append(parts, config.SeatID(i)+"→"+model)
			m.log(fmt.Sprintf("  Will set profiles.%s.reviewers[%d] = %s / %s", chosenProfile, i, adapter, model))
		}
		if edited {
			if a, b, dup := duplicateSeats(seats); dup {
				return res, fault.New(fault.Usage, fmt.Sprintf("reviewer seats %d and %d would be the same (adapter, model) — an identical seat adds no independent vantage and would double-count as agreement; nothing was written", a+1, b+1)).
					WithReason("panel_duplicate_seat")
			}
			panel = seats
		}
	}

	// 4. Summarize, then 5. confirm before any write.
	summary := "(none)"
	if len(pathNames) > 0 {
		summary = strings.Join(pathNames, ", ")
	}
	modelSummary := "(profile defaults)"
	if len(parts) > 0 {
		modelSummary = strings.Join(parts, ", ")
	}
	m.log("Summary: profile configured=" + chosenProfile + " (defaultProfile is not changed); adapter paths to record: " + summary + "; lane models: " + modelSummary)

	// config.yaml is written when it is new or a lane model was chosen; adapter paths go to the scope's
	// shared adapters.yaml. Resolve the shared target before confirming, so project scope outside a
	// repository blocks before anything is offered or written.
	writeConfig := !exists || len(laneChoices) > 0 || panel != nil
	var shared string
	if len(pathNames) > 0 {
		s, err := m.sharedWriteTarget()
		if err != nil {
			return res, err
		}
		shared = s
	}
	var targets []string
	if writeConfig {
		targets = append(targets, path)
	}
	if shared != "" {
		targets = append(targets, shared)
	}
	if len(targets) == 0 {
		m.log("Nothing to change; nothing was written.")
		res.Messages = append(res.Messages, "nothing to change")
		return res, nil
	}
	if !ask.Confirm("Write this configuration to " + strings.Join(targets, " and ") + "?") {
		m.log("Cancelled; nothing was written.")
		res.Messages = append(res.Messages, "cancelled")
		return res, nil
	}

	// 6. Write lane models to config.yaml, creating the file when absent.
	if writeConfig {
		patch, err := m.engine().PlanLaneChoices(chosenProfile, laneChoices)
		if err != nil {
			return res, err
		}
		if panel != nil {
			patch.Ops = append(patch.Ops, config.SetOp{Path: []string{"profiles", chosenProfile, "reviewers"}, Value: panelValue(panel)})
		}
		if exists {
			err = config.ApplyPatchToFile(path, patch)
		} else {
			// A new file holds only the choices; the seed supplies the rest. It is never written over a
			// file another writer created after the check above.
			err = config.CreateFromPatch(path, patch)
			if errors.Is(err, fs.ErrExist) {
				return res, fault.Wrap(fault.Config, fmt.Sprintf("a config was created at %s while the wizard ran; nothing was written — re-run the wizard to update it", path), err).
					WithReason("config_exists")
			}
		}
		if err != nil {
			return res, err
		}
		res.ConfigWritten, res.Path = true, path
		res.Messages = append(res.Messages, "wrote "+path)
		m.log("Wrote " + path + " (configured profile " + chosenProfile + "; defaultProfile unchanged; no secrets).")
	}

	// Shared adapters.yaml. When config.yaml was written first, a failure here is reported as partial.
	for _, name := range pathNames {
		if err := config.SetSharedAdapterPath(shared, name, paths[name]); err != nil {
			if writeConfig {
				return res, fmt.Errorf("config written to %s, but recording adapters.%s.path in %s failed: %w", path, name, shared, err)
			}
			return res, fmt.Errorf("recording adapters.%s.path in %s failed: %w", name, shared, err)
		}
		res.ConfigWritten = true
	}
	if len(pathNames) > 0 {
		res.AdaptersPath = shared
		if res.Path == "" {
			res.Path = shared
		}
		res.Messages = append(res.Messages, fmt.Sprintf("recorded %d adapter path(s) in %s", len(pathNames), shared))
		m.log(fmt.Sprintf("Recorded %d adapter path(s) in %s (no secrets).", len(pathNames), shared))
	}
	return res, nil
}

// LocalOllamaProfile is the example profile `setup --profile` can add to a config.
const LocalOllamaProfile = "fully-local-ollama"

// SetupLocalOllama adds the fully-local-ollama profile to the selected-scope config, using modelTag
// (typically REVIEWMESH_OLLAMA_MODEL) as the `ollama-local` model. With no config it writes the seed
// plus the profile; with an existing config it patches the profile in through the config store,
// preserving every other setting, and refuses when that file already defines the profile. An empty tag
// still adds a usable profile and recommends setting one. The `default` profile remains the default.
func (m *Manager) SetupLocalOllama(baseDir, modelTag string, ask review.Prompter) (Result, error) {
	path := targetConfigPath(baseDir)
	// fully-local-ollama is an example profile, not part of the seed, so add it here.
	prof, ok := config.ExampleProfile(LocalOllamaProfile)
	if !ok {
		return Result{}, fault.New(fault.Internal, "the "+LocalOllamaProfile+" example profile is not defined")
	}
	if modelTag == "" {
		m.log("No Ollama model tag provided. Set REVIEWMESH_OLLAMA_MODEL or edit modelCatalog.ollama-local.adapters.ollama.modelArg in the written config (pick a tag from `ollama list`).")
	} else {
		m.log("Configuring " + LocalOllamaProfile + " with model tag: " + modelTag)
	}
	m.log("Note: the `default` profile ships unconfigured and remains the default; no cloud adapter is selected. Run with --profile " + LocalOllamaProfile + " to use Ollama.")

	var res Result
	patch, err := m.engine().PlanAddProfile(LocalOllamaProfile, prof, modelTag)
	if err != nil {
		return res, err
	}
	if _, statErr := os.Stat(path); statErr != nil {
		// A new file holds only the profile and the model tag; the seed supplies the rest.
		return m.writeConfigIfAbsent(path, patch, ask, LocalOllamaProfile+" available; default profile: "+config.Default().DefaultProfile, esetup.SetupKindFullyLocalOllama)
	}

	// An existing config: add the profile without touching anything else. A malformed file is refused
	// by the strict load rather than overwritten.
	raw, err := config.LoadRawMap(path)
	if err != nil {
		return res, err
	}
	if profiles, _ := raw["profiles"].(map[string]any); profiles != nil {
		if _, exists := profiles[LocalOllamaProfile]; exists {
			return res, fault.New(fault.Config, fmt.Sprintf("%s already defines profile %q; nothing was written — edit it there, or run with --profile %s", path, LocalOllamaProfile, LocalOllamaProfile)).
				WithReason("profile_exists")
		}
	}
	if ask != nil && !ask.Confirm(fmt.Sprintf("Add profile %s to %s?", LocalOllamaProfile, path)) {
		m.log("Cancelled; nothing was written.")
		res.Messages = append(res.Messages, "cancelled")
		return res, nil
	}
	if err := config.ApplyPatchToFile(path, patch); err != nil {
		return res, err
	}
	res.ConfigWritten, res.Path = true, path
	res.Messages = append(res.Messages, "added profile "+LocalOllamaProfile+" to "+path)
	m.log("Added profile " + LocalOllamaProfile + " to " + path + " (other settings preserved; no secrets).")
	return res, nil
}

// SetAdapterPath records an adapter's binary path in the write scope's shared adapters.yaml, preserving
// other entries. It validates the name and path before writing and writes no secrets. The target comes
// from WriteScope; baseDir is unused.
func (m *Manager) SetAdapterPath(baseDir, name, binPath string) (Result, error) {
	_ = baseDir // the target is scope-anchored
	if _, acp := m.Layers.ACPInstances[name]; acp {
		return Result{}, fault.New(fault.Usage, fmt.Sprintf(
			"%q is an ACP adapter, which launches from the path saved with it; re-save it with `aimesh review setup --acp add --name %s --path <bin>` to change that path", name, name))
	}
	if err := m.engine().ValidateAdapterForPathCapture(name, m.configurableNames()); err != nil {
		return Result{}, err
	}
	if err := validateBinaryPath(binPath); err != nil {
		return Result{}, err
	}
	return m.writeAdapterPathShared(name, absPath(binPath))
}

// PromoteUserToProject copies selected overrides from the user config into the project config under
// projectBaseDir: defaultProfile, plus adapter paths when includePaths is set. It preserves unrelated
// project fields, refuses a malformed project file, and writes no secrets. An interactive ask confirms
// after a summary; otherwise assumeYes is required, and without it nothing is written.
func (m *Manager) PromoteUserToProject(projectBaseDir string, includePaths, assumeYes bool, ask review.Prompter) (Result, error) {
	var res Result
	userPath := config.DiscoverUserConfig()
	if userPath == "" {
		return res, fault.New(fault.Config, "no user/global config found to promote from (run `aimesh review setup` first)")
	}
	userRaw, err := config.LoadRawMap(userPath)
	if err != nil {
		return res, err
	}
	patch := m.engine().PlanPromotion(userRaw) // defaultProfile into the project config.yaml
	// Adapter paths are copied between shared adapters files only when requested.
	var pathNames []string
	if includePaths {
		if userShared, serr := config.SharedUserLocationsPath(); serr == nil {
			pathNames = config.SharedAdapterNames(userShared)
		}
	}
	if len(patch.Ops) == 0 && len(pathNames) == 0 {
		hint := ""
		if !includePaths {
			hint = " (adapter binary paths are skipped unless you pass --include-adapter-paths)"
		}
		m.log("Nothing to promote from " + userPath + hint + ".")
		res.Messages = append(res.Messages, "nothing to promote")
		return res, nil
	}
	m.log("Promote from " + userPath + " into the project config:")
	for _, op := range patch.Ops {
		m.log(fmt.Sprintf("  %s = %v", strings.Join(op.Path, "."), op.Value))
	}
	for _, n := range pathNames {
		m.log("  adapters." + n + ".path → project .aimesh/adapters.yaml")
	}
	if ask != nil {
		if !ask.Confirm("Write these settings into the project config?") {
			m.log("Cancelled; nothing was written.")
			res.Messages = append(res.Messages, "cancelled")
			return res, nil
		}
	} else if !assumeYes {
		m.log("Nothing written. Re-run with --yes to promote (or --interactive to confirm).")
		return res, fault.New(fault.Usage, "promotion needs --yes (non-interactive) or --interactive")
	}
	// Resolve the project shared target before any write, so a missing repository blocks cleanly.
	var projShared string
	if len(pathNames) > 0 {
		s, ok := config.SharedProjectLocationsPath(projectBaseDir)
		if !ok {
			return res, fault.New(fault.Usage, "this folder is not inside a repository, so there is no project scope for adapter paths — run `aimesh init` in the repo root first, or promote without --include-adapter-paths")
		}
		projShared = s
	}
	projPath := targetConfigPath(projectBaseDir)
	var written []string
	if len(patch.Ops) > 0 {
		if err := config.ApplyPatchToFile(projPath, patch); err != nil {
			return res, err
		}
		// Recorded as soon as it happens, so a later failure still reports this write.
		res.ConfigWritten, res.Path = true, projPath
		written = append(written, projPath)
		res.Messages = append(res.Messages, "promoted into "+projPath)
	}
	if len(pathNames) > 0 {
		userShared, _ := config.SharedUserLocationsPath()
		copied, cerr := config.CopySharedAdapterPaths(userShared, projShared)
		if cerr != nil {
			if res.ConfigWritten {
				return res, fmt.Errorf("promoted config into %s, but copying adapter paths into %s failed: %w", projPath, projShared, cerr)
			}
			return res, fmt.Errorf("copying adapter paths into %s failed; nothing was written: %w", projShared, cerr)
		}
		res.ConfigWritten, res.AdaptersPath = true, projShared
		if res.Path == "" {
			res.Path = projShared
		}
		written = append(written, projShared)
		res.Messages = append(res.Messages, fmt.Sprintf("promoted %d adapter path(s) into %s", len(copied), projShared))
	}
	m.log("Promoted into " + strings.Join(written, " and ") + " (selected keys only; no secrets).")
	return res, nil
}

// ProjectPromotionPreview describes what PromoteUserToProject would write: the target path, whether a
// project config already exists, and the keys to write.
type ProjectPromotionPreview struct {
	TargetPath     string   `json:"targetPath"`
	Exists         bool     `json:"exists"`
	DefaultProfile string   `json:"defaultProfile,omitempty"`
	AdapterPaths   []string `json:"adapterPaths,omitempty"`
	Ops            int      `json:"ops"`
}

// detectHint returns the binary name to suggest in a repair command (for example "claude" for
// "claude-code"), falling back to the adapter name.
func (m *Manager) detectHint(name string) string {
	if a, ok := m.Adapters[name]; ok {
		if d, ok := a.(interface{ DetectName() string }); ok {
			return d.DetectName()
		}
	}
	return name
}

// configurableNames returns the sorted names of registered adapters that take a binary path: every one
// except `fake` and the hosted APIs.
func (m *Manager) configurableNames() []string {
	out := make([]string, 0, len(m.Adapters))
	for n := range m.Adapters {
		if m.isConfigurable(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// chooseSeat offers an adapter and model for one lane or reviewer seat, and reports the choice. A seat
// on `fake` is never offered. A seat with no adapter (the shipped `default` profile's lanes) is offered
// one first, from the registered adapters the catalog has a model for, then that adapter's models; a
// seat with an adapter is offered a model when its adapter has two or more catalog entries, or one and
// the seat names no model yet.
func (m *Manager) chooseSeat(cfg config.Config, ask review.Prompter, label string, seat config.Lane) (adapter, model string, ok bool) {
	adapter = seat.Adapter
	switch {
	case adapter == "fake":
		return "", "", false
	case adapter == "":
		candidates := m.seatAdapterCandidates(cfg)
		if len(candidates) == 0 {
			return "", "", false
		}
		if !ask.Confirm(fmt.Sprintf("%s has no adapter. Choose an adapter and model for it?", capitalize(label))) {
			return "", "", false
		}
		sel := ask.Choose(fmt.Sprintf("Adapter for %s?", label), candidates)
		if sel < 0 || sel >= len(candidates) {
			m.log("  No adapter selected; leaving it unconfigured.")
			return "", "", false
		}
		adapter = candidates[sel]
	default:
		keys := catalogKeysForAdapter(cfg, adapter)
		if len(keys) < 2 && (len(keys) == 0 || seat.Model != "") {
			return "", "", false
		}
		if !ask.Confirm(fmt.Sprintf("Choose the model for %s (%s)?", label, adapter)) {
			return "", "", false
		}
	}
	keys := catalogKeysForAdapter(cfg, adapter)
	labels := make([]string, len(keys))
	for i, k := range keys {
		labels[i] = catalogLabel(cfg, k)
	}
	sel := ask.Choose(fmt.Sprintf("Model for %s (%s)?", label, adapter), labels)
	if sel < 0 || sel >= len(keys) {
		m.log("  No model selected; keeping the profile's setting.")
		return "", "", false
	}
	return adapter, keys[sel], true
}

// seatAdapterCandidates returns the sorted adapters a seat with no adapter may be given: registered,
// enabled in the configuration, not `fake`, and with at least one catalog model.
func (m *Manager) seatAdapterCandidates(cfg config.Config) []string {
	var out []string
	for name, a := range cfg.Adapters {
		if name == "fake" || !a.IsEnabled() {
			continue
		}
		if _, registered := m.Adapters[name]; !registered {
			continue
		}
		if len(catalogKeysForAdapter(cfg, name)) == 0 {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// duplicateSeats reports the first two panel seats with the same (adapter, model).
func duplicateSeats(seats []config.Lane) (int, int, bool) {
	seen := map[[2]string]int{}
	for i, s := range seats {
		k := [2]string{s.Adapter, s.Model}
		if j, dup := seen[k]; dup {
			return j, i, true
		}
		seen[k] = i
	}
	return 0, 0, false
}

// panelValue renders a reviewer panel as the generic list a config patch writes, with the schema's
// field names.
func panelValue(seats []config.Lane) []any {
	out := make([]any, 0, len(seats))
	for _, s := range seats {
		seat := map[string]any{"execution": s.Execution, "model": s.Model}
		if s.Adapter != "" {
			seat["adapter"] = s.Adapter
		}
		out = append(out, seat)
	}
	return out
}

// catalogKeysForAdapter returns the sorted model-catalog keys whose entry supports the given
// adapter (has an `Adapters[adapter]` modelArg) — the selectable models for a lane on that
// adapter. Empty adapter → none.
func catalogKeysForAdapter(cfg config.Config, adapter string) []string {
	if adapter == "" {
		return nil
	}
	var keys []string
	for k, entry := range cfg.ModelCatalog {
		if _, ok := entry.Adapters[adapter]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// catalogLabel is the user-facing label for a catalog key: its DisplayName (falling back to
// the key), the effort tier when set, and the key for disambiguation.
func catalogLabel(cfg config.Config, key string) string {
	entry, ok := cfg.ModelCatalog[key]
	if !ok {
		return key
	}
	label := entry.DisplayName
	if label == "" {
		label = key
	}
	if entry.Effort != "" {
		label += " [" + entry.Effort + "]"
	}
	return label + " (" + key + ")"
}

// absPath returns p made absolute against the current directory, or p when that fails. A saved
// binary path is resolved later from whatever directory aimesh then runs in, so a relative one would
// name a different file.
func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// validateBinaryPath checks a configured adapter binary path: it must exist, not be a
// directory, and (on POSIX) be executable.
func validateBinaryPath(p string) error {
	if p == "" {
		return fault.New(fault.Usage, "a binary path is required (--path)")
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fault.New(fault.Config, fmt.Sprintf("path %q not found", p))
	}
	if fi.IsDir() {
		return fault.New(fault.Config, fmt.Sprintf("path %q is a directory, not a binary", p))
	}
	if runtime.GOOS != "windows" && fi.Mode()&0o111 == 0 {
		return fault.New(fault.Config, fmt.Sprintf("path %q is not executable", p))
	}
	return nil
}

// writeConfigIfAbsent creates path holding only patch's values unless a config already exists there
// (idempotent, never clobbers, including a file another writer creates meanwhile). Interactive callers
// confirm first.
func (m *Manager) writeConfigIfAbsent(path string, patch config.ConfigPatch, ask review.Prompter, label string, kind esetup.SetupKind) (Result, error) {
	var res Result
	preserved := func(reason string) (Result, error) {
		m.log("Existing config at " + path + " left unchanged (preserving your settings).")
		res.Path = path
		res.Messages = append(res.Messages, reason)
		return res, nil
	}
	// I/O fact (does a config already exist?) → pure decision (preserve vs write).
	_, statErr := os.Stat(path)
	if plan := m.engine().PlanInitialSetup(kind, esetup.ConfigPresence{Exists: statErr == nil}); !plan.ShouldWrite {
		return preserved(plan.Reason)
	}
	if ask != nil {
		if !ask.Confirm(fmt.Sprintf("Write config to %s?", path)) {
			m.log("Cancelled; nothing was written.")
			res.Messages = append(res.Messages, "cancelled")
			return res, nil
		}
	}
	if err := config.CreateFromPatch(path, patch); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Another writer created it after the check above; its file wins.
			return preserved("a config was created concurrently and left unchanged")
		}
		return res, err
	}
	res.ConfigWritten, res.Path = true, path
	res.Messages = append(res.Messages, "wrote "+path)
	m.log("Wrote " + path + " (" + label + ", no secrets).")
	return res, nil
}

// isConfigurable reports whether name is a registered, path-configurable adapter: anything except the
// built-in `fake`, the hosted APIs, which have no binary, and user-defined ACP instances, which launch
// from the path their own entry records (see SaveACPAdapter).
func (m *Manager) isConfigurable(name string) bool {
	if _, hosted := httpapi.Recipes()[name]; name == "fake" || hosted {
		return false
	}
	if _, acp := m.Layers.ACPInstances[name]; acp {
		return false
	}
	_, ok := m.Adapters[name]
	return ok
}

// Repair prints guidance for each failed doctor check, including the setup command for an adapter
// issue. With a non-nil ask it also offers to set a validated binary path for an adapter issue. Other
// issues, including authentication, are guidance only. With a nil Prompter it writes nothing.
func (m *Manager) Repair(baseDir string, rep doctor.Report, ask review.Prompter) Result {
	var res Result
	if rep.OK {
		m.log("doctor --fix: all checks pass; nothing to repair.")
		res.Messages = append(res.Messages, "nothing to fix")
		return res
	}
	_ = baseDir // an adapter path goes to the write scope's shared adapters file
	for _, c := range rep.Checks {
		if c.OK {
			continue
		}
		// Resolve the binary hint here; the engine maps the issue to guidance and a repair command.
		name, isAdapter := strings.CutPrefix(c.Name, "adapter: ")
		hint, keyEnv := "", ""
		if isAdapter {
			hint = m.detectHint(name)
			keyEnv = httpapi.Recipes()[name].KeyEnv
		}
		g := m.engine().RepairGuidance(esetup.RepairIssue{Name: c.Name, Detail: c.Detail, BinHint: hint, KeyEnv: keyEnv})
		m.log(g.Message)
		if g.Command != "" {
			m.log("  Fix: " + g.Command)
		}
		// For an adapter issue, offer to set the path now.
		if ask != nil && isAdapter && m.isConfigurable(name) {
			if ask.Confirm("Set a binary path for " + name + " now?") {
				p := ask.AskPath("Full path to the " + name + " binary:")
				// Binary paths are read only from the shared adapters file, so the repair writes there.
				if verr := validateBinaryPath(p); verr != nil {
					m.log("  Rejected: " + verr.Error() + " — not applied.")
				} else if wres, werr := m.writeAdapterPathShared(name, absPath(p)); werr != nil {
					m.log("  Write failed: " + werr.Error())
				} else {
					res.ConfigWritten = true
					res.Path = wres.Path
					res.Messages = append(res.Messages, "repaired adapters."+name+".path")
					m.log("  Applied: set adapters." + name + ".path in " + wres.Path)
					continue
				}
			}
		}
		res.Messages = append(res.Messages, c.Name)
	}
	if ask == nil {
		m.log("(non-interactive: printed guidance only; no changes made.)")
	}
	return res
}
