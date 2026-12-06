package mail

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const recipientCandidatePageSize = 200
const recipientQueryBudget = 45 * time.Second

// NormalizeRecipientFilter accepts one mailbox address. Matching is case
// insensitive; dots, plus tags, and domains are otherwise preserved literally.
func NormalizeRecipientFilter(value string) (string, error) {
	if strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("--recipient requires one email address")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	address, err := netmail.ParseAddress(value)
	if err != nil || address.Name != "" {
		return "", fmt.Errorf("--recipient requires one email address")
	}
	at := strings.LastIndex(address.Address, "@")
	if at <= 0 || at == len(address.Address)-1 {
		return "", fmt.Errorf("--recipient requires one email address")
	}
	return strings.ToLower(address.Address), nil
}

// MatchRecipient uses only inspected To/Cc/Bcc collections. A positive match
// remains known even if a different field is unavailable. A negative match is
// known only after all three collections were inspected.
func MatchRecipient(message Message, recipient string) (matched, known bool) {
	known = true
	for _, field := range recipientFields(&message)[:3] {
		if field.status.State != "available" {
			known = false
		}
		if field.status.State != "available" && field.status.State != "partial" {
			continue
		}
		for _, address := range *field.values {
			if strings.EqualFold(address, recipient) {
				return true, true
			}
		}
	}
	return false, known
}

// RecipientQueryRequest paginates confirmed matches, rather than candidate
// envelopes. Query and metadata filters are applied before inspecting headers.
type RecipientQueryRequest struct {
	Scopes                                        []SearchMailbox
	Query, Recipient, Since, Sender, SenderDomain string
	Limit, Offset                                 int
	Unread, Flagged, WithContent                  bool
}

func normalizeRecipientQuery(req RecipientQueryRequest) (RecipientQueryRequest, error) {
	address, err := NormalizeRecipientFilter(req.Recipient)
	if err != nil {
		return req, err
	}
	if address == "" {
		return req, fmt.Errorf("recipient query requires --recipient")
	}
	req.Recipient = address
	if req.Limit < 0 || req.Offset < 0 || req.Limit > int(^uint(0)>>1)-req.Offset {
		return req, fmt.Errorf("recipient query needs non-negative limit and offset without overflow")
	}
	if strings.TrimSpace(req.Query) != "" && len(searchTerms(req.Query)) == 0 {
		return req, fmt.Errorf("query must contain a searchable term")
	}
	if _, _, err := parseSinceUnix(req.Since); err != nil {
		return req, err
	}
	for _, scope := range req.Scopes {
		if strings.TrimSpace(scope.Account) == "" || strings.TrimSpace(scope.Mailbox) == "" {
			return req, fmt.Errorf("recipient query scopes need account and mailbox")
		}
	}
	return req, nil
}

// RecipientMessages always reads scoped index candidates live. An unavailable
// index or unreadable recipient field cannot establish an empty result. Partial
// results contain only confirmed matches and describe each incomplete mailbox.
func (c *Client) RecipientMessages(req RecipientQueryRequest) (SearchResult, error) {
	req, err := normalizeRecipientQuery(req)
	if err != nil {
		return SearchResult{}, err
	}
	ctx, cancel := context.WithTimeout(c.Context(), recipientQueryBudget)
	defer cancel()
	return c.WithContext(ctx).recipientMessages(req, nil), nil
}

type recipientQueryPhysicalScope struct {
	id        int
	url       string
	ambiguous bool
}

type recipientQueryPhysicalScopesKey struct{}

// The map belongs to one query. It keeps index-based header and content reads
// bound to the same discovered row as candidate traversal.
type recipientQueryPhysicalScopes map[SearchMailbox]recipientQueryPhysicalScope

