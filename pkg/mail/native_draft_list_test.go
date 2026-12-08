package mail

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	ae "github.com/0xSMW/mail.app-cli/v3/internal/appleevents"
)

type nativeDraftListRow struct {
	id      int64
	date    int64
	deleted bool
}

type nativeDraftListFixture struct {
	accounts                        []ae.Value
	roles                           []ae.Value
	decoy                           ae.Value
	roleRows                        [][]nativeDraftListRow
	subjectReads                    []int64
	contentReads                    []int64
	deleteOnRead                    int64
	movedDraftID                    int64
	hierarchyErr                    error
	deleteDuringHierarchy           int64
	topLevelWithoutAccountContainer bool
	liveBody                        string
}

func newNativeDraftListFixture() *nativeDraftListFixture {
	accounts := []ae.Value{
		ae.ByID("mact", ae.String("workspace"), ae.Null()),
		ae.ByID("mact", ae.String("personal"), ae.Null()),
		ae.ByID("mact", ae.String("no-role"), ae.Null()),
	}
	return &nativeDraftListFixture{
		accounts: accounts,
		roles: []ae.Value{
			ae.ByName("mbxp", "Brouillons", ae.ByName("mbxp", "[Google Mail]", accounts[0])),
			ae.ByName("mbxp", "Drafts", accounts[1]),
		},
		decoy: ae.ByName("mbxp", "Brouillons", accounts[2]),
		roleRows: [][]nativeDraftListRow{
			{{id: 11, date: 1}, {id: 19, date: 9}, {id: 99, date: 99, deleted: true}},
			{{id: 22, date: 12}},
		},
	}
}

func (f *nativeDraftListFixture) get(ref ae.Value) (ae.Value, error) {
	if ref.Kind == "list" {
		values := make([]ae.Value, 0, len(ref.Items))
		for _, item := range ref.Items {
			value, err := f.get(item)
			if err != nil {
				return ae.Value{}, err
			}
			values = append(values, value)
		}
		return ae.List(values...), nil
	}
	names := []string{"Workspace", "Personal", "Without Drafts"}
	switch descriptorClass(ref) {
	case "mact":
		switch ref.Fields["form"].Code {
		case "indx":
			if ref.Fields["from"].Kind == "null" {
				return ae.List(f.accounts...), nil
			}
		case "test":
			selection := ref.Fields["seld"].Fields["obj2"].Text
			for i, name := range names {
				if selection == name {
					return ae.List(f.accounts[i]), nil
				}
			}
			return ae.List(), nil
		}
	case "mbxp":
		if reflect.DeepEqual(ref.Fields["from"], ae.Property("drmb", ae.Null())) {
			return ae.List(f.roles...), nil
		}
		if ref.Fields["form"].Code == "indx" && reflect.DeepEqual(ref.Fields["from"], f.accounts[2]) {
			return ae.List(f.decoy), nil
		}
	}

	property := descriptorProperty(ref)
	container := ref.Fields["from"]
	if property == "radd" && descriptorClass(container.Fields["from"]) == "mssg" {
		if descriptorClass(container) == "trcp" {
			return ae.List(ae.String("recipient@example.test")), nil
		}
		return ae.List(), nil
	}
	if property == "drmb" && container.Kind == "null" {
		return ref, nil
	}
	for i, account := range f.accounts {
		if !reflect.DeepEqual(account, container) {
			continue
		}
		switch property {
		case "pnam":
			return ae.String(names[i]), nil
		case "ID  ":
			return account.Fields["seld"], nil
		case "mbxc":
			return ae.Null(), nil
		}
	}
	if reflect.DeepEqual(f.roles[0].Fields["from"], container) && descriptorClass(container) == "mbxp" {
		switch property {
		case "pnam":
			return container.Fields["seld"], nil
		case "mbxc":
			if f.topLevelWithoutAccountContainer {
				return ae.Null(), nil
			}
			return f.accounts[0], nil
		case "mact":
			return f.accounts[0], nil
		case "ID  ":
			return ae.Value{}, &ae.Error{Code: -1708, Message: "mailbox ID property unavailable"}
		}
	}
	if reflect.DeepEqual(container, f.decoy) {
		switch property {
		case "pnam":
			return f.decoy.Fields["seld"], nil
		case "mact", "mbxc":
			return f.accounts[2], nil
		}
	}
	if descriptorClass(container) == "mssg" && reflect.DeepEqual(container.Fields["from"], f.decoy) && container.Fields["seld"].Number == 19 {
		if property == "mbxp" {
			return f.decoy, nil
		}
		return f.property(property, &nativeDraftListRow{id: 19, date: 99})
	}
	for i, role := range f.roles {
		if reflect.DeepEqual(role, container) {
			switch property {
			case "pnam":
				return role.Fields["seld"], nil
			case "mbxc":
				if f.hierarchyErr != nil {
					return ae.Value{}, f.hierarchyErr
				}
				for j := range f.roleRows[i] {
					if f.roleRows[i][j].id == f.deleteDuringHierarchy {
						f.roleRows[i][j].deleted = true
					}
				}
				return role.Fields["from"], nil
			case "mact":
				owner := role.Fields["from"]
				if descriptorClass(owner) == "mbxp" {
					owner = owner.Fields["from"]
				}
				return owner, nil
			}
		}
		if descriptorClass(container) != "mssg" || !reflect.DeepEqual(role, container.Fields["from"]) {
			continue
		}
		switch container.Fields["form"].Code {
		case "indx":
			values := make([]ae.Value, 0, len(f.roleRows[i]))
			for j := range f.roleRows[i] {
				value, err := f.property(property, &f.roleRows[i][j])
				if err != nil {
					return ae.Value{}, err
				}
				values = append(values, value)
			}
			return ae.List(values...), nil
		case "ID  ":
			for j := range f.roleRows[i] {
				if row := &f.roleRows[i][j]; row.id == container.Fields["seld"].Number {
					if property == "mbxp" {
						return role, nil
					}
					return f.property(property, row)
				}
			}
		case "test":
			id := container.Fields["seld"].Fields["obj2"]
			if property == "ID  " {
				// After the metadata read, the draft has left its mailbox
				// but Mail still resolves its global ID.
				if id.Number == f.movedDraftID {
					return ae.List(), nil
				}
				for _, row := range f.roleRows[i] {
					if row.id == id.Number {
						return ae.List(id), nil
					}
				}
				return ae.List(), nil
			}
		}
	}
	return ae.Value{}, fmt.Errorf("unexpected Drafts role query: %+v", ref)
}

