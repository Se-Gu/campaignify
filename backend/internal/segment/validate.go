package segment

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Lookups built once from the reference data in refdata.go, so the validator,
// the compiler and Describe cannot drift from it.
var (
	attributesByName = map[string]Attribute{}
	// valueLabels maps a text attribute to its allowed values and their labels.
	valueLabels    = map[string]map[string]string{}
	eventsByName   = map[string]Event{}
	textOpLabels   = optionLabels(TextOperators)
	compareLabels  = optionLabels(CompareOperators)
	logicLabelsSQL = map[Logic]string{And: "AND", Or: "OR"}
)

func init() {
	for _, a := range Attributes() {
		attributesByName[a.Name] = a
		if a.Type == TypeAttributeText {
			valueLabels[a.Name] = optionLabels(a.Values)
		}
	}
	for _, e := range Events {
		eventsByName[e.Name] = e
	}
}

func optionLabels(opts []Option) map[string]string {
	m := make(map[string]string, len(opts))
	for _, o := range opts {
		m[o.Value] = o.Label
	}
	return m
}

type checker struct{ errs validation.Errors }

func (c *checker) add(path, code, format string, a ...any) {
	c.errs = append(c.errs, validation.FieldError{Path: path, Code: code, Message: fmt.Sprintf(format, a...)})
}

// validateRule runs every semantic check of architecture §7.2 that the
// thin version covers. It returns nil when the rule is valid.
func validateRule(r Rule) validation.Errors {
	c := &checker{}
	if strings.TrimSpace(r.SegmentName) == "" {
		c.add("segment_name", validation.CodeRequired, "segment_name is required")
	} else if n := utf8.RuneCountInString(r.SegmentName); n > MaxSegmentNameLength {
		c.add("segment_name", validation.CodeTooLong, "segment_name is %d characters; the limit is %d", n, MaxSegmentNameLength)
	}
	if _, ok := logicLabelsSQL[r.GroupsOperator]; !ok {
		c.add("groups_operator", CodeInvalidLogic, "groups_operator must be \"and\" or \"or\", not %q", r.GroupsOperator)
	}
	if n := len(r.Groups); n < 1 || n > MaxGroups {
		c.add("groups", CodeGroupCount, "a rule needs 1 to %d groups; it has %d", MaxGroups, n)
	}
	for gi, g := range r.Groups {
		gp := fmt.Sprintf("groups[%d]", gi)
		if _, ok := logicLabelsSQL[g.Operator]; !ok {
			c.add(gp+".operator", CodeInvalidLogic, "%s.operator must be \"and\" or \"or\", not %q", gp, g.Operator)
		}
		if n := len(g.Conditions); n < 1 || n > MaxConditionsPerGroup {
			c.add(gp+".conditions", CodeConditionCount, "a group needs 1 to %d conditions; it has %d", MaxConditionsPerGroup, n)
		}
		for ci, cond := range g.Conditions {
			c.condition(fmt.Sprintf("%s.conditions[%d]", gp, ci), cond)
		}
		if g.Operator == And {
			c.contradictions(gp, g)
		}
	}
	c.notes("assumptions", r.Assumptions)
	c.notes("unsupported", r.Unsupported)
	if len(c.errs) == 0 {
		return nil
	}
	return c.errs
}