func recipientQueryPhysicalMailbox(ctx context.Context, account, mailbox string) bool {
	scopes, active := ctx.Value(recipientQueryPhysicalScopesKey{}).(recipientQueryPhysicalScopes)
	if !active {
		return false
	}
	_, physical := scopes[SearchMailbox{Account: account, Mailbox: mailbox}]
	return physical || !isArchiveAlias(mailbox)
}

func (c *Client) withRecipientQueryPhysicalScopes(physical recipientQueryPhysicalScopes) *Client {
	if physical == nil {
		physical = recipientQueryPhysicalScopes{}
	}
	return c.WithContext(context.WithValue(c.Context(), recipientQueryPhysicalScopesKey{}, physical))
}

func (c *Client) recipientMessages(req RecipientQueryRequest, physical recipientQueryPhysicalScopes) SearchResult {
	client := c.withRecipientQueryPhysicalScopes(physical)
	result := collectRecipientMessages(req, func(scope SearchMailbox, after *ScanPosition) (scanPage, error) {
		if err := client.Done(); err != nil {
			return scanPage{}, err
		}
		mbox, ok, err := client.resolveIndexMailbox(scope.Account, scope.Mailbox)
		if err != nil {
			return scanPage{}, err
		}
		if !ok {
			return scanPage{}, fmt.Errorf("mailbox unavailable in Mail Envelope Index: %s/%s", scope.Account, scope.Mailbox)
		}
		// Discovered scopes retain their full physical path. Carry it into the
		// candidate envelope as well as the subsequent scoped header reads.
		mbox.Name = scope.Mailbox
		page, err := client.scanMessagesFromIndex(scope.Account, mbox, ScanRequest{Query: req.Query, Since: req.Since, Unread: req.Unread, Flagged: req.Flagged}, recipientCandidatePageSize, after)
		if err != nil {
			return scanPage{}, err
		}
		// Preserve the original Last/Remaining boundary even if metadata filters
		// remove every candidate on this page.
		page.Messages = FilterBySender(page.Messages, req.Sender, req.SenderDomain)
		enriched, failures := client.enrichMessagesWithRecipientFailures(scope.Account, scope.Mailbox, page.Messages, req.Recipient)
		page.Messages = enriched
		if client.Done() == nil && recipientQueryPhysicalMailbox(client.Context(), scope.Account, scope.Mailbox) {
			// A disappearing physical row cannot establish an empty page or
			// authorize headers re-read from a newly substituted mailbox.
			if _, _, err := client.resolveIndexMailbox(scope.Account, scope.Mailbox); err != nil {
				return scanPage{}, err
			}
		}
		for _, message := range page.Messages {
			if err := failures[message.ID]; err != nil {
				return page, err
			}
		}
		if err := client.Done(); err != nil && page.Remaining > 0 {
			return page, err
		}
		return page, nil
	})
	if req.WithContent && len(result.Messages) > 0 {
		result.Messages = client.enrichMessagesWithContent("", "", result.Messages)
	}
	return result
}

