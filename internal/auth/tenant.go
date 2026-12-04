// Package auth validates workspace credentials and enforces tenant isolation.
//
// Authentication itself is delegated to the external Auth Service per the PRD;
// this package validates workspace API keys and (optionally) HS256 JWTs signed
// by that service, then binds the workspace to the request context.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Herutriana44/HeLLM/internal/utils"
)

// Member is a workspace member (organisation/enterprise only).
type Member struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

// Workspace is the tenant isolation unit from PRD section 6.6.
type Workspace struct {
	ID         string    `json:"id"`
	OwnerID    string    `json:"owner_id"`
	Type       string    `json:"type"`
	Name       string    `json:"name"`
	Plan       string    `json:"plan"`
	Members    []Member  `json:"members"`
	TokenLimit int64     `json:"token_limit,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Store holds workspaces indexed by id and API key hash.
type Store struct {
	byID      map[string]*Workspace
	byKey     map[string]*Workspace
	jwtSecret []byte
	adminKey  string
}

type ctxKey struct{}

// NewStore indexes configured workspaces. API keys are hashed with SHA-256
// before storage so plaintext keys never live in memory maps keyed by secret.
func NewStore(cfg utils.AuthConfig) (*Store, error) {
	s := &Store{
		byID:      map[string]*Workspace{},
		byKey:     map[string]*Workspace{},
		jwtSecret: []byte(cfg.JWTSecret),
		adminKey:  cfg.AdminKey,
	}
	for _, wc := range cfg.Workspaces {
		if wc.APIKey == "" {
			return nil, fmt.Errorf("workspace %s: api_key required", wc.ID)
		}
		if existing := s.byKey[HashKey(wc.APIKey)]; existing != nil {
			return nil, fmt.Errorf("workspace %s: api_key already used by %s", wc.ID, existing.ID)
		}
		ws := &Workspace{
			ID:         wc.ID,
			OwnerID:    wc.OwnerID,
			Type:       wc.Type,
			Name:       wc.Name,
			Plan:       wc.Plan,
			TokenLimit: wc.TokenLimit,
			CreatedAt:  time.Now().UTC(),
		}
		if ws.Type == "" {
			ws.Type = "personal"
		}
		for i := 0; i < wc.Members; i++ {
			ws.Members = append(ws.Members, Member{UserID: fmt.Sprintf("%s_member_%d", wc.ID, i+1), Role: "member"})
		}
		s.byID[ws.ID] = ws
		s.byKey[HashKey(wc.APIKey)] = ws
	}
	return s, nil
}

// HashKey returns the SHA-256 hex digest of a workspace API key.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// ByID looks a workspace up by id.
func (s *Store) ByID(id string) (*Workspace, bool) {
	ws, ok := s.byID[id]
	return ws, ok
}

// Authenticate resolves a bearer credential (API key or JWT) to a workspace.
func (s *Store) Authenticate(credential string) (*Workspace, error) {
	if credential == "" {
		return nil, errors.New("missing credential")
	}
	if strings.HasPrefix(credential, "eyJ") && len(s.jwtSecret) > 0 {
		wsID, err := s.validateJWT(credential)
		if err != nil {
			return nil, err
		}
		if ws, ok := s.byID[wsID]; ok {
			return ws, nil
		}
		return nil, errors.New("jwt workspace not found")
	}
	ws, ok := s.byKey[HashKey(credential)]
	if !ok {
		return nil, errors.New("invalid api key")
	}
	return ws, nil
}

type jwtClaims struct {
	Subject     string `json:"sub"`
	WorkspaceID string `json:"workspace_id"`
	Exp         int64  `json:"exp"`
}

func (s *Store) validateJWT(token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed jwt")
	}
	signingInput := parts[0] + "." + parts[1]
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("malformed jwt signature")
	}
	mac := hmac.New(sha256.New, s.jwtSecret)
	mac.Write([]byte(signingInput))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return "", errors.New("invalid jwt signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("malformed jwt payload")
	}
	var claims jwtClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errors.New("malformed jwt claims")
	}
	if claims.Exp > 0 && time.Now().Unix() > claims.Exp {
		return "", errors.New("jwt expired")
	}
	if claims.WorkspaceID != "" {
		return claims.WorkspaceID, nil
	}
	if claims.Subject != "" {
		return claims.Subject, nil
	}
	return "", errors.New("jwt missing workspace")
}

// IsAdmin checks the admin API key using a constant-time comparison.
func (s *Store) IsAdmin(provided string) bool {
	if s.adminKey == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.adminKey)) == 1
}

// Middleware authenticates every protected request and stores the workspace in
// the request context.
func (s *Store) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		credential := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if credential == header {
			credential = strings.TrimSpace(header)
		}
		ws, err := s.Authenticate(credential)
		if err != nil {
			writeAuthError(w, http.StatusUnauthorized, "unauthorized", "API key invalid")
			return
		}
		if requested := strings.TrimSpace(r.Header.Get("X-Workspace-ID")); requested != "" && requested != ws.ID {
			writeAuthError(w, http.StatusForbidden, "forbidden", "workspace does not match API key")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, ws)
		ctx = utils.WithWorkspaceID(ctx, ws.ID)
		if rc := utils.RequestContextFrom(ctx); rc != nil {
			rc.WorkspaceID = ws.ID
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// AdminMiddleware restricts an endpoint to the configured admin key.
func (s *Store) AdminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.IsAdmin(r.Header.Get("X-Admin-Key")) {
			writeAuthError(w, http.StatusForbidden, "forbidden", "admin key required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// FromContext returns the authenticated workspace.
func FromContext(ctx context.Context) (*Workspace, bool) {
	ws, ok := ctx.Value(ctxKey{}).(*Workspace)
	return ws, ok
}

// MustFromContext returns the workspace or nil.
func MustFromContext(ctx context.Context) *Workspace {
	ws, _ := FromContext(ctx)
	return ws
}

func writeAuthError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"code": code, "message": message, "type": "gateway_error"},
	})
}
