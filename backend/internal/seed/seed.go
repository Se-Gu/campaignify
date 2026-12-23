// Package seed fills an empty database with deterministic synthetic users
// and events (architecture §2, §4, D13). The same SEED, SEED_USERS and anchor
// time always produce the same rows. Names are Turkish, cities come from the
// segment reference data, and addresses and phone numbers are invented:
// example.com/.org/.net addresses cannot receive mail.
//
// Every event time is an offset from the anchor (the clock at the first
// run). The anchor is recoverable from the data itself, because the schema
// has no place to store it: one marker event (user 1, product AnchorProductID)
// sits exactly at the anchor. A re-run moves every event forward by the time
// since the anchor, so "in the last N days" audiences keep their size on a
// long-lived volume instead of shrinking day by day.
package seed

import (
	"context"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/store"
)

// lockKey serialises concurrent seeders (two setup runs at once).
const lockKey int64 = 0x7365656473656564 // "seedseed"

// DemoUsers is how many of the first users are guaranteed to match the
// sample brief's rule (İstanbul, added to cart in the last 30 days, no
// purchase in the last 30 days) and to be reachable on both channels, so the
// demo always shows a non-zero audience.
const DemoUsers = 12

// ShowcaseUsers is how many of the first users are scripted rather than
// random: the DemoUsers, then users who match the sample rule but are
// excluded on purpose (GDPR off, a channel opt-out, a missing or malformed
// address, an address shared with a demo user), then near misses the rule
// must not select. See scriptedUser.
const ShowcaseUsers = DemoUsers + 9

// AnchorProductID marks the anchor event: user 1's product_detail_page_view
// with this product sits exactly at the anchor time. No generated product
// uses it.
const AnchorProductID = "SEED-ANCHOR"

const anchorUserID int64 = 1

// Result reports what Run did.
type Result struct {
	// Skipped is true when the users table already had rows: no row was
	// inserted.
	Skipped bool
	Users   int // rows inserted
	Events  int
	// Shifted is how far a re-run moved the existing events forward: the
	// time since the previous anchor. Zero on a first run, when the clock has
	// not moved past the anchor, or when AnchorMissing.
	Shifted time.Duration
	// AnchorMissing is true on a re-run over users this seed did not write
	// (there is no anchor event): nothing was changed.
	AnchorMissing bool
}

// Run seeds the database, or brings an already seeded one up to date. now
// is the anchor; take it from the clock.
//
//   - On an empty users table it inserts the dataset of Generate(cfg, now).
//   - Otherwise it inserts nothing, finds the previous anchor from the anchor
//     event, and moves every event forward by now minus that anchor. Events
//     only ever move forward: a clock behind the anchor changes nothing.
//
// It runs in one transaction under an advisory lock, so a failed run leaves
// nothing behind and concurrent runs serialise.
//
// Only events move. Users (created_at, consent_updated_at, birthday) keep
// their first-run values: consent timestamps may have been changed by the
// app since, and must not be rewritten. Changing SEED or SEED_USERS on a
// seeded database has no effect until the volume is reset
// (docker compose down -v).
func Run(ctx context.Context, pool *pgxpool.Pool, cfg platform.SeedConfig, now time.Time) (Result, error) {
	if cfg.Users < 1 {
		return Result{}, fmt.Errorf("seed: users must be at least 1, not %d", cfg.Users)
	}
	now = now.UTC().Truncate(time.Microsecond) // Postgres keeps microseconds
	var res Result
	err := store.WithTx(ctx, pool, func(tx pgx.Tx) error {
		res = Result{}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&exists); err != nil {
			return err
		}
		if exists {
			res.Skipped = true
			return shiftEvents(ctx, tx, now, &res)
		}
		users, events := Generate(cfg, now)
		n, err := tx.CopyFrom(ctx, pgx.Identifier{"users"}, userColumns, pgx.CopyFromSlice(len(users), func(i int) ([]any, error) {
			return users[i].row(), nil
		}))
		if err != nil {
			return fmt.Errorf("copy users: %w", err)
		}
		res.Users = int(n)
		n, err = tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, pgx.CopyFromSlice(len(events), func(i int) ([]any, error) {
			return events[i].row(), nil
		}))
		if err != nil {
			return fmt.Errorf("copy events: %w", err)
		}
		res.Events = int(n)
		return nil
	})
	if err != nil {
		return Result{}, fmt.Errorf("seed: %w", err)
	}
	return res, nil
}

