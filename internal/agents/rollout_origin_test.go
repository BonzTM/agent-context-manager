package agents

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadRolloutOrigin(t *testing.T) {
	dir := t.TempDir()
	header := `{"type":"session_meta","payload":{"cwd":"/gone/app","git":{"repository_url":"https://example.invalid/o/app.git"}}}` + "\n{}\n"
	plain, packed := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	if err := os.WriteFile(plain, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	writeZstd(t, packed+".zst", header)
	for _, path := range []string{plain, packed} {
		got, err := ReadRolloutOrigin(path)
		if err != nil || got != (RolloutOrigin{Dir: "/gone/app", RepositoryURL: "https://example.invalid/o/app.git"}) {
			t.Fatalf("origin of %s = %+v, %v", path, got, err)
		}
	}
	for name, content := range map[string]string{"other": `{"type":"event_msg"}`, "empty": "", "garbage": "x"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRolloutOrigin(path); err == nil {
			t.Fatalf("%s rollout was accepted", name)
		}
	}
	if _, err := ReadRolloutOrigin(filepath.Join(dir, "gone")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing rollout error = %v", err)
	}
}
