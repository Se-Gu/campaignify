package segment

import (
	"fmt"
	"slices"
)

// outputSchema is the JSON Schema of Rule for structured outputs, built from
// the reference data. Structured outputs accept no recursion and no length
// or numeric keywords (minLength, maxItems, minimum, ...), so the schema
// fixes the shape and the enumerations, and states the limits only in
// descriptions; validateRule enforces them (architecture §7.1, §7.4).
//
// Each text attribute gets its own condition variant, so its values are an
// enum and an unknown city cannot be produced. The consent fields are not in
// the schema at all: the model has no way to name them.
func outputSchema() map[string]any {
	compareOps := enum(optionValues(CompareOperators)...)

	var variants []any
	for _, a := range Attributes() {
		switch a.Type {
		case TypeAttributeText:
			variants = append(variants, object(fmt.Sprintf("The user's %s is one of (is) or none of (is_not) the values.", a.Name), map[string]any{
				"type":      enum(string(TypeAttributeText)),
				"attribute": enum(a.Name),
				"operator":  enum(optionValues(TextOperators)...),
				"values": array(enum(optionValues(a.Values)...),
					fmt.Sprintf("1 to %d distinct values.", MaxValues)),
			}))
		case TypeAttributeNumber:
			variants = append(variants, object(fmt.Sprintf("Compares the user's %s with value.", a.Name), map[string]any{
				"type":      enum(string(TypeAttributeNumber)),
				"attribute": enum(a.Name),
				"operator":  compareOps,
				"value":     integer(fmt.Sprintf("%d to %d.", *a.Min, *a.Max)),
			}))
		}
	}
	variants = append(variants, object("Compares how many times the user did event in the last in_the_last_days days with count. \"Did not\" is count eq 0.", map[string]any{
		"type":             enum(string(TypeEvent)),
		"event":            enum(eventNames()...),
		"count_operator":   compareOps,
		"count":            integer(fmt.Sprintf("%d to %d.", MinCount, MaxCount)),
		"in_the_last_days": integer(fmt.Sprintf("%d to %d.", MinDays, MaxDays)),
	}))

	logic := enum(string(And), string(Or))
	group := object("", map[string]any{
		"operator":   logic,
		"conditions": array(map[string]any{"anyOf": variants}, fmt.Sprintf("1 to %d conditions.", MaxConditionsPerGroup)),
	})
	return object("", map[string]any{
		"segment_name":    str(fmt.Sprintf("A short name for the segment, at most %d characters.", MaxSegmentNameLength)),
		"groups_operator": logic,
		"groups":          array(group, fmt.Sprintf("1 to %d condition groups.", MaxGroups)),
		"assumptions": array(map[string]any{"type": "string"},
			fmt.Sprintf("Interpretations you made, at most %d, each at most %d characters.", MaxNotes, MaxNoteLength)),
		"unsupported": array(map[string]any{"type": "string"},
			fmt.Sprintf("Parts of the brief the rule cannot express, at most %d, each at most %d characters.", MaxNotes, MaxNoteLength)),
	})
}

// object is a closed object whose properties are all required.
func object(description string, props map[string]any) map[string]any {
	required := make([]string, 0, len(props))
	for k := range props {
		required = append(required, k)
	}
	slices.Sort(required)
	o := map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
	if description != "" {
		o["description"] = description
	}
	return o
}

func array(items map[string]any, description string) map[string]any {
	return map[string]any{"type": "array", "items": items, "description": description}
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func integer(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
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
