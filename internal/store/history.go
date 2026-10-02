package store

import (
	"context"
	"fmt"
	"time"

	"sync-engine/internal/crdt"
)

// HistoryEntry is one operation of a document's log together with where
// it sits in that log. CreatedAt is for display only: nothing orders or
// resolves conflicts by wall-clock time (Invariant 5), and a "version" of
// a document is identified by Sequence, never by timestamp.
type HistoryEntry struct {
	Sequence  int64
	Operation crdt.Operation
	CreatedAt time.Time
}

// LoadHistory returns up to limit log entries with sequence_id > after,
// ascending. When upTo > 0 it also stops at sequence_id <= upTo, which is
// how a past version is read: the prefix of the log up to that sequence.
// hasMore reports whether entries remain in the requested range.
func (s *OperationStore) LoadHistory(ctx context.Context, documentID string, after, upTo int64, limit int) (entries []HistoryEntry, hasMore bool, err error) {
	upperBound := int64(1<<63 - 1)
	if upTo > 0 {
		upperBound = upTo
	}
	// One row past limit answers hasMore without a COUNT query.
	rows, err := s.pool.Query(ctx, `
		SELECT sequence_id, operation_id, client_id, logical_clock, operation_type,
		       parent_element_id, target_element_id, value, created_at
		FROM operations
		WHERE document_id = $1 AND sequence_id > $2 AND sequence_id <= $3
		ORDER BY sequence_id ASC
		LIMIT $4
	`, documentID, after, upperBound, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("store: loading history of document %q after %d: %w", documentID, after, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			e                HistoryEntry
			operationIDBytes []byte
			clientID         int64
			logicalClock     int64
			operationType    int16
			parentBytes      []byte
			targetBytes      []byte
			value            *string
		)
		if err := rows.Scan(&e.Sequence, &operationIDBytes, &clientID, &logicalClock, &operationType,
			&parentBytes, &targetBytes, &value, &e.CreatedAt); err != nil {
			return nil, false, fmt.Errorf("store: scanning history row: %w", err)
		}
		if e.Operation, err = decodeOperationRow(documentID, operationIDBytes, clientID, logicalClock, operationType, parentBytes, targetBytes, value); err != nil {
			return nil, false, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("store: reading history of document %q: %w", documentID, err)
	}

	if hasMore = len(entries) > limit; hasMore {
		entries = entries[:limit]
	}
	return entries, hasMore, nil
}

// LatestSequence returns the highest sequence_id in documentID's log, or 0 when it is empty.
func (s *OperationStore) LatestSequence(ctx context.Context, documentID string) (int64, error) {
	var seq int64
	if err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence_id), 0) FROM operations WHERE document_id = $1`, documentID,
	).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: latest sequence of document %q: %w", documentID, err)
	}
	return seq, nil
}
