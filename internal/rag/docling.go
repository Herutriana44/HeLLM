package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// DoclingClient proxies document conversion to the Docling Python sidecar.
type DoclingClient struct {
	baseURL string
	client  *http.Client
}

// NewDoclingClient returns nil when no Docling endpoint is configured.
func NewDoclingClient(baseURL string) *DoclingClient {
	if strings.TrimSpace(baseURL) == "" {
		return nil
	}
	return &DoclingClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  &http.Client{Timeout: 120 * time.Second},
	}
}

// Convert sends a document to Docling and returns extracted Markdown/text.
func (d *DoclingClient) Convert(ctx context.Context, filename string, content []byte) (string, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("files", filepath.Base(filename))
	if err != nil {
		return "", err
	}
	if _, err := part.Write(content); err != nil {
		return "", err
	}
	if err := writer.WriteField("to_formats", "md"); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+"/v1/convert/file", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("docling: status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var doc struct {
		Document struct {
			MDContent   string `json:"md_content"`
			TextContent string `json:"text_content"`
			JSONContent any    `json:"json_content"`
		} `json:"document"`
		MDContent string `json:"md_content"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal(raw, &doc); err == nil {
		if doc.Document.MDContent != "" {
			return doc.Document.MDContent, nil
		}
		if doc.Document.TextContent != "" {
			return doc.Document.TextContent, nil
		}
		if doc.MDContent != "" {
			return doc.MDContent, nil
		}
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", errors.New("docling returned empty document")
	}
	return text, nil
}

var htmlTag = regexp.MustCompile(`(?s)<[^>]+>`)

// ExtractText is the fallback extractor used when Docling is unavailable or
// fails. It supports plain text formats and produces a best-effort extraction
// for binary documents.
func ExtractText(filename, contentType string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("empty document")
	}
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		switch {
		case strings.Contains(contentType, "html"):
			ext = ".html"
		case strings.Contains(contentType, "json"):
			ext = ".json"
		case strings.Contains(contentType, "markdown"):
			ext = ".md"
		default:
			ext = ".txt"
		}
	}
	switch ext {
	case ".html", ".htm":
		return strings.TrimSpace(html.UnescapeString(htmlTag.ReplaceAllString(string(data), " "))), nil
	case ".md", ".markdown", ".txt", ".text", ".csv", ".tsv", ".json", ".yaml", ".yml", ".xml", ".log", ".go", ".py", ".js", ".ts":
		return strings.TrimSpace(string(data)), nil
	}
	// Binary fallback: keep runs of printable characters. This is a last
	// resort; complex PDFs/DOCX should go through Docling.
	var b strings.Builder
	run := 0
	for _, r := range string(data) {
		if unicode.IsPrint(r) || r == '\n' || r == '\t' {
			b.WriteRune(r)
			run++
			continue
		}
		if run > 20 {
			b.WriteString("\n")
		}
		run = 0
	}
	text := strings.TrimSpace(b.String())
	if len([]rune(text)) < 40 {
		return "", fmt.Errorf("cannot extract %s without Docling", ext)
	}
	return text, nil
}