func collectRecipientMessages(req RecipientQueryRequest, read func(SearchMailbox, *ScanPosition) (scanPage, error)) SearchResult {
	result := SearchResult{Messages: []Message{}, Complete: true, SearchedMailboxes: []SearchMailbox{}, FailedMailboxes: []SearchMailboxFailure{}}
	type identity struct{ account, id string }
	type coverage struct {
		scope     SearchMailbox
		unknown   map[identity]recipientQueryOrder
		inspected int
		err       error
		unseen    bool
		last      *ScanPosition
	}
	var observed []coverage
	indices := map[identity]int{}
	knownRecipients := map[identity]bool{}
	keep := req.Offset + req.Limit
	for _, scope := range uniqueScanScopes(req.Scopes) {
		result.SearchedMailboxes = append(result.SearchedMailboxes, scope)
		var after *ScanPosition
		scopeMatches := map[identity]bool{}
		state := coverage{scope: scope, unknown: make(map[identity]recipientQueryOrder)}
		for {
			page, err := read(scope, after)
			state.inspected += len(page.Messages)
			for _, message := range page.Messages {
				message.Account, message.Mailbox = scope.Account, scope.Mailbox
				key := identity{scope.Account, message.ID}
				matched, known := MatchRecipient(message, req.Recipient)
				if known {
					knownRecipients[key] = true
				} else if req.Limit == 0 || len(scopeMatches) < keep {
					state.unknown[key] = recipientMessageOrder(message)
				}
				if !matched {
					continue
				}
				scopeMatches[key] = true
				if index, ok := indices[key]; ok {
					mergeRecipientEvidence(&result.Messages[index], message)
				} else {
					indices[key] = len(result.Messages)
					result.Messages = append(result.Messages, message)
				}
			}
			if err != nil {
				state.err = err
				state.unseen = (req.Limit == 0 || len(scopeMatches) < keep) && (page.Last == nil || page.Remaining > 0)
				state.last = page.Last
				if state.last == nil {
					state.last = after
				}
				break
			}
			// The top offset+limit matches from each mailbox suffice for the global
			// slice, even when the same identity belongs to several mailbox labels.
			if page.Remaining == 0 || req.Limit > 0 && len(scopeMatches) >= keep {
				break
			}
			if page.Last == nil || after != nil && (page.Last.ReceivedUnix > after.ReceivedUnix || page.Last.ReceivedUnix == after.ReceivedUnix && page.Last.ID >= after.ID) {
				state.err = fmt.Errorf("recipient candidate traversal did not advance")
				state.unseen, state.last = true, after
				break
			}
			position := *page.Last
			after = &position
		}
		observed = append(observed, state)
	}
	sort.SliceStable(result.Messages, func(i, j int) bool {
		return recipientMessageOrder(result.Messages[i]).before(recipientMessageOrder(result.Messages[j]))
	})
	var cutoff *recipientQueryOrder
	if req.Limit > 0 && len(result.Messages) >= keep {
		order := recipientMessageOrder(result.Messages[keep-1])
		cutoff = &order
	}
	for _, state := range observed {
		unknown := 0
		for key, order := range state.unknown {
			if !knownRecipients[key] && (cutoff == nil || order.before(*cutoff)) {
				unknown++
			}
		}
		unseen := state.unseen
		if unseen && cutoff != nil && state.last != nil {
			last := recipientQueryOrder{date: time.Unix(state.last.ReceivedUnix, 0).UTC().Format(time.RFC3339), account: state.scope.Account, id: state.last.ID}
			unseen = last.before(*cutoff)
		}
		if unknown == 0 && !unseen {
			continue
		}
		detail := fmt.Sprintf("recipient match unavailable for %d candidate messages; retry this mailbox", unknown)
		if state.err != nil {
			detail = recipientQueryFailure(state.err).Error()
		}
		result.Complete = false
		result.FailedMailboxes = append(result.FailedMailboxes, SearchMailboxFailure{Account: state.scope.Account, Mailbox: state.scope.Mailbox, Error: detail, ReadFailures: unknown, ScannedMessages: state.inspected})
	}
	if req.Offset >= len(result.Messages) {
		result.Messages = []Message{}
	} else {
		result.Messages = result.Messages[req.Offset:]
	}
	if req.Limit > 0 && len(result.Messages) > req.Limit {
		result.Messages = result.Messages[:req.Limit]
	}
	return result
}

type recipientQueryOrder struct {
	date, account string
	id            int64
}

func recipientMessageOrder(message Message) recipientQueryOrder {
	date := message.DateReceived
	if date == "" {
		// Keep the index's zero receipt-time and ID order for missing dates.
		date = "1970-01-01T00:00:00Z"
	}
	id, _ := strconv.ParseInt(message.ID, 10, 64)
	return recipientQueryOrder{date, message.Account, id}
}