func (f *nativeDraftListFixture) property(code string, row *nativeDraftListRow) (ae.Value, error) {
	switch code {
	case "ID  ":
		return ae.Int(row.id), nil
	case "subj":
		f.subjectReads = append(f.subjectReads, row.id)
		return ae.String(fmt.Sprintf("draft %d", row.id)), nil
	case "sndr":
		return ae.String("sender@example.test"), nil
	case "rdrc", "drcv":
		return ae.Date(time.Unix(row.date, 0)), nil
	case "isrd", "isfl":
		return ae.Bool(false), nil
	case "isdl":
		return ae.Bool(row.deleted), nil
	case "ctnt":
		f.contentReads = append(f.contentReads, row.id)
		if row.id == f.deleteOnRead {
			row.deleted = true
		}
		if f.liveBody != "" {
			return ae.String(f.liveBody), nil
		}
		return ae.String(fmt.Sprintf("body %d", row.id)), nil
	case "raso":
		return ae.String(fmt.Sprintf("To: recipient@example.test\r\n\r\nbody %d", row.id)), nil
	}
	return ae.Value{}, fmt.Errorf("unexpected draft property %q", code)
}

func (f *nativeDraftListFixture) client(t *testing.T) *Client {
	t.Helper()
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "lock"))
	t.Setenv("MAIL_APP_CLI_DISABLE_ENVELOPE_INDEX", "1")
	c := NewClient()
	c.shared.backend = BackendNative
	c.shared.nativeSender = func(_ context.Context, event ae.Event) (ae.Value, ae.Stats, error) {
		if event.Class != "core" || event.ID != "getd" {
			return ae.Value{}, ae.Stats{}, fmt.Errorf("unexpected Drafts role event %s/%s", event.Class, event.ID)
		}
		value, err := f.get(event.Params["----"])
		return value, ae.Stats{Events: 1, Attempted: true}, err
	}
	return c
}

