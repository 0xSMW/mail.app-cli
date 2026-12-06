package mail

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadRelocationReceiptFormatsAndRefusals(t *testing.T) {
	item := verificationItem()
	item.Status, item.MarkedRead = "succeeded", true
	receipt := BatchResult{Action: "archive", Items: []BatchItem{item}}
	raw, _ := json.Marshal(receipt)
	envelope, _ := json.Marshal(map[string]any{"ok": false, "data": receipt})
	started, _ := json.Marshal(map[string]any{"event": "started", "action": "archive", "markReadBefore": true})
	event, _ := json.Marshal(map[string]any{"event": "mutation_succeeded", "item": item})
	for name, data := range map[string][]byte{"raw": raw, "envelope": envelope, "interrupted-journal": append(append(started, '\n'), event...)} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "receipt")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := ReadRelocationReceipt(path)
			if err != nil || len(got.Items) != 1 || !got.MarkReadRequested {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
	for name, value := range map[string]BatchResult{"dry": {Action: "archive", DryRun: true, Items: []BatchItem{item}}, "wrong-action": {Action: "flag", Items: []BatchItem{item}}, "no-identity": {Action: "archive", Items: []BatchItem{{Status: "succeeded"}}}} {
		t.Run(name, func(t *testing.T) {
			data, _ := json.Marshal(value)
			path := filepath.Join(t.TempDir(), "receipt")
			os.WriteFile(path, data, 0600)
			if _, err := ReadRelocationReceipt(path); err == nil {
				t.Fatal("accepted unsafe receipt")
			}
		})
	}
}

