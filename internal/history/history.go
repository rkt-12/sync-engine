// Package history reads a document's past: the state it had at any point
// in its operation log. The log is append-only, so reading it never
// changes anything; reverting (see revert.go) only ever appends.
package history

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"sync-engine/internal/crdt"
	"sync-engine/internal/store"
)

// ErrBeyondLatest is returned when a requested version does not exist yet.
var ErrBeyondLatest = errors.New("history: sequence is beyond the end of the log")

// pageSize bounds one LoadHistory call while replaying.
const pageSize = 1000

// Source is the read side of the operation log; *store.OperationStore satisfies it.
type Source interface {
	LoadHistory(ctx context.Context, documentID string, after, upTo int64, limit int) (entries []store.HistoryEntry, hasMore bool, err error)
	LatestSequence(ctx context.Context, documentID string) (int64, error)
}

// Snapshots is the optional snapshot read side; *store.SnapshotStore satisfies it.
type Snapshots interface {
	LoadSnapshots(ctx context.Context, documentID string) ([]store.Snapshot, error)
}

// StateAt returns the document as it was once the operations with
// sequence_id <= seq had been applied (time travel). seq 0 is the empty
// document. A version is named by its sequence, never by wall-clock time
// (Invariant 5).
//
// It starts from the newest snapshot that covers no more than seq, and
// replays only the operations after it (Invariant 8). snaps may be nil.
// A snapshot that cannot be used is skipped; the log decides the answer.
func StateAt(ctx context.Context, src Source, snaps Snapshots, documentID string, seq int64) (*crdt.Document, error) {
	if seq < 0 {
		return nil, fmt.Errorf("history: negative sequence %d", seq)
	}
	latest, err := src.LatestSequence(ctx, documentID)
	if err != nil {
		return nil, err
	}
	if seq > latest {
		return nil, fmt.Errorf("%w: asked for %d, latest is %d", ErrBeyondLatest, seq, latest)
	}

	if snaps != nil {
		if doc, err := fromSnapshot(ctx, src, snaps, documentID, seq); err == nil {
			return doc, nil
		} else if !errors.Is(err, errNoSnapshot) {
			slog.Warn("ignoring snapshots for a time-travel read", "document_id", documentID, "seq", seq, "error", err)
		}
	}
	return replay(ctx, src, crdt.NewDocument(documentID), documentID, 0, seq)
}

var errNoSnapshot = errors.New("no usable snapshot at or before the requested sequence")

func fromSnapshot(ctx context.Context, src Source, snaps Snapshots, documentID string, seq int64) (*crdt.Document, error) {
	stored, err := snaps.LoadSnapshots(ctx, documentID)
	if err != nil {
		return nil, err
	}
	// Newest first, so the first match is the closest one before seq.
	for _, snap := range stored {
		if snap.IncludedUpToSeq > seq {
			continue // reflects operations after the requested version
		}
		doc, err := crdt.RestoreDocument(snap.State)
		if err != nil || doc.ID() != documentID {
			continue
		}
		return replay(ctx, src, doc, documentID, snap.IncludedUpToSeq, seq)
	}
	return nil, errNoSnapshot
}

// replay applies the operations in (after, upTo] to doc.
func replay(ctx context.Context, src Source, doc *crdt.Document, documentID string, after, upTo int64) (*crdt.Document, error) {
	for after < upTo {
		entries, hasMore, err := src.LoadHistory(ctx, documentID, after, upTo, pageSize)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if err := doc.Apply(e.Operation); err != nil {
				return nil, fmt.Errorf("history: replaying sequence %d of document %q: %w", e.Sequence, documentID, err)
			}
			after = e.Sequence
		}
		if !hasMore || len(entries) == 0 {
			break
		}
	}
	return doc, nil
}
