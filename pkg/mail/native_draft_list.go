package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"

	ae "github.com/0xSMW/mail.app-cli/v3/internal/appleevents"
)

func (c *Client) listNativeDrafts(accountName string, limit int) ([]Message, error) {
	messages := []Message{}
	err := c.withNativeAutomation(defaultAutomationTimeout, func(n *nativeMail) error {
		var accounts []ae.Value
		if accountName == "" {
			var err error
			accounts, err = n.collection("mact", ae.Null())
			if err != nil {
				return err
			}
		} else {
			account, err := n.account(accountName)
			if err != nil {
				return err
			}
			accounts = []ae.Value{account}
		}

		type draftMailbox struct {
			account ae.Value
			box     nativeMailboxRef
		}
		boxes := make(map[string]draftMailbox, len(accounts))
		seen := make(map[string]bool, len(accounts))
		for _, account := range accounts {
			name, err := n.stringProperty("pnam", account)
			if err != nil {
				return err
			}
			if accountName != "" && name != accountName {
				return notFound("account", accountName)
			}
			if seen[name] {
				return fmt.Errorf("account name is ambiguous: %s", name)
			}
			seen[name] = true
			box, err := n.outgoingDraftMailbox(account)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			mailbox, err := n.stringProperty("pnam", box)
			if err != nil {
				return err
			}
			boxes[name] = draftMailbox{account: account, box: nativeMailboxRef{ref: box, name: mailbox}}
			// Each role's newest page contains any of its drafts that can
			// appear in the global page, regardless of Mail's collection order.
			drafts, err := n.listMailboxMessages(box, name, mailbox, nativeMailboxListOptions{limit: limit, newestFirst: true})
			if err != nil {
				return err
			}
			for _, draft := range drafts {
				if !draft.Deleted {
					messages = append(messages, draft)
				}
			}
		}

		messages = sortAndSlice(messages, 0, limit)
		var staged []Message
		var diskComplete []bool
		if len(messages) > 0 && c.draftDiskBodiesEnabled() {
			staged = slices.Clone(messages)
			scopes := make(map[string]draftDiskRead, len(boxes))
			rows := make([]draftDiskRead, len(messages))
			for i := range staged {
				message := &staged[i]
				scope, checked := scopes[message.Account]
				if !checked {
					box := boxes[message.Account]
					scope.accountID, scope.path = n.draftDiskScope(box.account, box.box)
					scopes[message.Account] = scope
				}
				scope.message = message
				rows[i] = scope
			}
			diskComplete = c.WithContext(n.ctx).enrichDraftsFromDisk(rows)
		}
		content := *n
		contentContext, cancel := context.WithTimeout(n.ctx, mailContentFetchBudget())
		defer func() {
			// A budget interruption can leave rows unattempted in either phase.
			if err := contentContext.Err(); err != nil {
				for i := range messages {
					message := &messages[i]
					if message.ContentSource == "" && message.ContentError == "" {
						message.ContentError = err.Error()
					}
				}
			}
			cancel()
		}()
		content.ctx = contentContext
		// Validate complete cache entries before any optional Mail render can
		// exhaust the content budget.
		for i, complete := range diskComplete {
			if !complete {
				continue
			}
			message := &messages[i]
			if _, err := content.activeListedDraft(boxes[message.Account].box.ref, message.ID); err != nil {
				message.ContentError = err.Error()
				c.warnContentFallback(err)
				if contentContext.Err() != nil {
					return nil
				}
				continue
			}
			*message = staged[i]
		}
		for i := range messages {
			if diskComplete != nil && diskComplete[i] {
				continue
			}
			var cached *Message
			if staged != nil && staged[i].BodyDiagnostics != nil {
				cached = &staged[i]
			}
			message := &messages[i]
			err := content.readListedDraftContent(boxes[message.Account].box.ref, message, cached)
			if err != nil {
				message.ContentError = err.Error()
				c.warnContentFallback(err)
				if contentContext.Err() != nil {
					break
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
}

// draftDiskScope is optional. An unproved physical path leaves the draft on
// the existing Mail-rendered content path.
func (n *nativeMail) draftDiskScope(account ae.Value, box nativeMailboxRef) (string, []string) {
	accountID, err := n.stringProperty("ID  ", account)
	if err != nil || accountID == "" {
		return "", nil
	}
	parts, root, err := n.mailboxHierarchy(box, accountID)
	if err != nil {
		return "", nil
	}
	rootID, err := n.get(ae.Property("ID  ", root))
	if err != nil && !nativeOptionalProperty(err) {
		return "", nil
	}
	if len(parts) > 1 && rootID.Kind == "string" && rootID.Text == accountID {
		return accountID, parts[1:]
	}
	owner, err := n.get(ae.Property("mact", root))
	if err != nil {
		return "", nil
	}
	ownerID, err := n.stringProperty("ID  ", owner)
	if err != nil || ownerID != accountID {
		return "", nil
	}
	return accountID, parts
}

// activeListedDraft rechecks the role after metadata or cached MIME reads.
// Mail's index can still describe a draft that has moved or been deleted.
func (n *nativeMail) activeListedDraft(box ae.Value, id string) (ae.Value, error) {
	ref, err := n.message(box, id)
	if err != nil {
		return ae.Value{}, err
	}
	if err := n.requireActiveDraft(ref); err != nil {
		return ae.Value{}, err
	}
	if err := n.requireDraftMailboxMembership(box, ref.Fields["seld"]); err != nil {
		return ae.Value{}, err
	}
	return ref, nil
}

func (n *nativeMail) readListedDraftContent(box ae.Value, message, cached *Message) error {
	ref, err := n.activeListedDraft(box, message.ID)
	if err != nil {
		return err
	}
	body, renderErr := n.stringProperty("ctnt", ref)
	if renderErr != nil && cached == nil {
		return renderErr
	}
	fields, err := n.getFields(ref, "ID  ", "isdl")
	if err != nil {
		return err
	}
	if err := nativeRequireFields(fields, map[string]string{"ID  ": "int", "isdl": "bool"}); err != nil {
		return err
	}
	if outgoingID(fields["ID  "]) != message.ID {
		return fmt.Errorf("draft ID changed during content read")
	}
	if fields["isdl"].Boolean {
		return notFound("draft", message.ID)
	}
	if err := n.requireDraftMailboxMembership(box, fields["ID  "]); err != nil {
		return err
	}
	if cached != nil {
		*message = *cached
	}
	if renderErr != nil {
		return renderErr
	}
	message.Content = body
	message.ContentSource = BodySourceMail
	message.ContentError = ""
	populateMailLinks(message)
	return nil
}

func (n *nativeMail) requireDraftMailboxMembership(box, id ae.Value) error {
	if id.Kind != "int" || id.Number <= 0 {
		return fmt.Errorf("invalid draft ID for mailbox membership check")
	}
	// Mail can resolve an ID globally even when its specifier names a mailbox.
	// Confirm the message still appears in the designated Drafts collection.
	selector := ae.ByTest("mssg", ae.Comparison("=   ", ae.Property("ID  ", ae.Examined()), id), box)
	matches, err := n.get(ae.Property("ID  ", selector))
	if err != nil {
		return err
	}
	if matches.Kind != "list" {
		return fmt.Errorf("Mail returned %s for Drafts mailbox membership; expected list", matches.Kind)
	}
	switch len(matches.Items) {
	case 0:
		return notFound("draft", outgoingID(id))
	case 1:
		if matches.Items[0].Kind != "int" || matches.Items[0].Number != id.Number {
			return fmt.Errorf("Mail returned an inconsistent draft ID for Drafts mailbox membership")
		}
		return nil
	default:
		return fmt.Errorf("draft ID %s is ambiguous in the Drafts mailbox", outgoingID(id))
	}
}
