package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// keptSnapshots is how many snapshots per document survive a save. A
// snapshot is only an optimization (the operation log is the source of
// truth), so old ones are disposable; a few are kept so that a corrupt
// newest one still leaves an older one to fall back to.
const keptSnapshots = 3

// Snapshot is one persisted document state.
type Snapshot struct {
	Version         int64  // per-document, increasing
	State           []byte // crdt.Document.Snapshot output
	IncludedUpToSeq int64  // highest operation sequence_id the state includes
}

// SnapshotStore persists snapshots in the snapshots table.
type SnapshotStore struct {
	pool *pgxpool.Pool
}

// NewSnapshotStore constructs a SnapshotStore backed by pool.
func NewSnapshotStore(pool *pgxpool.Pool) *SnapshotStore {
	return &SnapshotStore{pool: pool}
}

// SaveSnapshot stores state as the newest snapshot of documentID and
// prunes all but the newest keptSnapshots.
//
// includedUpToSeq must be the highest sequence_id whose operation is
// reflected in state (Invariant 8): recovery replays the operations after
// it, so a value too low only repeats idempotent work, but a value too
// high would silently lose operations.
func (s *SnapshotStore) SaveSnapshot(ctx context.Context, documentID string, state []byte, includedUpToSeq int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: saving snapshot of document %q: %w", documentID, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	if _, err := tx.Exec(ctx, `
		INSERT INTO snapshots (document_id, snapshot_version, state, included_up_to_seq)
		SELECT $1, COALESCE(MAX(snapshot_version), 0) + 1, $2, $3
		FROM snapshots WHERE document_id = $1
	`, documentID, state, includedUpToSeq); err != nil {
		return fmt.Errorf("store: inserting snapshot of document %q: %w", documentID, err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM snapshots
		WHERE document_id = $1
		  AND snapshot_version <= (SELECT MAX(snapshot_version) FROM snapshots WHERE document_id = $1) - $2
	`, documentID, keptSnapshots); err != nil {
		return fmt.Errorf("store: pruning snapshots of document %q: %w", documentID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: committing snapshot of document %q: %w", documentID, err)
	}
	return nil
}

// LoadSnapshots returns the stored snapshots of documentID, newest
// first (empty when there are none), so a caller can fall back to an
// older one if the newest cannot be restored.
func (s *SnapshotStore) LoadSnapshots(ctx context.Context, documentID string) ([]Snapshot, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT snapshot_version, state, included_up_to_seq
		FROM snapshots WHERE document_id = $1
		ORDER BY snapshot_version DESC
	`, documentID)
	if err != nil {
		return nil, fmt.Errorf("store: loading snapshots of document %q: %w", documentID, err)
	}
	defer rows.Close()

	var out []Snapshot
	for rows.Next() {
		var snap Snapshot
		if err := rows.Scan(&snap.Version, &snap.State, &snap.IncludedUpToSeq); err != nil {
			return nil, fmt.Errorf("store: scanning snapshot of document %q: %w", documentID, err)
		}
		out = append(out, snap)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("store: reading snapshots of document %q: %w", documentID, err)
	}
	return out, nil
}
