package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
)

func (s *Server) handleRAGUpload(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	defer file.Close()

	limit := s.cfg.RAG.MaxDocumentBytes
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	if int64(len(data)) > limit {
		writeError(w, r, models.NewError(http.StatusRequestEntityTooLarge, "invalid_request", "document exceeds configured size limit", nil))
		return
	}
	title := r.FormValue("title")
	tags := parseTags(r.Form["tags"])
	doc, err := s.rag.Ingest(r.Context(), ws.ID, title, header.Filename, header.Header.Get("Content-Type"), data, tags)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

func parseTags(raw []string) []string {
	var tags []string
	for _, entry := range raw {
		for _, tag := range strings.Split(entry, ",") {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				tags = append(tags, tag)
			}
		}
	}
	return tags
}

func (s *Server) handleRAGList(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	docs := s.rag.List(ws.ID)
	writeJSON(w, http.StatusOK, map[string]any{"workspace_id": ws.ID, "documents": docs})
}

func (s *Server) handleRAGDelete(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	docID := pathParam(r, "doc_id")
	if err := s.rag.Delete(ws.ID, docID); err != nil {
		writeError(w, r, models.NewError(http.StatusNotFound, "not_found", "document not found", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"document_id": docID, "deleted": true})
}

type ragQueryRequest struct {
	Query          string  `json:"query"`
	TopK           int     `json:"top_k,omitempty"`
	ScoreThreshold float64 `json:"score_threshold,omitempty"`
}

func (s *Server) handleRAGQuery(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	var in ragQueryRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	started := time.Now()
	contextText, chunks, err := s.rag.Retrieve(r.Context(), ws.ID, in.Query, in.TopK, in.ScoreThreshold)
	s.metrics.Observe("rag_query_latency_seconds", map[string]string{"workspace": ws.ID}, time.Since(started).Seconds())
	if err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": ws.ID,
		"query":        in.Query,
		"chunks":       chunks,
		"context":      contextText,
	})
}
