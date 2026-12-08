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
	accounts     []ae.Value
	roles        []ae.Value
	roleRows     [][]nativeDraftListRow
	subjectReads []int64
	contentReads []int64
	deleteOnRead int64
	movedDraftID int64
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
	}

	property := descriptorProperty(ref)
	container := ref.Fields["from"]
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
		}
	}
	for i, role := range f.roles {
		if reflect.DeepEqual(role, container) {
			switch property {
			case "pnam":
				return role.Fields["seld"], nil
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
		return ae.String(fmt.Sprintf("body %d", row.id)), nil
	}
	return ae.Value{}, fmt.Errorf("unexpected draft property %q", code)
}

func (f *nativeDraftListFixture) client() *Client {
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
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "lock"))
	f := newNativeDraftListFixture()
	client := f.client()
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

func TestNativeDraftListMissingOrAmbiguousScope(t *testing.T) {
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "lock"))
	f := newNativeDraftListFixture()
	client := f.client()
	_, err := client.ListDrafts("Unknown", 2)
	var missing *NotFoundError
	if !errors.As(err, &missing) || missing.Kind != "account" || missing.Name != "Unknown" {
		t.Fatalf("missing account = %v", err)
	}
	if drafts, err := client.ListDrafts("Without Drafts", 2); err != nil || len(drafts) != 0 {
		t.Fatalf("account without role = %+v, %v", drafts, err)
	}

	f.roles = append(f.roles, f.roles[0])
	if _, err := client.ListDrafts("Workspace", 2); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("ambiguous role = %v", err)
	}
}

func TestNativeDraftListContentReadDoesNotPublishDeletedDraftBody(t *testing.T) {
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "lock"))
	f := newNativeDraftListFixture()
	f.deleteOnRead = 19
	drafts, err := f.client().ListDrafts("Workspace", 0)
	if err != nil || len(drafts) != 2 {
		t.Fatalf("listing after optional content failure = %+v, %v", drafts, err)
	}
	if drafts[0].ID != "19" || drafts[0].Content != "" || drafts[0].ContentSource != "" || drafts[0].ContentError == "" || drafts[1].ID != "11" || drafts[1].Content != "body 11" {
		t.Fatalf("wrong partial content result: %+v", drafts)
	}
}

func TestNativeDraftListDoesNotReadBodyAfterDraftMoves(t *testing.T) {
	t.Setenv("MAIL_APP_CLI_AUTOMATION_LOCK_PATH", filepath.Join(t.TempDir(), "lock"))
	f := newNativeDraftListFixture()
	f.movedDraftID = 19
	drafts, err := f.client().ListDrafts("Workspace", 1)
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
