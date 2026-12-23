// Package jobs defines the River job arguments shared by the api (which
// inserts send jobs at approval) and the worker (which runs them). It is a
// leaf package so the api does not import the worker's code.
//
// Contract file (Wave 0): frozen after Gate 0. See architecture §6.1, §6.2.
package jobs

import (
	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
)

// SendMessage sends one message. The job holds only the message ID: the
// messages row is the source of truth for what happened (D2). The message ID
// is also the provider Idempotency-Key (D3).
type SendMessage struct {
	MessageID uuid.UUID `json:"message_id"`
}

// Kind implements river.JobArgs.
func (SendMessage) Kind() string { return "send_message" }

// SendMessageParams is one SendMessage job for River's InsertManyFastTx, on
// the queue of the message's channel. MaxAttempts comes from the River
// client's config (SEND_MAX_ATTEMPTS), not from here.
func SendMessageParams(messageID uuid.UUID, ch channel.Channel) river.InsertManyParams {
	return river.InsertManyParams{
		Args:       SendMessage{MessageID: messageID},
		InsertOpts: &river.InsertOpts{Queue: string(ch)},
	}
}

// FinaliseCampaigns is the periodic job that moves sending campaigns with no
// queued, sending or retrying messages to completed.
type FinaliseCampaigns struct{}

// Kind implements river.JobArgs.
func (FinaliseCampaigns) Kind() string { return "finalise_campaigns" }

// QueueMaintenance runs FinaliseCampaigns, separate from the send queues so
// it never waits behind a rate-limited channel.
const QueueMaintenance = "maintenance"
