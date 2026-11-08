package crdt

import (
	"fmt"
	"math/rand"
	"runtime"
	"testing"
)

// Document shapes. The CRDT's cost depends heavily on the shape of its tree,
// so each benchmark runs on the shapes that matter:
//
//	typing  one author types a run of text: a chain, every element the child of the previous one (deepest tree)
//	random  every insert lands after a random existing element (a typical edited document; shallow, bushy)
//	wide    many authors each insert at the very start: every element is a child of the root (the worst case for sibling ordering)
type shape string

const (
	shapeTyping shape = "typing"
	shapeRandom shape = "random"
	shapeWide   shape = "wide"
)

var allShapes = []shape{shapeTyping, shapeRandom, shapeWide}
var sizes = []int{1_000, 10_000, 100_000}

// buildOps returns n insert operations in a valid (causal) order for the shape.
func buildOps(sh shape, n int) []Operation {
	rng := rand.New(rand.NewSource(1))
	ops := make([]Operation, 0, n)
	elems := make([]ElementID, 0, n)
	for i := 0; i < n; i++ {
		client := uint64(i%8) + 1
		counter := uint64(i/8) + 1
		id := Identifier{ClientID: client, Counter: counter}
		parent := ElementID(RootID)
		switch sh {
		case shapeTyping:
			// One author, so ids ascend and each element follows the last.
			id = Identifier{ClientID: 1, Counter: uint64(i) + 1}
			if i > 0 {
				parent = elems[i-1]
			}
		case shapeRandom:
			if i > 0 {
				parent = elems[rng.Intn(i)]
			}
		case shapeWide:
			// Counters ascend, so each new element sorts ahead of its siblings.
		}
		ops = append(ops, InsertOperation{
			OperationID: OperationID(id), DocumentID: "bench", ClientID: id.ClientID, LogicalClock: id.Counter,
			ParentElementID: parent, ElementID: ElementID(id), Value: rune('a' + i%26),
		})
		elems = append(elems, ElementID(id))
	}
	return ops
}

func buildDoc(b testing.TB, ops []Operation) *Document {
	b.Helper()
	d := NewDocument("bench")
	if err := d.ApplyBatch(ops); err != nil {
		b.Fatal(err)
	}
	return d
}

// withShapes runs fn for every shape and size. The wide shape at 100K elements is
// quadratic in sibling count; it runs, but a single iteration is enough to see it.
func withShapes(b *testing.B, fn func(b *testing.B, ops []Operation)) {
	for _, sh := range allShapes {
		for _, n := range sizes {
			b.Run(fmt.Sprintf("%s/%d", sh, n), func(b *testing.B) {
				ops := buildOps(sh, n)
				b.ResetTimer()
				fn(b, ops)
			})
		}
	}
}

// BenchmarkBuild is replaying n insert operations into an empty document:
// what a room does on recovery without a snapshot, and what a client does
// on a full initial_sync.
func BenchmarkBuild(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			d := NewDocument("bench")
			if err := d.ApplyBatch(ops); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(len(ops)), "ns/element")
	})
}

func BenchmarkMaterialize(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		d := buildDoc(b, ops)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = d.Materialize()
		}
	})
}

func BenchmarkVisibleElements(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		d := buildDoc(b, ops)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = d.VisibleElements()
		}
	})
}

func BenchmarkSnapshot(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		d := buildDoc(b, ops)
		b.ReportAllocs()
		b.ResetTimer()
		var size int
		for i := 0; i < b.N; i++ {
			data, err := d.Snapshot()
			if err != nil {
				b.Fatal(err)
			}
			size = len(data)
		}
		b.ReportMetric(float64(size)/float64(len(ops)), "snapshot-bytes/element")
	})
}

func BenchmarkRestore(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		data, err := buildDoc(b, ops).Snapshot()
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := RestoreDocument(data); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkOneInsertIntoLargeDocument is the steady-state cost of one
// keystroke arriving at a document that already has n elements: an insert
// after a random existing element, as in an edited document. (Repeatedly
// inserting under one parent is the "wide" shape, measured by BenchmarkBuild.)
func BenchmarkOneInsertIntoLargeDocument(b *testing.B) {
	withShapes(b, func(b *testing.B, ops []Operation) {
		d := buildDoc(b, ops)
		rng := rand.New(rand.NewSource(2))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			id := Identifier{ClientID: 99, Counter: uint64(i) + 1}
			parent := ops[rng.Intn(len(ops))].(InsertOperation).ElementID
			op := InsertOperation{OperationID: OperationID(id), DocumentID: "bench", ClientID: 99, LogicalClock: id.Counter,
				ParentElementID: parent, ElementID: ElementID(id), Value: 'z'}
			if err := d.Insert(op); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkMemory reports the live heap per element of a document, per shape.
func BenchmarkMemory(b *testing.B) {
	for _, sh := range allShapes {
		for _, n := range []int{10_000, 100_000} {
			b.Run(fmt.Sprintf("%s/%d", sh, n), func(b *testing.B) {
				ops := buildOps(sh, n)
				var best float64
				for i := 0; i < b.N; i++ {
					var before, after runtime.MemStats
					runtime.GC()
					runtime.ReadMemStats(&before)
					d := buildDoc(b, ops)
					runtime.GC()
					runtime.ReadMemStats(&after)
					best = float64(after.HeapAlloc-before.HeapAlloc) / float64(n)
					runtime.KeepAlive(d)
				}
				b.ReportMetric(best, "heap-bytes/element")
			})
		}
	}
}