func TestReadRelocationReceiptCrashAfterMutationStartedIsUnknown(t *testing.T) {
	item := verificationItem()
	item.Status = ""
	started, _ := json.Marshal(map[string]any{"event": "started", "action": "archive", "matched": 1})
	applying, _ := json.Marshal(map[string]any{"event": "mutation_started", "item": item})
	path := filepath.Join(t.TempDir(), "interrupted.jsonl")
	if err := os.WriteFile(path, append(append(started, '\n'), applying...), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRelocationReceipt(path)
	if err != nil || len(got.Items) != 1 || got.Items[0].Status != "unknown" || got.Attempted != 1 || got.Failed != 1 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestReconcileMixedReceiptWithUncertainMarkRead(t *testing.T) {
	moved := verificationItem()
	moved.Status, moved.TargetMailbox, moved.MarkedRead = "succeeded", "Archive", true
	pending := moved
	pending.ID, pending.Identity.Subject = "102", "near subject"
	pending.Status, pending.UnknownPhase, pending.MarkedRead = "unknown", "mark_read", false
	receipt := BatchResult{Action: "move", Matched: 2, Attempted: 2, Succeeded: 1, Failed: 1, MarkReadRequested: true, Items: []BatchItem{moved, pending}}
	for _, format := range []string{"memory", "raw", "envelope", "interrupted journal", "legacy journal with result", "journal result missing pending mark", "legacy terminal after mark record sync failed"} {
		t.Run(format, func(t *testing.T) {
			client, queryLog := snapshotSQLiteFixture(t, `
insert into mailboxes(rowid,url) values (1,'ews://ABC/INBOX'),(2,'ews://ABC/Archive');
insert into messages(rowid,mailbox,subject,sender,date_sent,size,read,deleted) values
 (205,2,1,1,1787961600,42,1,0),(206,2,2,1,1787961600,42,1,0);
`)
			previousBackoff := verificationBackoff
			verificationBackoff = []time.Duration{0}
			t.Cleanup(func() { verificationBackoff = previousBackoff })
			input := receipt
			switch format {
			case "memory":
			case "raw", "envelope":
				var value any = receipt
				if format == "envelope" {
					value = map[string]any{"ok": false, "data": receipt}
				}
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(t.TempDir(), "receipt.json")
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				input, err = ReadRelocationReceipt(path)
				if err != nil {
					t.Fatal(err)
				}
			default:
				started := pending
				started.Status, started.UnknownPhase = "", ""
				events := []map[string]any{
					{"event": "started", "action": "move", "matched": 2, "markReadBefore": true},
					{"event": "mutation_succeeded", "item": moved},
					{"event": "mark_read_started", "item": started},
				}
				if format == "legacy journal with result" {
					unknown := pending
					unknown.UnknownPhase, unknown.Error = "", "timeout"
					legacy := receipt
					legacy.Items = []BatchItem{moved, unknown}
					events = append(events,
						map[string]any{"event": "mark_read_failed", "item": unknown},
						map[string]any{"event": "interrupted", "result": legacy},
					)
				}
				if format == "journal result missing pending mark" {
					incomplete := receipt
					incomplete.Items, incomplete.Failed = []BatchItem{moved}, 0
					events = append(events, map[string]any{"event": "interrupted", "result": incomplete})
				}
				if format == "legacy terminal after mark record sync failed" {
					marked := started
					marked.MarkedRead = true
					unknown := pending
					unknown.MarkedRead, unknown.UnknownPhase = true, ""
					legacy := receipt
					legacy.Items = []BatchItem{moved, unknown}
					events = append(events,
						map[string]any{"event": "mark_read_succeeded", "item": marked},
						map[string]any{"event": "interrupted", "result": legacy},
					)
				}
				var err error
				input, err = ReadRelocationReceipt(writeRecoveryJournal(t, events))
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(input.Items) != 2 || input.Items[1].UnknownPhase != "mark_read" || input.Items[1].Status != "unknown" {
				t.Fatalf("pending mark was lost: %+v", input)
			}
			got, err := ReconcileMutations(client, BatchOptions{}, input)
			var failed *BatchFailedError
			if !errors.As(err, &failed) || failed.Unverified != 1 || got.Unverified != 1 || got.Succeeded != 1 || got.Failed != 1 {
				t.Fatalf("result=%+v err=%v", got, err)
			}
			if !strings.Contains(err.Error(), "reconciliation left 1 message unverified") || !strings.Contains(err.Error(), "uncertain mark-read phase") {
				t.Fatalf("unexpected reconciliation error: %v", err)
			}
			first, second := got.Items[0], got.Items[1]
			if first.Status != "succeeded" || first.VerifyStatus != "confirmed_destination" || first.Observed == nil || !first.Observed.DestinationPresent {
				t.Fatalf("earlier move was not verified: %+v", first)
			}
			if second.Status != "unknown" || second.UnknownPhase != "mark_read" || second.VerifyStatus != "mark_read_unverified" || !strings.Contains(second.VerifyError, "uncertain mark-read phase") || second.Observed != nil {
				t.Fatalf("pending mark was treated as a move: %+v", second)
			}
			query, err := os.ReadFile(queryLog)
			if err != nil || strings.Contains(string(query), "near subject") {
				t.Fatalf("reconciliation queried the pending mark identity: %s, %v", query, err)
			}
		})
	}
}

func TestReconcileRejectsNoEligibleReceiptBeforeReads(t *testing.T) {
	for _, items := range [][]BatchItem{nil, {{Status: "failed"}}, {{Status: "skipped"}}} {
		if _, err := ReconcileMutations(NewClient(), BatchOptions{}, BatchResult{Action: "archive", Items: items}); err == nil {
			t.Fatal("accepted receipt with no eligible observations")
		}
	}
}

func TestReadDeleteReceiptPreservesPinnedTrashAndUnknownMutation(t *testing.T) {
	item := verificationItem()
	item.Status, item.SourceMailbox, item.TargetMailbox, item.MarkedRead = "succeeded", "INBOX", "Deleted Items", true
	receipt := BatchResult{Action: "delete", MarkReadRequested: true, Attempted: 1, Succeeded: 1, Items: []BatchItem{item}}
	raw, _ := json.Marshal(receipt)
	envelope, _ := json.Marshal(map[string]any{"ok": true, "data": receipt})
	started, _ := json.Marshal(map[string]any{"event": "started", "action": "delete", "matched": 1, "markReadBefore": true})
	applying, _ := json.Marshal(map[string]any{"event": "mutation_started", "item": item})
	for name, data := range map[string][]byte{"raw": raw, "envelope": envelope, "uncertain-journal": append(append(started, '\n'), applying...)} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "receipt.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := ReadRelocationReceipt(path)
			if err != nil || got.Action != "delete" || !got.MarkReadRequested || len(got.Items) != 1 || got.Items[0].TargetMailbox != "Deleted Items" || !got.Items[0].Identity.valid() {
				t.Fatalf("receipt=%+v err=%v", got, err)
			}
			if name == "uncertain-journal" && got.Items[0].Status != "unknown" {
				t.Fatalf("unknown application lost: %+v", got)
			}
		})
	}
	for name, invalid := range map[string]BatchItem{"no-pinned-trash": {ID: "101", Account: "Work", SourceMailbox: "INBOX", Status: "succeeded", Identity: item.Identity}, "no-identity": {ID: "101", Account: "Work", SourceMailbox: "INBOX", TargetMailbox: "Deleted Items", Status: "succeeded"}} {
		t.Run(name, func(t *testing.T) {
			data, _ := json.Marshal(BatchResult{Action: "delete", Items: []BatchItem{invalid}})
			path := filepath.Join(t.TempDir(), "receipt.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadRelocationReceipt(path); err == nil {
				t.Fatal("accepted legacy delete receipt without recoverable destination evidence")
			}
		})
	}
}
