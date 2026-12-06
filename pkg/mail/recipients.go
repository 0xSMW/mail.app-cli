package mail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	ae "github.com/0xSMW/mail.app-cli/v3/internal/appleevents"
)

const maxRecipientHeaderBytes = 256 << 10
const maxRecipientCollectionBytes = 256 << 10
const maxRecipientScriptOutputBytes = 8 << 20
const recipientReadBudget = 15 * time.Second

type recipientCachedAccountsOnly struct{}

// Available means the stored field was inspected, including when absent. It
// does not reconstruct envelope recipients or Bcc removed before delivery.
type RecipientFieldStatus struct {
	State  string `json:"state"`
	Source string `json:"source,omitempty"`
	Error  string `json:"error,omitempty"`
}
type RecipientStatus struct {
	To          RecipientFieldStatus `json:"to"`
	Cc          RecipientFieldStatus `json:"cc"`
	Bcc         RecipientFieldStatus `json:"bcc"`
	DeliveredTo RecipientFieldStatus `json:"deliveredTo"`
	OriginalTo  RecipientFieldStatus `json:"originalTo"`
}

func (s RecipientStatus) withDefaults() RecipientStatus {
	for _, field := range []*RecipientFieldStatus{&s.To, &s.Cc, &s.Bcc, &s.DeliveredTo, &s.OriginalTo} {
		if field.State == "" {
			field.State = "not-requested"
		}
	}
	return s
}
func (s RecipientStatus) complete() bool {
	for _, field := range []RecipientFieldStatus{s.To, s.Cc, s.Bcc, s.DeliveredTo, s.OriginalTo} {
		if field.State != "available" {
			return false
		}
	}
	return true
}

type recipientField struct {
	name   string
	values *[]string
	status *RecipientFieldStatus
}

func recipientFields(m *Message) []recipientField {
	return []recipientField{{"To", &m.ToRecipients, &m.RecipientStatus.To}, {"Cc", &m.CcRecipients, &m.RecipientStatus.Cc}, {"Bcc", &m.BccRecipients, &m.RecipientStatus.Bcc}, {"Delivered-To", &m.DeliveredTo, &m.RecipientStatus.DeliveredTo}, {"X-Original-To", &m.OriginalTo, &m.RecipientStatus.OriginalTo}}
}
func unavailableRecipients(m *Message, err error) {
	for _, field := range recipientFields(m) {
		if field.status.State != "available" {
			if field.status.State == "partial" && len(*field.values) > 0 {
				continue
			}
			*field.values = nil
			if field.status.State != "unavailable" || field.status.Error == "" {
				*field.status = RecipientFieldStatus{State: "unavailable", Error: err.Error()}
			}
		}
	}
}

// Each field parses independently: a malformed Cc cannot erase a valid To.
func populateRecipientHeaders(m *Message, header netmail.Header, source string) {
	parser := &netmail.AddressParser{WordDecoder: headerWordDecoder()}
	for _, field := range recipientFields(m) {
		if field.status.State == "available" {
			continue
		}
		values := []string{}
		var parseErr error
		for _, raw := range header[field.name] {
			// Empty Bcc is valid; empty destination fields carry no observed addresses.
			if strings.TrimSpace(raw) == "" {
				continue
			}
			addresses, err := parseRecipientAddressList(parser, raw)
			if err != nil {
				parseErr = fmt.Errorf("parse %s recipients: %w", field.name, err)
				continue
			}
			for _, address := range addresses {
				values = append(values, address.Address)
			}
		}
		if parseErr != nil {
			// Preserve validated addresses from other repetitions of this field.
			appendRecipientFieldEvidence(field, values, source)
			recipientFieldFailure(field, source, parseErr)
		} else {
			*field.values = values
			*field.status = RecipientFieldStatus{State: "available", Source: source}
		}
	}
}