// shiftEvents moves every event forward so the anchor event lands on now.
func shiftEvents(ctx context.Context, tx pgx.Tx, now time.Time, res *Result) error {
	var anchor *time.Time
	err := tx.QueryRow(ctx,
		`SELECT max(occurred_at) FROM events WHERE user_id = $1 AND product_id = $2`,
		anchorUserID, AnchorProductID).Scan(&anchor)
	if err != nil {
		return fmt.Errorf("find anchor: %w", err)
	}
	if anchor == nil {
		res.AnchorMissing = true
		return nil
	}
	d := now.Sub(*anchor)
	if d <= 0 {
		return nil
	}
	// A pure microsecond interval (no day or month part) adds an exact
	// duration whatever the session time zone; '1 day' would follow DST.
	if _, err := tx.Exec(ctx,
		`UPDATE events SET occurred_at = occurred_at + $1::bigint * interval '1 microsecond'`,
		d.Microseconds()); err != nil {
		return fmt.Errorf("shift events: %w", err)
	}
	res.Shifted = d
	return nil
}

// User is one seeded users row.
type User struct {
	ID               int64
	FirstName        string
	LastName         string
	Email            *string
	Phone            *string
	City             string
	Country          string
	Language         string
	Gender           string
	Birthday         time.Time
	CreatedAt        time.Time
	GDPROptin        bool
	EmailOptin       bool
	SMSOptin         bool
	ConsentUpdatedAt time.Time
}

var userColumns = []string{
	"id", "first_name", "last_name", "email", "phone_number", "city", "country", "language", "gender",
	"birthday", "created_at", "gdpr_optin", "email_optin", "sms_optin", "consent_updated_at",
}

func (u User) row() []any {
	return []any{u.ID, u.FirstName, u.LastName, u.Email, u.Phone, u.City, u.Country, u.Language, u.Gender,
		u.Birthday, u.CreatedAt, u.GDPROptin, u.EmailOptin, u.SMSOptin, u.ConsentUpdatedAt}
}

// Event is one seeded events row.
type Event struct {
	UserID     int64
	Name       string
	OccurredAt time.Time
	ProductID  string
	UnitCents  int64 // unit_sale_price in cents, so it is exact; 0 is NULL
	Quantity   int32 // 0 is NULL
}

var eventColumns = []string{"user_id", "name", "occurred_at", "product_id", "unit_sale_price", "quantity"}

func (e Event) row() []any {
	price := pgtype.Numeric{}
	if e.UnitCents > 0 {
		price = pgtype.Numeric{Int: big.NewInt(e.UnitCents), Exp: -2, Valid: true}
	}
	qty := pgtype.Int4{Int32: e.Quantity, Valid: e.Quantity > 0}
	return []any{e.UserID, e.Name, e.OccurredAt, e.ProductID, price, qty}
}

// Event names (segment.Events, the events table's CHECK).
const (
	evView     = "product_detail_page_view"
	evCart     = "item_added_to_cart"
	evPurchase = "purchase"
)

const day = 24 * time.Hour

// Generate builds the dataset in memory. It is pure: the same cfg and now
// give the same users and events, in the same order. Each user draws from
// its own random stream, so the first n users are the same whatever
// SEED_USERS is.
func Generate(cfg platform.SeedConfig, now time.Time) ([]User, []Event) {
	g := &generator{
		anchor:  now.UTC().Truncate(time.Microsecond),
		seed:    uint64(cfg.Seed),
		catalog: newCatalog(uint64(cfg.Seed)),
	}
	n := max(cfg.Users, 0)
	g.users = make([]User, 0, n)
	for i := range n {
		id := int64(i + 1)
		r := rand.New(rand.NewPCG(g.seed, streamUser+uint64(id))) //nolint:gosec // synthetic data, not security
		if i < ShowcaseUsers {
			g.scriptedUser(r, i, id)
		} else {
			g.randomUser(r, id)
		}
	}
	if n > 0 {
		g.events = append(g.events, Event{
			UserID: anchorUserID, Name: evView, OccurredAt: g.anchor, ProductID: AnchorProductID,
		})
	}
	return g.users, g.events
}

// Random stream identifiers (the PCG's second word), so the catalogue and
// the users never share a sequence.
const (
	streamCatalog uint64 = 0x636174616c6f6700 // "catalog"
	streamUser    uint64 = 0x7573657273000000 // "users", plus the user id
)

type generator struct {
	anchor  time.Time
	seed    uint64
	catalog []int64 // unit price in cents by product index
	users   []User
	events  []Event
}

// numProducts products, P0001 to P0200, each with one fixed price.
const numProducts = 200

func newCatalog(seed uint64) []int64 {
	r := rand.New(rand.NewPCG(seed, streamCatalog)) //nolint:gosec // synthetic data, not security
	prices := make([]int64, numProducts)
	for i := range prices {
		prices[i] = int64(20+r.IntN(1980))*100 - 10 // 19.90 to 1998.90, shop-style
	}
	return prices
}

