package store

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestSnapshotStore_SaveLoadAndPrune(t *testing.T) {
	pool := testPool(t)
	docs := NewDocumentStore(pool)
	snaps := NewSnapshotStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	docID := testDocumentID(t)
	createTestDocument(t, ctx, docs, docID)

	got, err := snaps.LoadSnapshots(ctx, docID)
	if err != nil || len(got) != 0 {
		t.Fatalf("LoadSnapshots on a fresh document = (%v, %v), want empty", got, err)
	}

	for i := int64(1); i <= 5; i++ {
		if err := snaps.SaveSnapshot(ctx, docID, []byte{byte(i), 0, 255}, i*10); err != nil {
			t.Fatalf("SaveSnapshot %d failed: %v", i, err)
		}
	}

	got, err = snaps.LoadSnapshots(ctx, docID)
	if err != nil {
		t.Fatalf("LoadSnapshots failed: %v", err)
	}
	if len(got) != keptSnapshots {
		t.Fatalf("kept %d snapshots, want %d", len(got), keptSnapshots)
	}
	if got[0].Version != 5 || got[0].IncludedUpToSeq != 50 || !bytes.Equal(got[0].State, []byte{5, 0, 255}) {
		t.Errorf("newest snapshot = %+v, want version 5, seq 50, state {5 0 255}", got[0])
	}
	if got[len(got)-1].Version != 3 {
		t.Errorf("oldest kept version = %d, want 3", got[len(got)-1].Version)
	}
}

func TestSnapshotStore_SnapshotsAreScopedPerDocument(t *testing.T) {
	pool := testPool(t)
	docs := NewDocumentStore(pool)
	snaps := NewSnapshotStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	a, b := testDocumentID(t), testDocumentID(t)
	createTestDocument(t, ctx, docs, a)
	createTestDocument(t, ctx, docs, b)
	if err := snaps.SaveSnapshot(ctx, a, []byte("a"), 1); err != nil {
		t.Fatal(err)
	}

	if got, _ := snaps.LoadSnapshots(ctx, b); len(got) != 0 {
		t.Errorf("document b sees %d snapshots of document a", len(got))
	}
}
