package schema

import "testing"

// A string score is used only when it parses to a finite number; "NaN" and "Inf" are not scores.
func TestNumericValue_RejectsNonFinite(t *testing.T) {
	for _, s := range []string{"NaN", "nan", "inf", "+Inf", "-Infinity", " Infinity "} {
		if _, ok := numericValue(s); ok {
			t.Errorf("numericValue(%q) accepted a non-finite value", s)
		}
	}
	if v, ok := numericValue(" 7.5 "); !ok || v != 7.5 {
		t.Errorf("numericValue(\" 7.5 \") = %v, %v; want 7.5, true", v, ok)
	}
}
