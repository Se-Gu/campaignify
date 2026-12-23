package segment

import (
	"fmt"
	"strings"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
)

// The compiler turns a validated rule into a boolean SQL predicate over the
// users table, aliased "u". Identifiers come only from the whitelists below;
// every value from the rule is a bind parameter, never SQL text
// (architecture §7.2). The compiler re-checks what it relies on, so an
// unvalidated rule fails with an error instead of producing SQL.

// textColumns is the whitelisted attribute-to-column map.
var textColumns = map[string]string{
	"city":     "u.city",
	"country":  "u.country",
	"language": "u.language",
	"gender":   "u.gender",
}

// numberExprs is the whitelisted map for number attributes: a SQL
// expression over u whose one %s is today's UTC date as a bind parameter.
// Age is in whole years on that date; a user without a birthday never
// matches, whatever the operator.
var numberExprs = map[string]string{
	"age": "u.birthday IS NOT NULL AND date_part('year', age(%s::date, u.birthday))::int",
}

// compareSQL maps a comparison operator to its SQL token.
var compareSQL = map[string]string{
	OpEq: "=", OpNeq: "<>", OpGt: ">", OpGte: ">=", OpLt: "<", OpLte: "<=",
}

// params collects bind arguments and hands out their placeholders.
type params struct{ args []any }

func (p *params) add(v any) string {
	p.args = append(p.args, v)
	return fmt.Sprintf("$%d", len(p.args))
}

// compile returns the rule's predicate and its arguments, numbered from $1.
func compile(r Rule, now time.Time) (string, []any, error) {
	if errs := validateRule(r); len(errs) > 0 {
		return "", nil, fmt.Errorf("segment: refusing to compile an invalid rule: %w", errs)
	}
	now = now.UTC()
	p := &params{}
	groups := make([]string, 0, len(r.Groups))
	for gi, g := range r.Groups {
		conds := make([]string, 0, len(g.Conditions))
		for ci, c := range g.Conditions {
			sql, err := compileCondition(p, c, now)
			if err != nil {
				return "", nil, fmt.Errorf("segment: groups[%d].conditions[%d]: %w", gi, ci, err)
			}
			conds = append(conds, sql)
		}
		groups = append(groups, "("+strings.Join(conds, " "+logicLabelsSQL[g.Operator]+" ")+")")
	}
	return "(" + strings.Join(groups, " "+logicLabelsSQL[r.GroupsOperator]+" ") + ")", p.args, nil
}

func compileCondition(p *params, c Condition, now time.Time) (string, error) {
	switch c.Type {
	case TypeAttributeText:
		col, ok := textColumns[c.Attribute]
		if !ok {
			return "", fmt.Errorf("no column for attribute %q", c.Attribute)
		}
		in := fmt.Sprintf("%s = ANY(%s::text[])", col, p.add(append([]string(nil), c.Values...)))
		switch c.Operator {
		case OpIs:
			return "(" + in + ")", nil
		case OpIsNot:
			return "(NOT " + in + ")", nil
		}
		return "", fmt.Errorf("operator %q", c.Operator)

	case TypeAttributeNumber:
		expr, ok := numberExprs[c.Attribute]
		if !ok {
			return "", fmt.Errorf("no column for attribute %q", c.Attribute)
		}
		op, ok := compareSQL[c.Operator]
		if !ok || c.Value == nil {
			return "", fmt.Errorf("operator %q", c.Operator)
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		return fmt.Sprintf("("+expr+" %s %s::int)", p.add(today), op, p.add(*c.Value)), nil

	case TypeEvent:
		if _, ok := eventsByName[c.Event]; !ok {
			return "", fmt.Errorf("event %q", c.Event)
		}
		op, ok := compareSQL[c.CountOperator]
		if !ok || c.Count == nil || c.InTheLastDays == nil {
			return "", fmt.Errorf("count_operator %q", c.CountOperator)
		}
		// Rolling window: (now - N days, now]. Events after now are ignored,
		// so a clock-anchored seed gives the same audience at that clock.
		since := now.Add(-time.Duration(*c.InTheLastDays) * 24 * time.Hour)
		from := fmt.Sprintf("FROM events e WHERE e.user_id = u.id AND e.name = %s::text AND e.occurred_at > %s::timestamptz AND e.occurred_at <= %s::timestamptz",
			p.add(c.Event), p.add(since), p.add(now))
		n := *c.Count
		switch {
		case (c.CountOperator == OpEq && n == 0) || (c.CountOperator == OpLte && n == 0) || (c.CountOperator == OpLt && n == 1):
			return "(NOT EXISTS (SELECT 1 " + from + "))", nil
		case (c.CountOperator == OpGte && n == 1) || (c.CountOperator == OpGt && n == 0) || (c.CountOperator == OpNeq && n == 0):
			return "(EXISTS (SELECT 1 " + from + "))", nil
		}
		return fmt.Sprintf("((SELECT count(*) %s) %s %s::bigint)", from, op, p.add(n)), nil
	}
	return "", fmt.Errorf("condition type %q", c.Type)
}

// reachableSQL is the per-channel reachability predicate (§6.5). The
// contract's fragments are NULL-safe, so a missing address counts as invalid.
func reachableSQL(ch channel.Channel) string {
	return "(" + ConsentSQL(ch) + " AND " + validSQL(ch) + ")"
}

func validSQL(ch channel.Channel) string { return ValidAddressSQL(ch) }

// countSQL builds the Counts query around a compiled predicate.
func countSQL(pred string) string {
	var cols []string
	cols = append(cols, "count(*)")
	for _, ch := range []channel.Channel{channel.SMS, channel.Email} {
		consent, valid, recipient := ConsentSQL(ch), validSQL(ch), RecipientSQL(ch)
		cols = append(cols,
			fmt.Sprintf("count(*) FILTER (WHERE NOT %s)", consent),
			fmt.Sprintf("count(*) FILTER (WHERE %s AND NOT %s)", consent, valid),
			fmt.Sprintf("count(*) FILTER (WHERE %s AND %s)", consent, valid),
			fmt.Sprintf("count(DISTINCT %s) FILTER (WHERE %s AND %s)", recipient, consent, valid),
		)
	}
	return "SELECT " + strings.Join(cols, ",\n  ") + "\nFROM users u\nWHERE " + pred
}

// audienceSQL selects one row per distinct normalised recipient; the lowest
// user_id wins.
func audienceSQL(pred string, ch channel.Channel) string {
	recipient := RecipientSQL(ch)
	return "SELECT DISTINCT ON (" + recipient + ") u.id AS user_id, " + recipient + " AS recipient\n" +
		"FROM users u\nWHERE " + pred + " AND " + reachableSQL(ch) + "\n" +
		"ORDER BY " + recipient + ", u.id"
}

// placeholderColumns maps each content placeholder to its users column.
var placeholderColumns = map[string]string{
	"first_name": "u.first_name",
	"last_name":  "u.last_name",
	"city":       "u.city",
}
