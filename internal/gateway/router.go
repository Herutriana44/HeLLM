package gateway

import "github.com/Herutriana44/HeLLM/internal/models"

type Router interface {
	Route(req models.LLMRequest) (models.Provider, error)
}