func TestNativeDraftListUsesAccountOwnedRole(t *testing.T) {
	f := newNativeDraftListFixture()
	client := f.client(t)
	scoped, err := client.ListDrafts("Workspace", 1)
	if err != nil || len(scoped) != 1 {
		t.Fatalf("scoped listing = %+v, %v", scoped, err)
	}
	first := scoped[0]
	if first.ID != "19" || first.Subject != "draft 19" || first.Sender != "sender@example.test" || first.Mailbox != "Brouillons" || first.Account != "Workspace" || first.Content != "body 19" || first.ContentSource != BodySourceMail {
		t.Fatalf("wrong draft projection: %+v", first)
	}
	if !reflect.DeepEqual(f.contentReads, []int64{19}) {
		t.Fatalf("scoped content reads = %v", f.contentReads)
	}
	if !reflect.DeepEqual(f.subjectReads, []int64{19}) {
		t.Fatalf("scoped subject reads = %v", f.subjectReads)
	}

	f.contentReads = nil
	all, err := client.ListDrafts("", 2)
	if err != nil || len(all) != 2 {
		t.Fatalf("unscoped listing = %+v, %v", all, err)
	}
	if all[0].ID != "22" || all[0].Account != "Personal" || all[0].Content != "body 22" || all[1].ID != "19" || all[1].Account != "Workspace" || all[1].Content != "body 19" {
		t.Fatalf("wrong global draft page: %+v", all)
	}
	if !reflect.DeepEqual(f.contentReads, []int64{22, 19}) {
		t.Fatalf("unscoped content reads = %v", f.contentReads)
	}
}

func TestNativeDraftListToShowUsesNestedLocalizedRole(t *testing.T) {
	f := newNativeDraftListFixture()
	client := f.client(t)
	drafts, err := client.ListDrafts("Workspace", 1)
	if err != nil || len(drafts) != 1 || drafts[0].ID != "19" {
		t.Fatalf("scoped listing = %+v, %v", drafts, err)
	}
	listed := drafts[0]
	shown, err := client.GetDraft(listed.Account, listed.ID)
	if err != nil || shown == nil || shown.ID != listed.ID || shown.Account != "Workspace" || shown.Mailbox != "Brouillons" || shown.Subject != listed.Subject || shown.Content != listed.Content || !reflect.DeepEqual(shown.ToRecipients, []string{"recipient@example.test"}) {
		t.Fatalf("draft show for listed draft %+v = %+v, %v", listed, shown, err)
	}
}

func TestNativeDraftListMissingOrAmbiguousScope(t *testing.T) {
	f := newNativeDraftListFixture()
	client := f.client(t)
	_, err := client.ListDrafts("Unknown", 2)
	var missing *NotFoundError
	if !errors.As(err, &missing) || missing.Kind != "account" || missing.Name != "Unknown" {
		t.Fatalf("missing account = %v", err)
	}
	if drafts, err := client.ListDrafts("Without Drafts", 2); err != nil || len(drafts) != 0 {
		t.Fatalf("account without role = %+v, %v", drafts, err)
	}
	decoyMessage := ae.ByID("mssg", ae.Int(19), f.decoy)
	if id, err := f.get(ae.Property("ID  ", decoyMessage)); err != nil || id.Number != 19 {
		t.Fatalf("same-name decoy fixture = %+v, %v", id, err)
	}
	if draft, err := client.GetDraft("Without Drafts", "19"); draft != nil || !errors.As(err, &missing) || missing.Kind != "draft" || missing.Name != "19" {
		t.Fatalf("show in account without role = %+v, %v", draft, err)
	}
	if len(f.subjectReads) != 0 || len(f.contentReads) != 0 {
		t.Fatalf("missing role read a draft: subjects %v, content %v", f.subjectReads, f.contentReads)
	}

	f.roles = append(f.roles, f.roles[0])
	if _, err := client.ListDrafts("Workspace", 2); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("ambiguous role = %v", err)
	}
}

func TestNativeDraftListUsesDiskBodyFromVerifiedRolePath(t *testing.T) {
	const cachedBody = "Content-Type: text/html\n\n<p><a href=\"https://example.test/cached\">cached body</a></p>"
	for _, tc := range []struct {
		name, mailboxURL                string
		hierarchyErr                    error
		topLevelWithoutAccountContainer bool
		wantDisk                        bool
	}{
		{name: "complete cache", mailboxURL: "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", wantDisk: true},
		{name: "outermost mailbox without ID property", mailboxURL: "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", topLevelWithoutAccountContainer: true, wantDisk: true},
		{name: "same-name mailbox", mailboxURL: "imap://workspace/Brouillons"},
		{name: "missing hierarchy", mailboxURL: "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", hierarchyErr: &ae.Error{Code: -1708, Message: "container property unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeDraftListFixture()
			f.hierarchyErr = tc.hierarchyErr
			f.topLevelWithoutAccountContainer = tc.topLevelWithoutAccountContainer
			client := f.client(t)
			draftDiskFixture(t, tc.mailboxURL, 19, cachedBody)
			drafts, err := client.ListDrafts("Workspace", 1)
			if err != nil || len(drafts) != 1 {
				t.Fatalf("scoped listing = %+v, %v", drafts, err)
			}
			draft := drafts[0]
			if draft.ID != "19" || draft.Account != "Workspace" || draft.Mailbox != "Brouillons" || draft.Subject != "draft 19" || draft.ContentError != "" {
				t.Fatalf("unexpected draft metadata: %+v", draft)
			}
			if tc.wantDisk {
				if draft.Content != "cached body" || draft.ContentSource != BodySourceDisk || draft.LinkStatus == nil || !draft.LinkStatus.Complete || len(draft.Links) != 1 || len(f.contentReads) != 0 {
					t.Fatalf("disk draft = %+v, live content reads = %v", draft, f.contentReads)
				}
			} else if draft.Content != "body 19" || draft.ContentSource != BodySourceMail || !reflect.DeepEqual(f.contentReads, []int64{19}) {
				t.Fatalf("live fallback draft = %+v, live content reads = %v", draft, f.contentReads)
			}
		})
	}
}

