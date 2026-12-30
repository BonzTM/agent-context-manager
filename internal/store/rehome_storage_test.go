package store

import (
	"strings"
	"testing"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// storageStates bring a filled fixture into each stage of the storage upgrade.
var storageStates = []struct {
	name  string
	apply func(t *testing.T, f *rehomeFixture)
}{
	{"ready", func(*testing.T, *rehomeFixture) {}},
	{"pending", func(t *testing.T, f *rehomeFixture) { t.Helper(); revertLayout(t, f.db) }},
	{"indexing", func(t *testing.T, f *rehomeFixture) {
		t.Helper()
		revertLayout(t, f.db)
		stepUntil(t, f.SQLite, PhaseIndex)
	}},
	{"retiring", func(t *testing.T, f *rehomeFixture) {
		t.Helper()
		revertLayout(t, f.db)
		stepUntil(t, f.SQLite, PhaseSwitch)
	}},
	{"reducing", func(t *testing.T, f *rehomeFixture) {
		t.Helper()
		revertLayout(t, f.db)
		stepUntil(t, f.SQLite, PhasePayload)
	}},
}

func stepUntil(t *testing.T, sq *SQLite, phase UpgradePhase) {
	t.Helper()
	for range 1000 {
		step, err := sq.UpgradeStorageStep(t.Context(), StepLimits{Rows: 1, Bytes: 1 << 20})
		if err != nil {
			t.Fatal(err)
		}
		if step.Phase == phase {
			return
		}
	}
	t.Fatalf("no step did phase %s", phase)
}

func TestRehomeBetweenStorageStates(t *testing.T) {
	prompt := strings.Repeat("shared prompt ", 10)
	in := core.MessageInput{Role: core.RoleUser, Content: prompt, Raw: `{"cwd":"/w","prompt":"` + prompt + `"}`}
	for _, from := range storageStates {
		for _, to := range storageStates {
			t.Run(from.name+" to "+to.name, func(t *testing.T) {
				source, target := newRehomeFixture(t), newRehomeFixture(t)
				moved, stays := fullConversation(t, source, "moved"), fullConversation(t, source, "stays")
				fullConversation(t, target, "native")
				appendShared(t, source, moved, in)
				appendShared(t, target, target.conversation(t, "moved"), in)
				// The source holds the payload as acm 1.4 stored it.
				if _, err := source.db.sql.ExecContext(t.Context(), "UPDATE messages SET raw = ? WHERE content = ?", in.Raw, prompt); err != nil {
					t.Fatal(err)
				}
				from.apply(t, source)
				to.apply(t, target)

				if got := rehome(t, source, target, false, moved); got.Removed != 1 || got.Conflicts != 0 || got.Messages != 3 {
					t.Fatalf("result = %+v", got)
				}
				checkRehomed(t, source, target, stays)
				finishUpgrade(t, source.SQLite)
				finishUpgrade(t, target.SQLite)
				checkRehomed(t, source, target, stays)
			})
		}
	}
}

func appendShared(t *testing.T, f *rehomeFixture, conversation string, in core.MessageInput) {
	t.Helper()
	in.ConversationID = conversation
	if _, _, err := f.AppendMessage(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}

func checkRehomed(t *testing.T, source, target *rehomeFixture, stays string) {
	t.Helper()
	source.assertHealthy(t)
	target.assertHealthy(t)
	for _, check := range []struct {
		fixture *rehomeFixture
		word    string
		want    int
	}{{source, "moved", 0}, {source, "shared", 0}, {source, "stays", 3}, {target, "moved", 3}, {target, "shared", 1}, {target, "native", 3}} {
		if got := hitIDs(t, check.fixture.SQLite, core.SearchQuery{Text: check.word}); len(got) != check.want {
			t.Errorf("%q finds %d messages, want %d", check.word, len(got), check.want)
		}
	}
	if got := hitIDs(t, source.SQLite, core.SearchQuery{Text: "stays", ConversationID: stays}); len(got) != 3 {
		t.Errorf("conversation filter finds %d messages", len(got))
	}
}

func TestRehomeQueuesUnreducedPayloads(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	prompt := strings.Repeat("long prompt ", 10)
	raw := `{"cwd":"/w","prompt":"` + prompt + `"}`
	appendShared(t, source, id, core.MessageInput{Role: core.RoleUser, Content: prompt, Raw: raw})
	if _, err := source.db.sql.ExecContext(t.Context(), "UPDATE messages SET raw = ?", raw); err != nil {
		t.Fatal(err)
	}
	revertLayout(t, source.db)
	rehome(t, source, target, false, id)
	if status, err := target.StorageStatus(t.Context()); err != nil || status.RawLeft != 1 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	finishUpgrade(t, target.SQLite)
	values, err := queryStrings(t.Context(), target.db.sql, "SELECT raw FROM messages")
	if err != nil || len(values) != 1 || values[0] != `{"cwd":"/w","_acm_omitted":["prompt"]}` {
		t.Fatalf("raw = %v, %v", values, err)
	}
}

func TestRehomeKeepsMessagesWithDifferentPayloads(t *testing.T) {
	source, target := newRehomeFixture(t), newRehomeFixture(t)
	id := source.conversation(t, "s")
	target.conversation(t, "s")
	for f, raw := range map[*rehomeFixture]string{source: `{"cwd":"/a"}`, target: `{"cwd":"/b"}`} {
		appendShared(t, f, id, core.MessageInput{Role: core.RoleUser, Content: "text", ExternalID: "e", Raw: raw})
	}
	if got := rehome(t, source, target, false, id); got.Conflicts != 1 || got.Removed != 0 {
		t.Fatalf("result = %+v", got)
	}
}
