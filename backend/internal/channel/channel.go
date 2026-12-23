// Package channel names the delivery channels. It is a leaf package, so every
// layer can share the vocabulary without importing another layer.
//
// Contract file (Wave 0): frozen after Gate 0.
package channel

// Channel is a delivery channel. Its value is also the River queue name and
// the rate-limit key suffix.
type Channel string

const (
	SMS   Channel = "sms"
	Email Channel = "email"
)

// All lists the channels in display order.
func All() []Channel { return []Channel{SMS, Email} }

// Valid reports whether c is a known channel.
func (c Channel) Valid() bool { return c == SMS || c == Email }
