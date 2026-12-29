package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	scrubNewSuffix  = ".scrub-new"
	scrubOldSuffix  = ".scrub-old"
	scrubPathPage   = 500
	scrubWipeBuffer = 64 << 10
)

// scrubFiles inspects every file in the project's offload directory, including
// files without a database row, and recorded files that live elsewhere.
func (s *scrubber) scrubFiles(ctx context.Context) (scrubTally, error) {
	var tally scrubTally
	root := filepath.Join(filepath.Dir(s.app.cfg.DBPath), "files")
	if s.apply {
		if err := walkFiles(ctx, root, recoverOffload); err != nil {
			return tally, err
		}
	}
	visit := func(path string) error { return s.scrubFile(ctx, path, &tally) }
	if err := walkFiles(ctx, root, visit); err != nil {
		return tally, err
	}
	for after := ""; ; {
		paths, last, err := s.store.OffloadPaths(ctx, after, scrubPathPage)
		if err != nil || len(paths) == 0 {
			return tally, err
		}
		for _, path := range paths {
			if insideDirectory(root, path) {
				continue
			}
			if err := visit(path); err != nil {
				return tally, err
			}
		}
		after = last
	}
}

func insideDirectory(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(relative)
}

// walkFiles visits regular files only; it never follows a symbolic link.
func walkFiles(ctx context.Context, root string, visit func(string) error) error {
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return visit(path)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (s *scrubber) scrubFile(ctx context.Context, path string, tally *scrubTally) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.Mode().IsRegular()) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect offloaded file: %w", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read offloaded file: %w", err)
	}
	tally.scanned++
	redacted, counts := s.policy.RedactText(string(content))
	if redacted == string(content) {
		return nil
	}
	tally.matched++
	tally.add(counts)
	if !s.apply {
		return nil
	}
	if err := replaceOffload(path, []byte(redacted)); err != nil {
		return err
	}
	return s.store.SetOffloadSize(ctx, path, int64(len(redacted)))
}

// replaceOffload swaps in the new content and then overwrites the old file.
// Either the old or the new file is complete at every step, and
// recoverOffload finishes a swap that was interrupted.
func replaceOffload(path string, content []byte) error {
	replacement, old := path+scrubNewSuffix, path+scrubOldSuffix
	if err := writeSynced(replacement, content); err != nil {
		return fmt.Errorf("write scrubbed file: %w", err)
	}
	if err := os.Rename(path, old); err != nil {
		return fmt.Errorf("set aside offloaded file: %w", err)
	}
	if err := os.Rename(replacement, path); err != nil {
		return fmt.Errorf("replace offloaded file: %w", err)
	}
	return wipeFile(old)
}

func recoverOffload(path string) error {
	if strings.HasSuffix(path, scrubNewSuffix) {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove interrupted scrub file: %w", err)
		}
		return nil
	}
	original, ok := strings.CutSuffix(path, scrubOldSuffix)
	if !ok {
		return nil
	}
	if _, err := os.Lstat(original); err == nil {
		return wipeFile(path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect interrupted scrub file: %w", err)
	}
	if err := os.Rename(path, original); err != nil {
		return fmt.Errorf("restore interrupted scrub file: %w", err)
	}
	return nil
}

func writeSynced(path string, content []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	return finishFile(file, err)
}

// wipeFile overwrites a file with zeros before it removes the name.
func wipeFile(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open old offloaded file: %w", err)
	}
	info, err := file.Stat()
	if err == nil {
		_, err = io.CopyBuffer(struct{ io.Writer }{file}, io.LimitReader(zeroReader{}, info.Size()), make([]byte, scrubWipeBuffer))
	}
	if err = finishFile(file, err); err != nil {
		return fmt.Errorf("overwrite old offloaded file: %w", err)
	}
	if err = os.Remove(path); err != nil {
		return fmt.Errorf("remove old offloaded file: %w", err)
	}
	return nil
}

// finishFile syncs after a successful write, and closes in every case.
func finishFile(file *os.File, err error) error {
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

type zeroReader struct{}

func (zeroReader) Read(buffer []byte) (int, error) {
	clear(buffer)
	return len(buffer), nil
}
