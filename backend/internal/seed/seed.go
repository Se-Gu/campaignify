// Package seed fills an empty database with deterministic synthetic users
// and events (architecture §2, D13). The same SEED, SEED_USERS and anchor
// time always produce the same rows. Names, addresses and phone numbers are
// invented; example.com/example.org addresses cannot receive mail.
//
// Wave 1 (walking skeleton): a small but realistic mix. The full dataset
// (about 5,000 users with a richer consent and event mix) is Wave 2.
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

// Result reports what Run did.
type Result struct {
	// Skipped is true when the users table already had rows: nothing was
	// written.
	Skipped bool
	Users   int
	Events  int
}

// Run seeds the database unless it already holds users. Events are placed
// relative to now, the anchor (take it from the clock). It runs in one
// transaction, so a failed run leaves nothing behind and a second run
// changes nothing.
//
// Idempotency is "the users table is non-empty", not a comparison with
// cfg: changing SEED or SEED_USERS on a seeded database has no effect until
// the volume is reset (docker compose down -v).
func Run(ctx context.Context, pool *pgxpool.Pool, cfg platform.SeedConfig, now time.Time) (Result, error) {
	if cfg.Users < 1 {
		return Result{}, fmt.Errorf("seed: users must be at least 1, not %d", cfg.Users)
	}
	var res Result
	err := store.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", lockKey); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&exists); err != nil {
			return err
		}
		if exists {
			res.Skipped = true
			return nil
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
	UnitCents  int64 // unit_sale_price in cents, so it is exact
	Quantity   int32
}

var eventColumns = []string{"user_id", "name", "occurred_at", "product_id", "unit_sale_price", "quantity"}

func (e Event) row() []any {
	price := pgtype.Numeric{Int: big.NewInt(e.UnitCents), Exp: -2, Valid: true}
	return []any{e.UserID, e.Name, e.OccurredAt, e.ProductID, price, e.Quantity}
}

var (
	firstNames = []string{
		"Ayşe", "Mehmet", "Elif", "Mustafa", "Zeynep", "Ahmet", "Şule", "Emre", "Çağla", "Gökhan",
		"Büşra", "Oğuz", "Merve", "Burak", "İrem", "Hüseyin", "Selin", "Murat", "Deniz", "Can",
		"Ece", "Barış", "Gizem", "Onur", "Nur", "Kerem", "Dilara", "Serkan", "Özge", "Tolga",
	}
	lastNames = []string{
		"Yılmaz", "Kaya", "Demir", "Şahin", "Çelik", "Yıldız", "Yıldırım", "Öztürk", "Aydın", "Özdemir",
		"Arslan", "Doğan", "Kılıç", "Aslan", "Çetin", "Kara", "Koç", "Kurt", "Özkan", "Şimşek",
	}
	genders = []string{"female", "male", "other"}
)

// asciiFold maps Turkish letters to ASCII for e-mail local parts.
var asciiFold = strings.NewReplacer(
	"ş", "s", "Ş", "s", "ç", "c", "Ç", "c", "ğ", "g", "Ğ", "g", "ı", "i", "İ", "i",
	"ö", "o", "Ö", "o", "ü", "u", "Ü", "u",
)

