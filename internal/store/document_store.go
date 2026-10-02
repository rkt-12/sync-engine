package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DocumentStore persists document metadata.
type DocumentStore struct {
	pool *pgxpool.Pool
}

// NewDocumentStore constructs a DocumentStore backed by pool.
func NewDocumentStore(pool *pgxpool.Pool) *DocumentStore {
	return &DocumentStore{pool: pool}
}

// CreateDocument inserts a new document row.
func (s *DocumentStore) CreateDocument(ctx context.Context, id, title string) error {
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO documents (id, title) VALUES ($1, $2)`, id, title,
	); err != nil {
		return fmt.Errorf("store: creating document %q: %w", id, err)
	}
	return nil
}

// CreateDocumentIfNotExists inserts a new document row only if one with this id doesn't already exist.
func (s *DocumentStore) CreateDocumentIfNotExists(ctx context.Context, id, title string) error {
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO documents (id, title) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, title,
	); err != nil {
		return fmt.Errorf("store: creating document %q: %w", id, err)
	}
	return nil
}

// DocumentExists reports whether a document with this id has been created.
func (s *DocumentStore) DocumentExists(ctx context.Context, id string) (bool, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM documents WHERE id = $1)`, id,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("store: checking document %q: %w", id, err)
	}
	return exists, nil
}

// Document is a document's metadata row.
type Document struct {
	ID        string
	Title     string
	CreatedAt time.Time
}

// GetDocument returns the document with this id, and false when none exists.
func (s *DocumentStore) GetDocument(ctx context.Context, id string) (Document, bool, error) {
	var d Document
	err := s.pool.QueryRow(ctx,
		`SELECT id, title, created_at FROM documents WHERE id = $1`, id,
	).Scan(&d.ID, &d.Title, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, false, nil
	}
	if err != nil {
		return Document{}, false, fmt.Errorf("store: loading document %q: %w", id, err)
	}
	return d, true, nil
}

// ListDocuments returns every document, newest first.
func (s *DocumentStore) ListDocuments(ctx context.Context) ([]Document, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, title, created_at FROM documents ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("store: listing documents: %w", err)
	}
	defer rows.Close()

	docs := []Document{}
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.Title, &d.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scanning document row: %w", err)
		}
		docs = append(docs, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: reading documents: %w", err)
	}
	return docs, nil
}
