package mcp

type MCPHandler interface {
	HandleToolCall(tool string, args map[string]interface{}) (interface{}, error)
}
