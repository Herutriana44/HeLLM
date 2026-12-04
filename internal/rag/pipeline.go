// Package rag implements the retrieval-augmented generation middleware:
// document conversion (Docling), chunking, embedding and an in-memory vector
// index isolated per workspace.
package rag

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/tokenizer"
	"github.com/Herutriana44/HeLLM/internal/utils"
)

// Document is an ingested workspace document.
type Document struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Title       string    `json:"title"`
	Filename    string    `json:"filename,omitempty"`
	ContentType string    `json:"content_type,omitempty"`
	Tags        []string  `json:"tags,omitempty"`
	Chunks      int       `json:"chunks"`
	Tokens      int       `json:"tokens"`
	CreatedAt   time.Time `json:"created_at"`
}

// Chunk is a retrievable document fragment with its similarity score.
type Chunk struct {
	ID          string    `json:"id"`
	DocumentID  string    `json:"document_id"`
	WorkspaceID string    `json:"workspace_id"`
	Title       string    `json:"title"`
	Index       int       `json:"index"`
	Text        string    `json:"text"`
	Score       float64   `json:"score"`
	Vector      []float64 `json:"-"`
}

// Pipeline is the RAG middleware.
type Pipeline struct {
	mu       sync.RWMutex
	docs     map[string]map[string]*Document
	chunks   map[string][]*Chunk
	embedder Embedder
	docling  *DoclingClient
	cfg      utils.RAGConfig
	log      *slog.Logger
}

// NewPipeline builds the RAG pipeline.
func NewPipeline(cfg utils.RAGConfig, embedder Embedder, docling *DoclingClient, log *slog.Logger) *Pipeline {
	if embedder == nil {
		embedder = NewHashEmbedder(cfg.Embedder.Dims)
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 512
	}
	if cfg.ChunkOverlap < 0 || cfg.ChunkOverlap >= cfg.ChunkSize {
		cfg.ChunkOverlap = 0
	}
	return &Pipeline{
		docs:     map[string]map[string]*Document{},
		chunks:   map[string][]*Chunk{},
		embedder: embedder,
		docling:  docling,
		cfg:      cfg,
		log:      log,
	}
}

func newID(prefix string) string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(buf)
}

// Ingest extracts, chunks and indexes a document.
func (p *Pipeline) Ingest(ctx context.Context, workspaceID, title, filename, contentType string, data []byte, tags []string) (*Document, error) {
	if workspaceID == "" {
		return nil, errors.New("workspace_id required")
	}
	if max := p.cfg.MaxDocumentBytes; max > 0 && int64(len(data)) > max {
		return nil, fmt.Errorf("document exceeds %d bytes", max)
	}
	var text string
	if p.docling != nil {
		extracted, err := p.docling.Convert(ctx, filename, data)
		if err != nil && p.log != nil {
			p.log.Warn("docling conversion failed, using plain extraction", "error", err, "file", filename)
		}
		text = extracted
	}
	if strings.TrimSpace(text) == "" {
		extracted, err := ExtractText(filename, contentType, data)
		if err != nil {
			return nil, err
		}
		text = extracted
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("document contains no extractable text")
	}
	if title == "" {
		title = filename
	}
	return p.IngestText(ctx, workspaceID, title, filename, contentType, text, tags)
}

