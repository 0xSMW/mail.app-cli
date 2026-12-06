package mail

import (
	"testing"
	"time"

	"github.com/0xSMW/mail.app-cli/v3/internal/appleevents"
)

func TestRecipientContentLegacyUsesPhysicalNestedMailbox(t *testing.T) {
	c, _ := recipientLegacyClient(t, "nested content")
	selected := SearchMailbox{Account: "Work", Mailbox: "Clients/Projects"}
	other := SearchMailbox{Account: "Work", Mailbox: "Internal/Projects"}
	c = c.withRecipientQueryPhysicalScopes(recipientQueryPhysicalScopes{selected: {}, other: {}})

	bodies, err := c.getMessageContentBatch(selected.Account, selected.Mailbox, []string{"42"}, time.Second)
	if err != nil || bodies["42"] != "Nested body" {
		t.Fatalf("nested content: %v, %v", bodies, err)
	}
	bodies, err = c.getMessageContentBatch(other.Account, other.Mailbox, []string{"42"}, time.Second)
	if err == nil || len(bodies) != 0 {
		t.Fatalf("sibling content: %v, %v", bodies, err)
	}
}

func TestRecipientContentNativeDoesNotRedirectPhysicalArchive(t *testing.T) {
	f := newNativeReadFixture()
	f.messages["mbxp:archive"] = f.messages["mbxp:inbox"]
	f.boxes["mact:a"] = append(f.boxes["mact:a"], fixtureRef("mbxp", "physical-archive"))
	f.properties["mbxp:physical-archive"] = map[string]appleevents.Value{
		"pnam": appleevents.String("Archive"),
		"mact": fixtureRef("mact", "a"),
	}
	c := fixtureClient(t, f)
	scope := SearchMailbox{Account: "Personal", Mailbox: "Archive"}
	bodies, err := c.getMessageContentBatch(scope.Account, scope.Mailbox, []string{"42"}, time.Second)
	if err != nil || bodies["42"] != "Body" {
		t.Fatalf("unfiltered Archive alias: %v, %v", bodies, err)
	}

	c = c.withRecipientQueryPhysicalScopes(recipientQueryPhysicalScopes{scope: {}})
	bodies, err = c.getMessageContentBatch(scope.Account, scope.Mailbox, []string{"42"}, time.Second)
	if err == nil || len(bodies) != 0 {
		t.Fatalf("physical Archive redirected to All Mail: %v, %v", bodies, err)
	}
}
