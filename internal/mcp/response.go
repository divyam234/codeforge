package mcp

import (
	"encoding/json"
	"strings"
)

// ToolResponse is the uniform structuredContent envelope returned by every
// successful CodeForge tool call. Tool-specific data lives under Result while
// common presentation and control metadata stays stable across the tool set.
type ToolResponse[T any] struct {
	Status    string   `json:"status"`
	Summary   string   `json:"summary,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Result    T        `json:"result"`
}

func wrapToolResponse[T any](spec ToolSpec, value T) ToolResponse[T] {
	response := ToolResponse[T]{Status: "ok", Result: value}
	response.Summary = strings.TrimSpace(spec.InvokedStatus)
	if response.Summary == "" && strings.TrimSpace(spec.Title) != "" {
		response.Summary = strings.TrimSpace(spec.Title) + " completed"
	}

	data, err := json.Marshal(value)
	if err != nil {
		return response
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		return response
	}
	if truncated, ok := object["truncated"].(bool); ok {
		response.Truncated = truncated
	}
	if warnings, ok := object["warnings"].([]any); ok {
		for _, warning := range warnings {
			if text, ok := warning.(string); ok && strings.TrimSpace(text) != "" {
				response.Warnings = append(response.Warnings, text)
			}
		}
	}
	return response
}