// IngestText indexes already-extracted text (also used by MCP rag.save).
func (p *Pipeline) IngestText(ctx context.Context, workspaceID, title, filename, contentType, text string, tags []string) (*Document, error) {
	if workspaceID == "" {
		return nil, errors.New("workspace_id required")
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("text is empty")
	}
	parts := ChunkText(text, p.cfg.ChunkSize, p.cfg.ChunkOverlap)
	if len(parts) == 0 {
		return nil, errors.New("no chunks produced")
	}
	vectors, err := p.embedder.Embed(ctx, parts)
	if err != nil {
		return nil, fmt.Errorf("embed document: %w", err)
	}
	if len(vectors) != len(parts) {
		return nil, fmt.Errorf("embedder returned %d vectors for %d chunks", len(vectors), len(parts))
	}

	if title == "" {
		title = "Untitled document"
	}
	doc := &Document{
		ID:          newID("doc"),
		WorkspaceID: workspaceID,
		Title:       title,
		Filename:    filename,
		ContentType: contentType,
		Tags:        tags,
		Chunks:      len(parts),
		Tokens:      tokenizer.Estimate(text),
		CreatedAt:   time.Now().UTC(),
	}
	chunks := make([]*Chunk, 0, len(parts))
	for i, part := range parts {
		chunks = append(chunks, &Chunk{
			ID:          newID("chk"),
			DocumentID:  doc.ID,
			WorkspaceID: workspaceID,
			Title:       title,
			Index:       i,
			Text:        part,
			Vector:      vectors[i],
		})
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.docs[workspaceID] == nil {
		p.docs[workspaceID] = map[string]*Document{}
	}
	p.docs[workspaceID][doc.ID] = doc
	p.chunks[workspaceID] = append(p.chunks[workspaceID], chunks...)
	return doc, nil
}

// List returns the documents of a workspace.
func (p *Pipeline) List(workspaceID string) []Document {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]Document, 0, len(p.docs[workspaceID]))
	for _, d := range p.docs[workspaceID] {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// Delete removes a document and its chunks.
func (p *Pipeline) Delete(workspaceID, docID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	docs := p.docs[workspaceID]
	if docs == nil || docs[docID] == nil {
		return errors.New("document not found")
	}
	delete(docs, docID)
	remaining := p.chunks[workspaceID][:0]
	for _, c := range p.chunks[workspaceID] {
		if c.DocumentID != docID {
			remaining = append(remaining, c)
		}
	}
	p.chunks[workspaceID] = remaining
	return nil
}

// Query embeds the query and returns the top-K most similar chunks.
func (p *Pipeline) Query(ctx context.Context, workspaceID, query string, topK int, threshold float64) ([]Chunk, error) {
	if strings.TrimSpace(query) == "" {
		return nil, errors.New("query is empty")
	}
	if topK <= 0 {
		topK = p.cfg.TopK
	}
	if topK <= 0 {
		topK = 5
	}
	if threshold <= 0 {
		threshold = p.cfg.ScoreThreshold
	}
	vectors, err := p.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	if len(vectors) != 1 {
		return nil, errors.New("embedder returned no query vector")
	}
	qv := vectors[0]

	p.mu.RLock()
	defer p.mu.RUnlock()
	scored := make([]Chunk, 0, len(p.chunks[workspaceID]))
	for _, c := range p.chunks[workspaceID] {
		score := CosineSimilarity(qv, c.Vector)
		if score < threshold {
			continue
		}
		scored = append(scored, Chunk{
			ID: c.ID, DocumentID: c.DocumentID, WorkspaceID: c.WorkspaceID,
			Title: c.Title, Index: c.Index, Text: c.Text, Score: score,
		})
	}
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	if len(scored) > topK {
		scored = scored[:topK]
	}
	return scored, nil
}

// Retrieve returns a prompt-ready context block plus its source chunks.
func (p *Pipeline) Retrieve(ctx context.Context, workspaceID, query string, topK int, threshold float64) (string, []Chunk, error) {
	chunks, err := p.Query(ctx, workspaceID, query, topK, threshold)
	if err != nil {
		return "", nil, err
	}
	if len(chunks) == 0 {
		return "", nil, nil
	}
	var b strings.Builder
	b.WriteString("Berdasarkan dokumen berikut:\n")
	for i, c := range chunks {
		fmt.Fprintf(&b, "\n[%d] (%s, chunk %d)\n%s\n", i+1, c.Title, c.Index+1, c.Text)
	}
	return b.String(), chunks, nil
}

// RAGPipeline is kept for compatibility with the original scaffold.
type RAGPipeline interface {
	Retrieve(ctx context.Context, workspaceID, query string, topK int, threshold float64) (string, []Chunk, error)
}

var _ RAGPipeline = (*Pipeline)(nil)

// ChunkText splits text into overlapping token windows. Paragraph and sentence
// boundaries are preferred; oversized units fall back to word windows.
func ChunkText(text string, size, overlap int) []string {
	if size <= 0 {
		size = 512
	}
	if overlap < 0 {
		overlap = 0
	}
	if overlap >= size {
		overlap = size / 4
	}
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}

	units := splitUnits(text, size)
	var chunks []string
	current := ""
	for _, unit := range units {
		unit = strings.TrimSpace(unit)
		if unit == "" {
			continue
		}
		if current == "" {
			current = unit
			continue
		}
		if tokenizer.Estimate(current)+tokenizer.Estimate(unit)+1 <= size {
			current += "\n\n" + unit
			continue
		}
		chunks = append(chunks, current)
		tail := tailTokens(current, overlap)
		if tail != "" {
			current = tail + "\n\n" + unit
		} else {
			current = unit
		}
		for tokenizer.Estimate(current) > size*2 && len(current) > 0 {
			// Avoid pathological growth from overlap + oversized units.
			chunks = append(chunks, tokenizer.Truncate(current, size))
			current = strings.TrimSpace(strings.TrimPrefix(current, tokenizer.Truncate(current, size)))
		}
	}
	if strings.TrimSpace(current) != "" {
		chunks = append(chunks, strings.TrimSpace(current))
	}
	return chunks
}

func splitUnits(text string, size int) []string {
	paragraphs := strings.Split(text, "\n\n")
	var units []string
	for _, para := range paragraphs {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if tokenizer.Estimate(para) <= size {
			units = append(units, para)
			continue
		}
		for _, sent := range splitSentences(para) {
			if tokenizer.Estimate(sent) <= size {
				units = append(units, sent)
				continue
			}
			units = append(units, wordWindows(sent, size, size/8)...)
		}
	}
	return units
}

func splitSentences(text string) []string {
	var out []string
	var b strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		b.WriteRune(r)
		if r == '\n' || ((r == '.' || r == '!' || r == '?') && i+1 < len(runes) && runes[i+1] == ' ') {
			out = append(out, strings.TrimSpace(b.String()))
			b.Reset()
		}
	}
	if strings.TrimSpace(b.String()) != "" {
		out = append(out, strings.TrimSpace(b.String()))
	}
	return out
}

func wordWindows(text string, size, overlap int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	if overlap >= size {
		overlap = size / 4
	}
	step := size - overlap
	if step <= 0 {
		step = size
	}
	var out []string
	for start := 0; start < len(words); {
		end := start
		tokens := 0
		for end < len(words) {
			next := tokenizer.Estimate(words[end]) + 1
			if tokens+next > size && end > start {
				break
			}
			tokens += next
			end++
		}
		out = append(out, strings.Join(words[start:end], " "))
		if end >= len(words) {
			break
		}
		start += step
	}
	return out
}

func tailTokens(text string, tokens int) string {
	if tokens <= 0 {
		return ""
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return ""
	}
	start := len(words)
	total := 0
	for start > 0 {
		next := tokenizer.Estimate(words[start-1]) + 1
		if total+next > tokens && start < len(words) {
			break
		}
		total += next
		start--
	}
	return strings.Join(words[start:], " ")
}
