package cli

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

// maxTranscriptBatches bounds the reads of one hook. The next hook resumes at
// the saved cursor.
const maxTranscriptBatches = 256

// ingestHook stores the new part of the transcript and then the hook's own
// messages. The last part of the transcript commits together with the hook's
// messages. A transcript that cannot be read never blocks them.
func (a *app) ingestHook(ctx context.Context, sq *store.SQLite, capture agents.HookCapture, receivedAt time.Time) (string, error) {
	service := a.coreService(sq)
	request := capture.IngestRequest
	if capture.Transcript.Path != "" {
		batch, err := a.catchUpTranscript(ctx, sq, service, capture)
		switch {
		case errors.Is(err, os.ErrNotExist):
			a.logger.Debug("transcript not available", "session", capture.SessionID)
		case err != nil:
			a.logger.Warn("transcript reconciliation failed; storing the hook payload only", "session", capture.SessionID, "error", err)
		default:
			request.Messages = batch.Messages
			request.OriginHints = batch.Hints
			request.Cursor = &batch.Cursor
			request.Messages = append(request.Messages, stampReceived(capture.Messages, batch.Messages, receivedAt)...)
		}
	}
	if request.Cursor == nil {
		request.Messages = stampReceived(capture.Messages, nil, receivedAt)
	}
	if request.Cursor == nil && len(request.Messages) == 0 {
		return "", nil
	}
	result, err := service.Ingest(ctx, request)
	return result.ConversationID, err
}

// catchUpTranscript reads the transcript from its saved cursor, storing every
// full batch, and returns the last one for the caller to store.
func (a *app) catchUpTranscript(ctx context.Context, sq *store.SQLite, service *core.Service, capture agents.HookCapture) (agents.TranscriptBatch, error) {
	conversationID := core.DeriveConversationID(capture.Agent, capture.SessionID)
	cursor, err := sq.TranscriptCursor(ctx, conversationID, capture.Transcript.Path)
	if err != nil {
		return agents.TranscriptBatch{}, err
	}
	for range maxTranscriptBatches - 1 {
		batch, rErr := agents.ReadTranscript(capture.Agent, capture.Transcript, cursor, agents.TranscriptBatchBytes)
		if rErr != nil || !batch.More {
			return batch, rErr
		}
		if _, iErr := service.Ingest(ctx, core.IngestRequest{
			Agent: capture.Agent, SessionID: capture.SessionID,
			Messages: batch.Messages, OriginHints: batch.Hints, Cursor: &batch.Cursor,
		}); iErr != nil {
			return agents.TranscriptBatch{}, iErr
		}
		cursor = batch.Cursor
	}
	return agents.ReadTranscript(capture.Agent, capture.Transcript, cursor, agents.TranscriptBatchBytes)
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
