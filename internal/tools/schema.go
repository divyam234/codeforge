package tools

import "github.com/google/jsonschema-go/jsonschema"

func readInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "mode", "hashline", "plain")
	setNumberBoundsRecursive(schema, "start_line", 1, 0)
	setNumberBoundsRecursive(schema, "end_line", 1, 0)
	setNumberBoundsRecursive(schema, "depth", 0, 20)
	setNumberBoundsRecursive(schema, "max_entries", 1, 0)
}

func findInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "max_results", 1, 0)
}

func searchInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "max_results", 1, 0)
}

func astGrepInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "skip", 0, 0)
	setMinItemsRecursive(schema, "paths", 1)
}

func astEditInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "ops", 1)
	setEnumRecursive(schema, "mode", "replace", "insert_before", "insert_after")
	setNumberBoundsRecursive(schema, "start_line", 1, 0)
	setNumberBoundsRecursive(schema, "end_line", 1, 0)
	setOperationIDSchema(schema)
}

func astPreviewInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "ops", 1)
}

func astRewriteInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "ops", 1)
	setOperationIDSchema(schema)
}

func editInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "edits", 1)
	setEnumRecursive(schema, "mode", "replace", "insert_before", "insert_after")
	setNumberBoundsRecursive(schema, "start_line", 1, 0)
	setNumberBoundsRecursive(schema, "end_line", 1, 0)
	setOperationIDSchema(schema)
}

func writeInputSchema(schema *jsonschema.Schema) {
	setOperationIDSchema(schema)
}

func bashInputSchema(schema *jsonschema.Schema) {
	setMinItemsRecursive(schema, "argv", 1)
	setNumberBoundsRecursive(schema, "timeout_seconds", 1, 3600)
	setNumberBoundsRecursive(schema, "yield_time_ms", 1, 30000)
	schema.OneOf = commandOrArgvSchemas()
}

func todoInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "op", "set", "init", "view", "start", "done", "drop", "rm", "append", "archive")
	setEnumRecursive(schema, "status", "pending", "in_progress", "completed", "cancelled", "abandoned")
	setEnumRecursive(schema, "priority", "high", "medium", "low")
	setOperationIDSchema(schema)
}

func todoUpdateInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "set", "init", "start", "done", "drop", "rm", "append", "archive")
	setEnumRecursive(schema, "status", "pending", "in_progress", "completed", "cancelled", "abandoned")
	setEnumRecursive(schema, "priority", "high", "medium", "low")
	setOperationIDSchema(schema)
}

func planInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "op", "draft", "start", "revise", "status", "approve", "build", "reset")
	setNumberBoundsRecursive(schema, "max_chars", 1, 0)
	setOperationIDSchema(schema)
}

func planDraftInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "max_chars", 1, 0)
}

func planStatusInputSchema(schema *jsonschema.Schema) {
	setNumberBoundsRecursive(schema, "max_chars", 1, 0)
}

func planControlInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "start", "revise", "approve", "build", "reset")
	setNumberBoundsRecursive(schema, "max_chars", 1, 0)
	setOperationIDSchema(schema)
}

func lspInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "status", "capabilities", "diagnostics", "definition", "references", "hover", "symbols", "rename", "rename_file", "code_actions", "type_definition", "implementation", "reload", "request")
	setNumberBoundsRecursive(schema, "line", 1, 0)
	setNumberBoundsRecursive(schema, "timeout", 1, 60000)
}

func lspInspectInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "status", "capabilities", "diagnostics")
	setNumberBoundsRecursive(schema, "timeout", 1, 60000)
}

func jobInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "start", "poll", "list", "wait", "write", "signal", "restart", "cancel", "forget")
	setEnumRecursive(schema, "restart", "no", "on-failure", "always")
	setEnumRecursive(schema, "for", "ready", "exit", "pattern")
	setEnumRecursive(schema, "signal", "SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT", "SIGKILL")
	setMinItemsRecursive(schema, "argv", 1)
	setNumberBoundsRecursive(schema, "cursor", 0, 0)
	setNumberBoundsRecursive(schema, "timeout_seconds", 1, 3600)
	appendConditional(schema, "start", &jsonschema.Schema{OneOf: commandOrArgvSchemas()})
	for _, action := range []string{"poll", "wait", "write", "signal", "restart", "cancel", "forget"} {
		appendConditional(schema, action, &jsonschema.Schema{Required: []string{"id"}})
	}
	appendConditional(schema, "signal", &jsonschema.Schema{Required: []string{"signal"}})
}

func jobStatusInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "poll", "list", "wait")
	setEnumRecursive(schema, "for", "ready", "exit", "pattern")
	setNumberBoundsRecursive(schema, "cursor", 0, 0)
	setNumberBoundsRecursive(schema, "timeout_seconds", 1, 3600)
	appendConditional(schema, "poll", &jsonschema.Schema{Required: []string{"id"}})
	waitSchema := &jsonschema.Schema{Required: []string{"id"}}
	pattern := any("pattern")
	waitSchema.AllOf = append(waitSchema.AllOf, &jsonschema.Schema{
		If:   &jsonschema.Schema{Required: []string{"for"}, Properties: map[string]*jsonschema.Schema{"for": {Const: &pattern}}},
		Then: &jsonschema.Schema{Required: []string{"pattern"}},
	})
	appendConditional(schema, "wait", waitSchema)
}

