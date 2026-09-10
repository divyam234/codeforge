package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/divyam234/codeforge/internal/mcp"
	"github.com/google/jsonschema-go/jsonschema"
)

const virtualCapabilityPrefix = "cf://"

type VirtualCapabilitySummary struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	ReadOnly    bool   `json:"read_only"`
	Destructive bool   `json:"destructive"`
	OpenWorld   bool   `json:"open_world"`
	ExecuteVia  string `json:"execute_via"`
}

type VirtualCapabilityInfo struct {
	VirtualCapabilitySummary
	InputSchema any `json:"input_schema"`
}

type VirtualCapabilityResult struct {
	URI    string `json:"uri"`
	Name   string `json:"name"`
	Result any    `json:"result"`
}

type virtualCapability struct {
	summary  VirtualCapabilitySummary
	schema   *jsonschema.Schema
	resolved *jsonschema.Resolved
	invoke   func(context.Context, string, map[string]any) (any, error)
}

func addVirtualCapability[In, Out any](r *Registry, spec mcp.ToolSpec, handler func(context.Context, In) (Out, error)) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		panic("empty virtual capability name")
	}
	if handler == nil {
		panic("nil virtual capability handler: " + name)
	}
	if r.virtuals == nil {
		r.virtuals = make(map[string]virtualCapability)
	}
	if _, exists := r.virtuals[name]; exists {
		panic("duplicate virtual capability: " + name)
	}

	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic("infer virtual capability input schema for " + name + ": " + err.Error())
	}
	if spec.InputSchemaTransform != nil {
		spec.InputSchemaTransform(schema)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic("resolve virtual capability input schema for " + name + ": " + err.Error())
	}
	executeVia := "write.content"
	if spec.ReadOnly {
		executeVia = "read.arguments"
	}
	capability := virtualCapability{
		summary: VirtualCapabilitySummary{
			URI: virtualCapabilityPrefix + name, Name: name, Title: spec.Title,
			Description: spec.Description, ReadOnly: spec.ReadOnly, Destructive: spec.Destructive,
			OpenWorld: spec.OpenWorld, ExecuteVia: executeVia,
		},
		schema: schema, resolved: resolved,
	}
	capability.invoke = func(ctx context.Context, cwd string, arguments map[string]any) (any, error) {
		input, err := decodeVirtualInput[In](schema, resolved, cwd, arguments)
		if err != nil {
			return nil, fmt.Errorf("invalid %s arguments: %w", name, err)
		}
		return handler(ctx, input)
	}
	r.virtuals[name] = capability
}

