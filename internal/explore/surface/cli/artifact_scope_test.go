package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
)

// A typed --artifact is judged by the scope resolver: a read-denylisted file is refused as a containment
// fault, never read and sent to a provider.
func TestReadArtifact_DenylistedPathIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(p, []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	got, err := readArtifact(p, strings.NewReader(""))
	if err == nil {
		t.Fatalf("a .env artifact must be refused, got %q", got)
	}
	if fault.CodeOf(err) != fault.Containment {
		t.Errorf("code = %d, want containment (%d): %v", fault.CodeOf(err), fault.Containment, err)
	}
}

// Only a regular file is read as an artifact; a directory is refused rather than read.
func TestReadArtifact_NonRegularIsRefused(t *testing.T) {
	if _, err := readArtifact(t.TempDir(), strings.NewReader("")); err == nil {
		t.Fatal("a directory must be refused as an artifact")
	}
}

// A regular file is read, and one over the limit is refused without reading all of it into memory.
func TestReadArtifact_RegularFileAndLimit(t *testing.T) {
	dir := t.TempDir()
	ok := filepath.Join(dir, "design.md")
	if err := os.WriteFile(ok, []byte("the design"), 0o600); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if got, err := readArtifact(ok, strings.NewReader("")); err != nil || got != "the design" {
		t.Fatalf("readArtifact = %q, %v", got, err)
	}
	big := filepath.Join(dir, "big.md")
	if err := os.WriteFile(big, make([]byte, maxArtifactBytes+10), 0o600); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if _, err := readArtifact(big, strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("an oversized artifact must be refused by the limit, got %v", err)
	}
}
