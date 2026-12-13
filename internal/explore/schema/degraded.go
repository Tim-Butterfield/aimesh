package schema

// This file holds the degraded terminal artifact, emitted when the collator becomes unavailable after the
// fan-out or an identity halt fires. The blind round-1 responses are still valid, so the run still ends
// with a result. Its shape depends on the mode's space class:
//
//   - Emergent-space modes (map, synthesize, catalog), where explorers author the candidates, get the
//     raw attributed envelopes plus a mechanical claim index with no grouping, labeled uncollated.
//     Grouping free-form claims would be unrecorded entity resolution.
//   - Fixed-space modes (compare, forecast), where the options are declared, get a register grouped by
//     the exact value of the declared key field, which involves no judgment.

import (
	"encoding/json"
	"fmt"
	"sort"
)

// ModeClass is a mode's space class, which selects its degraded terminal artifact. It is set on the
// ModeSpec.
type ModeClass string

const (
	// EmergentSpace means explorers author the candidates, so grouping across explorers is entity
	// resolution and happens only through the recorded canonicalization ledger.
	EmergentSpace ModeClass = "emergent_space"
	// FixedSpace means the options are declared up front, so grouping by an exact declared value is
	// mechanical.
	FixedSpace ModeClass = "fixed_space"
)

// UncollatedLabel is the label on an emergent-space degraded artifact, stating that no entity resolution
// was performed.
const UncollatedLabel = "uncollated — no entity resolution performed"

// DegradedReason records why the degraded path ran.
type DegradedReason string

// The reasons a run ends with a degraded artifact.
const (
	DegradedCollatorUnavailable DegradedReason = "collator_unavailable_after_fanout"
	DegradedIdentityHalt        DegradedReason = "identity_halt"
	// DegradedModelUnavailable: a seat's executor refused the call because it does not offer the
	// requested model. No other model was run in its place.
	DegradedModelUnavailable DegradedReason = "model_unavailable"
	// DegradedTurnTimeout: the run's turn budget ran out after the fan-out.
	DegradedTurnTimeout DegradedReason = "turn_timeout"
)

// TypedClaim is one entry of the emergent-space claim index: a single field value exactly as one explorer
// wrote it, attributed to its envelope. Entries are never merged, deduplicated, ranked or clustered.
type TypedClaim struct {
	EnvelopeRef string           `json:"envelopeRef"`
	Explorer    ExplorerIdentity `json:"explorer"`
	Field       string           `json:"field"`
	Value       string           `json:"value"`
	Index       int              `json:"index"` // position within a repeated field (0 for a scalar)
}

// RegisterEntry is one row of a fixed-space degraded register: an exact value of the mode's declared key
// field and every explorer that reported it, with that explorer's full response. KeyType is empty for a
// string value and otherwise names the value's JSON type (Key is then its JSON encoding) or the shape of an
// envelope without a value, so values of different types never share a row.
type RegisterEntry struct {
	Key       string             `json:"key"`
	KeyType   string             `json:"keyType,omitempty"`
	Positions []RegisterPosition `json:"positions"`
}

// Register key types for a value that is not a string (see RegisterEntry.KeyType).
const (
	KeyTypeNumber     = "number"
	KeyTypeBoolean    = "boolean"
	KeyTypeObject     = "object"
	KeyTypeArray      = "array"       // an array nested inside the key field's array
	KeyTypeNull       = "null"        // the field is present with a JSON null
	KeyTypeMissing    = "missing"     // the envelope has no such field
	KeyTypeEmptyArray = "empty_array" // the field is an array with no elements
)

// RegisterPosition is one explorer's attributed row within a fixed-space register entry.
type RegisterPosition struct {
	Explorer    ExplorerIdentity `json:"explorer"`
	EnvelopeRef string           `json:"envelopeRef"`
	Response    map[string]any   `json:"response"`
}

// DegradedOutput is the terminal artifact of a degraded run. It satisfies the mode package's ModeOutput
// contract, so surfaces render it like any other result. ClaimIndex is set for emergent-space modes and
// Register for fixed-space modes.
type DegradedOutput struct {
	Class      ModeClass       `json:"class"`
	Mode       string          `json:"mode"`
	Reason     DegradedReason  `json:"reason"`
	Detail     string          `json:"detail"`
	Label      string          `json:"label"`
	Envelopes  []Envelope      `json:"envelopes"`            // the raw, attributed round-1 envelopes
	ClaimIndex []TypedClaim    `json:"claimIndex,omitempty"` // emergent-space only
	Register   []RegisterEntry `json:"register,omitempty"`   // fixed-space only
}

