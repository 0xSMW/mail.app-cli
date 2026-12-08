package mail

import (
	"fmt"
	"os"
	"strings"
	"time"
)

type DraftInput struct {
	Account     string   `json:"account"`
	Sender      string   `json:"sender,omitempty"`
	Subject     string   `json:"subject"`
	Body        string   `json:"body"`
	To          []string `json:"to"`
	Cc          []string `json:"cc,omitempty"`
	Bcc         []string `json:"bcc,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
	SubjectSet  bool     `json:"-"`
	BodySet     bool     `json:"-"`
}

func (c *Client) CreateDraft(input DraftInput) (*Message, error) {
	result, err := c.composeOutgoing(OutgoingInput{Account: input.Account, Sender: input.Sender, Subject: input.Subject, Body: input.Body, To: input.To, Cc: input.Cc, Bcc: input.Bcc, Attachments: input.Attachments}, "save")
	if err != nil {
		if result != nil && result.Draft != nil {
			return result.Draft, err
		}
		return nil, err
	}
	if result == nil || result.Draft == nil {
		return nil, fmt.Errorf("draft save returned no verified draft")
	}

	return result.Draft, nil
}

func (c *Client) UpdateDraft(accountName, draftID string, input DraftInput) (*Message, error) {
	attachments, err := ValidateDraftAttachments(input.Attachments)
	if err != nil {
		return nil, err
	}
	if c.nativeEnabled() {
		return c.updateNativeDraft(accountName, draftID, input, attachments)
	}
	snapshot, err := c.readDraftSnapshot(accountName, draftID)
	if err != nil {
		return nil, err
	}
	draft := snapshot.Message
	body, mimeAttachments, err := reconstructibleDraft(snapshot)
	if err != nil {
		return nil, fmt.Errorf("cannot preserve draft content: %w", err)
	}
	sender, err := draftSenderAddress(draft.Sender)
	if err != nil {
		return nil, err
	}
	replacement := draftReplacement(draft.Account, draft, sender, body, input)
	if replacement.Subject == draft.Subject && replacement.Body == body && len(attachments) == 0 {
		return draft, nil
	}
	if len(replacement.To) == 0 {
		return nil, fmt.Errorf("draft has no to recipients to preserve")
	}
	// Saved drafts are replaced, so export every attachment before creating the
	// replacement. Fail closed on enumeration/save errors; keep the original.
	dir, err := os.MkdirTemp("", "mail-app-cli-draft-attachments-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	preserved, err := c.exportDraftAttachments(draft, dir)
	if err != nil {
		return nil, fmt.Errorf("preserve draft attachments: %w", err)
	}
	if err := compareDraftMIMEAttachments(preserved, mimeAttachments); err != nil {
		return nil, fmt.Errorf("preserve draft attachment bytes: %w", err)
	}
	current, err := c.readDraftSnapshot(draft.Account, draft.ID)
	if err != nil {
		return nil, err
	}
	if !sameDraftSnapshot(snapshot, current) {
		return nil, fmt.Errorf("draft changed while preparing replacement")
	}
	replacement.Attachments = append(preserved, attachments...)
	updated, err := c.CreateDraft(replacement)
	if err != nil {
		return nil, err
	}
	if err := c.deleteUnchangedDraft(snapshot); err != nil {
		return updated, fmt.Errorf("created updated draft %s but failed to delete original draft %s: %w", updated.ID, draft.ID, err)
	}
	return updated, nil
}

// ListDrafts lists active messages in Mail's designated Drafts mailboxes,
// newest first. An empty account name lists drafts across accounts.
func (c *Client) ListDrafts(accountName string, limit int) ([]Message, error) {
	var messages []Message
	var err error
	if c.nativeEnabled() {
		messages, err = c.listNativeDrafts(accountName, limit)
	} else {
		messages, err = c.listLegacyDrafts(accountName, limit)
	}
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return []Message{}, nil
	}
	for i := range messages {
		if messages[i].LinkStatus == nil {
			populateMailLinks(&messages[i])
		}
	}
	return messages, nil
}

func (c *Client) GetDraft(accountName, draftID string) (*Message, error) {
	if !c.nativeEnabled() {
		return c.getLegacyDraft(accountName, draftID)
	}
	snapshot, err := c.readNativeDraftSnapshot(accountName, draftID)
	if err != nil {
		return nil, err
	}
	return snapshot.Message, nil
}

func (c *Client) SendDraft(accountName, draftID string) error {
	_, err := c.SendDraftResult(accountName, draftID)
	return err
}

func (c *Client) DeleteDraft(accountName, draftID string) error {
	if !c.nativeEnabled() {
		return c.deleteLegacyDraft(accountName, draftID)
	}
	draft, err := c.GetDraft(accountName, draftID)
	if err != nil {
		return err
	}
	return c.deleteNativeDraft(draft.Account, draft.Mailbox, draft.ID)
}

// ParseMessageTime parses the timestamp shapes Mail.app and the Envelope
// Index produce.
func ParseMessageTime(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z"} {
		if parsed, err := time.Parse(layout, strings.TrimSpace(value)); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}
