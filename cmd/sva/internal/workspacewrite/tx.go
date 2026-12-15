// Package workspacewrite provides locked, hash-verified, atomic Plan -> Apply file transactions.
package workspacewrite

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Servora-Kit/servora/cmd/sva/internal/output"
)

// OpKind describes a planned filesystem mutation.
type OpKind string

const (
	OpCreate OpKind = "create"
	OpUpdate OpKind = "update"
	OpDelete OpKind = "delete"
)

// Op represents one planned file operation relative to Plan.RootDir.
type Op struct {
	Path           string
	Kind           OpKind
	Content        []byte
	Mode           fs.FileMode
	Overwrite      bool
	ExpectedSHA256 string
}

// OpSummary is a serialization-friendly dry-run preview item.
type OpSummary struct {
	Path string `json:"path" yaml:"path"`
	Kind OpKind `json:"kind" yaml:"kind"`
}

// Plan holds an ordered set of file mutations applied atomically.
type Plan struct {
	RootDir string
	Ops     []Op
}

// Summaries returns preview entries for dry-run or JSON/YAML output.
func (p Plan) Summaries() []OpSummary {
	out := make([]OpSummary, 0, len(p.Ops))
	for _, op := range p.Ops {
		out = append(out, OpSummary{Path: op.Path, Kind: op.Kind})
	}
	return out
}

// SHA256Hex computes the lowercase hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var applyMu sync.Mutex

type backupRecord struct {
	absPath string
	existed bool
	content []byte
	mode    fs.FileMode
}

// Apply validates all preconditions up front, applies ops via atomic rename, and rolls back on failure.
func Apply(plan Plan) error {
	if strings.TrimSpace(plan.RootDir) == "" {
		return output.UsageError("workspace root directory is empty")
	}
	absRoot, err := filepath.Abs(plan.RootDir)
	if err != nil {
		return output.InternalError("resolve workspace root", err)
	}

	applyMu.Lock()
	defer applyMu.Unlock()

	rootExisted := dirExists(absRoot)
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return output.InternalError(fmt.Sprintf("create workspace root %s", absRoot), err)
	}

	lockPath := filepath.Join(absRoot, ".sva.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return output.ConflictError(fmt.Sprintf("workspace lock active at %s", lockPath))
		}
		return output.InternalError("acquire workspace lock", err)
	}
	_ = lockFile.Close()
	defer func() {
		_ = os.Remove(lockPath)
		if !rootExisted {
			_ = os.Remove(absRoot)
		}
	}()

	resolved := make([]struct {
		op      Op
		absPath string
		backup  backupRecord
	}, len(plan.Ops))

	// Phase 1: pre-flight validation and rollback snapshot before any disk write.
	for i, op := range plan.Ops {
		absPath, err := safeJoin(absRoot, op.Path)
		if err != nil {
			return err
		}
		st, statErr := os.Stat(absPath)
		existed := statErr == nil
		if statErr != nil && !os.IsNotExist(statErr) {
			return output.InternalError(fmt.Sprintf("stat %s", op.Path), statErr)
		}

		var rec backupRecord
		rec.absPath = absPath
		rec.existed = existed
		if existed {
			if st.IsDir() {
				return output.ConflictError(fmt.Sprintf("target path %s is a directory", op.Path))
			}
			raw, readErr := os.ReadFile(absPath)
			if readErr != nil {
				return output.InternalError(fmt.Sprintf("read existing %s", op.Path), readErr)
			}
			rec.content = raw
			rec.mode = st.Mode().Perm()
		}

		switch op.Kind {
		case OpCreate:
			if existed && !op.Overwrite {
				return output.ConflictError(fmt.Sprintf("target file already exists: %s", op.Path))
			}
		case OpUpdate:
			if !existed {
				return output.NotFoundError(fmt.Sprintf("cannot update missing file: %s", op.Path))
			}
			if op.ExpectedSHA256 != "" && SHA256Hex(rec.content) != op.ExpectedSHA256 {
				return output.ConflictError(fmt.Sprintf("file changed concurrently since planning: %s", op.Path))
			}
		case OpDelete:
			// Deleting a missing file is a safe no-op.
		default:
			return output.UsageError(fmt.Sprintf("unknown workspace op kind: %s", op.Kind))
		}

		resolved[i].op = op
		resolved[i].absPath = absPath
		resolved[i].backup = rec
	}

	// Phase 2: execute writes atomically and roll back all applied changes on failure.
	applied := make([]backupRecord, 0, len(resolved))
	createdDirs := make([]string, 0)
	rollback := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			rec := applied[i]
			if rec.existed {
				_ = os.MkdirAll(filepath.Dir(rec.absPath), 0o755)
				_ = writeAtomic(rec.absPath, rec.content, rec.mode)
			} else {
				_ = os.Remove(rec.absPath)
			}
		}
		for i := len(createdDirs) - 1; i >= 0; i-- {
			_ = os.Remove(createdDirs[i])
		}
	}

	for _, item := range resolved {
		switch item.op.Kind {
		case OpCreate, OpUpdate:
			parent := filepath.Dir(item.absPath)
			newDirs, err := mkdirAllTracked(absRoot, parent)
			if err != nil {
				rollback()
				return output.InternalError(fmt.Sprintf("create parent dir for %s", item.op.Path), err)
			}
			createdDirs = append(createdDirs, newDirs...)

			mode := item.op.Mode
			if mode == 0 {
				if item.backup.existed && item.backup.mode != 0 {
					mode = item.backup.mode
				} else {
					mode = 0o644
				}
			}
			if err := writeAtomic(item.absPath, item.op.Content, mode); err != nil {
				rollback()
				return output.InternalError(fmt.Sprintf("write %s", item.op.Path), err)
			}
			applied = append(applied, item.backup)
		case OpDelete:
			if item.backup.existed {
				if err := os.Remove(item.absPath); err != nil {
					rollback()
					return output.InternalError(fmt.Sprintf("delete %s", item.op.Path), err)
				}
				applied = append(applied, item.backup)
			}
		}
	}

	rootExisted = true // Keep newly created root on success.
	return nil
}

func safeJoin(absRoot, rel string) (string, error) {
	cleaned := filepath.Clean(rel)
	if filepath.IsAbs(cleaned) || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", output.UsageError(fmt.Sprintf("unsafe relative path %q", rel))
	}
	target := filepath.Join(absRoot, cleaned)
	relCheck, err := filepath.Rel(absRoot, target)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", output.UsageError(fmt.Sprintf("path escapes workspace root: %q", rel))
	}
	return target, nil
}

func writeAtomic(absPath string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(absPath)
	tmp, err := os.CreateTemp(dir, ".sva-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func mkdirAllTracked(absRoot, targetDir string) ([]string, error) {
	var missing []string
	curr := targetDir
	for curr != absRoot && curr != filepath.Dir(curr) {
		if dirExists(curr) {
			break
		}
		missing = append(missing, curr)
		curr = filepath.Dir(curr)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	// Return in outer-to-inner order so reverse iteration removes deepest first.
	created := make([]string, 0, len(missing))
	for i := len(missing) - 1; i >= 0; i-- {
		created = append(created, missing[i])
	}
	return created, nil
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
