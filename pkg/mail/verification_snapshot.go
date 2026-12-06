package mail

import (
	"encoding/json"
	"fmt"
	"strings"
)

type verificationMailboxKey struct{ account, mailbox string }

type identityVerificationScope struct {
	key        verificationMailboxKey
	identities []StableIdentity
	literal    *deleteIndexMailbox // A pinned physical path without aliases.
	strict     bool                // Reject multiple physical candidates instead of choosing one.
}

type identityVerificationResult struct {
	matches map[string][]Message
	err     error
}

// getIdentitySnapshotForVerification resolves mailbox IDs and reads all
// requested identities in one SQLite statement. Source and destination thus
// describe the same database snapshot, including label membership and new IDs.
// A missing mailbox is an error, never evidence that a message is absent.
func (c *Client) getIdentitySnapshotForVerification(scopes []identityVerificationScope) map[verificationMailboxKey]identityVerificationResult {
	results := make(map[verificationMailboxKey]identityVerificationResult, len(scopes))
	var ctes, selects []string
	var queried []identityVerificationScope
	for _, scope := range scopes {
		account, err := c.accountByName(scope.key.account)
		if err != nil {
			results[scope.key] = identityVerificationResult{err: err}
			continue
		}
		if scope.literal != nil && scope.literal.AccountID != "" && scope.literal.AccountID != account.ID {
			results[scope.key] = identityVerificationResult{err: fmt.Errorf("Mail account changed during verification")}
			continue
		}
		conditions, err := indexIdentityConditions(scope.identities)
		if err != nil {
			results[scope.key] = identityVerificationResult{err: err}
			continue
		}
		if len(conditions) == 0 {
			results[scope.key] = identityVerificationResult{matches: map[string][]Message{}}
			continue
		}
		index := len(queried)
		queried = append(queried, scope)
		name := fmt.Sprintf("verification_mailbox_%d", index)
		mailboxSelect := verificationMailboxSelect(account.ID, scope.key.mailbox)
		if scope.literal != nil {
			mailboxSelect = literalVerificationMailboxSelect(account.ID, scope.literal.Path)
		} else if scope.strict {
			mailboxSelect = strictVerificationMailboxSelect(account.ID, scope.key.mailbox)
		}
		ctes = append(ctes, name+" as ("+mailboxSelect+")")
		// All Mail and Archive use the backing mailbox, while other mailboxes
		// also include their labels, as in indexMailboxMembershipCondition.
		// GLOB treats the URL-encoded percent sign literally; LIKE would also
		// match custom labels such as All%20Work%20Mail as All Mail.
		membership := `(m.mailbox = box.ID or (
			lower(box.URL) not glob '*/all%20mail' and lower(box.URL) not glob '*/all mail'
			and lower(box.URL) not glob '*/archive'
			and ` + indexLabelMembershipCondition("box.ID") + "))"
		selects = append(selects, fmt.Sprintf(`select %d as VerificationScope,
		(select ID from %s) as MailboxID,
		(select Ambiguous from %s) as MailboxAmbiguous,
		(select URL from %s) as MailboxURL,
		(select json_group_array(json_object(
			'ID', m.ROWID, 'Subject', `+indexSubjectExpression+`,
			'Sender', case when coalesce(a.comment, '') = '' then coalesce(a.address, '') else a.comment || ' <' || a.address || '>' end,
			'DateSent', coalesce(strftime('%%Y-%%m-%%dT%%H:%%M:%%SZ', m.date_sent, 'unixepoch'), ''),
			'MessageSize', m.size, 'Read', m.read))
		from messages m join subjects s on s.ROWID = m.subject
		join addresses a on a.ROWID = m.sender cross join %s box
		where %s and m.deleted = 0 and (%s)) as Matches`, index, name, name, name, name, membership, verificationIdentityPredicate(conditions)))
	}
	if len(queried) == 0 {
		return results
	}
	var rows []struct {
		VerificationScope int
		MailboxID         *int
		MailboxAmbiguous  int
		MailboxURL        string
		Matches           string
	}
	err := c.runEnvelopeIndexQuery("with "+strings.Join(ctes, ",\n")+"\n"+verificationUnion(selects)+";", &rows)
	for _, scope := range queried {
		results[scope.key] = identityVerificationResult{err: fmt.Errorf("mailbox unavailable in Envelope Index: %s", scope.key.mailbox)}
		if err != nil {
			results[scope.key] = identityVerificationResult{err: err}
		}
	}
	if err != nil {
		return results
	}
	seen := make(map[int]bool)
	for _, row := range rows {
		if row.VerificationScope < 0 || row.VerificationScope >= len(queried) || seen[row.VerificationScope] {
			// A malformed snapshot must not produce a successful relocation.
			for _, scope := range queried {
				results[scope.key] = identityVerificationResult{err: fmt.Errorf("invalid verification snapshot scope")}
			}
			return results
		}
		seen[row.VerificationScope] = true
		scope := queried[row.VerificationScope]
		if row.MailboxAmbiguous != 0 {
			results[scope.key] = identityVerificationResult{err: fmt.Errorf("mailbox name is ambiguous in account: %s", scope.key.mailbox)}
			continue
		}
		if row.MailboxID == nil || row.MailboxURL == "" {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(row.Matches), "[") {
			results[scope.key] = identityVerificationResult{err: fmt.Errorf("verification snapshot messages must be an array")}
			continue
		}
		var messages []indexMessage
		if err := json.Unmarshal([]byte(row.Matches), &messages); err != nil {
			results[scope.key] = identityVerificationResult{err: fmt.Errorf("invalid verification snapshot messages: %w", err)}
			continue
		}
		matches, matchErr := c.matchVerificationSnapshot(scope, row.MailboxURL, indexMessagesToMessages(messages))
		results[scope.key] = identityVerificationResult{matches: matches, err: matchErr}
	}
	return results
}