func TestNativeDraftListMailFallbackKeepsDiskLinks(t *testing.T) {
	f := newNativeDraftListFixture()
	f.liveBody = "Mail body https://example.test/live"
	client := f.client(t)
	// The HTML link is available on disk even when an invalid recipient header
	// requires a live body read to complete the output.
	draftDiskFixture(t, "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", 19,
		"To: <broken>\nContent-Type: text/html\n\n<p><a href=\"https://example.test/cached\">cached link</a></p>")
	drafts, err := client.ListDrafts("Workspace", 1)
	if err != nil || len(drafts) != 1 {
		t.Fatalf("scoped listing = %+v, %v", drafts, err)
	}
	draft := drafts[0]
	if draft.Content != f.liveBody || draft.ContentSource != BodySourceMail || draft.ContentError != "" || draft.LinkStatus == nil || draft.LinkStatus.Complete || draft.LinkStatus.Source != "disk" {
		t.Fatalf("wrong live fallback with disk diagnostics: %+v", draft)
	}
	if len(draft.Links) != 2 || draft.Links[0].URL != "https://example.test/cached" || draft.Links[1].URL != "https://example.test/live" {
		t.Fatalf("wrong fallback links: %+v", draft.Links)
	}
}

func TestNativeDraftListContentReadDoesNotPublishDeletedDraftBody(t *testing.T) {
	f := newNativeDraftListFixture()
	f.deleteOnRead = 19
	drafts, err := f.client(t).ListDrafts("Workspace", 0)
	if err != nil || len(drafts) != 2 {
		t.Fatalf("listing after optional content failure = %+v, %v", drafts, err)
	}
	if drafts[0].ID != "19" || drafts[0].Content != "" || drafts[0].ContentSource != "" || drafts[0].ContentError == "" || drafts[1].ID != "11" || drafts[1].Content != "body 11" {
		t.Fatalf("wrong partial content result: %+v", drafts)
	}
}

func TestNativeDraftListDoesNotReadBodyAfterDraftMoves(t *testing.T) {
	f := newNativeDraftListFixture()
	f.movedDraftID = 19
	drafts, err := f.client(t).ListDrafts("Workspace", 1)
	if err != nil || len(drafts) != 1 {
		t.Fatalf("listing after a draft moved = %+v, %v", drafts, err)
	}
	if drafts[0].ID != "19" || drafts[0].Content != "" || drafts[0].ContentSource != "" || drafts[0].ContentError == "" {
		t.Fatalf("wrong metadata after a draft moved: %+v", drafts[0])
	}
	if len(f.contentReads) != 0 {
		t.Fatalf("content was requested after the draft moved: %v", f.contentReads)
	}
}

