package llm

// The mock's copy: one fixed, valid output per language, chosen by the same
// language test the segment planner uses, so an English brief gets English
// copy like a real model would write. The English copy makes no discount
// claim, because the mock cannot read what the brief offers. Both are raw
// JSON text, so callers run their real extraction, decoding and validation.
const mockContentEnglishJSON = `{"sms":"{{first_name|there}}, the items in your cart are waiting for you. Come back and complete your order today.",` +
	`"email_subject":"{{first_name|Hi}}, your cart is waiting for you",` +
	`"email_body":"Hi {{first_name|there}},\n\nThe items you added to your cart are still waiting for you. You can complete your order whenever you are ready.\n\nThank you for shopping with us.\n\nBest regards,\nThe store team"}`

// planContent returns the copy JSON for brief, in the brief's language.
func planContent(brief string) string {
	if isTurkish(brief, words(fold(brief))) {
		return mockContentJSON
	}
	return mockContentEnglishJSON
}
