package store

import (
	"context"
	"testing"
	"time"

	"sync-engine/internal/crdt"
)

func TestHistory_RangesPaginationAndLatestSequence(t *testing.T) {
	pool := testPool(t)
	docs, ops := NewDocumentStore(pool), NewOperationStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	docID := testDocumentID(t)
	createTestDocument(t, ctx, docs, docID)

	if seq, err := ops.LatestSequence(ctx, docID); err != nil || seq != 0 {
		t.Fatalf("LatestSequence on an empty log = (%d, %v), want 0", seq, err)
	}

	var seqs []int64
	parent := crdt.ElementID(crdt.RootID)
	for i := uint64(1); i <= 5; i++ {
		id := crdt.Identifier{ClientID: 1, Counter: i}
		op := crdt.InsertOperation{
			OperationID: crdt.OperationID(id), DocumentID: docID, ClientID: 1, LogicalClock: i,
			ParentElementID: parent, ElementID: crdt.ElementID(id), Value: rune('a' + i - 1),
		}
		seq, err := ops.AppendOperation(ctx, op)
		if err != nil {
			t.Fatalf("AppendOperation %d failed: %v", i, err)
		}
		seqs = append(seqs, seq)
		parent = op.ElementID
	}

	all, hasMore, err := ops.LoadHistory(ctx, docID, 0, 0, 10)
	if err != nil || hasMore || len(all) != 5 {
		t.Fatalf("full history = (%d entries, hasMore %v, %v), want 5 entries", len(all), hasMore, err)
	}
	if all[0].Sequence != seqs[0] || all[0].CreatedAt.IsZero() {
		t.Errorf("first entry = %+v, want sequence %d and a timestamp", all[0], seqs[0])
	}

	page, hasMore, _ := ops.LoadHistory(ctx, docID, 0, 0, 2)
	if len(page) != 2 || !hasMore {
		t.Errorf("page of 2 = (%d entries, hasMore %v), want 2 and true", len(page), hasMore)
	}

	prefix, hasMore, _ := ops.LoadHistory(ctx, docID, 0, seqs[2], 10) // the version as of the third operation
	if len(prefix) != 3 || hasMore || prefix[2].Sequence != seqs[2] {
		t.Errorf("prefix up to seq %d = %d entries, want 3", seqs[2], len(prefix))
	}

	mid, _, _ := ops.LoadHistory(ctx, docID, seqs[1], seqs[3], 10)
	if len(mid) != 2 || mid[0].Sequence != seqs[2] || mid[1].Sequence != seqs[3] {
		t.Errorf("range (%d, %d] = %d entries, want sequences %d and %d", seqs[1], seqs[3], len(mid), seqs[2], seqs[3])
	}

	if latest, _ := ops.LatestSequence(ctx, docID); latest != seqs[4] {
		t.Errorf("LatestSequence = %d, want %d", latest, seqs[4])
	}
}

func TestDocumentStore_GetAndList(t *testing.T) {
	pool := testPool(t)
	docs := NewDocumentStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	docID := testDocumentID(t)

	if _, found, err := docs.GetDocument(ctx, docID); err != nil || found {
		t.Fatalf("GetDocument of a missing document = (found %v, %v), want not found", found, err)
	}
	if err := docs.CreateDocument(ctx, docID, "Notes"); err != nil {
		t.Fatal(err)
	}
	d, found, err := docs.GetDocument(ctx, docID)
	if err != nil || !found || d.ID != docID || d.Title != "Notes" || d.CreatedAt.IsZero() {
		t.Errorf("GetDocument = (%+v, %v, %v), want the created document", d, found, err)
	}

	list, err := docs.ListDocuments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.ID == docID {
			return
		}
	}
	t.Error("ListDocuments did not include the created document")
}
