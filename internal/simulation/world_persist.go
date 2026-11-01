package simulation

import (
	"context"
	"sync"

	"sync-engine/internal/crdt"
	"sync-engine/internal/store"
)

// memPersister is an in-memory operation log shaped like the real one:
// append-only, idempotent per operation id, sequence ids 1, 2, 3... It is
// the "disk" of a simulated server: it survives a restart of the room
// (World.restartServer) the way Postgres survives a restart of the process.
// Unlike the test fakes in internal/sync it is indexed by sequence, so
// catching up from sequence N costs O(page), which keeps 100k-operation
// runs fast.
type memPersister struct {
	mu    sync.Mutex
	ops   []crdt.Operation // ops[i] has sequence i+1
	seqOf map[crdt.OperationID]int64
}

func newMemPersister() *memPersister {
	return &memPersister{seqOf: make(map[crdt.OperationID]int64)}
}

func (p *memPersister) AppendOperation(_ context.Context, op crdt.Operation) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq, ok := p.seqOf[op.ID()]; ok {
		return seq, nil
	}
	p.ops = append(p.ops, op)
	seq := int64(len(p.ops))
	p.seqOf[op.ID()] = seq
	return seq, nil
}

func (p *memPersister) LoadOperationsAfter(_ context.Context, _ string, after int64, limit int) ([]crdt.Operation, int64, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if after < 0 {
		after = 0
	}
	if after >= int64(len(p.ops)) {
		return nil, 0, false, nil
	}
	end := after + int64(limit)
	hasMore := end < int64(len(p.ops))
	if !hasMore {
		end = int64(len(p.ops))
	}
	page := append([]crdt.Operation(nil), p.ops[after:end]...)
	return page, end, hasMore, nil
}

// all returns a copy of the whole log in sequence order.
func (p *memPersister) all() []crdt.Operation {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]crdt.Operation(nil), p.ops...)
}

// memSnapshots is an in-memory sync.SnapshotStore, newest first, keeping a few like the real store.
type memSnapshots struct {
	mu    sync.Mutex
	snaps []store.Snapshot
}

func (m *memSnapshots) SaveSnapshot(_ context.Context, _ string, state []byte, seq int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	version := int64(1)
	if len(m.snaps) > 0 {
		version = m.snaps[0].Version + 1
	}
	m.snaps = append([]store.Snapshot{{Version: version, State: state, IncludedUpToSeq: seq}}, m.snaps...)
	if len(m.snaps) > 3 {
		m.snaps = m.snaps[:3]
	}
	return nil
}

func (m *memSnapshots) LoadSnapshots(_ context.Context, _ string) ([]store.Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.Snapshot(nil), m.snaps...), nil
}

// dropNewest forgets the most recent snapshot, as if its write never landed before a crash.
func (m *memSnapshots) dropNewest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.snaps) > 0 {
		m.snaps = m.snaps[1:]
	}
}

// corruptNewest damages the most recent snapshot's bytes, as a bad disk or a bug might.
func (m *memSnapshots) corruptNewest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.snaps) > 0 {
		m.snaps[0].State = append([]byte("corrupt:"), m.snaps[0].State...)
	}
}
