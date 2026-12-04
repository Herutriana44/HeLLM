package gateway

import (
	"net/http"
	"strconv"

	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
)

func (s *Server) handleListModels(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   s.router.Models(),
	})
}

func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	q, err := s.billing.Quota(ws.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	report, err := s.billing.Usage(ws.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": ws.ID,
		"records":      s.audit.List(ws.ID, limit),
	})
}

type localModel struct {
	ID        string `json:"id"`
	Provider  string `json:"provider"`
	Loaded    bool   `json:"loaded"`
	SizeVRAM  int64  `json:"size_vram_bytes,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

func (s *Server) handleLocalModels(w http.ResponseWriter, r *http.Request) {
	modelsOut := []localModel{}
	seen := map[string]bool{}
	for _, b := range s.router.LocalBackends() {
		for _, m := range b.Models {
			modelsOut = append(modelsOut, localModel{ID: m, Provider: b.Name})
			seen[m] = true
		}
	}
	if s.ollama != nil {
		running, err := s.ollama.Running(r.Context())
		if err == nil {
			byName := map[string]bool{}
			for _, rm := range running {
				byName[rm.Model] = true
				byName[rm.Name] = true
				for i := range modelsOut {
					if modelsOut[i].ID == rm.Name || modelsOut[i].ID == rm.Model {
						modelsOut[i].Loaded = true
						modelsOut[i].SizeVRAM = rm.SizeVRAM
						modelsOut[i].ExpiresAt = rm.ExpiresAt
					}
				}
			}
			_ = byName
		}
		if tags, err := s.ollama.Tags(r.Context()); err == nil {
			for _, t := range tags {
				key := t.Name
				if key == "" {
					key = t.Model
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				modelsOut = append(modelsOut, localModel{ID: key, Provider: "ollama"})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": modelsOut})
}

func (s *Server) handleLocalModelHealth(w http.ResponseWriter, r *http.Request) {
	name := pathParam(r, "name")
	backend, model, err := s.router.Resolve(r.Context(), "local:"+name)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"model": name, "status": "unavailable", "error": err.Error(),
		})
		return
	}
	loaded := false
	var vram int64
	if s.ollama != nil {
		if running, err := s.ollama.Running(r.Context()); err == nil {
			for _, m := range running {
				if m.Name == model || m.Model == model {
					loaded = true
					vram = m.SizeVRAM
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"model": model, "provider": backend.Name, "status": "ok",
		"loaded": loaded, "size_vram_bytes": vram,
	})
}

func (s *Server) handleLocalModelLoad(w http.ResponseWriter, r *http.Request) {
	if s.ollama == nil {
		writeError(w, r, models.ErrProviderUnavailable(nil))
		return
	}
	name := pathParam(r, "name")
	if err := s.ollama.Load(r.Context(), name); err != nil {
		writeError(w, r, models.ErrProviderUnavailable(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": name, "status": "loaded"})
}

func (s *Server) handleLocalModelUnload(w http.ResponseWriter, r *http.Request) {
	if s.ollama == nil {
		writeError(w, r, models.ErrProviderUnavailable(nil))
		return
	}
	name := pathParam(r, "name")
	if err := s.ollama.Unload(r.Context(), name); err != nil {
		writeError(w, r, models.ErrProviderUnavailable(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": name, "status": "unloaded"})
}

func (s *Server) handleGPUStats(w http.ResponseWriter, r *http.Request) {
	if s.ollama == nil {
		writeError(w, r, models.ErrProviderUnavailable(nil))
		return
	}
	stats, err := s.ollama.Stats(r.Context())
	if err != nil {
		writeError(w, r, models.ErrProviderUnavailable(err))
		return
	}
	writeJSON(w, http.StatusOK, stats)
}
