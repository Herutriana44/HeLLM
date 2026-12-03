package models

type Provider string

const (
	LocalOllama   Provider = "ollama"
	LocalVLLM     Provider = "vllm"
	CloudOpenAI   Provider = "openai"
)

type LLMRequest struct {
	Model    string
	Messages []Message
	Stream   bool
}

type Message struct {
	Role    string
	Content string
}
