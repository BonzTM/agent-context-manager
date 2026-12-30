package cli

import (
	"context"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	// transcriptBatchBytes is how much text one transaction stores. A host that
	// kills the hook loses at most the batch in progress.
	transcriptBatchBytes = 512 << 10
	// maxCatchUpTime bounds the reading of one hook. The shortest documented hook
	// timeout is Antigravity's 30 seconds, and the user waits for the hook. The next
	// hook resumes at the saved cursor.
	maxCatchUpTime = 3 * time.Second
)

// ingestHook stores the new part of the transcript and then the hook's own
// messages. The last part of the transcript commits together with the hook's
// messages. A transcript that cannot be read never blocks them. caughtUp is false
// when more of the transcript remains: messages older than the hook's own will then
// follow, and nothing may summarize the conversation before they are in place.
func (a *app) ingestHook(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) (conversationID string, caughtUp bool, err error) {
	service := a.coreService(sq)
	request := capture.IngestRequest
	var earlier []core.IngestMessage
	caughtUp = true
	if capture.Transcript.Path != "" {
		var batch agents.TranscriptBatch
		cErr := guard(func() (rErr error) {
			batch, rErr = a.catchUpTranscript(ctx, sq, service, capture)
			return rErr
		})
		a.recordTranscriptPanic(capture, cErr)
		switch {
		case errors.Is(cErr, os.ErrNotExist):
			a.logger.Debug("transcript not available", "session", capture.SessionID)
		case cErr != nil:
			a.logger.Warn("transcript reconciliation failed; storing the hook payload only", "session", capture.SessionID, "error", cErr)
		case batch.More:
			caughtUp = false
			a.logger.Info("transcript is long; the next hook continues", "session", capture.SessionID)
		default:
			earlier = batch.Messages
			request.OriginHints, request.Cursor = batch.Hints, &batch.Cursor
		}
	}
	request.Messages = slices.Concat(earlier, stampReceived(capture.Messages, earlier, receivedAt))
	if request.Cursor == nil && len(request.Messages) == 0 {
		return "", caughtUp, nil
	}
	conversationID, err = a.ingestGuarded(ctx, service, capture.Agent, request)
	if _, panicked := errors.AsType[panicError](err); panicked && request.Cursor != nil && len(capture.Messages) > 0 {
		// The cursor stays, so the transcript is read again. The hook's own message
		// must not wait for that: the host sends it only once.
		a.recordTranscriptPanic(capture, err)
		request.Messages, request.OriginHints, request.Cursor = capture.Messages, nil, nil
		conversationID, err = a.ingestGuarded(ctx, service, capture.Agent, request)
	}
	return conversationID, caughtUp, err
}

func (a *app) ingestGuarded(ctx context.Context, service *core.Service, agent core.Agent, request core.IngestRequest) (conversationID string, err error) {
	err = guard(func() error {
		result, iErr := service.Ingest(ctx, request)
		conversationID = result.ConversationID
		a.recordFailedRedaction(agent, "capture", result.Failed)
		return iErr
	})
	return conversationID, err
}

// recordTranscriptPanic makes a panic visible in acm doctor although the hook goes on.
func (a *app) recordTranscriptPanic(capture agents.HookCapture, err error) {
	if failure, panicked := errors.AsType[panicError](err); panicked {
		a.recordHookFailure(capture.Agent, capture.Event, hookFailure{stage: "transcript", err: failure})
	}
}

// catchUpTranscript reads the transcript from its saved cursor, storing every
// full batch, and returns the last one for the caller to store. When the time is
// up, it returns a batch that is already stored and has More set.
func (a *app) catchUpTranscript(ctx context.Context, sq *store.SQLite, service *core.Service, capture agents.HookCapture) (agents.TranscriptBatch, error) {
	conversationID := core.DeriveConversationID(capture.Agent, capture.SessionID)
	cursor, err := sq.TranscriptCursor(ctx, conversationID, capture.Transcript.Path)
	if err != nil {
		return agents.TranscriptBatch{}, err
	}
	for start := a.clock.Now(); ; {
		batch, rErr := agents.ReadTranscript(capture.Agent, capture.Transcript, cursor, transcriptBatchBytes)
		if rErr != nil || !batch.More {
			return batch, rErr
		}
		result, iErr := service.Ingest(ctx, core.IngestRequest{
			Agent: capture.Agent, SessionID: capture.SessionID,
			Messages: batch.Messages, OriginHints: batch.Hints, Cursor: &batch.Cursor,
		})
		if iErr != nil {
			return agents.TranscriptBatch{}, iErr
		}
		a.recordFailedRedaction(capture.Agent, "transcript", result.Failed)
		cursor = batch.Cursor
		if a.clock.Now().Sub(start) >= maxCatchUpTime {
			return batch, nil
		}
	}
}

// stampReceived sets the capture time of the hook's own messages. The hook fires
// after the host produced the text it finds in the transcript, so a host clock
// that runs ahead must not order the messages before that text.
func stampReceived(messages, transcript []core.IngestMessage, receivedAt time.Time) []core.IngestMessage {
	for _, earlier := range transcript {
		if earlier.EventAt.After(receivedAt) {
			receivedAt = earlier.EventAt
		}
	}
	for i := range messages {
		messages[i].CapturedAt = receivedAt
	}
	return messages
}
