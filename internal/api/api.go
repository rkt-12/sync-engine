// Package api is the REST interface to documents and their history. The
// live editing path stays on the WebSocket; this is for listing and
// creating documents, reading the log, time travel and revert.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"sync-engine/internal/crdt"
	"sync-engine/internal/history"
	"sync-engine/internal/store"
	"sync-engine/internal/sync"
)

const (
	defaultHistoryLimit = 100
	maxHistoryLimit     = 1000
	maxBodyBytes        = 1 << 20
)

// documentIDPattern keeps ids safe to put in URLs and logs.
var documentIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Documents is the document-metadata store; *store.DocumentStore satisfies it.
type Documents interface {
	GetDocument(ctx context.Context, id string) (store.Document, bool, error)
	ListDocuments(ctx context.Context) ([]store.Document, error)
	CreateDocument(ctx context.Context, id, title string) error
}

// Log is the read side of the operation log; *store.OperationStore satisfies it.
type Log interface {
	history.Source
}

// Reverter performs a revert on a live document; *sync.RoomManager satisfies it.
type Reverter interface {
	Revert(ctx context.Context, documentID string, toSequence int64) (sync.RevertResult, error)
}

// Server serves the REST API.
type Server struct {
	docs      Documents
	ops       Log
	snapshots history.Snapshots // optional
	reverter  Reverter
}

// New builds the API. snapshots may be nil.
func New(docs Documents, ops Log, snapshots history.Snapshots, reverter Reverter) *Server {
	return &Server{docs: docs, ops: ops, snapshots: snapshots, reverter: reverter}
}

// Router is what Register needs: *http.ServeMux and *logging.Mux both satisfy it.
type Router interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts the API routes on mux.
func (s *Server) Register(mux Router) {
	mux.HandleFunc("GET /api/documents", s.listDocuments)
	mux.HandleFunc("POST /api/documents", s.createDocument)
	mux.HandleFunc("GET /api/documents/{id}", s.getDocument)
	mux.HandleFunc("GET /api/documents/{id}/history", s.getHistory)
	mux.HandleFunc("GET /api/documents/{id}/versions/{sequence}", s.getVersion)
	mux.HandleFunc("POST /api/documents/{id}/revert", s.revert)
}

type documentJSON struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
}

func toDocumentJSON(d store.Document) documentJSON {
	return documentJSON{ID: d.ID, Title: d.Title, CreatedAt: d.CreatedAt}
}

