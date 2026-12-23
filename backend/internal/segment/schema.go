package segment

import "slices"

// outputSchema is the JSON Schema of Rule for structured outputs, built from
// the reference data. It is non-recursive and uses no length keywords:
// counts and lengths are enforced by validateRule (architecture §7.1, §7.4).
// Each text attribute gets its own variant, so its values are an enum and an
// unknown city cannot be produced.
func outputSchema() map[string]any {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	compareOps := enum(optionValues(CompareOperators)...)

	var variants []any
	for _, a := range Attributes() {
		switch a.Type {
		case TypeAttributeText:
			variants = append(variants, object(map[string]any{
				"type":      enum(string(TypeAttributeText)),
				"attribute": enum(a.Name),
				"operator":  enum(optionValues(TextOperators)...),
				"values":    map[string]any{"type": "array", "items": enum(optionValues(a.Values)...)},
			}))
		case TypeAttributeNumber:
			variants = append(variants, object(map[string]any{
				"type":      enum(string(TypeAttributeNumber)),
				"attribute": enum(a.Name),
				"operator":  compareOps,
				"value":     integer,
			}))
		}
	}
	events := make([]string, len(Events))
	for i, e := range Events {
		events[i] = e.Name
	}
	variants = append(variants, object(map[string]any{
		"type":             enum(string(TypeEvent)),
		"event":            enum(events...),
		"count_operator":   compareOps,
		"count":            integer,
		"in_the_last_days": integer,
	}))

	logic := enum(string(And), string(Or))
	group := object(map[string]any{
		"operator":   logic,
		"conditions": map[string]any{"type": "array", "items": map[string]any{"anyOf": variants}},
	})
	return object(map[string]any{
		"segment_name":    str,
		"groups_operator": logic,
		"groups":          map[string]any{"type": "array", "items": group},
		"assumptions":     map[string]any{"type": "array", "items": str},
		"unsupported":     map[string]any{"type": "array", "items": str},
	})
}

// object is a closed object whose properties are all required.
func object(props map[string]any) map[string]any {
	required := make([]string, 0, len(props))
	for k := range props {
		required = append(required, k)
	}
	slices.Sort(required)
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

func enum(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

func optionValues(opts []Option) []string {
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = o.Value
	}
	return out
}