func TestNativeDraftListDoesNotExposeCachedBodyAfterDraftLeavesRole(t *testing.T) {
	const cachedBody = "Content-Type: text/html\n\n<p><a href=\"https://example.test/cached\">cached body</a></p>"
	for _, tc := range []struct {
		name      string
		configure func(*nativeDraftListFixture)
		partial   bool
	}{
		{name: "complete cache after move", configure: func(f *nativeDraftListFixture) { f.movedDraftID = 19 }},
		{name: "partial cache after move", configure: func(f *nativeDraftListFixture) { f.movedDraftID = 19 }, partial: true},
		{name: "complete cache after delete", configure: func(f *nativeDraftListFixture) { f.deleteDuringHierarchy = 19 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeDraftListFixture()
			tc.configure(f)
			client := f.client(t)
			mime := cachedBody
			if tc.partial {
				mime = "To: <broken>\n" + mime
			}
			draftDiskFixture(t, "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", 19, mime)
			drafts, err := client.ListDrafts("Workspace", 1)
			if err != nil || len(drafts) != 1 {
				t.Fatalf("listing after the draft changed = %+v, %v", drafts, err)
			}
			draft := drafts[0]
			if draft.ID != "19" || draft.ContentError == "" || draft.Content != "" || draft.ContentSource != "" || draft.BodyDiagnostics != nil || len(draft.Links) != 0 || draft.LinkStatus != nil && draft.LinkStatus.Source == "disk" {
				t.Fatalf("cached draft content escaped live scope check: %+v", draft)
			}
			if len(f.contentReads) != 0 {
				t.Fatalf("live content was requested after the draft changed: %v", f.contentReads)
			}
		})
	}
}

func TestNativeDraftListAdoptsCacheBeforeOptionalMailRender(t *testing.T) {
	f := newNativeDraftListFixture()
	client := f.client(t)
	draftDiskFixture(t, "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", 11, "Content-Type: text/plain\n\ncached older draft")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := client.shared.nativeSender
	client.shared.nativeSender = func(ctx context.Context, event ae.Event) (ae.Value, ae.Stats, error) {
		if descriptorProperty(event.Params["----"]) == "ctnt" {
			cancel()
			return ae.Value{}, ae.Stats{}, ctx.Err()
		}
		return sender(ctx, event)
	}
	drafts, err := client.WithContext(ctx).ListDrafts("Workspace", 2)
	if err != nil || len(drafts) != 2 {
		t.Fatalf("listing after optional content cancellation = %+v, %v", drafts, err)
	}
	if drafts[0].ID != "19" || drafts[0].ContentError == "" || drafts[1].ID != "11" || drafts[1].Content != "cached older draft" || drafts[1].ContentSource != BodySourceDisk {
		t.Fatalf("complete cache was lost when a live render failed: %+v", drafts)
	}
}

func TestNativeDraftListReportsSkippedBodiesAfterBudgetExpires(t *testing.T) {
	for _, validateCache := range []bool{false, true} {
		name := "Mail render"
		if validateCache {
			name = "cache validation"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("MAIL_APP_CLI_CONTENT_TIMEOUT", "1")
			f := newNativeDraftListFixture()
			client := f.client(t)
			if validateCache {
				draftDiskFixture(t, "imap://workspace/%5BGoogle%20Mail%5D/Brouillons", 19, "Content-Type: text/plain\n\ncached draft")
			}
			var rendered []int64
			sender := client.shared.nativeSender
			client.shared.nativeSender = func(ctx context.Context, event ae.Event) (ae.Value, ae.Stats, error) {
				property := event.Params["----"]
				message := property.Fields["from"]
				if !validateCache && descriptorProperty(property) == "ctnt" {
					id := message.Fields["seld"].Number
					rendered = append(rendered, id)
					if id == 19 {
						<-ctx.Done()
						return ae.Value{}, ae.Stats{}, ctx.Err()
					}
					return ae.String(""), ae.Stats{}, nil
				}
				if validateCache && descriptorProperty(property) == "ID  " && descriptorClass(message) == "mssg" && message.Fields["form"].Code == "test" {
					<-ctx.Done()
					return ae.Value{}, ae.Stats{}, ctx.Err()
				}
				return sender(ctx, event)
			}

			drafts, err := client.ListDrafts("", 3)
			if err != nil || len(drafts) != 3 || drafts[0].ID != "22" || drafts[1].ID != "19" || drafts[2].ID != "11" {
				t.Fatalf("listing after content timeout = %+v, %v", drafts, err)
			}
			if !validateCache {
				if drafts[0].Content != "" || drafts[0].ContentSource != BodySourceMail || drafts[0].ContentError != "" || !reflect.DeepEqual(rendered, []int64{22, 19}) {
					t.Fatalf("empty body or render sequence changed: draft = %+v, rendered = %v", drafts[0], rendered)
				}
				drafts = drafts[1:]
			} else if len(f.contentReads) != 0 {
				t.Fatalf("Mail rendered after cache validation timed out: %v", f.contentReads)
			}
			for _, draft := range drafts {
				if draft.Content != "" || draft.ContentSource != "" || draft.ContentError != context.DeadlineExceeded.Error() {
					t.Errorf("draft %s missing timeout status: %+v", draft.ID, draft)
				}
			}
		})
	}
}
