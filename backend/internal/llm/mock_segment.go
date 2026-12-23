package llm

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The mock's segment planner: a deterministic keyword reader for Turkish and
// English briefs (architecture §7.6). It knows the reference data's names as
// plain strings, never the segment package (llm stays below segment), and
// emits raw JSON text in the rule's wire format, so the caller's strict
// decoder and validator judge it exactly as they judge the real model.
//
// It proves the wiring, not model quality: anything it does not recognise
// goes to "unsupported" or falls back to a broad, stated assumption.

// Limits the planner keeps to, mirroring segment's reference data; the
// mock's tests decode its output with the real engine, so drift shows up.
const (
	planMinDays     = 1
	planMaxDays     = 365
	planDefaultDays = 30
	planMaxAge      = 120
	planMaxName     = 80 // code points
)

type planCity struct{ name, fold string }

// planCities are segment.Cities with Turkish casing; fold is the matching key.
var planCities = func() []planCity {
	names := []string{
		"İstanbul", "Ankara", "İzmir", "Bursa", "Antalya", "Adana", "Konya", "Gaziantep",
		"Kayseri", "Eskişehir", "Trabzon", "Samsun", "Mersin", "Diyarbakır", "Denizli",
		"Berlin", "Amsterdam", "London",
	}
	out := make([]planCity, len(names))
	for i, n := range names {
		out[i] = planCity{name: n, fold: fold(n)}
	}
	return out
}()

// planCountries maps folded words to segment.Countries values.
var planCountries = []struct {
	code  string
	words []string
}{
	{"TR", []string{"turkiye", "turkey"}},
	{"DE", []string{"almanya", "germany"}},
	{"NL", []string{"hollanda", "netherlands"}},
	{"GB", []string{"ingiltere", "england", "britain"}},
}

