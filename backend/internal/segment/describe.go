package segment

import (
	"fmt"
	"strings"
)

// describe renders rule_text from a validated rule, for example:
//
//	City is one of İstanbul AND Added to cart at least 1 time in the last
//	30 days AND Purchased exactly 0 times in the last 30 days
//
// Several groups are each wrapped in parentheses when they hold more than one
// condition. Only labels from the reference data and numbers appear; nothing
// the model wrote as free text (segment_name, notes) is included.
func describe(r Rule) string {
	groups := make([]string, 0, len(r.Groups))
	for _, g := range r.Groups {
		conds := make([]string, 0, len(g.Conditions))
		for _, c := range g.Conditions {
			conds = append(conds, describeCondition(c))
		}
		text := strings.Join(conds, " "+logicLabelsSQL[g.Operator]+" ")
		if len(r.Groups) > 1 && len(conds) > 1 {
			text = "(" + text + ")"
		}
		groups = append(groups, text)
	}
	return strings.Join(groups, " "+logicLabelsSQL[r.GroupsOperator]+" ")
}

func describeCondition(c Condition) string {
	switch c.Type {
	case TypeAttributeText:
		labels := make([]string, len(c.Values))
		for i, v := range c.Values {
			labels[i] = label(valueLabels[c.Attribute], v)
		}
		return fmt.Sprintf("%s %s %s", attributesByName[c.Attribute].Label, label(textOpLabels, c.Operator), strings.Join(labels, ", "))
	case TypeAttributeNumber:
		return fmt.Sprintf("%s %s %d", attributesByName[c.Attribute].Label, label(numberLabels, c.Operator), deref(c.Value))
	case TypeEvent:
		count, days := deref(c.Count), deref(c.InTheLastDays)
		return fmt.Sprintf("%s %s %d %s in the last %d %s", eventsByName[c.Event].Label,
			label(compareLabels, c.CountOperator), count, plural(count, "time", "times"), days, plural(days, "day", "days"))
	}
	return string(c.Type)
}

// numberLabels read naturally after an attribute ("Age is at least 30");
// the builder's comparison labels ("fewer than") are worded for counts.
var numberLabels = map[string]string{
	OpEq: "is", OpNeq: "is not", OpGt: "is over", OpGte: "is at least", OpLt: "is under", OpLte: "is at most",
}

func label(labels map[string]string, v string) string {
	if l, ok := labels[v]; ok {
		return l
	}
	return v
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