// readEMLXRecipientHeaders stops at the header terminator. It accepts complete
// headers in partial files and never parses attachments, the body, or the plist.
func readEMLXRecipientHeaders(path string) (netmail.Header, error) {
	localFilesRead.Add(1)
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("message file is not regular")
	}
	reader := bufio.NewReader(file)
	lengthLine, err := reader.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("read message length: %w", err)
	}
	length, err := strconv.ParseInt(strings.TrimSpace(string(lengthLine)), 10, 64)
	if err != nil || length <= 0 {
		return nil, fmt.Errorf("message file has an invalid length line")
	}
	limit := length
	if limit > maxRecipientHeaderBytes+1 {
		limit = maxRecipientHeaderBytes + 1
	}
	bounded := bufio.NewReader(io.LimitReader(reader, limit))
	var raw bytes.Buffer
	for {
		line, err := bounded.ReadString('\n')
		if raw.Len()+len(line) > maxRecipientHeaderBytes {
			return nil, fmt.Errorf("message headers exceed %d bytes", maxRecipientHeaderBytes)
		}
		if err != nil {
			return nil, fmt.Errorf("message headers have no complete terminator")
		}
		if line != "\n" && line != "\r\n" && !recipientHeaderLine(line, raw.Len() > 0) {
			return parseRecipientHeaderPrefix(raw.Bytes())
		}
		raw.WriteString(line)
		if line == "\n" || line == "\r\n" {
			message, err := netmail.ReadMessage(bytes.NewReader(raw.Bytes()))
			if err != nil {
				return nil, fmt.Errorf("parse message headers: %w", err)
			}
			return message.Header, nil
		}
	}
}

// EnrichMessagesWithRecipients reads fresh recipient evidence for each selected
// row. It preserves envelope/body data and records failures on the affected
// fields; callers need not fetch content to inspect recipient availability.
func (c *Client) EnrichMessagesWithRecipients(accountName, mailboxName string, messages []Message) []Message {
	return c.enrichMessagesWithRecipients(accountName, mailboxName, messages, "")
}

// EnrichMessagesWithDiskRecipients uses only locally available recipient
// evidence and account identities already held by the client.
func (c *Client) EnrichMessagesWithDiskRecipients(accountName, mailboxName string, messages []Message) []Message {
	local := c.WithContext(context.WithValue(c.Context(), recipientCachedAccountsOnly{}, true))
	messages, _ = local.enrichMessagesWithRecipientFailures(accountName, mailboxName, messages, "")
	return messages
}

func (c *Client) enrichMessagesWithRecipients(accountName, mailboxName string, messages []Message, recipient string) []Message {
	messages, _ = c.enrichMessagesWithRecipientFailures(accountName, mailboxName, messages, recipient)
	return messages
}