func productID(i int) string { return fmt.Sprintf("P%04d", i+1) }

// base fills the attributes every user gets from its stream: name, gender,
// birthday, a city with its country and a language, the creation time, and
// valid addresses. Consent defaults to everything on.
func (g *generator) base(r *rand.Rand, id int64) User {
	u := User{ID: id, GDPROptin: true, EmailOptin: true, SMSOptin: true}
	switch x := r.IntN(100); {
	case x < 48:
		u.Gender, u.FirstName = "female", pick(r, femaleNames)
	case x < 96:
		u.Gender, u.FirstName = "male", pick(r, maleNames)
	default:
		u.Gender, u.FirstName = "other", pick(r, unisexNames)
	}
	u.LastName = pick(r, lastNames)
	u.Birthday = time.Date(1950+r.IntN(58), time.Month(1+r.IntN(12)), 1+r.IntN(28), 0, 0, 0, 0, time.UTC)

	city := pickCity(r)
	u.City, u.Country = city.Name, city.Country
	u.Language = "tr"
	if (city.Country == "TR" && r.IntN(100) < 4) || (city.Country != "TR" && r.IntN(100) < 60) {
		u.Language = "en"
	}

	u.CreatedAt = g.anchor.Add(-time.Duration(30+r.IntN(1065))*day - time.Duration(r.IntN(86400))*time.Second)
	u.ConsentUpdatedAt = u.CreatedAt

	email := validEmail(r, u)
	phone := validPhone(r, u)
	u.Email, u.Phone = &email, &phone
	return u
}

// scriptedUser writes showcase user i (0-based) and its events. Every one
// lives in İstanbul unless noted, and has a cart addition in the last 30
// days. The comments say how the sample rule must treat each.
func (g *generator) scriptedUser(r *rand.Rand, i int, id int64) {
	u := g.base(r, id)
	u.City, u.Country, u.Language = istanbul.Name, istanbul.Country, "tr"
	// Old enough for a purchase 250 days back.
	u.CreatedAt = g.anchor.Add(-time.Duration(300+r.IntN(400)) * day)
	u.ConsentUpdatedAt = u.CreatedAt
	recentCart, recentPurchase, oldPurchase := true, false, i%2 == 0

	switch k := i - DemoUsers; {
	case k < 0:
		// Demo: matched and reachable on both channels.
	case k == 0:
		// GDPR off with both channel opt-ins on: no consent on either channel.
		u.GDPROptin = false
	case k == 1:
		u.SMSOptin = false // no SMS consent; reachable by email
	case k == 2:
		u.EmailOptin = false // no email consent; reachable by SMS
	case k == 3:
		u.Phone = nil // consented, no phone: invalid SMS address
	case k == 4:
		bad := strings.Replace(*u.Email, "@", "", 1) // consented, malformed e-mail
		u.Email = &bad
	case k == 5:
		// The same phone as user 1 and the same mailbox as user 2, typed
		// differently: duplicates on both channels, so one message each.
		if len(g.users) >= 2 {
			p := "  " + *g.users[0].Phone + " "
			e := " " + strings.ToUpper(*g.users[1].Email)
			u.Phone, u.Email = &p, &e
		}
	case k == 6:
		recentPurchase = true // bought in the last 30 days: not matched
	case k == 7:
		recentCart = false // cart 40 days ago only: not matched
		g.session(r, id, g.anchor.Add(-40*day), true, false)
	default:
		// Recent cart, no purchase, but in Ankara: not matched.
		for _, c := range segment.Cities {
			if c.Name == "Ankara" {
				u.City, u.Country = c.Name, c.Country
			}
		}
	}
	g.users = append(g.users, u)

	if recentCart {
		at := g.anchor.Add(-time.Duration(1+i%20)*day - time.Duration(r.IntN(3600))*time.Second)
		g.session(r, id, at, true, false)
	}
	if recentPurchase {
		g.session(r, id, g.anchor.Add(-time.Duration(2+r.IntN(5))*day), true, true)
	}
	if oldPurchase {
		// Outside the 30-day window, so it must not exclude the user.
		g.session(r, id, g.anchor.Add(-time.Duration(45+r.IntN(200))*day), true, true)
	}
}

