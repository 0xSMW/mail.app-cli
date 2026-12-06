package mail

import (
	"reflect"
	"testing"
)

func TestRecipientDiskBatchKeepsDuplicateIDsWithinEachScope(t *testing.T) {
	for _, test := range []struct {
		name, account, mailbox string
		rows                   []Message
		wantAvailable          []bool
	}{
		{"foreign account", "", "", []Message{{ID: "101", Account: "Work", Mailbox: "INBOX"}, {ID: "101", Account: "Other", Mailbox: "INBOX"}}, []bool{true, false}},
		{"unknown account before valid scope", "", "", []Message{{ID: "101", Account: "Missing", Mailbox: "INBOX"}, {ID: "101", Account: "Work", Mailbox: "INBOX"}}, []bool{false, true}},
		{"foreign mailbox", "", "", []Message{{ID: "101", Account: "Work", Mailbox: "INBOX"}, {ID: "101", Account: "Work", Mailbox: "邮件 café"}}, []bool{true, false}},
		{"valid labels", "", "", []Message{{ID: "101", Account: "Work", Mailbox: "INBOX"}, {ID: "101", Account: "Work", Mailbox: "All Mail"}}, []bool{true, true}},
		{"explicit scope overrides rows", "Work", "INBOX", []Message{{ID: "101", Account: "Other", Mailbox: "INBOX"}, {ID: "101", Account: "Work", Mailbox: "邮件 café"}}, []bool{true, true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _, events := localReadFixture(t)
			got := client.EnrichMessagesWithRecipients(test.account, test.mailbox, test.rows)
			for i, wantAvailable := range test.wantAvailable {
				if wantAvailable {
					if !got[i].RecipientStatus.complete() || got[i].RecipientStatus.To.Source != "disk" || !reflect.DeepEqual(got[i].ToRecipients, []string{"li@example.com", "cafe@example.com", "second@example.com"}) {
						t.Fatalf("valid row %d lost scoped cached evidence: %+v", i, got[i])
					}
					continue
				}
				for _, field := range recipientFields(&got[i]) {
					if len(*field.values) != 0 || field.status.State != "unavailable" || field.status.Error == "" {
						t.Fatalf("out-of-scope row %d acquired %s evidence from another row: %+v", i, field.name, got[i])
					}
				}
			}
			if test.wantAvailable[0] && test.wantAvailable[1] && events.Load() != 0 {
				t.Fatalf("fully cached scoped rows sent %d Mail events", events.Load())
			}
		})
	}
}

func TestRecipientIndexBatchKeepsDuplicateIDsWithinEachScope(t *testing.T) {
	for _, scope := range []SearchMailbox{{"Other", "INBOX"}, {"Work", "邮件 café"}, {"Missing", "INBOX"}} {
		t.Run(scope.Account+"/"+scope.Mailbox, func(t *testing.T) {
			client, _ := recipientIndexFixture(t, `
insert into addresses(ROWID,address,comment) values (201,'indexed@example.test','');
insert into recipients(message,address,type,position) values (105,201,0,0);`)
			got := client.enrichMessagesWithRecipients("", "", []Message{{ID: "105", Account: "Work", Mailbox: "INBOX"}, {ID: "105", Account: scope.Account, Mailbox: scope.Mailbox}}, "indexed@example.test")
			if !reflect.DeepEqual(got[0].ToRecipients, []string{"indexed@example.test"}) || got[0].RecipientStatus.To.State != "partial" || got[0].RecipientStatus.To.Source != "index" {
				t.Fatalf("valid row lost scoped index evidence: %+v", got[0])
			}
			for _, field := range recipientFields(&got[1]) {
				if len(*field.values) != 0 || field.status.State != "unavailable" {
					t.Fatalf("out-of-scope row acquired %s index evidence from another row: %+v", field.name, got[1])
				}
			}
		})
	}
}

func TestEnrichMessagesWithDiskRecipientsUsesOnlyCachedAccountIdentity(t *testing.T) {
	client, _, events := localReadFixture(t)
	input := []Message{{ID: "101"}, {ID: "105"}}
	withCache := client.EnrichMessagesWithDiskRecipients("Work", "INBOX", input)
	if !withCache[0].RecipientStatus.complete() || withCache[0].RecipientStatus.To.Source != "disk" || withCache[1].RecipientStatus.To.State != "unavailable" {
		t.Fatalf("disk-only enrichment did not preserve local evidence: %+v", withCache)
	}
	client.ResetAccountCache()
	withoutCache := client.EnrichMessagesWithDiskRecipients("Work", "INBOX", input)
	if withoutCache[0].RecipientStatus.To.State != "unavailable" || withoutCache[1].RecipientStatus.To.State != "unavailable" || events.Load() != 0 {
		t.Fatalf("disk-only enrichment speculated about account or went to Mail: %+v, events=%d", withoutCache, events.Load())
	}
}
