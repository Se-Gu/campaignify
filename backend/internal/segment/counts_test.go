package segment_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// TestEveryConditionFormOnAHandBuiltDataset checks the compiler's SQL for
// every condition form against audiences worked out by hand. Every user is
// fully consented with a unique valid email, so the email audience is
// exactly the set of users the rule matches. now is 2026-12-23 12:00 UTC.
//
//	id city     country lang gender birthday    age  events (age of event)
//	1  İstanbul TR      tr   female 2000-12-23  26   purchase 1d 2d 3d, cart 1d
//	2  Ankara   TR      tr   male   2000-12-24  25   purchase 10d, view 5d
//	3  Berlin   DE      en   other  (none)      -    view exactly 7d
//	4  London   GB      en   female 1956-06-01  70   cart 5d 40d
//	5  İzmir    TR      en   male   2008-01-01  18   purchase 100d 200d and 1h in the future, cart 400d
func TestEveryConditionFormOnAHandBuiltDataset(t *testing.T) {
	db := testenv.DB(t)
	ctx := context.Background()
	day := 24 * time.Hour
	type person struct {
		city, country, lang, gender string
		birthday                    *time.Time
	}
	date := func(y int, m time.Month, d int) *time.Time { v := time.Date(y, m, d, 0, 0, 0, 0, time.UTC); return &v }
	people := []person{
		{"İstanbul", "TR", "tr", "female", date(2000, 12, 23)},
		{"Ankara", "TR", "tr", "male", date(2000, 12, 24)},
		{"Berlin", "DE", "en", "other", nil},
		{"London", "GB", "en", "female", date(1956, 6, 1)},
		{"İzmir", "TR", "en", "male", date(2008, 1, 1)},
	}
	for i, p := range people {
		id := i + 1
		if _, err := db.Exec(ctx, `INSERT INTO users
			(id, first_name, last_name, email, phone_number, city, country, language, gender, birthday, gdpr_optin, sms_optin, email_optin)
			VALUES ($1, 'U', 'V', $2, $3, $4, $5, $6, $7, $8, true, true, true)`,
			id, fmt.Sprintf("u%d@example.com", id), fmt.Sprintf("+9055500000%02d", id), p.city, p.country, p.lang, p.gender, p.birthday); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []event{
		{1, "purchase", 1 * day}, {1, "purchase", 2 * day}, {1, "purchase", 3 * day}, {1, "item_added_to_cart", 1 * day},
		{2, "purchase", 10 * day}, {2, "product_detail_page_view", 5 * day},
		{3, "product_detail_page_view", 7 * day},
		{4, "item_added_to_cart", 5 * day}, {4, "item_added_to_cart", 40 * day},
		{5, "purchase", 100 * day}, {5, "purchase", 200 * day}, {5, "purchase", -time.Hour}, {5, "item_added_to_cart", 400 * day},
	} {
		if _, err := db.Exec(ctx, `INSERT INTO events (user_id, name, occurred_at) VALUES ($1, $2, $3)`, e.userID, e.name, now.Add(-e.ago)); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name string
		rule segment.Rule
		want []int64
	}{
		{"age at least 26 (birthday today counts)", one(age(segment.OpGte, 26)), []int64{1, 4}},
		{"age under 26 (no birthday never matches)", one(age(segment.OpLt, 26)), []int64{2, 5}},
		{"age not 26", one(age(segment.OpNeq, 26)), []int64{2, 4, 5}},
		{"age exactly 25 (birthday tomorrow)", one(age(segment.OpEq, 25)), []int64{2}},
		{"purchased at least twice in 30 days (count subquery)", one(ev("purchase", segment.OpGte, 2, 30)), []int64{1}},
		{"purchased 0 times in 30 days (NOT EXISTS; future events ignored)", one(ev("purchase", segment.OpEq, 0, 30)), []int64{3, 4, 5}},
		{"purchased fewer than 1 time in 30 days (NOT EXISTS)", one(ev("purchase", segment.OpLt, 1, 30)), []int64{3, 4, 5}},
		{"purchased at least once in 30 days (EXISTS)", one(ev("purchase", segment.OpGte, 1, 30)), []int64{1, 2}},
		{"purchased more than once in 365 days", one(ev("purchase", segment.OpGt, 1, 365)), []int64{1, 5}},
		{"purchased not exactly once in 30 days (includes zero)", one(ev("purchase", segment.OpNeq, 1, 30)), []int64{1, 3, 4, 5}},
		{"added to cart at most once in 30 days (includes zero)", one(ev("item_added_to_cart", segment.OpLte, 1, 30)), []int64{1, 2, 3, 4, 5}},
		{"viewed in the last 7 days (window start is exclusive)", one(ev("product_detail_page_view", segment.OpGte, 1, 7)), []int64{2}},
		{"viewed in the last 8 days", one(ev("product_detail_page_view", segment.OpGte, 1, 8)), []int64{2, 3}},
		{"city is none of İstanbul, Ankara", one(text("city", segment.OpIsNot, "İstanbul", "Ankara")), []int64{3, 4, 5}},
		{"city is one of two", one(text("city", segment.OpIs, "Berlin", "London")), []int64{3, 4}},
		{"language and gender", rule(segment.And, and(text("language", segment.OpIs, "en"), text("gender", segment.OpIs, "female"))), []int64{4}},
		{"or group", rule(segment.And, or(text("city", segment.OpIs, "Berlin"), age(segment.OpGt, 60))), []int64{3, 4}},
		{"groups joined by or", rule(segment.Or,
			and(text("country", segment.OpIs, "TR"), text("gender", segment.OpIs, "male")),
			and(ev("item_added_to_cart", segment.OpGte, 1, 7))), []int64{1, 2, 4, 5}},
		{"groups joined by and", rule(segment.And,
			or(text("city", segment.OpIs, "İstanbul"), text("city", segment.OpIs, "London")),
			and(ev("purchase", segment.OpEq, 0, 30))), []int64{4}},
		{"nobody", one(text("country", segment.OpIs, "NL")), nil},
	}
	e := segment.NewEngine()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if errs := e.Validate(tc.rule); errs != nil {
				t.Fatalf("rule is invalid: %v", errs)
			}
			q, err := e.Audience(tc.rule, channel.Email, now)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := db.Query(ctx, "SELECT user_id FROM ("+q.SQL+") a ORDER BY user_id", q.Args...)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				got = append(got, id)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("matched users = %v, want %v\nSQL: %s", got, tc.want, q.SQL)
			}
			counts, err := e.Count(ctx, db, tc.rule, now)
			if err != nil {
				t.Fatal(err)
			}
			n := int64(len(tc.want))
			want := segment.Counts{Matched: n,
				SMS:   segment.ChannelCounts{Reachable: n},
				Email: segment.ChannelCounts{Reachable: n}}
			if counts != want {
				t.Fatalf("Count = %+v, want %+v", counts, want)
			}
		})
	}
}
