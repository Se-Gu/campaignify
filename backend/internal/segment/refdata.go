package segment

// Reference data: the single source for the validator's enumerations, the
// model's output schema (Engine.OutputSchema), the group builder's options
// (Schema, served at GET /api/segment-schema) and the seed. Attribute and
// event names follow Insider One's defaults (architecture §4, §7.1).
//
// Contract file (Wave 0): frozen after Gate 0.

// Limits (architecture §7.1, §7.2).
const (
	MaxGroups             = 3 // Insider's limit
	MaxConditionsPerGroup = 10
	MaxValues             = 20 // values in one attribute_text condition
	MinDays               = 1  // in_the_last_days
	MaxDays               = 365
	MinCount              = 0 // event count
	MaxCount              = 1000
	MinAge                = 0
	MaxAge                = 120
	MaxSegmentNameLength  = 80  // code points
	MaxNotes              = 10  // entries in assumptions, and in unsupported
	MaxNoteLength         = 300 // code points per entry
)

// Option is a value with its label for the marketer.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Attribute is one user attribute a condition can test.
type Attribute struct {
	Name  string        `json:"name"`
	Label string        `json:"label"`
	Type  ConditionType `json:"type"` // attribute_text or attribute_number
	// Values enumerates the allowed values of a text attribute.
	Values []Option `json:"values,omitempty"`
	// Min and Max bound a number attribute.
	Min *int `json:"min,omitempty"`
	Max *int `json:"max,omitempty"`
}

// Event is one event type a condition can count.
type Event struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// City is a city with its country, so the seed stays consistent.
type City struct {
	Name    string
	Country string
}

// Cities. Names are exact, with Turkish casing (İstanbul, not Istanbul): an
// unknown spelling is impossible in structured output, and invalid in edits.
var Cities = []City{
	{"İstanbul", "TR"}, {"Ankara", "TR"}, {"İzmir", "TR"}, {"Bursa", "TR"},
	{"Antalya", "TR"}, {"Adana", "TR"}, {"Konya", "TR"}, {"Gaziantep", "TR"},
	{"Kayseri", "TR"}, {"Eskişehir", "TR"}, {"Trabzon", "TR"}, {"Samsun", "TR"},
	{"Mersin", "TR"}, {"Diyarbakır", "TR"}, {"Denizli", "TR"},
	{"Berlin", "DE"}, {"Amsterdam", "NL"}, {"London", "GB"},
}

// Countries, languages and genders, with labels.
var (
	Countries = []Option{
		{"TR", "Türkiye"}, {"DE", "Germany"}, {"NL", "Netherlands"}, {"GB", "United Kingdom"},
	}
	Languages = []Option{{"tr", "Turkish"}, {"en", "English"}}
	Genders   = []Option{{"female", "Female"}, {"male", "Male"}, {"other", "Other"}}
)

// Events, in Insider's names.
var Events = []Event{
	{"item_added_to_cart", "Added to cart"},
	{"purchase", "Purchased"},
	{"product_detail_page_view", "Viewed a product"},
}

// Operator labels, as the builder and rule_text show them.
var (
	LogicOptions = []Option{{string(And), "all of"}, {string(Or), "any of"}}

	TextOperators = []Option{{OpIs, "is one of"}, {OpIsNot, "is none of"}}

	CompareOperators = []Option{
		{OpEq, "exactly"}, {OpNeq, "not exactly"},
		{OpGt, "more than"}, {OpGte, "at least"},
		{OpLt, "fewer than"}, {OpLte, "at most"},
	}
)

// Attributes returns every attribute, in builder order.
func Attributes() []Attribute {
	cities := make([]Option, len(Cities))
	for i, c := range Cities {
		cities[i] = Option{c.Name, c.Name}
	}
	minAge, maxAge := MinAge, MaxAge
	return []Attribute{
		{Name: "city", Label: "City", Type: TypeAttributeText, Values: cities},
		{Name: "country", Label: "Country", Type: TypeAttributeText, Values: Countries},
		{Name: "language", Label: "Language", Type: TypeAttributeText, Values: Languages},
		{Name: "gender", Label: "Gender", Type: TypeAttributeText, Values: Genders},
		{Name: "age", Label: "Age", Type: TypeAttributeNumber, Min: &minAge, Max: &maxAge},
	}
}

// BuilderSchema is what the group builder may offer (GET
// /api/segment-schema). It is generated from the reference data above, like
// the validator and the model's output schema, so the builder can only
// offer what the validator accepts (D12).
type BuilderSchema struct {
	Limits           SchemaLimits `json:"limits"`
	Logic            []Option     `json:"logic"`
	ConditionTypes   []Option     `json:"condition_types"`
	Attributes       []Attribute  `json:"attributes"`
	Events           []Event      `json:"events"`
	TextOperators    []Option     `json:"text_operators"`
	CompareOperators []Option     `json:"compare_operators"`
}

// SchemaLimits are the limits the builder enforces as you edit.
type SchemaLimits struct {
	MaxGroups             int `json:"max_groups"`
	MaxConditionsPerGroup int `json:"max_conditions_per_group"`
	MaxValues             int `json:"max_values"`
	MinDays               int `json:"min_days"`
	MaxDays               int `json:"max_days"`
	MinCount              int `json:"min_count"`
	MaxCount              int `json:"max_count"`
	MaxSegmentNameLength  int `json:"max_segment_name_length"`
}

// Schema returns the builder schema. It must equal
// contracts/fixtures/http/segment-schema.json (asserted by a test).
func Schema() BuilderSchema {
	return BuilderSchema{
		Limits: SchemaLimits{
			MaxGroups: MaxGroups, MaxConditionsPerGroup: MaxConditionsPerGroup, MaxValues: MaxValues,
			MinDays: MinDays, MaxDays: MaxDays, MinCount: MinCount, MaxCount: MaxCount,
			MaxSegmentNameLength: MaxSegmentNameLength,
		},
		Logic: LogicOptions,
		ConditionTypes: []Option{
			{string(TypeAttributeText), "Attribute"},
			{string(TypeAttributeNumber), "Number attribute"},
			{string(TypeEvent), "Event count"},
		},
		Attributes:       Attributes(),
		Events:           Events,
		TextOperators:    TextOperators,
		CompareOperators: CompareOperators,
	}
}
