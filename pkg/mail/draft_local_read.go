package mail

import (
	"net/url"
	"os"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

type draftDiskRead struct {
	message   *Message
	accountID string
	path      []string
}

func (c *Client) draftDiskBodiesEnabled() bool {
	return !c.shared.bodyFromMail && os.Getenv("MAIL_APP_CLI_DISABLE_ENVELOPE_INDEX") == ""
}

// enrichDraftsFromDisk uses the role-derived location to check the physical
// owner of each selected ID before opening its cached MIME file.
func (c *Client) enrichDraftsFromDisk(drafts []draftDiskRead) []bool {
	complete := make([]bool, len(drafts))
	if !c.draftDiskBodiesEnabled() {
		return complete
	}
	ids := make([]int64, len(drafts))
	var candidates []string
	for i, draft := range drafts {
		if draft.message == nil || draft.accountID == "" || len(draft.path) == 0 {
			continue
		}
		id, err := strconv.ParseInt(draft.message.ID, 10, 64)
		if err == nil && id > 0 {
			ids[i] = id
			candidates = append(candidates, strconv.FormatInt(id, 10))
		}
	}
	if len(candidates) == 0 {
		return complete
	}
	var rows []struct {
		ID  int64
		URL string
	}
	query := "select m.ROWID as ID, mb.url as URL from messages m join mailboxes mb on mb.ROWID = m.mailbox where m.deleted = 0 and m.ROWID in (" + strings.Join(candidates, ",") + ");"
	if err := c.runEnvelopeIndexQuery(query, &rows); err != nil {
		return complete
	}
	owners := make(map[int64]string, len(rows))
	for _, row := range rows {
		owners[row.ID] = row.URL
	}
	for i, draft := range drafts {
		if c.Done() != nil {
			break
		}
		owner := owners[ids[i]]
		if owner == "" || !draft.matchesIndexMailbox(owner) {
			continue
		}
		path, err := messageFilePathForMailbox(ids[i], owner)
		if err == nil {
			// The live role identified the draft and projected its current
			// envelope. Cached MIME can lag a subject or recipient edit.
			cached := *draft.message
			complete[i], _ = c.hydrateLocalMessage(&cached, path)
			draft.message.Content = cached.Content
			draft.message.ContentSource = cached.ContentSource
			draft.message.ContentError = cached.ContentError
			draft.message.BodyDiagnostics = cached.BodyDiagnostics
			draft.message.Links = cached.Links
			draft.message.LinkStatus = cached.LinkStatus
			draft.message.Unsubscribe = cached.Unsubscribe
		}
	}
	return complete
}

func (draft draftDiskRead) matchesIndexMailbox(rawURL string) bool {
	owner, err := url.Parse(rawURL)
	if err != nil || owner.Scheme == "" || owner.User != nil || owner.Host != draft.accountID {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(owner.EscapedPath(), "/"), "/")
	if len(parts) != len(draft.path) {
		return false
	}
	for i, part := range parts {
		name, err := url.PathUnescape(part)
		if err != nil || name == "" || norm.NFC.String(name) != norm.NFC.String(draft.path[i]) {
			return false
		}
	}
	return true
}