// Bound live metadata reads per requested identity. The SQL query only narrows
// candidates; an RFC identity is never proved by indexed metadata alone.
const maxVerificationIdentityCandidates = 32

func (c *Client) matchVerificationSnapshot(scope identityVerificationScope, mailboxURL string, messages []Message) (map[string][]Message, error) {
	candidates := make(map[string][]Message)
	rfcCandidates := make(map[string][]Message)
	for _, message := range messages {
		if message.ID == "0" {
			return nil, fmt.Errorf("verification snapshot message lacks indexed identity")
		}
		identity := StableIdentityFromMessage(message)
		if !identity.hasFallback() {
			return nil, fmt.Errorf("verification snapshot message lacks indexed identity")
		}
		message.Account, message.Mailbox = scope.key.account, mailboxLeafFromURL(mailboxURL)
		key := identity.envelopeKey()
		candidates[key] = append(candidates[key], message)
		rfcKey := identity.rfcEnvelopeKey()
		if rfcKey != "" {
			rfcCandidates[rfcKey] = append(rfcCandidates[rfcKey], message)
		}
	}
	matches := make(map[string][]Message)
	enriched := make(map[string]*Message)
	for _, identity := range scope.identities {
		key := identity.verificationKey()
		if _, done := matches[key]; done {
			continue
		}
		matches[key] = nil
		rows := candidates[identity.envelopeKey()]
		rfc := validRFCMessageID(identity.RFCMessageID)
		if rfc != "" {
			if identity.rfcEnvelopeKey() == "" {
				return nil, fmt.Errorf("RFC stable identity lacks a valid sender address")
			}
			rows = rfcCandidates[identity.rfcEnvelopeKey()]
		}
		if rfc != "" && len(rows) > maxVerificationIdentityCandidates {
			return nil, fmt.Errorf("stable identity has too many metadata candidates in %s", scope.key.mailbox)
		}
		for _, row := range rows {
			if rfc == "" {
				if identity.matchesEnvelope(row) {
					matches[key] = append(matches[key], row)
				}
				continue
			}
			actual, read := enriched[row.ID]
			if !read {
				var err error
				if scope.literal != nil {
					actual, err = c.getLiteralMessageDetailsForVerification(scope.key.account, scope.key.mailbox, row.ID)
				} else {
					actual, err = c.GetMessageDetailsForVerificationJSON(scope.key.account, scope.key.mailbox, row.ID)
				}
				if err != nil {
					return nil, fmt.Errorf("read RFC identity candidate %s: %w", row.ID, err)
				}
				if actual == nil {
					return nil, fmt.Errorf("RFC identity candidate %s disappeared during verification", row.ID)
				}
				enriched[row.ID] = actual
			}
			actualIdentity := StableIdentityFromMessage(*actual)
			if actualIdentity.RFCMessageID == "" || actualIdentity.rfcEnvelopeKey() != identity.rfcEnvelopeKey() {
				return nil, fmt.Errorf("RFC identity candidate %s lacks a consistent live identity", row.ID)
			}
			// Both the snapshot's guarded envelope and the live header must agree.
			// Keep snapshot membership/read state; live metadata only proves identity.
			if !actual.Deleted && identity.matchesEnvelope(*actual) {
				row.RFCMessageID = rfc
				matches[key] = append(matches[key], row)
			}
		}
	}
	return matches, nil
}

