package engine

import (
	"cmp"
	"slices"

	"github.com/bonztm/agent-context-manager/internal/core"
)

// maxLoadedBytes bounds the message text one pass keeps in memory.
const maxLoadedBytes = 64 << 20

// loadedMessages keeps the messages beneath the nodes that one pass has built.
// Condensing reads original messages at every level, and while a backlog is
// folded those were read moments before.
type loadedMessages struct {
	bySummary map[string][]core.Message
	bytes     int
}

func (l *loadedMessages) put(summaryID string, messages []core.Message) {
	size := contentBytes(messages)
	if l.bytes+size > maxLoadedBytes {
		return
	}
	l.bySummary[summaryID] = messages
	l.bytes += size
}

// take removes and returns the messages beneath all given nodes, once each and
// ordered by seq as the store returns them. It returns nil unless every node is
// present.
func (l *loadedMessages) take(summaryIDs []string) []core.Message {
	var out []core.Message
	complete := true
	for _, id := range summaryIDs {
		messages, ok := l.bySummary[id]
		complete = complete && ok
		out = append(out, messages...)
		l.bytes -= contentBytes(messages)
		delete(l.bySummary, id)
	}
	if !complete {
		return nil
	}
	slices.SortStableFunc(out, func(a, b core.Message) int { return cmp.Compare(a.Seq, b.Seq) })
	return slices.CompactFunc(out, func(a, b core.Message) bool { return a.ID == b.ID })
}

func contentBytes(messages []core.Message) int {
	total := 0
	for i := range messages {
		total += len(messages[i].Content)
	}
	return total
}
