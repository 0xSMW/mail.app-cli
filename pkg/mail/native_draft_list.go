package mail

import (
	"context"
	"errors"
	"fmt"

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

		boxes := make(map[string]ae.Value, len(accounts))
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
			boxes[name] = box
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
		content := *n
		contentContext, cancel := context.WithTimeout(n.ctx, mailContentFetchBudget())
		defer cancel()
		content.ctx = contentContext
		for i := range messages {
			message := &messages[i]
			body, err := content.readListedDraftContent(boxes[message.Account], message.ID)
			if err != nil {
				message.ContentError = err.Error()
				c.warnContentFallback(err)
				if contentContext.Err() != nil {
					break
				}
				continue
			}
			message.Content = body
			message.ContentSource = BodySourceMail
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
}

func (n *nativeMail) readListedDraftContent(box ae.Value, id string) (string, error) {
	ref, err := n.message(box, id)
	if err != nil {
		return "", err
	}
	if err := n.requireActiveDraft(ref); err != nil {
		return "", err
	}
	if err := n.requireDraftMailboxMembership(box, ref.Fields["seld"]); err != nil {
		return "", err
	}
	body, err := n.stringProperty("ctnt", ref)
	if err != nil {
		return "", err
	}
	fields, err := n.getFields(ref, "ID  ", "isdl")
	if err != nil {
		return "", err
	}
	if err := nativeRequireFields(fields, map[string]string{"ID  ": "int", "isdl": "bool"}); err != nil {
		return "", err
	}
	if outgoingID(fields["ID  "]) != id {
		return "", fmt.Errorf("draft ID changed during content read")
	}
	if fields["isdl"].Boolean {
		return "", notFound("draft", id)
	}
	if err := n.requireDraftMailboxMembership(box, fields["ID  "]); err != nil {
		return "", err
	}
	return body, nil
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
