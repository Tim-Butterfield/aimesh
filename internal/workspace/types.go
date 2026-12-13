package workspace

// Edit is a structured, appliable change: one search/replace block in one file.
type Edit struct {
	File        string `json:"file"`
	Anchor      string `json:"anchor"` // exact pre-image to locate (whole file for a full replace)
	Replacement string `json:"replacement"`
	Occurrence  int    `json:"occurrence,omitempty"` // 1-based; 0 = all/unique
}

// HaltClass is the classification of a halted call (A–G adapter, M1–M6 mechanical).
type HaltClass string