// Failures reports the shared automation error for each interrupted row.
// Scan and query callers use it within a single account and mailbox.
func (c *Client) enrichMessagesWithRecipientFailures(accountName, mailboxName string, messages []Message, recipient string) ([]Message, map[string]error) {
	if len(messages) == 0 {
		return messages, nil
	}
	ctx, cancel := context.WithTimeout(c.Context(), recipientReadBudget)
	defer cancel()
	client := c.WithContext(ctx)
	// Copy the slice so enriching cached or journal envelopes cannot mutate the
	// caller's original inventory. Discard old evidence before a fresh read.
	messages = append([]Message(nil), messages...)
	for i := range messages {
		messages[i].ToRecipients, messages[i].CcRecipients, messages[i].BccRecipients = nil, nil, nil
		messages[i].DeliveredTo, messages[i].OriginalTo = nil, nil
		messages[i].RecipientStatus = RecipientStatus{}
	}
	paths := client.recipientFilePathsForMessages(accountName, mailboxName, messages)
	if len(paths) > 0 {
		jobs := make(chan int)
		var workers sync.WaitGroup
		for worker := 0; worker < 4 && worker < len(messages); worker++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for i := range jobs {
					if ctx.Err() != nil {
						continue
					}
					if path := paths[i]; path != "" {
						header, err := readEMLXRecipientHeaders(path)
						if err == nil {
							populateRecipientHeaders(&messages[i], header, "disk")
						} else if header != nil {
							populateRecipientHeaderPrefix(&messages[i], header, "disk", err)
						} else {
							unavailableRecipients(&messages[i], err)
						}
					}
				}
			}()
		}
		for i := range messages {
			jobs <- i
		}
		close(jobs)
		workers.Wait()
	}
	// The optional recipient index can preserve positive addressed evidence when
	// cached headers are missing. Unsupported schemas still use scoped Mail reads.
	_ = client.enrichRecipientIndexEvidence(accountName, mailboxName, messages)
	pending := []int{}
	if ctx.Value(recipientCachedAccountsOnly{}) == nil {
		for i := range messages {
			if messages[i].RecipientStatus.complete() {
				continue
			}
			if recipient != "" {
				if _, known := MatchRecipient(messages[i], recipient); known {
					continue
				}
			}
			pending = append(pending, i)
		}
	}
	// Resolve addressed recipients before spending the bounded Mail budget on
	// optional delivery-chain fields that cannot establish an exact match.
	addressed, delivery := []int{}, []int{}
	for _, i := range pending {
		needsAddress := false
		for _, field := range recipientFields(&messages[i])[:3] {
			if field.status.State != "available" {
				needsAddress = true
			}
		}
		if needsAddress {
			addressed = append(addressed, i)
		} else {
			delivery = append(delivery, i)
		}
	}
	pending = append(addressed, delivery...)
	var failures map[string]error
	if len(pending) > 0 {
		var err error
		attempted := make(map[int]bool)
		completed := make(map[int]bool)
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if client.nativeEnabled() {
			err = client.withNativeAutomation(recipientReadBudget, func(n *nativeMail) error {
				refs := newRecipientReferenceCache()

				for _, i := range pending {
					if n.ctx.Err() != nil {
						return n.ctx.Err()
					}
					m := &messages[i]
					account, mailbox := recipientScope(*m, accountName, mailboxName)
					attempted[i] = true
					e := n.readMessageRecipientsWithCache(account, mailbox, m, refs)
					if e != nil {
						// Permission/transport failures must not be replayed for every row.
						if recipientSystemicError(e) {
							return e
						}
						unavailableRecipients(m, e)
					}
					completed[i] = true
				}
				return nil
			})
		} else {
			for _, i := range pending {
				if ctx.Err() != nil {
					err = ctx.Err()
					break
				}
				m := &messages[i]
				account, mailbox := recipientScope(*m, accountName, mailboxName)
				attempted[i] = true
				e := client.readLegacyMessageRecipients(account, mailbox, m)
				if e != nil {
					if recipientSystemicError(e) {
						err = e
						break
					}
					unavailableRecipients(m, e)
				}
				completed[i] = true
			}
		}
		if err != nil {
			systemic := recipientSystemicError(err)
			for _, i := range pending {
				if completed[i] {
					continue
				}
				if systemic && !messages[i].RecipientStatus.complete() {
					if failures == nil {
						failures = make(map[string]error)
					}
					failures[messages[i].ID] = err
				}
				rowErr := err
				if !attempted[i] {
					rowErr = fmt.Errorf("recipient lookup not attempted because shared batch stopped: %w", err)
				}
				// Retain the disk failure while explaining whether Mail tried
				// this row. Partial and observed fields keep their evidence.
				for _, field := range recipientFields(&messages[i]) {
					if field.status.State == "unavailable" && field.status.Error != "" && !strings.Contains(field.status.Error, rowErr.Error()) {
						field.status.Error += "; " + rowErr.Error()
					}
				}
				unavailableRecipients(&messages[i], rowErr)
			}
		}
	}
	unavailable := 0
	for i := range messages {
		// Every requested field must finish in an explicit observed or unknown state.
		unavailableRecipients(&messages[i], fmt.Errorf("recipient headers unavailable"))
		if !messages[i].RecipientStatus.complete() {
			unavailable++
		}
	}
	if unavailable > 0 {
		c.warn(fmt.Sprintf("recipient fields incomplete for %d of %d messages; inspect recipientStatus", unavailable, len(messages)))
	}
	return messages, failures
}
func recipientScope(m Message, account, mailbox string) (string, string) {
	if account == "" {
		account = m.Account
	}
	if mailbox == "" {
		mailbox = m.Mailbox
	}
	return account, mailbox
}

// Keep file evidence tied to each row's effective scope. Local IDs identify
// files, but a valid scope's lookup cannot authorize another row's read.
func (c *Client) recipientFilePathsForMessages(account, mailbox string, messages []Message) []string {
	type scope struct{ account, mailbox string }
	type group struct {
		scope scope
		rows  []int
	}
	groups := []*group{}
	byScope := make(map[scope]*group)
	for i, message := range messages {
		a, m := recipientScope(message, account, mailbox)
		key := scope{a, m}
		g := byScope[key]
		if g == nil {
			g = &group{scope: key}
			groups = append(groups, g)
			byScope[key] = g
		}
		g.rows = append(g.rows, i)
	}
	var paths []string
	for _, g := range groups {
		selected := make([]Message, len(g.rows))
		for j, i := range g.rows {
			selected[j] = messages[i]
		}
		resolved, err := c.messageFilePathsForMessages(g.scope.account, g.scope.mailbox, selected)
		if err != nil {
			for _, i := range g.rows {
				if resolved[messages[i].ID] == "" {
					unavailableRecipients(&messages[i], err)
				}
			}
		}
		if len(resolved) == 0 {
			continue
		}
		if paths == nil {
			paths = make([]string, len(messages))
		}
		for _, i := range g.rows {
			paths[i] = resolved[messages[i].ID]
		}
	}
	return paths
}