func (left recipientQueryOrder) before(right recipientQueryOrder) bool {
	if left.date != right.date {
		return left.date > right.date
	}
	if left.account != right.account {
		return left.account < right.account
	}
	return left.id > right.id
}

type recipientScopeDiscovery struct {
	scopes   []SearchMailbox
	physical recipientQueryPhysicalScopes
	failures []SearchMailboxFailure
}

// discoverRecipientScopes reads each account independently. A complete result
// needs to account for every selected account's inventory.
func (c *Client) discoverRecipientScopes(accountName, kind string) (recipientScopeDiscovery, error) {
	var accounts []Account
	if accountName != "" {
		account, err := c.accountByName(accountName)
		if err != nil {
			return recipientScopeDiscovery{}, recipientQueryFailure(err)
		}
		accounts = []Account{*account}
	} else {
		var err error
		accounts, err = c.GetAccountsJSON()
		if err != nil {
			return recipientScopeDiscovery{}, recipientQueryFailure(err)
		}
	}
	discovery := recipientScopeDiscovery{physical: make(recipientQueryPhysicalScopes)}
	for _, account := range accounts {
		if accountName == "" && !account.Enabled {
			continue
		}
		mailboxes, ok, err := c.recipientDiscoveryMailboxes(account)
		if strings.TrimSpace(account.ID) == "" {
			ok = false
		}
		if err != nil || !ok {
			detail := "exact recipient filtering requires a readable mailbox inventory in Mail Envelope Index"
			if err != nil {
				detail = recipientQueryFailure(err).Error()
			}
			discovery.failures = append(discovery.failures, SearchMailboxFailure{Account: account.Name, Mailbox: "(mailbox discovery)", Error: detail})
			continue
		}
		rootInbox := false
		for _, mailbox := range mailboxes {
			leaf := mailboxLeafFromURL(mailbox.URL)
			if kind == "" && mailbox.TotalCount == 0 && !strings.EqualFold(leaf, "INBOX") || kind != "" && !isSpecialMailboxName(kind, leaf) {
				continue
			}
			// The general inventory intentionally exposes leaf names. Exact
			// coverage must keep Clients/Projects and Internal/Projects separate.
			_, authority, hasScheme := strings.Cut(mailbox.URL, "://")
			path, hasAccount := strings.CutPrefix(authority, account.ID+"/")
			name, err := url.PathUnescape(path)
			if !hasScheme || !hasAccount || err != nil || name == "" || strings.Count(name, "/") != strings.Count(path, "/") {
				discovery.failures = append(discovery.failures, SearchMailboxFailure{Account: account.Name, Mailbox: "(mailbox discovery)", Error: "unreadable physical mailbox path in Mail Envelope Index"})
				continue
			}
			if strings.EqualFold(name, "INBOX") {
				rootInbox = true
				name = "INBOX"
			}
			scope := SearchMailbox{Account: account.Name, Mailbox: name}
			if previous, exists := discovery.physical[scope]; exists {
				previous.ambiguous = true
				discovery.physical[scope] = previous
				continue
			}
			discovery.physical[scope] = recipientQueryPhysicalScope{id: mailbox.ID, url: mailbox.URL}
			discovery.scopes = append(discovery.scopes, scope)
		}
		if kind == "" && !rootInbox {
			// Search always covers the account's root Inbox, even when it is
			// missing from the inventory. Keep the scope so its read fails
			// explicitly when the account has only nested mailboxes named INBOX.
			discovery.scopes = append(discovery.scopes, SearchMailbox{Account: account.Name, Mailbox: "INBOX"})
		}
	}
	return discovery, nil
}

// Keep physical URLs for this inventory; the general mailbox API exposes leaf
// names and therefore cannot establish that every distinct mailbox was covered.
func (c *Client) recipientDiscoveryMailboxes(account Account) ([]indexMailbox, bool, error) {
	var rows []indexMailbox
	query := "select ROWID as ID, url as URL, coalesce(total_count, -1) as TotalCount from mailboxes where " + indexAccountMailboxCondition(account.ID) + " order by url;"
	if err := c.runEnvelopeIndexQuery(query, &rows); err != nil {
		return nil, false, err
	}
	return rows, len(rows) > 0, nil
}

