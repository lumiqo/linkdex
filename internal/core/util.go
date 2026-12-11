package core

import (
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

const stateDir = ".linkdex"

// BackupPath returns a per-key directory for saved originals.
func BackupPath(root, key string) string {
	h := sha1.Sum([]byte(key))
	return filepath.Join(root, stateDir, "backups", hex.EncodeToString(h[:])[:12])
}

// Rel returns a display-friendly path relative to root.
func Rel(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(r)
}

const (
	BlockBegin = "# linkdex:begin"
	BlockEnd   = "# linkdex:end"
)

// ReplaceBlock inserts or replaces the marker-delimited block in content.
func ReplaceBlock(content, body string) string {
	content = RemoveBlock(content)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if content != "" {
		content += "\n"
	}
	return content + BlockBegin + "\n" + body + BlockEnd + "\n"
}

// RemoveBlock strips the marker-delimited block from content.
func RemoveBlock(content string) string {
	s := strings.Index(content, BlockBegin)
	if s < 0 {
		return content
	}
	e := strings.Index(content[s:], BlockEnd)
	if e < 0 {
		return content
	}
	end := s + e + len(BlockEnd)
	if end < len(content) && content[end] == '\n' {
		end++
	}
	out := content[:s] + content[end:]
	return strings.TrimRight(out, "\n") + func() string {
		if strings.TrimSpace(out) == "" {
			return ""
		}
		return "\n"
	}()
}

// Exists reports whether a path exists (without following symlinks).
func Exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