// Resolve collection membership explicitly: Mail can resolve a by-ID specifier
// globally even when it carries a different mailbox container.
func (n *nativeMail) recipientMessageReference(account, mailbox, messageID string) (ae.Value, error) {
	return n.recipientMessageReferenceWithCache(account, mailbox, messageID, nil)
}

type recipientMailboxScope struct{ account, mailbox string }

// References are reused only inside one serialized recipient invocation.
// Membership remains a fresh, scoped observation for every selected message.
type recipientReferenceCache struct {
	accounts  map[string]ae.Value
	mailboxes map[recipientMailboxScope]ae.Value
}

func newRecipientReferenceCache() *recipientReferenceCache {
	return &recipientReferenceCache{accounts: make(map[string]ae.Value), mailboxes: make(map[recipientMailboxScope]ae.Value)}
}

func (n *nativeMail) recipientMessageReferenceWithCache(account, mailbox, messageID string, refs *recipientReferenceCache) (ae.Value, error) {
	var id int64
	if err := n.phase("recipient_scope", func() error {
		if strings.TrimSpace(account) == "" || strings.TrimSpace(mailbox) == "" {
			return fmt.Errorf("recipient read needs account and mailbox")
		}
		var err error
		id, err = strconv.ParseInt(messageID, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("invalid message ID")
		}
		return nil
	}); err != nil {
		return ae.Value{}, err
	}
	var acc, box ae.Value
	if refs != nil {
		acc = refs.accounts[account]
		box = refs.mailboxes[recipientMailboxScope{account, mailbox}]
	}
	if acc.Kind == "" {
		if err := n.phase("recipient_account", func() error {
			var err error
			acc, err = n.account(account)
			return err
		}); err != nil {
			return ae.Value{}, err
		}
		if refs != nil {
			refs.accounts[account] = acc
		}
	}
	if box.Kind == "" {
		if err := n.phase("recipient_mailbox", func() error {
			var err error
			if recipientQueryPhysicalMailbox(n.ctx, account, mailbox) {
				box, err = n.recipientPhysicalMailbox(acc, mailbox)
			} else {
				box, err = n.mailbox(acc, mailbox)
			}
			return err
		}); err != nil {
			return ae.Value{}, err
		}
		if refs != nil {
			refs.mailboxes[recipientMailboxScope{account, mailbox}] = box
		}
	}
	var ref ae.Value
	err := n.phase("recipient_membership", func() error {
		selector := ae.ByTest("mssg", ae.Comparison("=   ", ae.Property("ID  ", ae.Examined()), ae.Int(id)), box)
		value, err := n.getRecipientEvidence(ae.Property("ID  ", selector), 1024)
		if err != nil {
			return err
		}
		ids, err := nativeList(value, "scoped message IDs")
		if err != nil {
			return err
		}
		if len(ids) != 1 || ids[0].Kind != "int" || ids[0].Number != id {
			return notFound("message", messageID)
		}
		ref, err = n.message(box, messageID)
		return err
	})
	return ref, err
}

