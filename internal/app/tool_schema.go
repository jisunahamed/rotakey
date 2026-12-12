package app

import "strconv"

// Some clients serialize JSON Schema size constraints as strings. Normalize
// them regardless of which provider or text protocol receives the tools.
func normalizeToolSchemas(payload map[string]any) {
	tools, ok := cloneRequestValue(payload["tools"]).([]any)
	if !ok {
		return
	}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		function, _ := tool["function"].(map[string]any)
		normalizeSchemaSizes(function["parameters"])
		normalizeSchemaSizes(tool["parameters"])
		normalizeSchemaSizes(tool["input_schema"])
	}
	payload["tools"] = tools
}

func normalizeSchemaSizes(value any) {
	schema, ok := value.(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"minLength", "maxLength", "minItems", "maxItems",
		"minProperties", "maxProperties", "minContains", "maxContains"} {
		if raw, ok := schema[key].(string); ok {
			if size, err := strconv.ParseInt(raw, 10, 64); err == nil && size >= 0 {
				schema[key] = size
			}
		}
	}
	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		children, _ := schema[key].(map[string]any)
		for _, child := range children {
			normalizeSchemaSizes(child)
		}
	}
	for _, key := range []string{"items", "additionalItems", "additionalProperties", "contains",
		"propertyNames", "not", "if", "then", "else", "unevaluatedItems", "unevaluatedProperties",
		"prefixItems", "allOf", "anyOf", "oneOf"} {
		if children, ok := schema[key].([]any); ok {
			for _, child := range children {
				normalizeSchemaSizes(child)
			}
		} else {
			normalizeSchemaSizes(schema[key])
		}
	}
}
