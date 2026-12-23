package segment

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Lookups built once from the reference data in refdata.go, so the validator,
// the compiler and Describe cannot drift from it.
var (
	attributesByName = map[string]Attribute{}
	// valueLabels maps a text attribute to its allowed values and their labels.
	valueLabels = map[string]map[string]string{}
	// foldedValues maps a text attribute to its values keyed by fold(value),
	// for "did you mean" suggestions.
	foldedValues   = map[string]map[string]string{}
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
			foldedValues[a.Name] = map[string]string{}
			for _, v := range a.Values {
				foldedValues[a.Name][fold(v.Value)] = v.Value
			}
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

// fold lowercases and strips the Turkish letters' marks, so "Istanbul",
// "istanbul" and "İSTANBUL" all fold to "istanbul".
var turkishFold = strings.NewReplacer(
	"İ", "i", "I", "i", "ı", "i", "Ş", "s", "ş", "s", "Ğ", "g", "ğ", "g",
	"Ü", "u", "ü", "u", "Ö", "o", "ö", "o", "Ç", "c", "ç", "c", "i̇", "i",
)

func fold(s string) string {
	return strings.ToLower(turkishFold.Replace(strings.TrimSpace(s)))
}

type checker struct{ errs validation.Errors }

func (c *checker) add(path, code, format string, a ...any) {
	c.errs = append(c.errs, validation.FieldError{Path: path, Code: code, Message: fmt.Sprintf(format, a...)})
}

// validateRule runs every semantic check of architecture §7.2. It returns
// nil when the rule is valid. Each problem is one FieldError with the path
// of the offending value, so a repair attempt or the builder can point at it.
func validateRule(r Rule) validation.Errors {
	c := &checker{}
	if strings.TrimSpace(r.SegmentName) == "" {
		c.add("segment_name", validation.CodeRequired, "segment_name is required")
	} else if n := utf8.RuneCountInString(r.SegmentName); n > MaxSegmentNameLength {
		c.add("segment_name", validation.CodeTooLong, "segment_name is %d characters; the limit is %d", n, MaxSegmentNameLength)
	}
	c.logic("groups_operator", r.GroupsOperator)
	if n := len(r.Groups); n < 1 || n > MaxGroups {
		c.add("groups", CodeGroupCount, "a rule needs 1 to %d groups; it has %d", MaxGroups, n)
	}
	for gi, g := range r.Groups {
		gp := fmt.Sprintf("groups[%d]", gi)
		c.logic(gp+".operator", g.Operator)
		if n := len(g.Conditions); n < 1 || n > MaxConditionsPerGroup {
			c.add(gp+".conditions", CodeConditionCount, "a group needs 1 to %d conditions; it has %d", MaxConditionsPerGroup, n)
		}
		for ci, cond := range g.Conditions {
			c.condition(fmt.Sprintf("%s.conditions[%d]", gp, ci), cond)
		}
	}
	// Contradictions are checked only on a rule whose conditions are
	// individually valid, so one mistake is not reported twice.
	if len(c.errs) == 0 {
		c.contradictions(r)
	}
	c.notes("assumptions", r.Assumptions)
	c.notes("unsupported", r.Unsupported)
	if len(c.errs) == 0 {
		return nil
	}
	return c.errs
}

func (c *checker) logic(path string, l Logic) {
	switch {
	case l == "":
		c.add(path, validation.CodeRequired, "%s is required: \"and\" or \"or\"", path)
	case logicLabelsSQL[l] == "":
		c.add(path, CodeInvalidLogic, "%s must be \"and\" or \"or\", not %q", path, l)
	}
}

func (c *checker) condition(p string, cond Condition) {
	switch cond.Type {
	case TypeAttributeText:
		c.unexpected(p, cond, "value", "event", "count_operator", "count", "in_the_last_days")
		a, known := attributesByName[cond.Attribute]
		switch {
		case cond.Attribute == "":
			c.add(p+".attribute", validation.CodeRequired, "attribute is required")
		case !known || a.Type != TypeAttributeText:
			c.add(p+".attribute", CodeUnknownAttribute, "%q is not a text attribute; use one of %s", cond.Attribute, strings.Join(attributeNames(TypeAttributeText), ", "))
		}
		c.operator(p+".operator", cond.Operator, textOpLabels, TextOperators)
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
					c.unknownValue(vp, a, v)
				}
			}
			if seen[v] {
				c.add(vp, CodeDuplicateValue, "%q is listed more than once", v)
			}
			seen[v] = true
		}

	case TypeAttributeNumber:
		c.unexpected(p, cond, "values", "event", "count_operator", "count", "in_the_last_days")
		a, known := attributesByName[cond.Attribute]
		switch {
		case cond.Attribute == "":
			c.add(p+".attribute", validation.CodeRequired, "attribute is required")
		case !known || a.Type != TypeAttributeNumber:
			c.add(p+".attribute", CodeUnknownAttribute, "%q is not a number attribute; use one of %s", cond.Attribute, strings.Join(attributeNames(TypeAttributeNumber), ", "))
			known = false
		}
		opOK := c.operator(p+".operator", cond.Operator, compareLabels, CompareOperators)
		switch {
		case cond.Value == nil:
			c.add(p+".value", validation.CodeRequired, "value is required")
		case known && (*cond.Value < *a.Min || *cond.Value > *a.Max):
			c.add(p+".value", CodeOutOfRange, "%s must be between %d and %d, got %d", cond.Attribute, *a.Min, *a.Max, *cond.Value)
		case known && opOK && compareRange(cond.Operator, *cond.Value).intersect(span{int64(*a.Min), int64(*a.Max)}).empty():
			c.add(p+".value", CodeOutOfRange, "%s %s %d can never match: %s is between %d and %d",
				cond.Attribute, compareLabels[cond.Operator], *cond.Value, cond.Attribute, *a.Min, *a.Max)
		}

	case TypeEvent:
		c.unexpected(p, cond, "attribute", "operator", "values", "value")
		if _, ok := eventsByName[cond.Event]; !ok {
			if cond.Event == "" {
				c.add(p+".event", validation.CodeRequired, "event is required")
			} else {
				c.add(p+".event", CodeUnknownEvent, "%q is not a known event; use one of %s", cond.Event, strings.Join(eventNames(), ", "))
			}
		}
		opOK := c.operator(p+".count_operator", cond.CountOperator, compareLabels, CompareOperators)
		switch {
		case cond.Count == nil:
			c.add(p+".count", validation.CodeRequired, "count is required")
		case *cond.Count < MinCount || *cond.Count > MaxCount:
			c.add(p+".count", CodeOutOfRange, "count must be between %d and %d, got %d", MinCount, MaxCount, *cond.Count)
		case opOK && compareRange(cond.CountOperator, *cond.Count).intersect(span{MinCount, math.MaxInt64}).empty():
			c.add(p+".count", CodeOutOfRange, "%s %d times can never match: a count is never negative", compareLabels[cond.CountOperator], *cond.Count)
		}
		switch {
		case cond.InTheLastDays == nil:
			c.add(p+".in_the_last_days", validation.CodeRequired, "in_the_last_days is required")
		case *cond.InTheLastDays < MinDays || *cond.InTheLastDays > MaxDays:
			c.add(p+".in_the_last_days", CodeOutOfRange, "in_the_last_days must be between %d and %d, got %d", MinDays, MaxDays, *cond.InTheLastDays)
		}

	case "":
		c.add(p+".type", validation.CodeRequired, "type is required: attribute_text, attribute_number or event")
	default:
		c.add(p+".type", CodeUnknownType, "type must be attribute_text, attribute_number or event, not %q", cond.Type)
	}
}