func (n *nativeMail) recipientPhysicalMailbox(account ae.Value, mailbox string) (ae.Value, error) {
	box, err := n.mailboxNamed(account, mailbox, true)
	if !strings.EqualFold(mailbox, "INBOX") || !errors.Is(err, ErrNotFound) {
		return box, err
	}
	// The application Inbox groups account-owned mailboxes, including
	// localized folders whose index name is still the logical INBOX.
	id, err := n.stringProperty("ID  ", account)
	if err != nil {
		return ae.Value{}, err
	}
	if id == "" {
		return ae.Value{}, fmt.Errorf("Mail returned an empty account ID")
	}
	root, err := n.get(ae.Property("inmb", ae.Null()))
	if err != nil && !nativeOptionalProperty(err) {
		return ae.Value{}, err
	}
	if !nativeReference(root) {
		return ae.Value{}, notFound("mailbox", mailbox)
	}
	boxes, err := n.collection("mbxp", root)
	if err != nil {
		return ae.Value{}, err
	}
	if len(boxes) > 4096 {
		return ae.Value{}, fmt.Errorf("Inbox mailbox collection exceeds 4096 entries")
	}
	var match ae.Value
	for _, box := range boxes {
		owner, err := n.get(ae.Property("mact", box))
		if err != nil {
			return ae.Value{}, err
		}
		if owner.Kind == "null" || (owner.Kind == "enum" || owner.Kind == "type") && owner.Code == "msng" {
			continue
		}
		if !nativeReference(owner) {
			return ae.Value{}, fmt.Errorf("Mail returned an invalid Inbox mailbox account")
		}
		ownerID, err := n.stringProperty("ID  ", owner)
		if err != nil {
			return ae.Value{}, err
		}
		if ownerID != id {
			continue
		}
		name, err := n.stringProperty("pnam", box)
		if err != nil {
			return ae.Value{}, err
		}
		_, path, err := n.canonicalMailboxPath(nativeMailboxRef{ref: box, name: name}, id, true)
		if err != nil {
			return ae.Value{}, err
		}
		if strings.TrimSpace(path) == "" || strings.Contains(path, "/") {
			continue
		}
		if match.Kind != "" {
			return ae.Value{}, fmt.Errorf("Inbox mailbox is ambiguous in the requested account")
		}
		match = box
	}
	if match.Kind == "" {
		return ae.Value{}, notFound("mailbox", mailbox)
	}
	return match, nil
}

func (n *nativeMail) readMessageRecipients(account, mailbox string, m *Message) error {
	return n.readMessageRecipientsWithCache(account, mailbox, m, nil)
}

func (n *nativeMail) readMessageRecipientsWithCache(account, mailbox string, m *Message, refs *recipientReferenceCache) error {
	ref, err := n.recipientMessageReferenceWithCache(account, mailbox, m.ID, refs)
	if err != nil {
		return err
	}
	var headers string
	err = n.phase("recipient_headers", func() error {
		value, err := n.getRecipientEvidence(ae.Property("alhe", ref), maxRecipientHeaderBytes)
		if err != nil {
			return err
		}
		headers, err = nativeString(value, "Mail message headers")
		return err
	})
	if err == nil {
		if len(headers) > maxRecipientHeaderBytes {
			err = fmt.Errorf("Mail message headers exceed %d bytes", maxRecipientHeaderBytes)
		} else if strings.TrimSpace(headers) != "" {
			var header netmail.Header
			header, err = headerTextMessage(headers)
			if err == nil {
				populateRecipientHeaders(m, header, "mail")
			}
		}
	}
	if err != nil {
		if recipientSystemicError(err) {
			return err
		}
	}
	for i, class := range []string{"trcp", "crcp", "brcp"} {
		field := recipientFields(m)[i]
		if field.status.State == "available" {
			continue
		}
		var values []string
		e := n.phase("recipient_"+strings.ToLower(field.name), func() error {
			value, err := n.getRecipientEvidence(ae.Property("radd", ae.All(class, ref)), maxRecipientCollectionBytes)
			if err != nil {
				return err
			}
			values, err = nativeStrings(value, "recipient addresses", "recipient address", true)
			if err != nil {
				return err
			}
			remaining := maxRecipientCollectionBytes
			for _, address := range values {
				remaining -= len(address) + 1
				if remaining < 0 {
					return fmt.Errorf("Mail recipient collection exceeds %d bytes", maxRecipientCollectionBytes)
				}
			}
			return nil
		})
		if e != nil {
			if recipientSystemicError(e) {
				return e
			}
			recipientFieldFailure(field, "mail", e)
		} else {
			populateMailRecipientCollection(field, values)
		}
	}
	if err != nil {
		unavailableRecipients(m, err)
	}
	return nil
}

func (n *nativeMail) getRecipientEvidence(object ae.Value, textLimit int) (ae.Value, error) {
	// The flattened descriptor can contain UTF-16 and list/type information.
	// Check its size before decoding and check actual UTF-8 lengths in Go.
	return n.sendEvent(ae.Event{
		Class: "core", ID: "getd", Params: map[string]ae.Value{"----": object},
		Timeout: defaultAutomationTimeout, MaxReplyBytes: 2*textLimit + (64 << 10),
	})
}