func recipientDiscoveryFailures(result SearchResult, failures []SearchMailboxFailure) SearchResult {
	if len(failures) > 0 {
		result.Complete = false
		result.FailedMailboxes = append(failures, result.FailedMailboxes...)
	}
	return result
}

func recipientQueryFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w. Try a paginated recipient scan with `messages scan --recipient` and a smaller `--limit`. Use `--checkpoint` to resume", err)
	}
	return err
}

// SearchRecipientMessages selects the same search mailbox categories as text
// search, retaining account discovery failures. Empty Query searches recipients.
func (c *Client) SearchRecipientMessages(account, mailbox string, req RecipientQueryRequest) (SearchResult, error) {
	if req.Limit == 0 {
		req.Limit = 50
	}
	validated, err := normalizeRecipientQuery(req)
	if err != nil {
		return SearchResult{}, err
	}
	req = validated
	ctx, cancel := context.WithTimeout(c.Context(), recipientQueryBudget)
	defer cancel()
	client := c.WithContext(ctx)
	var discovery recipientScopeDiscovery
	if mailbox != "" {
		if strings.TrimSpace(account) == "" {
			return SearchResult{}, fmt.Errorf("--mailbox requires --account")
		}
		req.Scopes = []SearchMailbox{{Account: account, Mailbox: mailbox}}
	} else {
		discovery, err = client.discoverRecipientScopes(account, "")
		if err != nil {
			return SearchResult{}, err
		}
		req.Scopes = discovery.scopes
	}
	result := client.recipientMessages(req, discovery.physical)
	return recipientDiscoveryFailures(result, discovery.failures), nil
}

// UnifiedRecipientMessages retains existing enabled-account and special
// mailbox selection rules, with filtering before the global limit.
func (c *Client) UnifiedRecipientMessages(kind string, req RecipientQueryRequest) (SearchResult, error) {
	return c.UnifiedRecipientMessagesForAccount("", kind, req)
}

// UnifiedRecipientMessagesForAccount searches an account's root Inbox or its
// physical mailboxes for the requested special view. An empty account uses all
// enabled accounts.
func (c *Client) UnifiedRecipientMessagesForAccount(account, kind string, req RecipientQueryRequest) (SearchResult, error) {
	validated, err := normalizeRecipientQuery(req)
	if err != nil {
		return SearchResult{}, err
	}
	req = validated
	ctx, cancel := context.WithTimeout(c.Context(), recipientQueryBudget)
	defer cancel()
	client := c.WithContext(ctx)
	req.Scopes = nil
	var discovery recipientScopeDiscovery
	switch kind {
	case "inbox", "unread", "flagged":
		if account != "" {
			req.Scopes = []SearchMailbox{{Account: account, Mailbox: "INBOX"}}
		} else {
			accounts, err := client.GetAccountsJSON()
			if err != nil {
				return SearchResult{}, recipientQueryFailure(err)
			}
			for _, account := range accounts {
				if account.Enabled {
					req.Scopes = append(req.Scopes, SearchMailbox{Account: account.Name, Mailbox: "INBOX"})
				}
			}
		}
		req.Unread, req.Flagged = kind == "unread", kind == "flagged"
	case "sent", "drafts", "trash", "junk":
		discovery, err = client.discoverRecipientScopes(account, kind)
		if err != nil {
			return SearchResult{}, err
		}
		req.Scopes = discovery.scopes
	default:
		return SearchResult{}, fmt.Errorf("unknown unified mailbox type: %s", kind)
	}
	result := client.recipientMessages(req, discovery.physical)
	return recipientDiscoveryFailures(result, discovery.failures), nil
}
