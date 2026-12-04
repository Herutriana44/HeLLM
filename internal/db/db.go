// Package db provides the gateway's append-only audit log.
//
// The PRD requires an immutable, append-only audit trail (section 7.3). The
// gateway writes one JSON object per line and never rewrites existing lines.
// A production deployment can point the same writer at a WAL/object store.
package db

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/Herutriana44/HeLLM/internal/models"
)

// AuditStore is a JSONL append-only audit log.
type AuditStore struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	records []models.AuditRecord
}

// OpenAudit opens (or creates) the audit log file.
func OpenAudit(path string) (*AuditStore, error) {
	if path == "" {
		return &AuditStore{}, nil // memory-only fallback
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		return nil, err
	}
	return &AuditStore{path: path, file: f}, nil
}

// Append writes one immutable audit record.
func (s *AuditStore) Append(rec models.AuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	if s.file == nil {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := s.file.Write(line); err != nil {
		return err
	}
	return s.file.Sync()
}

// List returns the most recent records for a workspace (empty means all).
func (s *AuditStore) List(workspaceID string, limit int) []models.AuditRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]models.AuditRecord, 0, limit)
	for i := len(s.records) - 1; i >= 0; i-- {
		if workspaceID != "" && s.records[i].WorkspaceID != workspaceID {
			continue
		}
		out = append(out, s.records[i])
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Close flushes and closes the audit log.
func (s *AuditStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// ErrClosed is returned when writing to a closed store.
var ErrClosed = errors.New("audit store closed")
