package mail

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMessageMarshalJSONLinkInventory(t *testing.T) {
	link := MessageLink{URL: "https://example.test/"}
	for _, tt := range []struct {
		name    string
		message Message
		want    string
	}{
		{"complete nil links", Message{LinkStatus: &LinkExtractionStatus{Complete: true}}, "[]"},
		{"complete empty links", Message{LinkStatus: &LinkExtractionStatus{Complete: true}, Links: []MessageLink{}}, "[]"},
		{"incomplete nil links", Message{LinkStatus: &LinkExtractionStatus{}}, "[]"},
		{"incomplete empty links", Message{LinkStatus: &LinkExtractionStatus{}, Links: []MessageLink{}}, "[]"},
		{"populated links", Message{LinkStatus: &LinkExtractionStatus{Complete: true}, Links: []MessageLink{link}}, "populated"},
		{"uninspected metadata", Message{}, ""},
		{"uninspected empty links", Message{Links: []MessageLink{}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			encoded, err := json.Marshal(tt.message)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			want := tt.want
			if want == "populated" {
				data, err := json.Marshal([]MessageLink{link})
				if err != nil {
					t.Fatal(err)
				}
				want = string(data)
			}
			if got := string(fields["links"]); got != want {
				t.Errorf("links = %q, want %q", got, want)
			}
			for _, field := range []string{"toRecipients", "ccRecipients", "bccRecipients"} {
				if got := string(fields[field]); got != "[]" {
					t.Errorf("%s = %q, want []", field, got)
				}
			}
			var decoded Message
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded.LinkStatus, tt.message.LinkStatus) {
				t.Errorf("link status changed: got %+v, want %+v", decoded.LinkStatus, tt.message.LinkStatus)
			}
			if len(tt.message.Links) > 0 && !reflect.DeepEqual(decoded.Links, tt.message.Links) {
				t.Errorf("links changed: got %+v, want %+v", decoded.Links, tt.message.Links)
			}
		})
	}
}

func TestMessageMarshalOmitsUninspectedRecipientStatus(t *testing.T) {
	// Older cache/journal entries have arrays but no recipient evidence status.
	var cached Message
	if err := json.Unmarshal([]byte(`{"id":"42","toRecipients":[],"ccRecipients":[],"bccRecipients":[]}`), &cached); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cached)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["recipientStatus"]; ok {
		t.Fatalf("uninspected message emitted recipientStatus: %s", encoded)
	}
	for _, field := range []string{"toRecipients", "ccRecipients", "bccRecipients"} {
		if got := string(fields[field]); got != "[]" {
			t.Errorf("%s = %q, want []", field, got)
		}
	}
	var observed Message
	if err := json.Unmarshal(encoded, &observed); err != nil {
		t.Fatal(err)
	}
	for _, field := range recipientFields(&observed) {
		if *field.status != (RecipientFieldStatus{}) || len(*field.values) != 0 {
			t.Fatalf("old empty arrays became recipient evidence: %s: %+v", field.name, *field.status)
		}
	}
}

func TestMessageMarshalIncludesInspectedRecipientFields(t *testing.T) {
	message := Message{
		ToRecipients: []string{"target@example.test"},
		DeliveredTo:  []string{"delivery@example.test"},
		OriginalTo:   []string{"original@example.test"},
		RecipientStatus: RecipientStatus{
			To:          RecipientFieldStatus{State: "available", Source: "disk"},
			Cc:          RecipientFieldStatus{State: "unavailable", Error: "malformed field"},
			DeliveredTo: RecipientFieldStatus{State: "available", Source: "disk"},
			OriginalTo:  RecipientFieldStatus{State: "available", Source: "mail"},
		},
		LinkStatus: &LinkExtractionStatus{Complete: true},
	}
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := message.RecipientStatus
	want.Bcc.State = "not-requested"
	if got.RecipientStatus != want {
		t.Errorf("status = %+v, want %+v", got.RecipientStatus, want)
	}
	if !reflect.DeepEqual(got.DeliveredTo, message.DeliveredTo) || !reflect.DeepEqual(got.OriginalTo, message.OriginalTo) {
		t.Errorf("delivery addresses = %v, %v", got.DeliveredTo, got.OriginalTo)
	}
	if got.CcRecipients == nil || got.BccRecipients == nil || got.Links == nil {
		t.Errorf("empty recipient and link inventories must remain arrays: %s", data)
	}
}
