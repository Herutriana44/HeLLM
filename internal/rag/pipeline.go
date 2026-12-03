package rag

type RAGPipeline interface {
	Retrieve(query string) (string, error)
}
