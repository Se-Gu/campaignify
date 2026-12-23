package httpapi

import (
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/campaign"
	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Conversions from domain values to wire types. Timestamps go out in UTC.

func campaignDTO(c campaign.Campaign) CampaignResponse {
	r := CampaignResponse{
		ID:              c.ID.String(),
		Brief:           c.Brief,
		Status:          string(c.Status),
		Version:         c.Version,
		CopyStale:       c.CopyIsStale(),
		ApprovedVersion: c.ApprovedVersion,
		ApprovedAt:      utcPtr(c.ApprovedAt),
		CompletedAt:     utcPtr(c.CompletedAt),
		CreatedAt:       c.CreatedAt.UTC(),
		UpdatedAt:       c.UpdatedAt.UTC(),
	}
	if c.Segment != nil {
		rule := c.Segment.Rule
		if rule.Assumptions == nil {
			rule.Assumptions = []string{}
		}
		if rule.Unsupported == nil {
			rule.Unsupported = []string{}
		}
		lengths := c.Segment.PlaceholderLengths
		if lengths == nil {
			lengths = content.PlaceholderLengths{}
		}
		r.Segment = &SegmentResponse{Rule: rule, RuleText: c.Segment.RuleText, Counts: c.Segment.Counts, PlaceholderLengths: lengths}
	}
	if c.Content != nil {
		cc := *c.Content
		r.Content = &cc
	}
	return r
}

func summaryDTO(s campaign.Summary) CampaignSummary {
	return CampaignSummary{
		ID:          s.ID.String(),
		Brief:       s.Brief,
		SegmentName: s.SegmentName,
		Status:      string(s.Status),
		CreatedAt:   s.CreatedAt.UTC(),
		ApprovedAt:  utcPtr(s.ApprovedAt),
		CompletedAt: utcPtr(s.CompletedAt),
	}
}

func approveDTO(a campaign.ApproveResult) ApproveResponse {
	return ApproveResponse{
		CampaignID: a.CampaignID.String(),
		Version:    a.Version,
		ApprovedAt: a.ApprovedAt.UTC(),
		Messages:   MessagesPerChan{SMS: a.Messages[channel.SMS], Email: a.Messages[channel.Email]},
	}
}

func previewDTO(p campaign.Preview) PreviewResponse {
	r := PreviewResponse{Samples: make([]PreviewSample, 0, len(p.Samples)), Measurement: p.Measurement}
	if r.Measurement.SMSInfo.NonGSM == nil {
		r.Measurement.SMSInfo.NonGSM = []string{}
	}
	for _, s := range p.Samples {
		ps := PreviewSample{UserID: s.UserID, Name: s.Name, City: s.City}
		if s.SMS != nil {
			ps.SMS = &PreviewSMS{Text: s.SMS.Text, Length: s.SMS.Length, Encoding: string(s.SMS.Encoding), Parts: s.SMS.Parts}
		}
		if s.Email != nil {
			ps.Email = &PreviewEmail{Subject: s.Email.Subject, SubjectLength: s.Email.SubjectLength, Body: s.Email.Body, HTML: s.Email.HTML}
		}
		r.Samples = append(r.Samples, ps)
	}
	return r
}

func consentDTO(c campaign.Consent) ConsentResponse {
	return ConsentResponse{UserID: c.UserID, GDPROptin: c.GDPR, SMSOptin: c.SMS, EmailOptin: c.Email, UpdatedAt: c.UpdatedAt.UTC()}
}

func progressDTO(p campaign.ProgressSnapshot) ProgressResponse {
	r := ProgressResponse{
		CampaignID:   p.CampaignID.String(),
		Status:       string(p.Status),
		Channels:     make([]ChannelProgress, 0, len(p.Channels)),
		RecentErrors: make([]RecentErrorEntry, 0, len(p.RecentErrors)),
		At:           p.At.UTC(),
	}
	for _, c := range p.Channels {
		r.Channels = append(r.Channels, ChannelProgress{
			Channel: string(c.Channel), Total: c.Total, Queued: c.Queued, Sending: c.Sending,
			Retrying: c.Retrying, Sent: c.Sent, Failed: c.Failed, Dropped: c.Dropped, SentLast5s: c.SentLast5s,
		})
	}
	for _, e := range p.RecentErrors {
		r.RecentErrors = append(r.RecentErrors, RecentErrorEntry{
			MessageID: e.MessageID.String(), Channel: string(e.Channel), Status: e.Status,
			Error: e.Error, HTTPStatus: e.HTTPStatus, At: e.At.UTC(),
		})
	}
	return r
}

// contentEvent maps a generation event to its SSE name and payload.
func contentEvent(ev generation.ContentEvent) (string, any) {
	if ev.Kind == generation.EventReset {
		errs := []validation.FieldError(ev.Errors)
		if errs == nil {
			errs = []validation.FieldError{}
		}
		return EventContentReset, ContentResetEvent{Attempt: ev.Attempt, Errors: errs}
	}
	return EventContentDelta, ContentDeltaEvent{Attempt: ev.Attempt, Field: string(ev.Field), Text: ev.Text}
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