func decodeVirtualInput[In any](schema *jsonschema.Schema, resolved *jsonschema.Resolved, cwd string, arguments map[string]any) (In, error) {
	var zero In
	values := make(map[string]any, len(arguments)+1)
	for key, value := range arguments {
		values[key] = value
	}
	if _, exists := values["cwd"]; !exists && schemaDeclaresProperty(schema, "cwd") && strings.TrimSpace(cwd) != "" {
		values["cwd"] = cwd
	}
	data, err := json.Marshal(values)
	if err != nil {
		return zero, err
	}
	var validated any = make(map[string]any)
	if err := json.Unmarshal(data, &validated); err != nil {
		return zero, err
	}
	if resolved != nil {
		if err := resolved.ApplyDefaults(&validated); err != nil {
			return zero, fmt.Errorf("apply schema defaults: %w", err)
		}
		if err := resolved.Validate(&validated); err != nil {
			return zero, err
		}
		data, err = json.Marshal(validated)
		if err != nil {
			return zero, err
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var input In
	if err := decoder.Decode(&input); err != nil {
		return zero, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return zero, errors.New("multiple JSON values are not allowed")
		}
		return zero, err
	}
	return input, nil
}

func schemaDeclaresProperty(schema *jsonschema.Schema, property string) bool {
	found := false
	walkSchema(schema, func(current *jsonschema.Schema) {
		if found || current.Properties == nil {
			return
		}
		_, found = current.Properties[property]
	})
	return found
}

func (r *Registry) virtualCatalog() []VirtualCapabilitySummary {
	items := make([]VirtualCapabilitySummary, 0, len(r.virtuals))
	for _, capability := range r.virtuals {
		items = append(items, capability.summary)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

func (r *Registry) readVirtual(ctx context.Context, cwd string, input ReadInput) (ReadOutput, bool, error) {
	name, ok := virtualCapabilityName(input.Path)
	if !ok {
		return ReadOutput{}, false, nil
	}
	if name == "" {
		return ReadOutput{
			CWD: cwd, Path: virtualCapabilityPrefix, Type: "capability_catalog",
			Capabilities: r.virtualCatalog(),
		}, true, nil
	}
	capability, exists := r.virtuals[name]
	if !exists {
		return ReadOutput{}, true, fmt.Errorf("virtual capability %q not found; read %s to list available capabilities", name, virtualCapabilityPrefix)
	}
	info := &VirtualCapabilityInfo{VirtualCapabilitySummary: capability.summary, InputSchema: capability.schema}
	if input.Arguments == nil {
		return ReadOutput{
			CWD: cwd, Path: capability.summary.URI, Type: "capability",
			Content: virtualCapabilityDocs(*info), Capability: info,
		}, true, nil
	}
	if !capability.summary.ReadOnly {
		return ReadOutput{}, true, fmt.Errorf("virtual capability %q mutates state; execute it with write path=%q and content containing a JSON object", name, capability.summary.URI)
	}
	result, err := capability.invoke(ctx, cwd, input.Arguments)
	if err != nil {
		return ReadOutput{}, true, err
	}
	return ReadOutput{
		CWD: cwd, Path: capability.summary.URI, Type: "capability_result",
		CapabilityResult: &VirtualCapabilityResult{URI: capability.summary.URI, Name: name, Result: result},
	}, true, nil
}

func (r *Registry) writeVirtual(ctx context.Context, cwd string, input WriteInput) (WriteOutput, bool, error) {
	name, ok := virtualCapabilityName(input.Path)
	if !ok {
		return WriteOutput{}, false, nil
	}
	if name == "" {
		return WriteOutput{}, true, errors.New("write cf:// requires a capability name; read cf:// to list available capabilities")
	}
	capability, exists := r.virtuals[name]
	if !exists {
		return WriteOutput{}, true, fmt.Errorf("virtual capability %q not found; read %s to list available capabilities", name, virtualCapabilityPrefix)
	}
	if capability.summary.ReadOnly {
		return WriteOutput{}, true, fmt.Errorf("virtual capability %q is read-only; execute it with read path=%q and arguments", name, capability.summary.URI)
	}
	if name != "plan_control" {
		if err := r.requireBuildMode(ctx, cwd, capability.summary.URI); err != nil {
			return WriteOutput{}, true, err
		}
	}
	arguments, err := decodeVirtualArguments(input.Content)
	if err != nil {
		return WriteOutput{}, true, fmt.Errorf("invalid %s content: %w", name, err)
	}
	result, err := capability.invoke(ctx, cwd, arguments)
	if err != nil {
		return WriteOutput{}, true, err
	}
	return WriteOutput{
		CWD: cwd, Type: "capability",
		CapabilityResult: &VirtualCapabilityResult{URI: capability.summary.URI, Name: name, Result: result},
	}, true, nil
}

func decodeVirtualArguments(content string) (map[string]any, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, errors.New("content must be a JSON object; use {} when the capability has no arguments")
	}
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	var arguments map[string]any
	if err := decoder.Decode(&arguments); err != nil {
		return nil, err
	}
	if arguments == nil {
		return nil, errors.New("content must be a JSON object")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("multiple JSON values are not allowed")
		}
		return nil, err
	}
	return arguments, nil
}

func virtualCapabilityName(path string) (string, bool) {
	path = strings.TrimSpace(path)
	if !strings.HasPrefix(strings.ToLower(path), virtualCapabilityPrefix) {
		return "", false
	}
	name := strings.Trim(strings.TrimSpace(path[len(virtualCapabilityPrefix):]), "/")
	return name, true
}

func virtualCapabilityDocs(info VirtualCapabilityInfo) string {
	schema, err := json.MarshalIndent(info.InputSchema, "", "  ")
	if err != nil {
		schema = []byte("{}")
	}
	return fmt.Sprintf("# %s — %s\n\n%s\n\nExecute via `%s`.\n\n## Input schema\n\n```json\n%s\n```", info.Name, info.Title, info.Description, info.ExecuteVia, schema)
}