func recipientSystemicError(err error) bool {
	var lock *AutomationLockTimeoutError
	return nativeAppleError(err, -1743, -1712, -609, -600, -10004) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &lock)
}

const jxaRecipientScopeHelper = `
function recipientSystemic(e) {
 return e && [-1712, -609, -600, -1743, -10004].includes(e.errorNumber);
}
function recipientMissing(e) {
 return e && [-1728, -1708].includes(e.errorNumber);
}
function recipientAccount(mail, name) {
 const accounts = mail.accounts.whose({name: name})();
 if (accounts.length !== 1 || accounts[0].name() !== name) throw new Error('recipient account cannot be identified uniquely');
 recipientAccountID(accounts[0]);
 return accounts[0];
}
function recipientAccountID(account) {
 const id = account && account.id();
 if (typeof id !== 'string' || !id.trim()) throw new Error('recipient account ID is unavailable');
 return id;
}
function recipientMailboxPath(box, accountID) {
 if (recipientAccountID(box.account()) !== accountID) throw new Error('mailbox resolved outside requested recipient account');
 const parts = [];
 let current = box;
 for (let depth = 0; depth <= 32; depth++) {
  const name = current.name();
  if (typeof name !== 'string' || !name.trim()) throw new Error('recipient mailbox name is unavailable');
  parts.unshift(name);
  let parent;
  try {parent = current.container();} catch(e) {
   if (e.errorNumber === -1728) return parts;
   throw e;
  }
  if (parent === null || parent === undefined) return parts;
  // Mail can return the account object as the outermost container.
  try {
   if (typeof parent.id === 'function' && parent.id() === accountID) return parts;
  } catch(e) {if (!recipientMissing(e)) throw e;}
  current = parent;
 }
 throw new Error('recipient mailbox hierarchy exceeds 32 levels');
}
function recipientMailbox(account, requested, archiveAlias, physical) {
 const id = recipientAccountID(account);
 const name = requested.normalize('NFC');
 const inbox = name.toLowerCase() === 'inbox';
 if (inbox && typeof account.inbox === 'function') {
  let box;
  try {box = account.inbox();} catch(e) {
   if (!recipientMissing(e)) throw e;
  }
  if (box !== null && box !== undefined) {
   const path = recipientMailboxPath(box, id);
   if (!physical || (path.length === 1 && !path[0].includes('/'))) return box;
  }
 }
 const byName = new Map();
 const archive = archiveAlias && !physical;
 function candidate(leaf) {
  return archive ? ['All Mail', 'Archive'].includes(leaf) :
   leaf === name || name.endsWith('/' + leaf) || (inbox && leaf.toLowerCase() === 'inbox');
 }
 function consider(box, leaf) {
  const path = recipientMailboxPath(box, id).join('/').normalize('NFC');
  if (archive || (!physical && !name.includes('/')) || path === name || (inbox && path.toLowerCase() === 'inbox')) {
   const key = archive ? leaf : name;
   const choices = byName.get(key) || [];
   choices.push(box);
   byName.set(key, choices);
  }
 }
 let visited = 0;
 function count(count) {
  visited += count;
  if (visited > 4096) throw new Error('recipient mailbox hierarchy exceeds 4096 entries');
 }
 function walk(container, depth) {
  if (depth > 32) throw new Error('recipient mailbox hierarchy exceeds 32 levels');
  // Ask for names by level so unrelated leaf mailboxes need no individual
  // round trip. Older transports can require one getter per mailbox.
  const list = container.mailboxes;
  let names, children;
  try {
   names = list.name();
   if (names.length === 0) return;
   children = list.mailboxes.name();
   if (children.length !== names.length || children.some(level => !Array.isArray(level))) throw new Error('inconsistent mailbox child names');
  } catch(e) {
   if (recipientSystemic(e)) throw e;
   const boxes = container.mailboxes();
   count(boxes.length);
   for (const box of boxes) {
    const leaf = box.name().normalize('NFC');
    if (candidate(leaf)) consider(box, leaf);
    walk(box, depth + 1);
   }
   return;
  }
  count(names.length);
  for (let i = 0; i < names.length; i++) {
   const leaf = names[i].normalize('NFC');
   const matches = candidate(leaf);
   const hasChildren = children[i] && children[i].length > 0;
   if (!matches && !hasChildren) continue;
   const box = list[i];
   if (box.name() !== names[i]) throw new Error('recipient mailbox collection changed during lookup');
   if (matches) consider(box, leaf);
   if (hasChildren) walk(box, depth + 1);
  }
 }
 walk(account, 0);
 let matches = archive ? byName.get('All Mail') || byName.get('Archive') : byName.get(name);
 if (!matches && inbox && typeof mail.inbox === 'function') {
  let root;
  try {root = mail.inbox();} catch(e) {
   if (!recipientMissing(e)) throw e;
  }
  if (root !== null && root !== undefined) {
   const boxes = root.mailboxes();
   count(boxes.length);
   matches = [];
   for (const box of boxes) {
    const owner = box.account();
    if (owner === null || owner === undefined || recipientAccountID(owner) !== id) continue;
    const path = recipientMailboxPath(box, id);
    if (path.length === 1 && !path[0].includes('/')) matches.push(box);
   }
  }
 }
 if (!matches || matches.length === 0) return null;
 if (matches.length !== 1) throw new Error('recipient mailbox name is ambiguous');
 return matches[0];
}
`

func (c *Client) readLegacyMessageRecipients(account, mailbox string, m *Message) error {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil || id <= 0 || strings.TrimSpace(account) == "" || strings.TrimSpace(mailbox) == "" {
		return fmt.Errorf("recipient read needs a scoped numeric message ID")
	}
	script := fmt.Sprintf(`
const mail=Application('Mail');
%s
const result={headers:null,to:null,cc:null,bcc:null,errors:{},failure:null};
function diagnostic(e) {return String(e).slice(0, 1024);}
function utf8Bytes(text, limit) {
 if (typeof text !== 'string') throw new Error('Mail recipient evidence is not text');
 if (text.length > limit) return limit + 1;
 let bytes = 0;
 for (const character of text) {
  const code = character.codePointAt(0);
  bytes += code < 128 ? 1 : code < 2048 ? 2 : code < 65536 ? 3 : 4;
  if (bytes > limit) break;
 }
 return bytes;
}
try {
 const acc=recipientAccount(mail, '%s');
 const mbox=recipientMailbox(acc, '%s', %t, %t);
 if (!mbox) throw new Error('mailbox not found in requested recipient scope');
 const matches=mbox.messages.whose({id:{_equals:%d}})();
 if(matches.length!==1 || Number(matches[0].id())!==%d) throw new Error('message not found in requested recipient scope');
 const msg=matches[0];
 try {
  const headers=msg.allHeaders();
  if (utf8Bytes(headers, %d) > %d) throw new Error('Mail message headers exceed %d bytes');
  result.headers=headers;
 } catch(e) {if(recipientSystemic(e)) throw e;result.errors.headers=diagnostic(e);}
 // Return collections alongside headers so Go can recover an individual
 // malformed field without fetching content or launching another process.
 for(const [key,property] of [['to','toRecipients'],['cc','ccRecipients'],['bcc','bccRecipients']]) {
  try {
   const values=[];
   let remaining=%d;
   for (const recipient of msg[property]()) {
    const address=recipient.address();
    remaining-=utf8Bytes(address, remaining)+1;
    if (remaining < 0) throw new Error('Mail recipient collection exceeds %d bytes');
    values.push(address);
   }
   result[key]=values;
  } catch(e) {if(recipientSystemic(e)) throw e;result.errors[key]=diagnostic(e);}
 }
} catch(e) {result.failure={number:e.errorNumber || 0,message:diagnostic(e)};}
JSON.stringify(result);`, jxaRecipientScopeHelper, escapeJSString(account), escapeJSString(mailbox), isArchiveAlias(mailbox), recipientQueryPhysicalMailbox(c.Context(), account, mailbox), id, id, maxRecipientHeaderBytes, maxRecipientHeaderBytes, maxRecipientHeaderBytes, maxRecipientCollectionBytes, maxRecipientCollectionBytes)
	var result struct {
		Headers     *string `json:"headers"`
		To, Cc, Bcc *[]string
		Errors      map[string]string `json:"errors"`
		Failure     *struct {
			Number  int    `json:"number"`
			Message string `json:"message"`
		} `json:"failure"`
	}
	output, err := runAutomationWithOutputLimit(c.Context(), "jxa", recipientReadBudget, maxRecipientScriptOutputBytes, "-l", "JavaScript", "-e", script)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		return fmt.Errorf("failed to parse recipients JSON: %w", err)
	}
	// A later getter may fail after headers or other collections succeeded.
	// Preserve those observations before propagating the systemic error.
	var failureErr error
	if result.Failure != nil {
		if strings.Contains(result.Failure.Message, "message not found") {
			failureErr = notFound("message", m.ID)
		} else {
			failureErr = &ae.Error{Code: result.Failure.Number, Message: result.Failure.Message}
		}
	}
	headerError := result.Errors["headers"]
	if headerError == "" && failureErr != nil {
		headerError = failureErr.Error()
	}
	if result.Headers != nil && strings.TrimSpace(*result.Headers) != "" {
		if len(*result.Headers) > maxRecipientHeaderBytes {
			headerError = fmt.Sprintf("Mail message headers exceed %d bytes", maxRecipientHeaderBytes)
		} else {
			header, err := headerTextMessage(*result.Headers)
			if err != nil {
				headerError = err.Error()
			} else {
				populateRecipientHeaders(m, header, "mail")
			}
		}
	}
	for i, values := range []*[]string{result.To, result.Cc, result.Bcc} {
		field := recipientFields(m)[i]
		if field.status.State == "available" {
			continue
		}
		if values != nil {
			populateMailRecipientCollection(field, *values)
		} else {
			detail := result.Errors[[]string{"to", "cc", "bcc"}[i]]
			if detail == "" {
				detail = field.status.Error
			}
			if detail == "" {
				detail = headerError
			}
			if detail == "" {
				detail = "Mail did not expose this recipient field"
			}
			recipientFieldFailure(field, "mail", fmt.Errorf("%s", detail))
		}
	}
	for _, field := range recipientFields(m)[3:] {
		if field.status.State != "available" {
			detail := field.status.Error
			if detail == "" {
				detail = headerError
			}
			if detail == "" {
				detail = "Mail did not expose delivery headers"
			}
			recipientFieldFailure(field, "mail", fmt.Errorf("%s", detail))
		}
	}
	return failureErr
}

// Merge newly inspected fields without losing successful evidence from another
// label or earlier checkpoint page when the later attempt was unavailable.
func mergeRecipientEvidence(target *Message, observed Message) {
	fields := recipientFields(target)
	rank := func(state string) int {
		if state == "available" {
			return 2
		}
		if state == "partial" {
			return 1
		}
		return 0
	}
	for i, field := range recipientFields(&observed) {
		if rank(field.status.State) < rank(fields[i].status.State) {
			continue
		}
		if field.status.State == "partial" && fields[i].status.State == "partial" {
			appendRecipientFieldEvidence(fields[i], *field.values, field.status.Source)
			continue
		}
		*fields[i].values = *field.values
		*fields[i].status = *field.status
	}
}

// GetMessageMetadataJSON reads the full envelope without requesting body or
// recipient collections. Unlike mutation-state reads it retains display fields.
func (c *Client) GetMessageMetadataJSON(account, mailbox, id string) (*Message, error) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number <= 0 {
		return nil, fmt.Errorf("invalid message ID")
	}
	if c.nativeEnabled() {
		var message *Message
		err := c.withNativeAutomation(recipientReadBudget, func(n *nativeMail) error {
			ref, err := n.recipientMessageReference(account, mailbox, id)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			message, err = n.messageMetadata(ref, account, mailbox)
			return err
		})
		return message, err
	}
	script := fmt.Sprintf(`
const mail=Application('Mail');
%s
const acc=recipientAccount(mail, '%s');
const mbox=recipientMailbox(acc, '%s', %t, false);
const matches=mbox ? mbox.messages.whose({id:{_equals:%d}})() : [];
if(matches.length>1) throw new Error('message ID is ambiguous');
let result=null;
if(matches.length===1) {
 const msg=matches[0];
 if(Number(msg.id())!==%d) throw new Error('message ID changed');
 result={%s};
}
JSON.stringify(result);`, jxaRecipientScopeHelper, escapeJSString(account), escapeJSString(mailbox), isArchiveAlias(mailbox), number, number, jxaMessageProjection{ID: "String(msg.id())", Size: "msg.messageSize()", Mailbox: "mbox.name()", Account: "acc.name()"}.fields())
	return c.runJXAMessage(script, recipientReadBudget, "message metadata")
}
