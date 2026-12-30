package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	scrubNewSuffix  = ".scrub-new"
	scrubOldSuffix  = ".scrub-old"
	scrubPathPage   = 500
	scrubWipeBuffer = 64 << 10
)

// offloadName is the layout of an offload file: <conversation id>/<message id>.txt.
var offloadName = regexp.MustCompile(`^conv_[0-9a-f]{24}/msg_[0-9a-f]{24}\.txt$`)

// isOwnOffload reports whether path is an offload file that acm wrote: it has
// acm's names, lies in a "files" directory next to this database or in a .acm
// directory, and is a regular file that no symbolic link leads to. Everything
// else belongs to the user, also when a database row names it.
func isOwnOffload(databaseDir, path string) bool {
	return isOffloadLocation(databaseDir, path) && isRegular(path)
}

func isOffloadLocation(databaseDir, path string) bool {
	conversation := filepath.Dir(path)
	files := filepath.Dir(conversation)
	if !offloadName.MatchString(filepath.Base(conversation)+"/"+filepath.Base(path)) || filepath.Base(files) != "files" {
		return false
	}
	owner := filepath.Dir(files)
	if owner != filepath.Clean(databaseDir) && filepath.Base(owner) != config.DirName {
		return false
	}
	for _, directory := range []string{files, conversation} {
		if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// scrubFiles inspects the recorded offload files. In a .acm directory it also
// finds files without a database row. Any other directory belongs to the user, and
// acm never searches it.
func (s *scrubber) scrubFiles(ctx context.Context) (scrubTally, error) {
	var tally scrubTally
	databaseDir := filepath.Dir(s.app.cfg.DBPath)
	seen := map[string]bool{}
	visit := func(path string) error {
		if seen[path] {
			return nil
		}
		seen[path] = true
		return s.scrubRecorded(ctx, databaseDir, path, &tally)
	}
	if filepath.Base(databaseDir) == config.DirName {
		root := filepath.Join(databaseDir, "files")
		strip := func(path string) error {
			return visit(strings.TrimSuffix(strings.TrimSuffix(path, scrubNewSuffix), scrubOldSuffix))
		}
		if err := walkFiles(ctx, root, strip); err != nil {
			return tally, err
		}
	}
	for after := ""; ; {
		offloads, last, err := s.store.RecordedOffloads(ctx, after, scrubPathPage)
		if err != nil || len(offloads) == 0 {
			return tally, err
		}
		for _, offload := range offloads {
			path, err := s.recordedPath(databaseDir, offload)
			if err != nil {
				return tally, err
			}
			if err := visit(path); err != nil {
				return tally, err
			}
			if !exists(path) {
				tally.missing++
			}
		}
		after = last
	}
}

// recordedPath returns where a recorded offload file is now. The directory of the
// database can have moved since acm recorded the path.
func (s *scrubber) recordedPath(databaseDir string, offload core.Offload) (string, error) {
	filesDir := store.OffloadDir(s.app.cfg.DBPath)
	if s.apply {
		// An interrupted swap leaves only the set-aside file at the new place.
		if err := recoverOffload(databaseDir, filepath.Join(filesDir, offload.ConversationID, offload.MessageID+".txt")); err != nil {
			return "", err
		}
	}
	return store.CurrentOffloadPath(filesDir, offload), nil
}

// scrubRecorded finishes an interrupted swap of an offload file and scrubs it.
func (s *scrubber) scrubRecorded(ctx context.Context, databaseDir, path string, tally *scrubTally) error {
	if s.apply {
		if err := recoverOffload(databaseDir, path); err != nil {
			return err
		}
	}
	if isOwnOffload(databaseDir, path) {
		return s.scrubFile(ctx, path, tally)
	}
	if _, err := os.Lstat(path); err == nil {
		tally.foreign++
	}
	return nil
}

func (s *scrubber) reportSkippedFiles(tally scrubTally) {
	if tally.missing > 0 {
		fmt.Fprintf(s.out, "WARNING: %d recorded offloaded file(s) are missing. If the database was moved or copied without its files directory, the old files can still hold secrets.\n", tally.missing)
	}
	if tally.foreign > 0 {
		fmt.Fprintf(s.out, "WARNING: %d file(s) were not checked, because they are not acm's own offload files\n", tally.foreign)
	}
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
	if err != nil {
		return fmt.Errorf("inspect offloaded file: %w", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read offloaded file: %w", err)
	}
	tally.scanned++
	redacted, counts := s.redactOrKeep(path, string(content), s.policy.TryRedactText)
	if redacted == string(content) {
		return nil
	}
	tally.matched++
	tally.add(counts)
	if !s.apply {
		return nil
	}
	if err := replaceOffload(path, []byte(redacted), info.Mode().Perm()); err != nil {
		return err
	}
	conversationID, messageID := filepath.Base(filepath.Dir(path)), strings.TrimSuffix(filepath.Base(path), ".txt")
	return s.store.SetOffloadSize(ctx, conversationID, messageID, int64(len(redacted)))
}

// replaceOffload swaps in the new content and then overwrites the old file.
// Either the old or the new file is complete at every step, and
// recoverOffload finishes a swap that was interrupted.
func replaceOffload(path string, content []byte, mode fs.FileMode) error {
	replacement, old := path+scrubNewSuffix, path+scrubOldSuffix
	if err := writeSynced(replacement, content, mode); err != nil {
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

// recoverOffload finishes a swap of path that was interrupted.
func recoverOffload(databaseDir, path string) error {
	replacement, old := path+scrubNewSuffix, path+scrubOldSuffix
	if !isOffloadLocation(databaseDir, path) {
		return nil
	}
	if isRegular(old) && !exists(path) {
		if err := os.Rename(old, path); err != nil {
			return fmt.Errorf("restore interrupted scrub file: %w", err)
		}
	}
	if !isRegular(path) {
		return nil
	}
	if isRegular(replacement) {
		if err := os.Remove(replacement); err != nil {
			return fmt.Errorf("remove interrupted scrub file: %w", err)
		}
	}
	if isRegular(old) {
		return wipeFile(old)
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func isRegular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func writeSynced(path string, content []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err == nil {
		err = file.Chmod(mode)
	}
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