func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	docs, err := s.docs.ListDocuments(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	out := make([]documentJSON, 0, len(docs))
	for _, d := range docs {
		out = append(out, toDocumentJSON(d))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createDocument(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ID == "" {
		req.ID = randomID()
	}
	if !documentIDPattern.MatchString(req.ID) {
		writeError(w, http.StatusBadRequest, "id must be 1-128 characters: letters, digits, '.', '_' or '-', starting with a letter or digit")
		return
	}
	if _, found, err := s.docs.GetDocument(r.Context(), req.ID); err != nil {
		s.serverError(w, r, err)
		return
	} else if found {
		writeError(w, http.StatusConflict, fmt.Sprintf("document %q already exists", req.ID))
		return
	}
	if err := s.docs.CreateDocument(r.Context(), req.ID, req.Title); err != nil {
		s.serverError(w, r, err)
		return
	}
	d, _, err := s.docs.GetDocument(r.Context(), req.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toDocumentJSON(d))
}

func (s *Server) getDocument(w http.ResponseWriter, r *http.Request) {
	d, ok := s.requireDocument(w, r)
	if !ok {
		return
	}
	latest, err := s.ops.LatestSequence(r.Context(), d.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		documentJSON
		LatestSequence int64 `json:"latestSequence"`
	}{toDocumentJSON(d), latest})
}

type historyEntryJSON struct {
	Sequence  int64     `json:"sequence"`
	Type      string    `json:"type"` // "insert" or "delete"
	ClientID  uint64    `json:"clientId"`
	Counter   uint64    `json:"counter"`
	Value     *string   `json:"value,omitempty"`
	Parent    *idJSON   `json:"parentElementId,omitempty"`
	Target    *idJSON   `json:"targetElementId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type idJSON struct {
	ClientID uint64 `json:"clientId"`
	Counter  uint64 `json:"counter"`
}

func toHistoryEntryJSON(e store.HistoryEntry) historyEntryJSON {
	out := historyEntryJSON{
		Sequence:  e.Sequence,
		ClientID:  e.Operation.ID().ClientID,
		Counter:   e.Operation.ID().Counter,
		CreatedAt: e.CreatedAt,
	}
	switch op := e.Operation.(type) {
	case crdt.InsertOperation:
		v := string(op.Value)
		out.Type, out.Value = "insert", &v
		out.Parent = &idJSON{op.ParentElementID.ClientID, op.ParentElementID.Counter}
	case crdt.DeleteOperation:
		out.Type = "delete"
		out.Target = &idJSON{op.TargetElementID.ClientID, op.TargetElementID.Counter}
	}
	return out
}

func (s *Server) getHistory(w http.ResponseWriter, r *http.Request) {
	d, ok := s.requireDocument(w, r)
	if !ok {
		return
	}
	after, ok := queryInt(w, r, "after", 0, 0, 1<<62)
	if !ok {
		return
	}
	limit, ok := queryInt(w, r, "limit", defaultHistoryLimit, 1, maxHistoryLimit)
	if !ok {
		return
	}
	entries, hasMore, err := s.ops.LoadHistory(r.Context(), d.ID, after, 0, int(limit))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	out := make([]historyEntryJSON, 0, len(entries))
	next := after
	for _, e := range entries {
		out = append(out, toHistoryEntryJSON(e))
		next = e.Sequence
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "hasMore": hasMore, "nextAfter": next})
}

func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	d, ok := s.requireDocument(w, r)
	if !ok {
		return
	}
	seq, err := strconv.ParseInt(r.PathValue("sequence"), 10, 64)
	if err != nil || seq < 0 {
		writeError(w, http.StatusBadRequest, "sequence must be a non-negative integer")
		return
	}
	doc, err := history.StateAt(r.Context(), s.ops, s.snapshots, d.ID, seq)
	if errors.Is(err, history.ErrBeyondLatest) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sequence": seq, "text": doc.Materialize()})
}

func (s *Server) revert(w http.ResponseWriter, r *http.Request) {
	d, ok := s.requireDocument(w, r)
	if !ok {
		return
	}
	var req struct {
		ToSequence *int64 `json:"toSequence"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ToSequence == nil || *req.ToSequence < 0 {
		writeError(w, http.StatusBadRequest, "toSequence is required and must be a non-negative integer")
		return
	}
	res, err := s.reverter.Revert(r.Context(), d.ID, *req.ToSequence)
	if errors.Is(err, history.ErrBeyondLatest) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"appended": res.Appended, "latestSequence": res.LatestSequence})
}

// requireDocument loads the document named by the {id} path value, or writes the error response.
func (s *Server) requireDocument(w http.ResponseWriter, r *http.Request) (store.Document, bool) {
	id := r.PathValue("id")
	d, found, err := s.docs.GetDocument(r.Context(), id)
	if err != nil {
		s.serverError(w, r, err)
		return store.Document{}, false
	}
	if !found {
		writeError(w, http.StatusNotFound, fmt.Sprintf("document %q not found", id))
		return store.Document{}, false
	}
	return d, true
}

func queryInt(w http.ResponseWriter, r *http.Request, name string, def, min, max int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < min || v > max {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s must be an integer between %d and %d", name, min, max))
		return 0, false
	}
	return v, true
}

func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// An encode error here means the client went away mid-response (the
	// header is already sent), so there is nothing to act on or report.
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// serverError logs the cause and returns a generic message, so internals
// (SQL, paths) never reach the client.
func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("api internal error", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func randomID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the OS random source failing is unrecoverable
	}
	return hex.EncodeToString(b)
}