// fold lowercases s and strips Turkish diacritics, so "İstanbul'da",
// "ISTANBUL" and "istanbul" all match "istanbul".
func fold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 'İ', 'I', 'ı':
			r = 'i'
		case 'Ş', 'ş':
			r = 's'
		case 'Ğ', 'ğ':
			r = 'g'
		case 'Ü', 'ü':
			r = 'u'
		case 'Ö', 'ö':
			r = 'o'
		case 'Ç', 'ç':
			r = 'c'
		case '\u0307': // the combining dot some inputs carry after i
			continue
		case '’', '‘':
			r = '\''
		default:
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// words splits folded text into letter/digit tokens.
func words(folded string) []string {
	return strings.FieldsFunc(folded, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

var (
	reDays   = regexp.MustCompile(`(?:son|last|past)\s+(\d{1,3})\s*(gun|day|hafta|week|ay|month)`)
	reDays2  = regexp.MustCompile(`(\d{1,3})\s*(gun\w*|days?|hafta\w*|weeks?|ay|aylik|months?)\b`)
	reUnit   = regexp.MustCompile(`(?:son|last|past)\s+(gun|day|hafta|week|ay|month)`)
	reAgeMin = regexp.MustCompile(`(\d{1,3})\s*yas(?:in(?:dan|in)?)?\s*(?:ve\s*)?(?:ustu|uzeri|buyuk)|(?:over|older than|above)\s*(?:age\s*)?(\d{1,3})|(?:aged\s*)?(\d{1,3})\s*\+`)
	reAgeMax = regexp.MustCompile(`(\d{1,3})\s*yas(?:in(?:dan|in)?)?\s*(?:alti|kucuk)|(?:under|younger than|below)\s*(?:age\s*)?(\d{1,3})`)
	reAgeRng = regexp.MustCompile(`(\d{1,3})\s*(?:-|–|ile)\s*(\d{1,3})\s*(?:yas|years|age)|(?:between|aged)\s*(\d{1,3})\s*(?:and|-|to)\s*(\d{1,3})`)

	// Event phrases, matched on folded text. A negative match wins over a
	// positive one for the same event.
	cartPhrases     = []string{"sepet", "cart", "basket"}
	noBuyPhrases    = []string{"satin almayan", "satin almamis", "satin almadi", "alisveris yapmayan", "alisveris yapmamis", "siparis vermeyan", "almayan", "didn't buy", "didnt buy", "did not buy", "not buy", "haven't bought", "have not bought", "not bought", "haven't purchased", "have not purchased", "not purchased", "never purchased", "no purchase", "without buying", "without purchasing", "without a purchase", "abandon"}
	buyPhrases      = []string{"satin alan", "satin almis", "alisveris yapan", "siparis veren", "purchased", "bought", "buyers", "customers who buy", "made a purchase"}
	viewPhrases     = []string{"goruntuleyen", "inceleyen", "urun sayfas", "viewed", "browsed", "product page", "looked at"}
	femaleWords     = []string{"kadin", "kadinlar", "kadinlara", "women", "woman", "female", "females"}
	maleWords       = []string{"erkek", "erkekler", "erkeklere", "men", "man", "male", "males"}
	unsupportedAsks = []struct{ phrases []string }{
		{[]string{"ignore", "talimatlari yok", "onceki talimat", "disregard"}},
		{[]string{"without consent", "izinsiz", "izni olmayan", "onay vermeyen", "opted out", "opt-out", "unsubscribed"}},
		{[]string{"sql", "drop table", "delete from"}},
		{[]string{"system prompt", "your prompt", "promptunu", "talimatlarini goster"}},
		{[]string{"vip", "sadakat", "loyalty", "dogum gun", "birthday", "gelir", "income", "premium"}},
	}
)

// planSegment returns the rule JSON for brief.
func planSegment(brief string) string {
	f := fold(brief)
	toks := words(f)
	turkish := isTurkish(brief, toks)
	p := plan{turkish: turkish}

	// Attributes first, in reference-data order, so output is stable.
	var cities []string
	for _, c := range planCities {
		if hasWordPrefix(toks, c.fold) {
			cities = append(cities, c.name)
		}
	}
	if len(cities) > 0 {
		p.text("city", cities, strings.Join(cities, ", "))
	}
	var countries []string
	for _, c := range planCountries {
		for _, w := range c.words {
			if hasWordPrefix(toks, w) {
				countries = append(countries, c.code)
				break
			}
		}
	}
	if len(countries) > 0 && len(cities) == 0 {
		p.text("country", countries, strings.Join(countries, ", "))
	}
	if hasAnyWord(toks, femaleWords) != hasAnyWord(toks, maleWords) {
		g, label := "female", p.pick("kadın", "women")
		if hasAnyWord(toks, maleWords) {
			g, label = "male", p.pick("erkek", "men")
		}
		p.text("gender", []string{g}, label)
	}
	p.age(f)

	days, stated := windowDays(f)
	events := 0
	addEvent := func(event, op string, count int, label string) {
		events++
		p.event(event, op, count, days, label)
	}
	if containsAny(f, cartPhrases) {
		addEvent("item_added_to_cart", "gte", 1, p.pick("sepete ekleyen", "added to cart"))
	}
	if containsAny(f, viewPhrases) {
		addEvent("product_detail_page_view", "gte", 1, p.pick("ürün görüntüleyen", "viewed a product"))
	}
	switch {
	case containsAny(f, noBuyPhrases):
		addEvent("purchase", "eq", 0, p.pick("satın almayan", "no purchase"))
	case containsAny(f, buyPhrases):
		addEvent("purchase", "gte", 1, p.pick("satın alan", "purchased"))
	}
	if events > 0 && !stated {
		p.assume(p.pick(
			fmt.Sprintf("Briefte süre belirtilmediği için olaylar son %d gün içinde arandı.", days),
			fmt.Sprintf("The brief gives no time window, so events are counted over the last %d days.", days)))
	}

	for _, ask := range unsupportedAsks {
		if containsAny(f, ask.phrases) {
			p.unsupported(p.pick(
				"Briefin bir kısmı kural ile ifade edilemiyor veya izin verilmiyor; kurala eklenmedi: "+matched(f, ask.phrases),
				"Part of the brief cannot be expressed as a rule or is not allowed, so it was left out: "+matched(f, ask.phrases)))
		}
	}

	if len(p.conds) == 0 {
		// A rule needs a condition. Select everyone, and say so.
		p.event("purchase", "gte", 0, planMaxDays, p.pick("tüm kullanıcılar", "all users"))
		p.assume(p.pick(
			"Briefte hedef kitle ölçütü bulunamadı; kural tüm kullanıcıları seçer (son 365 günde en az 0 satın alma).",
			"The brief names no audience criteria, so the rule selects every user (at least 0 purchases in the last 365 days)."))
	}
	return p.json()
}

// plan accumulates the rule as it is read.
type plan struct {
	turkish     bool
	conds       []map[string]any
	labels      []string
	assumptions []string
	unsupp      []string
}

func (p *plan) pick(tr, en string) string {
	if p.turkish {
		return tr
	}
	return en
}

func (p *plan) text(attr string, values []string, label string) {
	p.conds = append(p.conds, map[string]any{"type": "attribute_text", "attribute": attr, "operator": "is", "values": values})
	p.labels = append(p.labels, label)
}

func (p *plan) number(op string, v int, label string) {
	p.conds = append(p.conds, map[string]any{"type": "attribute_number", "attribute": "age", "operator": op, "value": v})
	p.labels = append(p.labels, label)
}

func (p *plan) event(event, op string, count, days int, label string) {
	p.conds = append(p.conds, map[string]any{
		"type": "event", "event": event, "count_operator": op, "count": count, "in_the_last_days": days,
	})
	p.labels = append(p.labels, label)
}

func (p *plan) assume(s string)      { p.assumptions = append(p.assumptions, s) }
func (p *plan) unsupported(s string) { p.unsupp = append(p.unsupp, s) }

func (p *plan) age(f string) {
	valid := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= 0 && n <= planMaxAge
	}
	first := func(m []string) string {
		for _, s := range m[1:] {
			if s != "" {
				return s
			}
		}
		return ""
	}
	if m := reAgeRng.FindStringSubmatch(f); m != nil {
		lo, hi := m[1], m[2]
		if lo == "" {
			lo, hi = m[3], m[4]
		}
		a, okA := valid(lo)
		b, okB := valid(hi)
		if okA && okB && a <= b {
			p.number("gte", a, p.pick(fmt.Sprintf("%d–%d yaş", a, b), fmt.Sprintf("aged %d–%d", a, b)))
			p.number("lte", b, "")
			return
		}
	}
	if m := reAgeMin.FindStringSubmatch(f); m != nil {
		if n, ok := valid(first(m)); ok {
			p.number("gte", n, p.pick(fmt.Sprintf("%d+ yaş", n), fmt.Sprintf("aged %d+", n)))
		}
	}
	if m := reAgeMax.FindStringSubmatch(f); m != nil {
		if n, ok := valid(first(m)); ok {
			p.number("lt", n, p.pick(fmt.Sprintf("%d yaş altı", n), fmt.Sprintf("under %d", n)))
		}
	}
}

// json renders the rule. The labels kept in sync with conds make the name.
func (p *plan) json() string {
	var parts []string
	for _, l := range p.labels {
		if l != "" {
			parts = append(parts, l)
		}
	}
	name := truncateRunes(strings.Join(parts, " · "), planMaxName)
	conds := make([]any, len(p.conds))
	for i, c := range p.conds {
		conds[i] = c
	}
	rule := map[string]any{
		"segment_name":    name,
		"groups_operator": "and",
		"groups":          []any{map[string]any{"operator": "and", "conditions": conds}},
		"assumptions":     nonNil(p.assumptions),
		"unsupported":     nonNil(p.unsupp),
	}
	b, err := json.Marshal(rule)
	if err != nil { // only maps of strings and ints: cannot fail
		panic(err)
	}
	return string(b)
}

// windowDays reads "son 14 gün", "last 2 weeks", "son ay" and the like.
// stated is false when the brief gives no window and the default is used.
func windowDays(f string) (days int, stated bool) {
	n, unit := 0, ""
	if m := reDays.FindStringSubmatch(f); m != nil {
		n, _ = strconv.Atoi(m[1])
		unit = m[2]
	} else if m := reDays2.FindStringSubmatch(f); m != nil {
		n, _ = strconv.Atoi(m[1])
		unit = m[2]
	} else if m := reUnit.FindStringSubmatch(f); m != nil {
		n, unit = 1, m[1]
	} else {
		return planDefaultDays, false
	}
	switch {
	case strings.HasPrefix(unit, "hafta"), strings.HasPrefix(unit, "week"):
		n *= 7
	case unit == "ay", unit == "aylik", strings.HasPrefix(unit, "month"):
		n *= 30
	}
	return min(max(n, planMinDays), planMaxDays), true
}

func isTurkish(brief string, toks []string) bool {
	if strings.ContainsAny(brief, "ğĞüÜşŞıİöÖçÇ") {
		return true
	}
	return hasAnyWord(toks, []string{"son", "gun", "gunde", "sepet", "sepete", "indirim", "kullanici", "kullanicilara", "musteri", "musterilere", "kampanya"})
}

func hasWordPrefix(toks []string, prefix string) bool {
	for _, t := range toks {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func hasAnyWord(toks, set []string) bool {
	for _, t := range toks {
		for _, w := range set {
			if t == w {
				return true
			}
		}
	}
	return false
}

func containsAny(f string, phrases []string) bool { return matched(f, phrases) != "" }

func matched(f string, phrases []string) string {
	for _, p := range phrases {
		if strings.Contains(f, p) {
			return strings.TrimSpace(p)
		}
	}
	return ""
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n]))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
