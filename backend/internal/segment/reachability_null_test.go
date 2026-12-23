package segment_test

import (
	"context"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/testenv"
)

// The contract's address fragments must be false, never NULL, for a missing
// address. NULL made such users vanish from every count bucket instead of
// counting as invalid_address.
func TestValidAddressFragmentsAreFalseForMissingAddresses(t *testing.T) {
	db := testenv.DB(t)
	for _, ch := range channel.All() {
		for name, row := range map[string]string{
			"null":    `SELECT NULL::text AS phone_number, NULL::text AS email`,
			"blank":   `SELECT '  '::text AS phone_number, ''::text AS email`,
			"garbage": `SELECT 'call me'::text AS phone_number, 'not-an-email'::text AS email`,
		} {
			var got *bool
			q := `SELECT ` + segment.ValidAddressSQL(ch) + ` FROM (` + row + `) u`
			if err := db.QueryRow(context.Background(), q).Scan(&got); err != nil {
				t.Fatalf("%s/%s: %v", ch, name, err)
			}
			if got == nil || *got {
				t.Errorf("%s/%s: valid address = %v, want false (not NULL)", ch, name, got)
			}
		}
		var ok bool
		good := `SELECT '+905550000001'::text AS phone_number, 'ada@example.test'::text AS email`
		if err := db.QueryRow(context.Background(), `SELECT `+segment.ValidAddressSQL(ch)+` FROM (`+good+`) u`).Scan(&ok); err != nil || !ok {
			t.Errorf("%s: a valid address gave %v, %v", ch, ok, err)
		}
	}
}
