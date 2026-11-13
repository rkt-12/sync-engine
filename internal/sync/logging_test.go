package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"sync-engine/internal/crdt"
	"sync-engine/internal/protocol"
	"sync-engine/internal/store"
)

// captureLogs routes the default slog logger into a buffer, as JSON, for one test.
func captureLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return func() []map[string]any {
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var rec map[string]any
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("log line is not JSON: %v\n%s", err, line)
			}
			out = append(out, rec)
		}
		return out
	}
}

func findLog(records []map[string]any, msg string) map[string]any {
	for _, r := range records {
		if r["msg"] == msg {
			return r
		}
	}
	return nil
}

func TestLogging_RoomOpenedReportsHowItRecovered(t *testing.T) {
	logs := captureLogs(t)
	ctx := context.Background()
	persister, snaps := newFakePersister(), newFakeSnapshotStore()

	// A fresh document: nothing to replay.
	room, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 4))
	if err != nil {
		t.Fatal(err)
	}
	opened := findLog(logs(), "room opened")
	if opened == nil || opened["document_id"] != "doc-1" || opened["recovered_from"] != "log" || opened["replayed_operations"] != float64(0) {
		t.Fatalf("fresh room log = %v", opened)
	}

	// Type enough for snapshots, then recover from one.
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "hello world")
	room.snapWG.Wait()

	if _, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 4)); err != nil {
		t.Fatal(err)
	}
	all := logs()
	var last map[string]any
	for _, r := range all {
		if r["msg"] == "room opened" {
			last = r
		}
	}
	if last["recovered_from"] != "snapshot" || last["snapshot_version"].(float64) < 1 {
		t.Errorf("recovery from a snapshot logged as %v", last)
	}
	if replayed := last["replayed_operations"].(float64); replayed >= 11 {
		t.Errorf("replayed %v operations after a snapshot, want only the tail (< 11)", replayed)
	}
	if findLog(all, "snapshot saved") == nil {
		t.Error("no debug line for a saved snapshot")
	}
}

func TestLogging_AUnusableSnapshotIsWarnedAboutWithDocumentAndVersion(t *testing.T) {
	logs := captureLogs(t)
	ctx := context.Background()
	persister, snaps := newFakePersister(), newFakeSnapshotStore()
	snaps.SaveSnapshot(ctx, "doc-1", []byte("garbage"), 3)

	if _, err := NewDocumentRoom(ctx, "doc-1", persister, WithSnapshots(snaps, 4)); err != nil {
		t.Fatal(err)
	}
	all := logs()
	skip := findLog(all, "skipping unusable snapshot")
	if skip == nil || skip["level"] != "WARN" || skip["document_id"] != "doc-1" || skip["snapshot_version"] != float64(1) {
		t.Fatalf("skip warning = %v", skip)
	}
	if skip["error"] == nil {
		t.Error("the warning does not say why the snapshot was unusable")
	}
	if opened := findLog(all, "room opened"); opened["recovered_from"] != "log" {
		t.Errorf("room opened = %v, want recovery from the log", opened)
	}
}

func TestLogging_AFailedSnapshotSaveIsAnError(t *testing.T) {
	logs := captureLogs(t)
	persister := newFakePersister()
	room, err := NewDocumentRoom(context.Background(), "doc-1", persister, WithSnapshots(failingSnapshots{}, 2))
	if err != nil {
		t.Fatal(err)
	}
	client := newFakeRoomClient("c")
	room.Join(client)
	typeText(t, room, client, 1, 1, crdt.ElementID(crdt.RootID), "abc")
	room.snapWG.Wait()

	rec := findLog(logs(), "saving snapshot failed")
	if rec == nil || rec["level"] != "ERROR" || rec["document_id"] != "doc-1" || rec["seq"] == nil {
		t.Errorf("save failure log = %v", rec)
	}
}

type failingSnapshots struct{}

func (failingSnapshots) SaveSnapshot(context.Context, string, []byte, int64) error {
	return errors.New("disk full")
}
func (failingSnapshots) LoadSnapshots(context.Context, string) ([]store.Snapshot, error) {
	return nil, nil
}

func TestLogging_ARejectedMessageIsWarnedAboutWithWhoAndWhy(t *testing.T) {
	logs := captureLogs(t)
	room := newTestRoom(t, newFakePersister(), "doc-1")
	client := NewClient("client-9", nil)
	room.Join(client)

	foreign := insertOp(1, 1, crdt.ElementID(crdt.RootID), "some-other-doc", 'x')
	env, err := protocol.NewOperationEnvelope("doc-1", "client-9", "m1", foreign)
	if err != nil {
		t.Fatal(err)
	}
	HandleEnvelope(context.Background(), room, client, env)

	rec := findLog(logs(), "message rejected")
	if rec == nil || rec["level"] != "WARN" {
		t.Fatalf("no warning for a rejected message: %v", logs())
	}
	if rec["document_id"] != "doc-1" || rec["client_id"] != "client-9" || rec["type"] != "operation" {
		t.Errorf("who/what missing: %v", rec)
	}
	if !strings.Contains(rec["error"].(string), "different document") {
		t.Errorf("error = %v, want the reason", rec["error"])
	}
}