// randomUser writes one ordinary user: a consent and address mix, and a
// year of activity.
func (g *generator) randomUser(r *rand.Rand, id int64) {
	u := g.base(r, id)

	// Consent. GDPR off blocks every channel whatever the opt-ins say
	// (Insider's semantics), so the opt-ins are drawn independently.
	u.GDPROptin = r.IntN(100) < 88
	u.EmailOptin = r.IntN(100) < 72
	u.SMSOptin = r.IntN(100) < 58
	if r.IntN(100) < 35 {
		span := g.anchor.Sub(u.CreatedAt)
		u.ConsentUpdatedAt = u.CreatedAt.Add(time.Duration(r.Int64N(int64(span/time.Second))) * time.Second)
	}

	// Addresses: missing, malformed, or shared with an earlier user (a
	// family phone, a shared mailbox), typed differently so only
	// normalisation reveals the duplicate.
	switch x := r.IntN(100); {
	case x < 3:
		u.Email = nil
	case x < 6:
		bad := malformedEmail(r, *u.Email)
		u.Email = &bad
	case x < 8:
		if other := g.users[r.IntN(len(g.users))].Email; other != nil {
			shared := " " + strings.ToUpper(strings.TrimSpace(*other)) + " "
			u.Email = &shared
		}
	}
	switch x := r.IntN(100); {
	case x < 4:
		u.Phone = nil
	case x < 7:
		bad := malformedPhone(r, *u.Phone)
		u.Phone = &bad
	case x < 9:
		if other := g.users[r.IntN(len(g.users))].Phone; other != nil {
			shared := " " + strings.TrimSpace(*other)
			u.Phone = &shared
		}
	}
	g.users = append(g.users, u)

	// Activity: some never act, most act a little, some a lot. Sessions
	// fall after the account was created and within the last year, with a
	// quarter of them in the last 60 days so recent windows are populated.
	var sessions int
	switch x := r.IntN(100); {
	case x < 15:
		sessions = 0
	case x < 70:
		sessions = 1 + r.IntN(3)
	default:
		sessions = 3 + r.IntN(8)
	}
	from := u.CreatedAt
	if yearAgo := g.anchor.Add(-365 * day); from.Before(yearAgo) {
		from = yearAgo
	}
	to := g.anchor.Add(-2 * time.Hour) // a session's events span under 2 hours
	for range sessions {
		lo := from
		if r.IntN(100) < 25 {
			if recent := g.anchor.Add(-60 * day); recent.After(lo) {
				lo = recent
			}
		}
		span := int64(to.Sub(lo) / time.Second)
		if span <= 0 {
			continue
		}
		at := lo.Add(time.Duration(r.Int64N(span)) * time.Second)
		cart := r.IntN(100) < 35
		g.session(r, id, at, cart, cart && r.IntN(100) < 50)
	}
}

// session appends one visit starting at at: 1-3 views of a product, then
// optionally a cart addition, then optionally its purchase. Its events span
// at most 15+20+90 minutes after at.
func (g *generator) session(r *rand.Rand, userID int64, at time.Time, cart, purchase bool) {
	p := r.IntN(numProducts)
	price, id := g.catalog[p], productID(p)
	t := at
	for v := range 1 + r.IntN(3) {
		if v > 0 {
			t = t.Add(time.Duration(60+r.IntN(240)) * time.Second)
		}
		g.events = append(g.events, Event{UserID: userID, Name: evView, OccurredAt: t, ProductID: id, UnitCents: price, Quantity: 1})
	}
	if !cart {
		return
	}
	qty := int32(1 + r.IntN(3))
	t = t.Add(time.Duration(120+r.IntN(1080)) * time.Second)
	g.events = append(g.events, Event{UserID: userID, Name: evCart, OccurredAt: t, ProductID: id, UnitCents: price, Quantity: qty})
	if !purchase {
		return
	}
	t = t.Add(time.Duration(300+r.IntN(5100)) * time.Second)
	g.events = append(g.events, Event{UserID: userID, Name: evPurchase, OccurredAt: t, ProductID: id, UnitCents: price, Quantity: qty})
}

// asciiFold maps Turkish letters to ASCII for e-mail local parts. It runs
// before lowercasing: strings.ToLower("İ") is "i" plus a combining dot,
// which no e-mail pattern accepts.
var asciiFold = strings.NewReplacer(
	"ş", "s", "Ş", "S", "ç", "c", "Ç", "C", "ğ", "g", "Ğ", "G", "ı", "i", "İ", "I",
	"ö", "o", "Ö", "O", "ü", "u", "Ü", "U",
)

var emailDomains = []string{"example.com", "example.org", "example.net"}

// validEmail is unique per user: the id is part of the local part.
func validEmail(r *rand.Rand, u User) string {
	local := strings.ToLower(asciiFold.Replace(u.FirstName + "." + u.LastName))
	return fmt.Sprintf("%s.%d@%s", local, u.ID, pick(r, emailDomains))
}