func jobControlInputSchema(schema *jsonschema.Schema) {
	setEnumRecursive(schema, "action", "start", "write", "signal", "resize", "restart", "cancel", "forget")
	setEnumRecursive(schema, "restart", "no", "on-failure", "always")
	setEnumRecursive(schema, "signal", "SIGINT", "SIGTERM", "SIGHUP", "SIGQUIT", "SIGKILL")
	setMinItemsRecursive(schema, "argv", 1)
	setNumberBoundsRecursive(schema, "timeout_seconds", 1, 3600)
	setStringBoundsRecursive(schema, "name", 1, 64, `^[A-Za-z0-9._-]+$`)
	appendConditional(schema, "start", &jsonschema.Schema{OneOf: commandOrArgvSchemas()})
	for _, action := range []string{"write", "signal", "resize", "restart", "cancel", "forget"} {
		appendConditional(schema, action, &jsonschema.Schema{Required: []string{"id"}})
	}
	appendConditional(schema, "signal", &jsonschema.Schema{Required: []string{"signal"}})
	appendConditional(schema, "resize", &jsonschema.Schema{Required: []string{"rows", "cols"}})
	setNumberBoundsRecursive(schema, "rows", 1, 1000)
	setNumberBoundsRecursive(schema, "cols", 1, 1000)
	setNumberBoundsRecursive(schema, "expected_seconds", 1, 86400)
}

func commandOrArgvSchemas() []*jsonschema.Schema {
	return []*jsonschema.Schema{
		{Required: []string{"command"}, Not: &jsonschema.Schema{Required: []string{"argv"}}},
		{Required: []string{"argv"}, Not: &jsonschema.Schema{Required: []string{"command"}}},
	}
}

func appendConditional(schema *jsonschema.Schema, value string, thenSchema *jsonschema.Schema) {
	constant := any(value)
	schema.AllOf = append(schema.AllOf, &jsonschema.Schema{
		If: &jsonschema.Schema{
			Required: []string{"action"},
			Properties: map[string]*jsonschema.Schema{
				"action": {Const: &constant},
			},
		},
		Then: thenSchema,
	})
}

func setOperationIDSchema(schema *jsonschema.Schema) {
	walkSchema(schema, func(current *jsonschema.Schema) {
		field := current.Properties["operation_id"]
		if field == nil {
			return
		}
		min := 1
		max := 128
		field.MinLength = &min
		field.MaxLength = &max
		field.Pattern = `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`
	})
}

func setEnumRecursive(schema *jsonschema.Schema, property string, values ...string) {
	walkSchema(schema, func(current *jsonschema.Schema) {
		field := current.Properties[property]
		if field == nil {
			return
		}
		field.Enum = make([]any, len(values))
		for i, value := range values {
			field.Enum[i] = value
		}
	})
}

func setStringBoundsRecursive(schema *jsonschema.Schema, property string, minimum, maximum int, pattern string) {
	walkSchema(schema, func(current *jsonschema.Schema) {
		field := current.Properties[property]
		if field == nil {
			return
		}
		field.MinLength = jsonschema.Ptr(minimum)
		field.MaxLength = jsonschema.Ptr(maximum)
		if pattern != "" {
			field.Pattern = pattern
		}
	})
}

func setNumberBoundsRecursive(schema *jsonschema.Schema, property string, minimum, maximum float64) {
	walkSchema(schema, func(current *jsonschema.Schema) {
		field := current.Properties[property]
		if field == nil {
			return
		}
		field.Minimum = jsonschema.Ptr(minimum)
		if maximum > 0 {
			field.Maximum = jsonschema.Ptr(maximum)
		}
	})
}

func setMinItemsRecursive(schema *jsonschema.Schema, property string, minimum int) {
	walkSchema(schema, func(current *jsonschema.Schema) {
		field := current.Properties[property]
		if field != nil {
			field.MinItems = jsonschema.Ptr(minimum)
		}
	})
}

func walkSchema(schema *jsonschema.Schema, visit func(*jsonschema.Schema)) {
	if schema == nil {
		return
	}
	visit(schema)
	for _, child := range schema.Defs {
		walkSchema(child, visit)
	}
	for _, child := range schema.Properties {
		walkSchema(child, visit)
	}
	walkSchema(schema.Items, visit)
	walkSchema(schema.AdditionalProperties, visit)
	for _, list := range [][]*jsonschema.Schema{schema.AllOf, schema.AnyOf, schema.OneOf, schema.PrefixItems} {
		for _, child := range list {
			walkSchema(child, visit)
		}
	}
	walkSchema(schema.Not, visit)
	walkSchema(schema.If, visit)
	walkSchema(schema.Then, visit)
	walkSchema(schema.Else, visit)
}
