package acp

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// Inline-workspace bounds, shared with the MCP surface so both admit the same content. Inline content
// is caller-authored and written to disk, so it is bounded per entry, in total and in count.
const (
	MaxInlineEntries    = 200
	MaxInlineEntryBytes = 256 << 10
	MaxInlineTotalBytes = 768 << 10
)

// MaterializeInline writes caller-supplied content to a new temp directory named by pattern (see
// os.MkdirTemp) and returns its path. The content must be within the inline bounds, and each path must
// be workspace-relative and not excluded under the call's workspace overrides; on any violation nothing
// is left behind and an error is returned. The caller removes the directory when done.
func MaterializeInline(files map[string]string, pattern string, exclusions workspace.Overrides) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("inlineWorkspace is empty")
	}
	if len(files) > MaxInlineEntries {
		return "", fmt.Errorf("inlineWorkspace has %d entries, exceeding the limit of %d", len(files), MaxInlineEntries)
	}
	total := 0
	for rel, content := range files {
		if len(content) > MaxInlineEntryBytes {
			return "", fmt.Errorf("entry %q is %d bytes, exceeding the per-file limit of %d", rel, len(content), MaxInlineEntryBytes)
		}
		total += len(content)
	}
	if total > MaxInlineTotalBytes {
		return "", fmt.Errorf("inlineWorkspace is %d bytes in total, exceeding the limit of %d", total, MaxInlineTotalBytes)
	}
	dir, err := os.MkdirTemp("", pattern)
	if err != nil {
		return "", err
	}
	for rel, content := range files {
		clean := filepath.Clean(rel)
		// SafeRel is the shared path-safety check used by workspace access too.
		if !workspace.SafeRel(rel) {
			os.RemoveAll(dir)
			return "", fmt.Errorf("unsafe path %q (entries must be relative and stay inside the workspace)", rel)
		}
		if exclusions.Excluded(clean) {
			os.RemoveAll(dir)
			return "", fmt.Errorf("excluded path %q", rel)
		}
		dst := filepath.Join(dir, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			os.RemoveAll(dir)
			return "", err
		}
	}
	return dir, nil
}