// operator checks a condition's operator and reports whether it is valid.
func (c *checker) operator(path, op string, labels map[string]string, opts []Option) bool {
	if op == "" {
		c.add(path, validation.CodeRequired, "%s is required", lastSegment(path))
		return false
	}
	if _, ok := labels[op]; !ok {
		c.add(path, CodeInvalidOperator, "%s must be one of %s, not %q", lastSegment(path), strings.Join(optionValues(opts), ", "), op)
		return false
	}
	return true
}

// unknownValue reports a text value outside the enumeration, suggesting the
// right spelling when the value differs only in case or Turkish marks
// ("Istanbul" → "İstanbul").
func (c *checker) unknownValue(path string, a Attribute, v string) {
	noun := strings.ToLower(a.Label)
	if s, ok := foldedValues[a.Name][fold(v)]; ok {
		c.add(path, CodeUnknownValue, "%q is not a known %s; did you mean %q?", v, noun, s)
		return
	}
	c.add(path, CodeUnknownValue, "%q is not a known %s", v, noun)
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

// pathed is a condition with its path.
type pathed struct {
	path string
	cond Condition
}

// contradictions reports conditions that can never hold together. It looks
// at each set of conditions that must all be true:
//
//   - with groups_operator "and": every condition of an "and" group, and the
//     single condition of any one-condition group, across all groups;
//   - with groups_operator "or": each "and" group on its own.
//
// Within such a set it finds, per text attribute, a value both required and
// excluded, or two "is" lists with nothing in common; per number attribute,
// and per event and window, comparisons with no value in common.
func (c *checker) contradictions(r Rule) {
	var sets [][]pathed
	var shared []pathed
	for gi, g := range r.Groups {
		if g.Operator != And && len(g.Conditions) != 1 {
			continue
		}
		var set []pathed
		for ci, cond := range g.Conditions {
			set = append(set, pathed{fmt.Sprintf("groups[%d].conditions[%d]", gi, ci), cond})
		}
		if r.GroupsOperator == And {
			shared = append(shared, set...)
		} else {
			sets = append(sets, set)
		}
	}
	if shared != nil {
		sets = append(sets, shared)
	}
	for _, set := range sets {
		c.textContradictions(set)
		c.rangeContradictions(set)
	}
}

func (c *checker) textContradictions(set []pathed) {
	// required[attr] is the intersection of every "is" list so far.
	required := map[string]map[string]bool{}
	for _, pc := range set {
		cond := pc.cond
		if cond.Type != TypeAttributeText || cond.Operator != OpIs {
			continue
		}
		vals := map[string]bool{}
		for _, v := range cond.Values {
			vals[v] = true
		}
		prev, seen := required[cond.Attribute]
		if !seen {
			required[cond.Attribute] = vals
			continue
		}
		both := map[string]bool{}
		for v := range vals {
			if prev[v] {
				both[v] = true
			}
		}
		if len(both) == 0 {
			c.add(pc.path, CodeContradiction, "%s cannot be one of %s and also one of %s: the lists have nothing in common, so nobody matches",
				cond.Attribute, joinSorted(prev), joinSorted(vals))
		}
		required[cond.Attribute] = both
	}
	for _, pc := range set {
		cond := pc.cond
		if cond.Type != TypeAttributeText || cond.Operator != OpIsNot {
			continue
		}
		for _, v := range cond.Values {
			if required[cond.Attribute][v] {
				c.add(pc.path, CodeContradiction, "%s is both required and excluded to be %q, so nobody matches", cond.Attribute, v)
			}
		}
	}
}

func (c *checker) rangeContradictions(set []pathed) {
	type key struct {
		subject string
		days    int
	}
	ranges := map[key]span{}
	// excluded holds the neq values per subject: neq alone never empties a
	// range, but it does once the range has narrowed to that one value
	// (eq 30 with neq 30, or gte 30, lte 30 and neq 30), in either order.
	excluded := map[key]map[int64]bool{}
	for _, pc := range set {
		var (
			k      key
			op     string
			v      int
			domain span
			what   string
		)
		switch cond := pc.cond; cond.Type {
		case TypeAttributeNumber:
			a := attributesByName[cond.Attribute]
			k, op, v = key{subject: cond.Attribute}, cond.Operator, *cond.Value
			domain, what = span{int64(*a.Min), int64(*a.Max)}, cond.Attribute
		case TypeEvent:
			k, op, v = key{subject: cond.Event, days: *cond.InTheLastDays}, cond.CountOperator, *cond.Count
			domain = span{MinCount, math.MaxInt64}
			what = fmt.Sprintf("the %s count in the last %d days", cond.Event, *cond.InTheLastDays)
		default:
			continue
		}
		prev, seen := ranges[k]
		if !seen {
			prev = domain
		}
		next := prev
		if op == OpNeq {
			if excluded[k] == nil {
				excluded[k] = map[int64]bool{}
			}
			excluded[k][int64(v)] = true
		} else {
			next = prev.intersect(compareRange(op, v))
		}
		if !prev.empty() && (next.empty() || next.lo == next.hi && excluded[k][next.lo]) {
			c.add(pc.path, CodeContradiction, "%s cannot be %s %d together with the other conditions on it in this group, so nobody matches",
				what, compareLabels[op], v)
			next = span{1, 0} // report once per subject
		}
		ranges[k] = next
	}
}

// span is an inclusive integer range; lo > hi means empty.
type span struct{ lo, hi int64 }

func (s span) intersect(o span) span { return span{max(s.lo, o.lo), min(s.hi, o.hi)} }
func (s span) empty() bool           { return s.lo > s.hi }

// compareRange is the set of integers x for which "x op v" holds. neq has
// no single range, so it is the whole line.
func compareRange(op string, v int) span {
	n := int64(v)
	switch op {
	case OpEq:
		return span{n, n}
	case OpGt:
		return span{n + 1, math.MaxInt64}
	case OpGte:
		return span{n, math.MaxInt64}
	case OpLt:
		return span{math.MinInt64, n - 1}
	case OpLte:
		return span{math.MinInt64, n}
	}
	return span{math.MinInt64, math.MaxInt64}
}

func (c *checker) notes(field string, notes []string) {
	if len(notes) > MaxNotes {
		c.add(field, CodeTooManyNotes, "%s has %d entries; the limit is %d", field, len(notes), MaxNotes)
	}
	for i, n := range notes {
		p := fmt.Sprintf("%s[%d]", field, i)
		if strings.TrimSpace(n) == "" {
			c.add(p, validation.CodeRequired, "%s is empty; remove it or say what it means", p)
		} else if l := utf8.RuneCountInString(n); l > MaxNoteLength {
			c.add(p, validation.CodeTooLong, "%s is %d characters; the limit is %d", p, l, MaxNoteLength)
		}
	}
}

func attributeNames(t ConditionType) []string {
	var out []string
	for _, a := range Attributes() {
		if a.Type == t {
			out = append(out, a.Name)
		}
	}
	return out
}

func eventNames() []string {
	out := make([]string, len(Events))
	for i, e := range Events {
		out[i] = e.Name
	}
	return out
}

func lastSegment(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}

// joinSorted renders a value set in reference-data order, for stable
// messages. It does not modify set.
func joinSorted(set map[string]bool) string {
	var out []string
	done := map[string]bool{}
	for _, a := range Attributes() {
		for _, v := range a.Values {
			if set[v.Value] && !done[v.Value] {
				out = append(out, fmt.Sprintf("%q", v.Value))
				done[v.Value] = true
			}
		}
	}
	return strings.Join(out, ", ")
}