// Large identity sets must not turn a compound snapshot into a linear-depth
// expression tree. Parentheses preserve every exact tuple while bounding depth.
func verificationIdentityPredicate(conditions []string) string {
	if len(conditions) <= 32 {
		return strings.Join(conditions, " or ")
	}
	middle := len(conditions) / 2
	return "(" + verificationIdentityPredicate(conditions[:middle]) + ") or (" + verificationIdentityPredicate(conditions[middle:]) + ")"
}

// SQLite limits each compound SELECT to 500 terms. Nest bounded groups in the
// same statement so large batches retain a single consistent database snapshot.
func verificationUnion(selects []string) string {
	const termsPerGroup = 100
	if len(selects) <= termsPerGroup {
		return strings.Join(selects, "\nunion all\n")
	}
	groups := make([]string, 0, (len(selects)+termsPerGroup-1)/termsPerGroup)
	for start := 0; start < len(selects); start += termsPerGroup {
		end := min(start+termsPerGroup, len(selects))
		groups = append(groups, "select * from ("+strings.Join(selects[start:end], "\nunion all\n")+")")
	}
	return verificationUnion(groups)
}

// Preserve resolveIndexMailbox's exact/Gmail, literal Archive, nested Archive,
// then broad nested-leaf preference, resolving it afresh in every snapshot.
func verificationMailboxSelect(accountID, mailbox string) string {
	return indexMailboxSelect(accountID, mailbox, false)
}

// Literal scopes use the exact account-relative physical path.
// Reject duplicate rows and never broaden an absent path to a leaf or alias.
func literalVerificationMailboxSelect(accountID, mailbox string) string {
	forms := escapeMailboxURLPathForms(mailbox)
	comparisons := make([]string, len(forms))
	for i, form := range forms {
		comparisons[i] = indexMailboxPath(accountID) + " = " + sqlQuote(form) + " collate binary"
	}
	return "select ROWID as ID, url as URL, case when count(*) over () > 1 then 1 else 0 end as Ambiguous from mailboxes where " + indexAccountMailboxCondition(accountID) + " and (" + strings.Join(comparisons, " or ") + ") order by ROWID limit 1"
}

// Strict selection preserves ordinary aliases but cannot infer absence by
// choosing one of several physical mailboxes accepted by those aliases.
func strictVerificationMailboxSelect(accountID, mailbox string) string {
	preference := indexMailboxPreference(accountID, mailbox)
	where := preference.exact + " or " + preference.broad
	if preference.literal != "" {
		where += " or " + preference.literal + " or " + preference.nested
	}
	return "select ROWID as ID, url as URL, case when count(*) over () > 1 then 1 else 0 end as Ambiguous from mailboxes where " + where + " order by ROWID limit 1"
}