func (c *checker) condition(p string, cond Condition) {
	switch cond.Type {
	case TypeAttributeText:
		c.unexpected(p, cond, "value", "event", "count_operator", "count", "in_the_last_days")
		a, ok := attributesByName[cond.Attribute]
		if !ok || a.Type != TypeAttributeText {
			c.add(p+".attribute", CodeUnknownAttribute, "%q is not a text attribute", cond.Attribute)
		}
		if _, ok := textOpLabels[cond.Operator]; !ok {
			c.add(p+".operator", CodeInvalidOperator, "operator must be \"is\" or \"is_not\", not %q", cond.Operator)
		}
		switch n := len(cond.Values); {
		case n == 0:
			c.add(p+".values", CodeEmptyValues, "values must list at least one value")
		case n > MaxValues:
			c.add(p+".values", CodeTooManyValues, "values lists %d values; the limit is %d", n, MaxValues)
		}
		allowed := valueLabels[cond.Attribute]
		seen := map[string]bool{}
		for vi, v := range cond.Values {
			vp := fmt.Sprintf("%s.values[%d]", p, vi)
			if allowed != nil {
				if _, ok := allowed[v]; !ok {
					c.add(vp, CodeUnknownValue, "%q is not a known value of %s", v, cond.Attribute)
				}
			}
			if seen[v] {
				c.add(vp, CodeDuplicateValue, "%q is listed more than once", v)
			}
			seen[v] = true
		}
	case TypeAttributeNumber:
		c.unexpected(p, cond, "values", "event", "count_operator", "count", "in_the_last_days")
		a, ok := attributesByName[cond.Attribute]
		if !ok || a.Type != TypeAttributeNumber {
			c.add(p+".attribute", CodeUnknownAttribute, "%q is not a number attribute", cond.Attribute)
		}
		if _, ok := compareLabels[cond.Operator]; !ok {
			c.add(p+".operator", CodeInvalidOperator, "operator must be one of eq, neq, gt, gte, lt, lte, not %q", cond.Operator)
		}
		if cond.Value == nil {
			c.add(p+".value", validation.CodeRequired, "value is required")
		} else if ok && a.Min != nil && a.Max != nil && (*cond.Value < *a.Min || *cond.Value > *a.Max) {
			c.add(p+".value", CodeOutOfRange, "%s must be between %d and %d, not %d", cond.Attribute, *a.Min, *a.Max, *cond.Value)
		}
	case TypeEvent:
		c.unexpected(p, cond, "attribute", "operator", "values", "value")
		if _, ok := eventsByName[cond.Event]; !ok {
			c.add(p+".event", CodeUnknownEvent, "%q is not a known event", cond.Event)
		}
		if _, ok := compareLabels[cond.CountOperator]; !ok {
			c.add(p+".count_operator", CodeInvalidOperator, "count_operator must be one of eq, neq, gt, gte, lt, lte, not %q", cond.CountOperator)
		}
		if cond.Count == nil {
			c.add(p+".count", validation.CodeRequired, "count is required")
		} else if *cond.Count < MinCount || *cond.Count > MaxCount {
			c.add(p+".count", CodeOutOfRange, "count must be between %d and %d, not %d", MinCount, MaxCount, *cond.Count)
		}
		if cond.InTheLastDays == nil {
			c.add(p+".in_the_last_days", validation.CodeRequired, "in_the_last_days is required")
		} else if *cond.InTheLastDays < MinDays || *cond.InTheLastDays > MaxDays {
			c.add(p+".in_the_last_days", CodeOutOfRange, "in_the_last_days must be between %d and %d, not %d", MinDays, MaxDays, *cond.InTheLastDays)
		}
	default:
		c.add(p+".type", CodeUnknownType, "type must be attribute_text, attribute_number or event, not %q", cond.Type)
	}
}

// unexpected reports the named fields when they are present on cond.
func (c *checker) unexpected(p string, cond Condition, fields ...string) {
	for _, f := range fields {
		present := false
		switch f {
		case "attribute":
			present = cond.Attribute != ""
		case "operator":
			present = cond.Operator != ""
		case "values":
			present = cond.Values != nil
		case "value":
			present = cond.Value != nil
		case "event":
			present = cond.Event != ""
		case "count_operator":
			present = cond.CountOperator != ""
		case "count":
			present = cond.Count != nil
		case "in_the_last_days":
			present = cond.InTheLastDays != nil
		}
		if present {
			c.add(p+"."+f, CodeUnexpectedField, "%s does not belong to a %s condition", f, cond.Type)
		}
	}
}

// contradictions flags, inside one AND group, a text value that one
// condition requires and another excludes.
func (c *checker) contradictions(gp string, g Group) {
	is := map[string]map[string]bool{}
	for _, cond := range g.Conditions {
		if cond.Type == TypeAttributeText && cond.Operator == OpIs {
			if is[cond.Attribute] == nil {
				is[cond.Attribute] = map[string]bool{}
			}
			for _, v := range cond.Values {
				is[cond.Attribute][v] = true
			}
		}
	}
	for ci, cond := range g.Conditions {
		if cond.Type != TypeAttributeText || cond.Operator != OpIsNot {
			continue
		}
		for _, v := range cond.Values {
			if is[cond.Attribute][v] {
				c.add(fmt.Sprintf("%s.conditions[%d]", gp, ci), CodeContradiction,
					"%s is both required and excluded to be %q in one \"and\" group", cond.Attribute, v)
			}
		}
	}
}

func (c *checker) notes(field string, notes []string) {
	if len(notes) > MaxNotes {
		c.add(field, CodeTooManyNotes, "%s has %d entries; the limit is %d", field, len(notes), MaxNotes)
	}
	for i, n := range notes {
		if l := utf8.RuneCountInString(n); l > MaxNoteLength {
			c.add(fmt.Sprintf("%s[%d]", field, i), validation.CodeTooLong, "%s[%d] is %d characters; the limit is %d", field, i, l, MaxNoteLength)
		}
	}
}