// Generate builds the dataset in memory. It is pure: the same cfg and now
// give the same users and events, in the same order.
func Generate(cfg platform.SeedConfig, now time.Time) ([]User, []Event) {
	now = now.UTC().Truncate(time.Microsecond)               // Postgres keeps microseconds
	r := rand.New(rand.NewPCG(uint64(cfg.Seed), 0x636d7067)) //nolint:gosec // synthetic data, not security
	day := 24 * time.Hour

	users := make([]User, 0, cfg.Users)
	var events []Event
	for i := 0; i < cfg.Users; i++ {
		id := int64(i + 1)
		u := User{
			ID:        id,
			FirstName: pick(r, firstNames),
			LastName:  pick(r, lastNames),
			Gender:    pick(r, genders),
			Birthday:  time.Date(1950+r.IntN(57), time.Month(1+r.IntN(12)), 1+r.IntN(28), 0, 0, 0, 0, time.UTC),
			CreatedAt: now.Add(-time.Duration(30+r.IntN(700)) * day),
		}
		u.ConsentUpdatedAt = u.CreatedAt
		city := pickCity(r)
		u.City, u.Country = city.Name, city.Country
		u.Language = "en"
		if city.Country == "TR" {
			u.Language = "tr"
		}

		local := asciiFold.Replace(strings.ToLower(u.FirstName + "." + u.LastName))
		email := fmt.Sprintf("%s.%d@example.com", local, id)
		phone := fmt.Sprintf("+905%02d%07d", r.IntN(60), id)

		demo := i < DemoUsers
		if demo {
			// Guaranteed sample-brief audience: reachable on both channels,
			// one recent cart addition, no recent purchase.
			u.City, u.Country, u.Language = "İstanbul", "TR", "tr"
			u.GDPROptin, u.EmailOptin, u.SMSOptin = true, true, true
			u.Email, u.Phone = &email, &phone
			events = append(events, Event{
				UserID: id, Name: "item_added_to_cart",
				OccurredAt: now.Add(-time.Duration(1+i%20)*day - time.Duration(r.IntN(3600))*time.Second),
				ProductID:  fmt.Sprintf("P%04d", 1+r.IntN(200)), UnitCents: cents(r), Quantity: int32(1 + r.IntN(3)),
			})
			// An old purchase (outside 30 days) for half of them, which must not exclude them.
			if i%2 == 0 {
				events = append(events, Event{
					UserID: id, Name: "purchase",
					OccurredAt: now.Add(-time.Duration(45+r.IntN(200)) * day),
					ProductID:  fmt.Sprintf("P%04d", 1+r.IntN(200)), UnitCents: cents(r), Quantity: 1,
				})
			}
			users = append(users, u)
			continue
		}

		// Consent mix: GDPR off blocks every channel; channel opt-outs.
		u.GDPROptin = r.Float64() < 0.85
		u.EmailOptin = r.Float64() < 0.75
		u.SMSOptin = r.Float64() < 0.65

		// Address mix: missing, malformed, shared with an earlier user.
		switch x := r.Float64(); {
		case x < 0.03:
			u.Email = nil
		case x < 0.06:
			bad := strings.Replace(email, "@", "", 1) // no @
			u.Email = &bad
		case x < 0.08 && len(users) > 0:
			// Same mailbox as an earlier user, typed differently.
			other := users[r.IntN(len(users))].Email
			if other != nil {
				shared := " " + strings.ToUpper(*other) + " "
				u.Email = &shared
			} else {
				u.Email = &email
			}
		default:
			u.Email = &email
		}
		switch x := r.Float64(); {
		case x < 0.03:
			u.Phone = nil
		case x < 0.06:
			bad := "0" + phone[3:] // national format, not E.164
			u.Phone = &bad
		case x < 0.08 && len(users) > 0:
			u.Phone = users[r.IntN(len(users))].Phone
		default:
			u.Phone = &phone
		}
		users = append(users, u)

		// 0-6 events over the last year, each strictly before now.
		for range r.IntN(7) {
			name := pick(r, []string{"product_detail_page_view", "product_detail_page_view", "item_added_to_cart", "purchase"})
			events = append(events, Event{
				UserID: id, Name: name,
				OccurredAt: now.Add(-time.Duration(1+r.Int64N(int64(365*day/time.Second))) * time.Second),
				ProductID:  fmt.Sprintf("P%04d", 1+r.IntN(200)), UnitCents: cents(r), Quantity: int32(1 + r.IntN(3)),
			})
		}
	}
	return users, events
}

var istanbul = func() segment.City {
	for _, c := range segment.Cities {
		if c.Name == "İstanbul" {
			return c
		}
	}
	panic("seed: İstanbul is missing from segment.Cities")
}()

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

// pickCity weights İstanbul at about 30%, like a real Turkish customer base.
func pickCity(r *rand.Rand) segment.City {
	if r.Float64() < 0.3 {
		return istanbul
	}
	return segment.Cities[r.IntN(len(segment.Cities))]
}

func cents(r *rand.Rand) int64 { return int64(2000 + r.IntN(200000)) }
