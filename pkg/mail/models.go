package mail

import "encoding/json"

// SchemaVersion identifies the JSON shape of every structured value this
// package emits. Bump it when a field is renamed or removed.
const SchemaVersion = 1

type Account struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	EmailAddress   string   `json:"emailAddress"`
	EmailAddresses []string `json:"emailAddresses,omitempty"`
	AccountType    string   `json:"accountType"`
	UserName       string   `json:"userName"`
	Enabled        bool     `json:"enabled"`
}

type Mailbox struct {
	Name        string `json:"name"`
	UnreadCount int    `json:"unreadCount"`
	TotalCount  int    `json:"totalCount"`
	Account     string `json:"account"`
}

type Message struct {
	ID string `json:"id"`
	// RFCMessageID is the RFC 5322 Message-ID header when Mail.app exposes it.
	// It deliberately differs from the numeric local id above.
	RFCMessageID string                `json:"rfcMessageId,omitempty"`
	InReplyTo    string                `json:"inReplyTo,omitempty"`
	References   string                `json:"references,omitempty"`
	Subject      string                `json:"subject"`
	Sender       string                `json:"sender"`
	DateSent     string                `json:"dateSent"`
	DateReceived string                `json:"dateReceived"`
	Read         bool                  `json:"read"`
	Flagged      bool                  `json:"flagged"`
	Deleted      bool                  `json:"deleted"`
	MessageSize  int                   `json:"messageSize"`
	Content      string                `json:"content"`
	Links        []MessageLink         `json:"links,omitempty"`
	LinkStatus   *LinkExtractionStatus `json:"linkStatus,omitempty"`
	Unsubscribe  *MessageUnsubscribe   `json:"unsubscribe,omitempty"`
	ContentError string                `json:"contentError,omitempty"`
	// ContentSource is "disk" when the body was read from Mail.app's message
	// file and "mail" when Mail.app rendered it.
	ContentSource string `json:"contentSource,omitempty"`
	// BodyDiagnostics inventories local extraction; it does not certify semantic completeness.
	BodyDiagnostics *BodyDiagnostics `json:"bodyDiagnostics,omitempty"`
	// Snippet is Mail's indexed summary, present on index-backed listings.
	Snippet         string          `json:"snippet,omitempty"`
	Mailbox         string          `json:"mailbox"`
	Account         string          `json:"account"`
	ToRecipients    []string        `json:"toRecipients"`
	CcRecipients    []string        `json:"ccRecipients"`
	BccRecipients   []string        `json:"bccRecipients"`
	DeliveredTo     []string        `json:"deliveredTo,omitempty"`
	OriginalTo      []string        `json:"originalTo,omitempty"`
	RecipientStatus RecipientStatus `json:"recipientStatus,omitzero"`
}

// MarshalJSON keeps recipient lists and inspected link inventories as arrays
// so consumers can always iterate them; nil slices would otherwise be null.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	p := plain(m)
	// Keep pre-inspection messages stable for checksummed checkpoints.
	if p.RecipientStatus != (RecipientStatus{}) {
		p.RecipientStatus = p.RecipientStatus.withDefaults()
	}
	if p.ToRecipients == nil {
		p.ToRecipients = []string{}
	}
	if p.CcRecipients == nil {
		p.CcRecipients = []string{}
	}
	if p.BccRecipients == nil {
		p.BccRecipients = []string{}
	}
	if p.LinkStatus != nil {
		if p.Links == nil {
			p.Links = []MessageLink{}
		}
		return json.Marshal(struct {
			plain
			Links []MessageLink `json:"links"`
		}{plain: p, Links: p.Links})
	}
	return json.Marshal(p)
}

type Attachment struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	FileSize int    `json:"fileSize"`
	MimeType string `json:"mimeType"`
}
