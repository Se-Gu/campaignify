// Package segment turns an audience rule into an exact, consent-aware
// audience. The rule is data: it is decoded strictly, validated, and compiled
// by our code into parameterised SQL. It is never executed as SQL itself
// (architecture §7.1, §7.2; D8).
//
// Contract file (Wave 0): frozen after Gate 0. Implementations of Engine
// live in other files of this package.
package segment

import (
	"context"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/store"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Logic joins the conditions of a group, or the groups of a rule.
type Logic string

const (
	And Logic = "and"
	Or  Logic = "or"
)

// ConditionType discriminates Condition.
type ConditionType string

const (
	TypeAttributeText   ConditionType = "attribute_text"
	TypeAttributeNumber ConditionType = "attribute_number"
	TypeEvent           ConditionType = "event"
)

// Operators. Text conditions use Is/IsNot ("is one of" the values); number
// and event-count conditions use the comparisons.
const (
	OpIs    = "is"
	OpIsNot = "is_not"

	OpEq  = "eq"
	OpNeq = "neq"
	OpGt  = "gt"
	OpGte = "gte"
	OpLt  = "lt"
	OpLte = "lte"
)

// Rule is the audience rule: Insider-style condition groups, two levels, no
// recursion. It is both the model's structured output and the body of
// PUT /api/campaigns/{id}/segment.
type Rule struct {
	SegmentName    string  `json:"segment_name"`
	GroupsOperator Logic   `json:"groups_operator"`
	Groups         []Group `json:"groups"` // 1..MaxGroups
	// Assumptions are interpretations the model made; shown to the marketer.
	Assumptions []string `json:"assumptions"`
	// Unsupported are parts of the brief the rule cannot express; shown,
	// never silently dropped.
	Unsupported []string `json:"unsupported"`
}

// Group is one condition group.
type Group struct {
	Operator   Logic       `json:"operator"`
	Conditions []Condition `json:"conditions"` // 1..MaxConditionsPerGroup
}

// Condition is a tagged union on Type. Only the fields of its type may be
// present; validation rejects the others with CodeUnexpectedField.
//
//	attribute_text:   attribute (text attribute), operator (is|is_not), values
//	attribute_number: attribute (age), operator (eq..lte), value
//	event:            event, count_operator (eq..lte), count, in_the_last_days
type Condition struct {
	Type ConditionType `json:"type"`

	Attribute string   `json:"attribute,omitempty"`
	Operator  string   `json:"operator,omitempty"`
	Values    []string `json:"values,omitempty"`
	Value     *int     `json:"value,omitempty"`

	Event         string `json:"event,omitempty"`
	CountOperator string `json:"count_operator,omitempty"`
	Count         *int   `json:"count,omitempty"`
	InTheLastDays *int   `json:"in_the_last_days,omitempty"`
}

// Validation error codes, in addition to the validation.Code* decoder codes.
// This list covers every check in architecture §7.2.
const (
	CodeGroupCount       = "group_count"            // 0 groups or more than MaxGroups
	CodeConditionCount   = "condition_count"        // 0 conditions or more than MaxConditionsPerGroup
	CodeInvalidLogic     = "invalid_logic"          // operator / groups_operator not and|or
	CodeUnknownType      = "unknown_condition_type" // type not one of the three
	CodeUnknownAttribute = "unknown_attribute"      // not a text/number attribute of that type
	CodeUnknownEvent     = "unknown_event"
	CodeInvalidOperator  = "invalid_operator" // operator not allowed for the condition type
	CodeUnexpectedField  = "unexpected_field" // a field that belongs to another condition type
	CodeUnknownValue     = "unknown_value"    // a text value outside the attribute's enumeration
	CodeEmptyValues      = "empty_values"
	CodeDuplicateValue   = "duplicate_value"
	CodeTooManyValues    = "too_many_values"
	CodeOutOfRange       = "out_of_range"   // days, age or count outside its range
	CodeContradiction    = "contradiction"  // e.g. city is X and city is_not X in one AND group
	CodeTooManyNotes     = "too_many_notes" // assumptions or unsupported over MaxNotes
)

// Counts is the audience of a rule, exactly as approval would enqueue it.
// For each channel: Matched = Reachable + NoConsent + InvalidAddress +
// DuplicateAddress.
type Counts struct {
	Matched int64         `json:"matched"` // users the rule selects, before consent
	SMS     ChannelCounts `json:"sms"`
	Email   ChannelCounts `json:"email"`
}

// ChannelCounts breaks one channel's matched users down. The exclusions are
// applied in this order, so each user counts once.
type ChannelCounts struct {
	// Reachable is the number of messages approval would create: distinct
	// normalised recipients among reachable users.
	Reachable int64 `json:"reachable"`
	// NoConsent: gdpr_optin or the channel opt-in is false.
	NoConsent int64 `json:"no_consent"`
	// InvalidAddress: consented, but the address is missing or malformed.
	InvalidAddress int64 `json:"invalid_address"`
	// DuplicateAddress: reachable, but another reachable user has the same
	// normalised address, so only one message goes to it.
	DuplicateAddress int64 `json:"duplicate_address"`
}

// For returns the counts of one channel.
func (c Counts) For(ch channel.Channel) ChannelCounts {
	if ch == channel.SMS {
		return c.SMS
	}
	return c.Email
}

// AudienceQuery is parameterised SQL selecting one channel's audience. Its
// columns are exactly (user_id bigint, recipient text), one row per distinct
// normalised recipient (the lowest user_id wins), reachability included.
// Approval embeds it in INSERT INTO messages ... SELECT ... FROM (SQL) a.
// Placeholders are numbered from $1; a caller that adds its own arguments
// appends them after Args and numbers them from len(Args)+1.
type AudienceQuery struct {
	SQL  string
	Args []any
}

// Engine is everything other packages need from segment. Package segment
// provides the implementation (constructor wired in cmd/*); tests of other
// packages may use a fake.
type Engine interface {
	// Decode parses raw JSON strictly (unknown fields rejected) and runs
	// every semantic check. The rule may be used only when errs is empty.
	// Model output and human edits both go through Decode.
	Decode(raw []byte) (Rule, validation.Errors)
	// Validate runs the semantic checks on a rule built in Go.
	Validate(r Rule) validation.Errors
	// Describe renders rule_text: the marketer-readable statement of what
	// will run, written by our code (never by the model). It is also the
	// trusted input of the copy prompt.
	Describe(r Rule) string
	// Count returns exact counts. now anchors the "in the last N days"
	// windows (rolling: now - N days).
	Count(ctx context.Context, q store.Querier, r Rule, now time.Time) (Counts, error)
	// Audience returns the query that selects one channel's recipients.
	Audience(r Rule, ch channel.Channel, now time.Time) (AudienceQuery, error)
	// PlaceholderMaxLengths returns, for every placeholder in
	// content.Placeholders, the longest real value (in code points) among
	// the users reachable on any channel. A placeholder with no values maps
	// to 0.
	PlaceholderMaxLengths(ctx context.Context, q store.Querier, r Rule, now time.Time) (map[string]int, error)
	// OutputSchema is the JSON Schema of Rule for structured outputs. It is
	// built from the same reference data as the validator and Schema().
	OutputSchema() map[string]any
}

// Reachability, shared by the compiler (§6.5) and the worker's send-time
// re-check, so both agree on who may receive a message. Each fragment refers
// to the users table as "u" and takes no arguments. Every fragment is true or
// false, never NULL: a missing address is invalid, so it counts in the
// invalid-address bucket instead of vanishing from every bucket.
const (
	SQLRecipientSMS   = `btrim(u.phone_number)`
	SQLRecipientEmail = `lower(btrim(u.email))`

	SQLConsentSMS   = `(u.gdpr_optin AND u.sms_optin)`
	SQLConsentEmail = `(u.gdpr_optin AND u.email_optin)`

	SQLValidAddressSMS   = `coalesce(btrim(u.phone_number) ~ '^\+[1-9][0-9]{7,14}$', false)`
	SQLValidAddressEmail = `coalesce(lower(btrim(u.email)) ~ '^[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}$', false)`
)

// RecipientSQL, ConsentSQL and ValidAddressSQL return the fragment for ch.
func RecipientSQL(ch channel.Channel) string {
	if ch == channel.SMS {
		return SQLRecipientSMS
	}
	return SQLRecipientEmail
}

func ConsentSQL(ch channel.Channel) string {
	if ch == channel.SMS {
		return SQLConsentSMS
	}
	return SQLConsentEmail
}

func ValidAddressSQL(ch channel.Channel) string {
	if ch == channel.SMS {
		return SQLValidAddressSMS
	}
	return SQLValidAddressEmail
}