// Summary returns a one-line summary that names the degraded state, so it cannot be mistaken for a
// collation.
func (o DegradedOutput) Summary() string {
	switch o.Class {
	case FixedSpace:
		return fmt.Sprintf("DEGRADED (%s, %s): host register over %d envelope(s), %d key(s) — %s",
			o.Mode, o.Reason, len(o.Envelopes), len(o.Register), o.Detail)
	default:
		return fmt.Sprintf("DEGRADED (%s, %s): %s — %d raw attributed envelope(s), %d mechanical claim(s); %s",
			o.Mode, o.Reason, o.Label, len(o.Envelopes), len(o.ClaimIndex), o.Detail)
	}
}

// Degrade builds the degraded terminal artifact for a mode class from the round-1 envelopes. keyField is
// the fixed-space mode's declared key field and is ignored for emergent-space modes, whose artifact
// always carries UncollatedLabel.
func Degrade(class ModeClass, modeName string, reason DegradedReason, detail string, envelopes []Envelope, keyField string) DegradedOutput {
	out := DegradedOutput{
		Class: class, Mode: modeName, Reason: reason, Detail: detail,
		Envelopes: append([]Envelope(nil), envelopes...),
	}
	if class == FixedSpace {
		out.Register = hostRegister(envelopes, keyField)
		return out
	}
	out.Label = UncollatedLabel
	out.ClaimIndex = claimIndex(envelopes)
	return out
}

// claimIndex lists every response field value of every envelope as one attributed entry. Fields are
// visited in sorted order and repeated values in their written order, so the index is deterministic;
// non-string values are formatted with %v.
func claimIndex(envelopes []Envelope) []TypedClaim {
	var out []TypedClaim
	for _, env := range envelopes {
		names := make([]string, 0, len(env.Response))
		for name := range env.Response {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			switch v := env.Response[name].(type) {
			case []any:
				for i, el := range v {
					out = append(out, TypedClaim{
						EnvelopeRef: EnvelopeRef(1, env.Order), Explorer: env.Identity,
						Field: name, Value: fmt.Sprintf("%v", el), Index: i,
					})
				}
			default:
				out = append(out, TypedClaim{
					EnvelopeRef: EnvelopeRef(1, env.Order), Explorer: env.Identity,
					Field: name, Value: fmt.Sprintf("%v", v),
				})
			}
		}
	}
	return out
}

// hostRegister groups the envelopes by the exact value of keyField and its JSON type, one row per value of
// a repeated field, sorted by key then type. An envelope whose field is missing, null or an empty array
// gets a row of that kind under the empty key, so none is dropped.
func hostRegister(envelopes []Envelope, keyField string) []RegisterEntry {
	type rowKey struct{ key, keyType string }
	byKey := map[rowKey][]RegisterPosition{}
	add := func(k rowKey, env Envelope) {
		byKey[k] = append(byKey[k], RegisterPosition{
			Explorer: env.Identity, EnvelopeRef: EnvelopeRef(1, env.Order), Response: env.Response,
		})
	}
	for _, env := range envelopes {
		v, present := env.Response[keyField]
		switch {
		case !present:
			add(rowKey{keyType: KeyTypeMissing}, env)
		case v == nil:
			add(rowKey{keyType: KeyTypeNull}, env)
		default:
			if arr, ok := v.([]any); ok {
				if len(arr) == 0 {
					add(rowKey{keyType: KeyTypeEmptyArray}, env)
				}
				for _, el := range arr {
					key, keyType := registerKey(el)
					add(rowKey{key, keyType}, env)
				}
				continue
			}
			key, keyType := registerKey(v)
			add(rowKey{key, keyType}, env)
		}
	}
	keys := make([]rowKey, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].key != keys[j].key {
			return keys[i].key < keys[j].key
		}
		return keys[i].keyType < keys[j].keyType
	})
	out := make([]RegisterEntry, 0, len(keys))
	for _, k := range keys {
		out = append(out, RegisterEntry{Key: k.key, KeyType: k.keyType, Positions: byKey[k]})
	}
	return out
}

// registerKey returns a register row's key and key type for one value: a string as itself with an empty
// type, anything else as its JSON encoding with its JSON type.
func registerKey(v any) (key, keyType string) {
	switch t := v.(type) {
	case string:
		return t, ""
	case nil:
		return "", KeyTypeNull
	case bool:
		keyType = KeyTypeBoolean
	case float64, json.Number, int, int64:
		keyType = KeyTypeNumber
	case []any:
		keyType = KeyTypeArray
	default:
		keyType = KeyTypeObject
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v), keyType
	}
	return string(b), keyType
}