// validPhone is E.164 in the city's country and unique per user (below ten
// million users): the id is part of the subscriber number.
func validPhone(r *rand.Rand, u User) string {
	switch u.Country {
	case "DE":
		return fmt.Sprintf("+491%d%08d", 5+r.IntN(3), u.ID%1e8)
	case "NL":
		return fmt.Sprintf("+316%08d", u.ID%1e8)
	case "GB":
		return fmt.Sprintf("+447%09d", u.ID%1e9)
	default:
		return fmt.Sprintf("+905%02d%07d", r.IntN(60), u.ID%1e7)
	}
}

// malformedEmail breaks a valid address the ways real data does.
func malformedEmail(r *rand.Rand, valid string) string {
	local, domain, _ := strings.Cut(valid, "@")
	switch r.IntN(4) {
	case 0:
		return local + domain // no @
	case 1:
		return local + "@" + strings.TrimSuffix(domain, domain[strings.LastIndex(domain, "."):]) // no TLD
	case 2:
		return local + "@@" + domain
	default:
		return valid + "." // trailing dot
	}
}

// malformedPhone breaks a valid E.164 number the ways real data does.
func malformedPhone(r *rand.Rand, valid string) string {
	switch r.IntN(3) {
	case 0:
		return "0" + valid[3:] // national format (correct for +90 only, still not E.164)
	case 1:
		return valid[:3] + " " + valid[3:6] + " " + valid[6:] // spaces inside
	default:
		return valid[:7] // too short
	}
}

var (
	femaleNames = []string{
		"Ayşe", "Fatma", "Emine", "Elif", "Zeynep", "Şule", "Çağla", "Büşra", "Merve", "İrem",
		"Selin", "Ece", "Gizem", "Dilara", "Özge", "Hülya", "Gül", "Sevgi", "Yasemin", "Esra",
		"Ebru", "Tuğba", "Aslı", "Pınar", "Şeyma", "Melis", "Beyza", "Nazlı", "Gülşen", "Ömür",
	}
	maleNames = []string{
		"Mehmet", "Mustafa", "Ahmet", "Ali", "Hüseyin", "Hasan", "İbrahim", "Emre", "Gökhan", "Oğuz",
		"Burak", "Murat", "Kerem", "Serkan", "Tolga", "Barış", "Onur", "Çağrı", "Yiğit", "Uğur",
		"Fırat", "Şahin", "Volkan", "Cem", "Tarık", "Ercan", "Doğukan", "İsmail", "Kadir", "Özgür",
	}
	lastNames = []string{
		"Yılmaz", "Kaya", "Demir", "Şahin", "Çelik", "Yıldız", "Yıldırım", "Öztürk", "Aydın", "Özdemir",
		"Arslan", "Doğan", "Kılıç", "Aslan", "Çetin", "Kara", "Koç", "Kurt", "Özkan", "Şimşek",
		"Polat", "Erdoğan", "Güneş", "Aksoy", "Bulut", "Tekin", "Ünal", "Karaca", "Erdem", "Işık",
		"Korkmaz", "Güler", "Akın", "Bozkurt", "Turan", "Uçar", "Sarı", "Avcı", "Taş", "Gündoğdu",
	}
	unisexNames = []string{"Deniz", "Can", "Nur", "Umut", "Evren", "Ilgın", "Derya", "Ozan"}
)

var istanbul = func() segment.City {
	for _, c := range segment.Cities {
		if c.Name == "İstanbul" {
			return c
		}
	}
	panic("seed: İstanbul is missing from segment.Cities")
}()

// cityWeights skews the population like a Turkish customer base. Cities
// in segment.Cities but not listed here get defaultCityWeight.
var cityWeights = map[string]int{
	"İstanbul": 300, "Ankara": 110, "İzmir": 90, "Bursa": 55, "Antalya": 50,
	"Berlin": 20, "Amsterdam": 12, "London": 12,
}

const defaultCityWeight = 25

// cityTable is segment.Cities with cumulative weights, in its order.
var cityTable, cityTotal = func() ([]int, int) {
	cum := make([]int, len(segment.Cities))
	total := 0
	for i, c := range segment.Cities {
		w, ok := cityWeights[c.Name]
		if !ok {
			w = defaultCityWeight
		}
		total += w
		cum[i] = total
	}
	return cum, total
}()

func pickCity(r *rand.Rand) segment.City {
	x := r.IntN(cityTotal)
	for i, c := range cityTable {
		if x < c {
			return segment.Cities[i]
		}
	}
	return istanbul // unreachable
}

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }
