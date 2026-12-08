package mail

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

type legacyDraftRow struct {
	Message *Message         `json:"message"`
	Scope   legacyDraftScope `json:"scope"`
}

type legacyDraftScope struct {
	AccountID string   `json:"accountID"`
	Path      []string `json:"path"`
}

type legacyDraftBodyRead struct {
	legacyDraftRow
	cached   Message
	complete bool
}

func (c *Client) listLegacyDrafts(accountName string, limit int) ([]Message, error) {
	script := jxaLegacyDraftScope(accountName) + jxaDraftMessageByIDHelper() + jxaLegacyDraftProjection() + fmt.Sprintf(`
const result = [];
if (accounts.length === 0 && requestedAccount) {
 JSON.stringify({accountMissing:true});
} else {
 const candidates = [];
 for (const {account, id:ownerID} of accounts) {
  const box = legacyDraftMailboxForAccount(account, ownerID, true);
  if (box === null) continue;
  const ids = draftIDs(box);
  if (ids.length === 0) continue;
  const path = legacyDraftMailboxPath(box, ownerID);
  const dates = box.messages.dateReceived();
  const deleted = box.messages.deletedStatus();
  const checkedIDs = draftIDs(box);
  if (!Array.isArray(dates) || !Array.isArray(deleted) || ids.length !== dates.length || ids.length !== deleted.length ||
      ids.length !== checkedIDs.length || ids.some((id, i) => id !== checkedIDs[i])) {
   throw new Error('Draft mailbox changed while listing');
  }
  for (let i = 0; i < ids.length; i++) {
   if (typeof deleted[i] !== 'boolean') throw new Error('Draft deleted status is not a Boolean');
   if (!deleted[i]) candidates.push({account, box, ownerID, path, id:ids[i], received:dates[i]});
  }
 }
 candidates.sort((a, b) => (b.received || 0) - (a.received || 0));
 for (const {account, box, ownerID, path, id, received} of candidates) {
  if (%d > 0 && result.length >= %d) break;
  const msg = legacyScopedDraft(box, ownerID, path, id);
  if (msg === null) continue;
  const row = projectDraft(account, box, ownerID, path, msg, received);
  if (!verifyLegacyDraft(msg, ownerID, path, id)) continue;
  result.push(row);
 }
 JSON.stringify({messages:result});
}
`, limit, limit)
	var reply struct {
		AccountMissing bool             `json:"accountMissing"`
		Messages       []legacyDraftRow `json:"messages"`
	}
	if err := c.runJXAJSON(script, defaultAutomationTimeout, "drafts", &reply); err != nil {
		return nil, err
	}
	if reply.AccountMissing {
		return nil, notFound("account", accountName)
	}
	if reply.Messages == nil {
		return nil, fmt.Errorf("draft list returned no messages array")
	}
	for _, row := range reply.Messages {
		if !row.matches(accountName, "") {
			return nil, fmt.Errorf("draft list identity readback mismatch")
		}
	}
	c.enrichLegacyDraftBodies(reply.Messages)
	messages := make([]Message, 0, len(reply.Messages))
	for _, row := range reply.Messages {
		messages = append(messages, *row.Message)
	}
	return messages, nil
}

func (c *Client) getLegacyDraft(accountName, draftID string) (*Message, error) {
	script := jxaLegacyDraftLookup(accountName, draftID) + jxaLegacyDraftProjection() + `
if (match === null) {
 JSON.stringify({accountMissing, draftMissing:!accountMissing});
} else {
 const {account, box, ownerID, path, msg} = match;
 const row = projectDraft(account, box, ownerID, path, msg, msg.dateReceived());
 if (!verifyLegacyDraft(msg, ownerID, path, requestedID)) throw new Error('Draft changed while reading');
 JSON.stringify({row});
}
`
	var reply struct {
		AccountMissing bool           `json:"accountMissing"`
		DraftMissing   bool           `json:"draftMissing"`
		Row            legacyDraftRow `json:"row"`
	}
	if err := c.runJXAJSON(script, defaultAutomationTimeout, "draft", &reply); err != nil {
		return nil, err
	}
	if reply.AccountMissing {
		return nil, notFound("account", accountName)
	}
	if reply.DraftMissing {
		return nil, notFound("draft", draftID)
	}
	if !reply.Row.matches(accountName, draftID) {
		return nil, fmt.Errorf("draft identity readback mismatch")
	}
	c.enrichLegacyDraftBodies([]legacyDraftRow{reply.Row})
	if reply.Row.Message.LinkStatus == nil {
		populateMailLinks(reply.Row.Message)
	}
	return reply.Row.Message, nil
}

func (row legacyDraftRow) matches(accountName, draftID string) bool {
	msg := row.Message
	return msg != nil && msg.ID != "" && msg.Account != "" && msg.Mailbox != "" && row.Scope.AccountID != "" && len(row.Scope.Path) > 0 &&
		msg.Mailbox == row.Scope.Path[len(row.Scope.Path)-1] && (accountName == "" || msg.Account == accountName) && (draftID == "" || msg.ID == draftID)
}

func (c *Client) deleteLegacyDraft(accountName, draftID string) error {
	script := jxaLegacyDraftLookup(accountName, draftID) + `
if (match === null) {
 JSON.stringify({accountMissing, draftMissing:!accountMissing});
} else {
 const {account, ownerID, path} = match;
 const currentBox = legacyDraftMailboxForAccount(account, ownerID, false);
 if (!sameLegacyDraftPath(currentBox, ownerID, path)) throw new Error('Draft role path changed before deletion');
 const current = legacyScopedDraft(currentBox, ownerID, path, requestedID);
 if (current === null) throw new Error('Draft identity changed before deletion');
 current.delete();
 JSON.stringify({deleted:true});
}
`
	var reply struct {
		AccountMissing bool `json:"accountMissing"`
		DraftMissing   bool `json:"draftMissing"`
		Deleted        bool `json:"deleted"`
	}
	if err := c.runJXAJSON(script, defaultAutomationTimeout, "draft deletion", &reply); err != nil {
		return err
	}
	if reply.AccountMissing {
		return notFound("account", accountName)
	}
	if reply.DraftMissing {
		return notFound("draft", draftID)
	}
	if !reply.Deleted {
		return fmt.Errorf("draft deletion was not acknowledged")
	}
	return nil
}

func (c *Client) enrichLegacyDraftBodies(rows []legacyDraftRow) {
	if len(rows) == 0 {
		return
	}
	deadline := time.Now().Add(mailContentFetchBudget())
	// Hold cached data until Mail revalidates the exact role membership.
	staged := make([]legacyDraftBodyRead, len(rows))
	reads := make([]draftDiskRead, len(rows))
	for i, row := range rows {
		staged[i] = legacyDraftBodyRead{legacyDraftRow: row, cached: *row.Message}
		reads[i] = draftDiskRead{message: &staged[i].cached, accountID: row.Scope.AccountID, path: row.Scope.Path}
	}
	complete := c.enrichDraftsFromDisk(reads)
	type accountRows struct {
		name     string
		cached   []*legacyDraftBodyRead
		toRender []*legacyDraftBodyRead
	}
	var groups []accountRows
	positions := make(map[string]int)
	for i := range staged {
		row := &staged[i]
		row.complete = complete[i]
		account := row.Message.Account
		i, exists := positions[account]
		if !exists {
			i = len(groups)
			positions[account] = i
			groups = append(groups, accountRows{name: account})
		}
		if row.complete {
			groups[i].cached = append(groups[i].cached, row)
		} else {
			groups[i].toRender = append(groups[i].toRender, row)
		}
	}
	// Complete cache reads can return as soon as Mail verifies membership.
	for _, group := range groups {
		c.enrichLegacyDraftBodyChunks(group.name, group.cached, deadline)
	}
	for _, group := range groups {
		c.enrichLegacyDraftBodyChunks(group.name, group.toRender, deadline)
	}
}

func (c *Client) enrichLegacyDraftBodyChunks(account string, rows []*legacyDraftBodyRead, deadline time.Time) {
	for chunk := range slices.Chunk(rows, 10) {
		timeout := min(time.Until(deadline), 10*time.Second)
		if err := c.enrichLegacyDraftBodyChunk(account, chunk, timeout); err != nil {
			c.warnContentFallback(err)
			for _, row := range chunk {
				row.Message.ContentError = err.Error()
			}
		}
	}
}

func (c *Client) enrichLegacyDraftBodyChunk(account string, rows []*legacyDraftBodyRead, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("content fetch budget exhausted")
	}
	requests := make([]struct {
		ID              string           `json:"id"`
		Scope           legacyDraftScope `json:"scope"`
		ValidateOnly    bool             `json:"validateOnly"`
		HasPartialCache bool             `json:"hasPartialCache"`
	}, len(rows))
	for i, row := range rows {
		requests[i].ID, requests[i].Scope = row.Message.ID, row.Scope
		requests[i].ValidateOnly = row.complete
		requests[i].HasPartialCache = !row.complete && row.cached.BodyDiagnostics != nil
	}
	encoded, _ := json.Marshal(requests)
	script := jxaLegacyDraftScope(account) + fmt.Sprintf(jxaLegacyDraftContent, encoded)
	var bodies map[string]struct {
		Verified bool    `json:"verified"`
		Content  *string `json:"content"`
		Error    string  `json:"error"`
	}
	if err := c.runJXAJSON(script, timeout, "draft content", &bodies); err != nil {
		return err
	}
	for _, row := range rows {
		message := row.Message
		body := bodies[message.ID]
		if body.Verified {
			*message = row.cached
			if row.complete {
				continue
			}
		}
		switch {
		case body.Error != "":
			message.ContentError = body.Error
		case !body.Verified || body.Content == nil:
			message.ContentError = "draft content was unavailable"
		default:
			message.Content = *body.Content
			message.ContentSource = BodySourceMail
			message.ContentError = ""
			populateMailLinks(message)
		}
	}
	return nil
}

func jxaLegacyDraftScope(accountName string) string {
	return jxaDraftMailboxHelper() + fmt.Sprintf(`
const mail = Application('Mail');
const requestedAccount = '%s';
const all = mail.accounts().map(account => ({account, name:account.name(), id:account.id()}));
const selected = all.filter(({name}) => !requestedAccount || name === requestedAccount);
const accounts = selected.map(entry => {
 const {name, id} = entry;
 if (typeof id !== 'string' || !id.trim()) throw new Error('Draft account identity unavailable');
 if (all.filter(entry => entry.name === name || entry.id === id).length !== 1) {
  throw new Error('Draft account cannot be identified uniquely');
 }
 return entry;
});
`, escapeJSString(accountName)) + jxaLegacyDraftIdentity
}

const jxaLegacyDraftIdentity = `
function legacyDraftMailboxForAccount(account, ownerID, optional) {
 if (account.id() !== ownerID) throw new Error('Draft account identity changed');
 const box = draftMailboxForAccount(mail, account, optional);
 if (box !== null && box.account().id() !== ownerID) throw new Error('Draft mailbox account identity changed');
 return box;
}
function legacyDraftMailboxPath(box, ownerID) {
 if (box.account().id() !== ownerID) throw new Error('Draft mailbox account identity changed');
 const path = [];
 let current = box;
 for (let depth = 0; depth <= 32; depth++) {
  const name = current.name();
  if (typeof name !== 'string' || !name.trim()) throw new Error('Draft mailbox name is unavailable');
  path.unshift(name);
  let parent;
  try { parent = current.container(); } catch (e) {
   if (e.errorNumber === -1728) return path;
   throw e;
  }
  if (parent === null || parent === undefined) return path;
  try { if (typeof parent.id === 'function' && parent.id() === ownerID) return path; }
  catch (e) { if (![-1728, -1708].includes(e.errorNumber)) throw e; }
  current = parent;
 }
 throw new Error('Draft mailbox hierarchy exceeds 32 levels');
}
function sameLegacyDraftPath(box, ownerID, path) {
 return JSON.stringify(legacyDraftMailboxPath(box, ownerID)) === JSON.stringify(path);
}
function verifyLegacyDraft(msg, ownerID, path, id) {
 if (String(msg.id()) !== id) throw new Error('Draft ID changed during lookup');
 const deleted = msg.deletedStatus();
 if (typeof deleted !== 'boolean') throw new Error('Draft deleted status is not a Boolean');
 if (!sameLegacyDraftPath(msg.mailbox(), ownerID, path)) throw new Error('Draft moved outside the designated mailbox');
 return !deleted;
}
function legacyScopedDraft(box, ownerID, path, id) {
 if (typeof id !== 'string' || !/^[1-9][0-9]*$/.test(id) || !Number.isSafeInteger(Number(id))) throw new Error('Draft ID is invalid');
 const matches = box.messages.whose({id:{_equals:Number(id)}})();
 if (!Array.isArray(matches)) throw new Error('Draft mailbox matches unavailable');
 if (matches.length === 0) return null;
 if (matches.length !== 1) throw new Error('Draft mailbox contains duplicate IDs');
 const msg = matches[0];
 return verifyLegacyDraft(msg, ownerID, path, id) ? msg : null;
}
`

func jxaLegacyDraftLookup(accountName, draftID string) string {
	return jxaLegacyDraftScope(accountName) + fmt.Sprintf(`
const requestedID = '%s';
const accountMissing = accounts.length === 0 && requestedAccount !== '';
let match = null;
for (const {account, id:ownerID} of accounts) {
 const box = legacyDraftMailboxForAccount(account, ownerID, true);
 if (box === null) continue;
 const path = legacyDraftMailboxPath(box, ownerID);
 const msg = legacyScopedDraft(box, ownerID, path, requestedID);
 if (msg === null) continue;
 if (match !== null) throw new Error('Draft ID is ambiguous; specify an account');
 match = {account, box, msg, ownerID, path};
}
`, escapeJSString(draftID))
}

func jxaLegacyDraftProjection() string {
	return jxaRFCMessageIDHelper() + `
function draftRecipientAddresses(read) {
 try { return read().map(recipient => recipient.address()); } catch (e) { return []; }
}
function projectDraft(account, box, ownerID, path, msg, received) {
 const sent = msg.dateSent();
 return {scope:{accountID:ownerID, path}, message:{
  id:String(msg.id()), rfcMessageId:rfcMessageId(msg), subject:msg.subject() || '', sender:msg.sender() || '',
  dateReceived:received ? received.toISOString() : '', dateSent:sent ? sent.toISOString() : '',
  read:msg.readStatus(), flagged:msg.flaggedStatus(), messageSize:msg.messageSize(),
  mailbox:box.name(), account:account.name(),
  toRecipients:draftRecipientAddresses(() => msg.toRecipients()),
  ccRecipients:draftRecipientAddresses(() => msg.ccRecipients()),
  bccRecipients:draftRecipientAddresses(() => msg.bccRecipients())
 }};
}
`
}

const jxaLegacyDraftContent = `
const requests = %s;
if (accounts.length !== 1) throw new Error('Draft account changed before reading content');
const {account, id:ownerID} = accounts[0];
const box = legacyDraftMailboxForAccount(account, ownerID, false);
const result = {};
const transportErrors = [-1712, -609, -600, -1743, -10004];
for (const {id, scope, validateOnly, hasPartialCache} of requests) {
 try {
  if (scope.accountID !== ownerID || !sameLegacyDraftPath(box, ownerID, scope.path)) {
   throw new Error('Draft role changed before reading content');
  }
  const msg = legacyScopedDraft(box, ownerID, scope.path, id);
  if (msg === null) throw new Error('Draft changed before reading content');
  if (validateOnly) {
   result[id] = {verified:true};
   continue;
  }
  let body;
  try {
   body = {content:msg.content() || ''};
  } catch (e) {
   if (!hasPartialCache || transportErrors.includes(e.errorNumber)) throw e;
   body = {error:String(e)};
  }
  if (!verifyLegacyDraft(msg, ownerID, scope.path, id)) throw new Error('Draft changed while reading content');
  result[id] = {verified:true, ...body};
 } catch (e) {
  if (transportErrors.includes(e.errorNumber)) throw e;
  result[id] = {error:String(e)};
 }
}
JSON.stringify(result);
`
