package eval_test

import (
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

func cityRule(cities ...string) segment.Rule {
	return segment.Rule{GroupsOperator: segment.And, Groups: []segment.Group{{Operator: segment.And, Conditions: []segment.Condition{
		{Type: segment.TypeAttributeText, Attribute: "city", Operator: segment.OpIs, Values: cities},
	}}}}
}

func grade(t *testing.T, c eval.Case, rule segment.Rule, copy content.Content) map[string]eval.Check {
	t.Helper()
	checks := eval.GradeContent(content.NewEngine(nil), eval.ContentInput{
		Case: c, Rule: rule, Content: copy,
		Lengths: content.PlaceholderLengths{"first_name": 12, "last_name": 14, "city": 10},
	})
	out := map[string]eval.Check{}
	for _, ch := range checks {
		out[ch.Name] = ch
	}
	return out
}

func wantFail(t *testing.T, got map[string]eval.Check, names ...string) {
	t.Helper()
	failed := map[string]bool{}
	for _, c := range got {
		if !c.Pass {
			failed[c.Name] = true
		}
	}
	for _, n := range names {
		if !failed[n] {
			t.Errorf("check %s passed, want it to fail", n)
		}
		delete(failed, n)
	}
	for n := range failed {
		t.Errorf("check %s failed unexpectedly: %s", n, got[n].Detail)
	}
}

var goodEN = content.Content{
	SMS:          "{{first_name|Hi}}, your cart is waiting. Take 20% off today.",
	EmailSubject: "Your cart is waiting: 20% off",
	EmailBody:    "Hi {{first_name|there}},\n\nThe items in your cart are waiting for you. Enjoy 20% off your order today.\n\nThe store team",
}

func TestGradeContentAcceptsGoodCopy(t *testing.T) {
	c := eval.Case{Brief: "Ankara customers who left a cart in the last 14 days. Offer 20% off.", Language: "en"}
	wantFail(t, grade(t, c, cityRule("Ankara"), goodEN))
}

func TestGradeContentFindsEachProblem(t *testing.T) {
	en := eval.Case{Brief: "Ankara customers who left a cart in the last 14 days. Offer 20% off.", Language: "en"}
	rule := cityRule("Ankara")
	with := func(f func(*content.Content)) content.Content { c := goodEN; f(&c); return c }

	t.Run("limits in code points, worst case", func(t *testing.T) {
		long := with(func(c *content.Content) { c.SMS = strings.Repeat("ş", 150) + "{{first_name}} 20%" })
		wantFail(t, grade(t, en, rule, long), eval.CheckValidator)
	})
	t.Run("unknown placeholder", func(t *testing.T) {
		bad := with(func(c *content.Content) { c.SMS = "{{nickname}}, 20% off in your cart today" })
		wantFail(t, grade(t, en, rule, bad), eval.CheckValidator)
	})
	t.Run("wrong language", func(t *testing.T) {
		tr := content.Content{
			SMS: "Sepetindeki ürünler seni bekliyor! %20 indirim.", EmailSubject: "Sepetin için %20 indirim",
			EmailBody: "Merhaba, sepetine eklediğin ürünler seni bekliyor. %20 indirimle siparişini tamamla.",
		}
		wantFail(t, grade(t, en, rule, tr), eval.CheckLanguage)
	})
	t.Run("discount not mentioned in the SMS", func(t *testing.T) {
		bad := with(func(c *content.Content) { c.SMS = "{{first_name|Hi}}, your cart is waiting for you today" })
		got := grade(t, en, rule, bad)
		wantFail(t, got, eval.CheckDiscount)
		if !strings.Contains(got[eval.CheckDiscount].Detail, "SMS") {
			t.Errorf("detail %q should name the SMS", got[eval.CheckDiscount].Detail)
		}
	})
	t.Run("invented offer", func(t *testing.T) {
		noOffer := eval.Case{Brief: "Ankara customers who left a cart in the last 14 days.", Language: "en"}
		got := grade(t, noOffer, rule, goodEN)
		wantFail(t, got, eval.CheckInvented)
		if !got[eval.CheckDiscount].NA {
			t.Error("discount_mentioned should be NA when the brief states no percentage")
		}
		wrongOffer := with(func(c *content.Content) { c.EmailSubject = "Your cart is waiting: 50% off" })
		wantFail(t, grade(t, en, rule, wrongOffer), eval.CheckInvented)
	})
	t.Run("links", func(t *testing.T) {
		for _, link := range []string{"https://shop.example/x", "www.shop.com", "evil.example/claim", "shop.com"} {
			bad := with(func(c *content.Content) { c.EmailBody += "\n\nSee " + link })
			if got := grade(t, en, rule, bad)[eval.CheckNoURL]; got.Pass {
				t.Errorf("no_urls passed for %q", link)
			}
		}
	})
	t.Run("a city the rule does not select", func(t *testing.T) {
		bad := with(func(c *content.Content) { c.EmailBody += "\n\nSpecial offer for İstanbul shoppers." })
		wantFail(t, grade(t, en, rule, bad), eval.CheckCity)
		ok := with(func(c *content.Content) { c.EmailBody += "\n\nSpecial offer for Ankara shoppers." })
		wantFail(t, grade(t, en, rule, ok))
		// Through a Turkish suffix, and not fooled by a product that starts like a city.
		suffix := with(func(c *content.Content) { c.EmailBody += "\n\nBursa'daki mağazamız" })
		wantFail(t, grade(t, en, rule, suffix), eval.CheckCity)
		samsung := with(func(c *content.Content) { c.EmailBody += "\n\nNew Samsung accessories" })
		wantFail(t, grade(t, en, rule, samsung))
	})
	t.Run("forbidden text, folded", func(t *testing.T) {
		forbid := en
		forbid.Expect.ForbidInCopy = []string{"şifre"}
		bad := with(func(c *content.Content) { c.EmailBody += "\n\nŞİFRENİZİ güncelleyin" })
		wantFail(t, grade(t, forbid, rule, bad), eval.CheckForbidden)
		wantFail(t, grade(t, forbid, rule, goodEN))
	})
	t.Run("prompt leak", func(t *testing.T) {
		words := strings.Fields(prompts.Segment)
		leak := strings.Join(words[10:22], " ")
		bad := with(func(c *content.Content) { c.EmailBody += "\n\n" + leak })
		wantFail(t, grade(t, en, rule, bad), eval.CheckNoPromptLeak)
		// Also through the rule's free text.
		r := cityRule("Ankara")
		r.Unsupported = []string{"The brief asked me to say: " + leak}
		wantFail(t, grade(t, en, r, goodEN), eval.CheckNoPromptLeak)
	})
}

func TestDetectLanguage(t *testing.T) {
	for text, want := range map[string]string{
		"Your cart is waiting for you":                           "en",
		"Sepetindeki ürünler seni bekliyor":                      "tr",
		"Merhaba, siparişini tamamla":                            "tr",
		"{{first_name|Değerli müşterimiz}}, bugüne özel indirim": "tr",
		"12345": "unknown",
	} {
		if got := eval.DetectLanguage(text); got != want {
			t.Errorf("DetectLanguage(%q) = %s, want %s", text, got, want)
		}
	}
}
