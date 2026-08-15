package crdt

import (
	"errors"
	"testing"
)

func TestDocument_Validate(t *testing.T) {
	d := NewDocument("doc")
	a := insertOp("doc", 1, 1, ElementID(RootID), 'a')
	if err := d.Insert(a); err != nil {
		t.Fatalf("setup Insert failed: %v", err)
	}
	unknown := ElementID{ClientID: 9, Counter: 99}

	tests := []struct {
		name    string
		op      Operation
		wantErr error // nil means valid
	}{
		{"insert at root", insertOp("doc", 2, 1, ElementID(RootID), 'x'), nil},
		{"insert after known element", insertOp("doc", 2, 2, a.ElementID, 'x'), nil},
		{"already-applied insert is a valid no-op", a, nil},
		{"insert with unknown parent", insertOp("doc", 2, 3, unknown, 'x'), ErrParentNotFound},
		{"insert for another document", insertOp("other", 2, 4, ElementID(RootID), 'x'), ErrDocumentMismatch},
		{"delete of known element", deleteOp("doc", 2, 5, a.ElementID), nil},
		{"delete before insert is valid", deleteOp("doc", 2, 6, unknown), nil},
		{"delete for another document", deleteOp("other", 2, 7, a.ElementID), ErrDocumentMismatch},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := d.Validate(tt.op)
			if tt.wantErr == nil && err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("Validate = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDocument_Validate_DuplicateElementUnderNewOperationID(t *testing.T) {
	d := NewDocument("doc")
	a := insertOp("doc", 1, 1, ElementID(RootID), 'a')
	if err := d.Insert(a); err != nil {
		t.Fatalf("setup Insert failed: %v", err)
	}

	// Same element, different operation ID: not a retry, a conflict.
	dup := a
	dup.OperationID = OperationID{ClientID: 1, Counter: 2}
	if err := d.Validate(dup); !errors.Is(err, ErrDuplicateElement) {
		t.Fatalf("Validate = %v, want ErrDuplicateElement", err)
	}
}

func TestDocument_Validate_DoesNotModifyDocument(t *testing.T) {
	d := NewDocument("doc")
	op := insertOp("doc", 1, 1, ElementID(RootID), 'a')

	if err := d.Validate(op); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if d.HasOperation(op.OperationID) || d.Materialize() != "" {
		t.Fatal("Validate must not apply the operation")
	}
}
