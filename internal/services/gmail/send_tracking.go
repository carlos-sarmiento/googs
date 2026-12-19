package gmail

import (
	"encoding/base64"
	"fmt"
	"html"
	"net/url"
	"strings"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/tracking"
)

// TrackingConfig is provisioned by the operator for an existing tracking worker.
// Tool callers cannot choose the worker or read its encryption key.
type TrackingConfig struct {
	WorkerURL  string `yaml:"worker_url"`
	Key        string `yaml:"key"`
	KeyVersion int    `yaml:"key_version"`
}

func (c TrackingConfig) Validate() error {
	u, err := url.Parse(c.WorkerURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return invalid("tracking worker_url must be an HTTPS URL without credentials, query or fragment")
	}

	k, err := base64.StdEncoding.DecodeString(c.Key)
	if err != nil || len(k) != 32 || c.KeyVersion < 0 || c.KeyVersion > 255 {
		return invalid("tracking requires a base64 32-byte key and key_version from 0 through 255")
	}

	return nil
}

type TrackedSend struct {
	Message    Message `json:"message"`
	To         string  `json:"to"`
	TrackingID string  `json:"tracking_id"`
}

// Prebuild every message before dispatch so malformed MIME/pixel inputs cannot
// leave an earlier recipient sent and a later recipient locally invalid.
func (s *Service) prepareTracked(a core.Access, in ComposeInput, attachments []mailmime.Attachment, reply, references string) ([]*api.Message, []TrackedSend, error) {
	c, ok := s.Tracking[a.Account.Alias]
	if !ok {
		return nil, nil, core.E("configuration_required", 503, "tracking is not configured for this Google account")
	}

	if e := c.Validate(); e != nil {
		return nil, nil, e
	}

	if strings.TrimSpace(in.BodyHTML) == "" {
		return nil, nil, invalid("tracking requires an HTML body")
	}
	var recipients []string

	for _, raw := range []string{in.To, in.CC, in.BCC} {
		values, err := parseAddresses(raw)
		if err != nil {
			return nil, nil, err
		}

		recipients = append(recipients, values...)
	}

	if len(recipients) == 0 || !in.TrackSplit && len(recipients) != 1 {
		return nil, nil, invalid("tracking requires one recipient or track_split")
	}

	if len(recipients) > 1000 {
		return nil, nil, invalid("tracked send supports at most 1000 recipients")
	}

	split := in.TrackSplit && len(recipients) > 1
	if in.TrackSplit {
		seen := map[string]bool{}
		unique := []string{}

		for _, recipient := range recipients {
			bare, err := parseMailbox(recipient)
			if err != nil {
				return nil, nil, err
			}

			key := strings.ToLower(bare)
			if !seen[key] {
				unique = append(unique, recipient)
				seen[key] = true
			}
		}
		recipients = unique
	}
	cfg := &tracking.Config{Enabled: true, WorkerURL: strings.TrimRight(c.WorkerURL, "/"), TrackingKey: c.Key, TrackingCurrentKeyVersion: c.KeyVersion}
	var messages []*api.Message
	var results []TrackedSend
	var totalBytes int

	for _, recipient := range recipients {
		batch := in
		if split {
			batch.To, batch.CC, batch.BCC = recipient, "", ""
		}

		bare, err := parseMailbox(recipient)
		if err != nil {
			return nil, nil, err
		}

		pixel, id, err := tracking.GeneratePixelURL(cfg, bare, in.Subject)
		if err != nil {
			return nil, nil, fmt.Errorf("%w", err)
		}
		tag := tracking.GeneratePixelHTML(html.EscapeString(pixel))

		pos := strings.LastIndex(strings.ToLower(batch.BodyHTML), "</body>")
		if pos < 0 {
			pos = strings.LastIndex(strings.ToLower(batch.BodyHTML), "</html>")
		}

		if pos < 0 {
			pos = len(batch.BodyHTML)
		}
		batch.BodyHTML = batch.BodyHTML[:pos] + tag + batch.BodyHTML[pos:]

		raw, err := compose(a, batch, attachments, reply, references)
		if err != nil {
			return nil, nil, err
		}

		totalBytes += len(raw)
		if totalBytes > 64<<20 {
			return nil, nil, invalid("tracked send batch exceeds 64 MiB; use smaller recipient batches")
		}

		messages = append(messages, &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw), ThreadId: batch.ThreadID})
		results = append(results, TrackedSend{To: recipient, TrackingID: id})
	}

	return messages, results, nil
}
