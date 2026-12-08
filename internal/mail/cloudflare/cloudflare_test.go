package cloudflare

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	cf "github.com/cloudflare/cloudflare-go/v7"
	"github.com/cloudflare/cloudflare-go/v7/option"

	"github.com/eleven-am/talos/internal/mail/dnsplan"
)

const recordsPage = `{"success":true,"errors":[],"messages":[],"result_info":{"page":1,"per_page":100,"count":3,"total_count":3,"total_pages":1},"result":[
{"id":"mx1","name":"mail.app.maix.ovh","type":"MX","content":"feedback-smtp.eu-west-3.amazonses.com","priority":10,"proxiable":false,"proxied":false,"ttl":1,"settings":{},"meta":{},"comment":null,"tags":[],"created_on":"2026-12-08T13:41:14Z","modified_on":"2026-12-08T13:41:14Z"},
{"id":"txt1","name":"mail.app.maix.ovh","type":"TXT","content":"\"v=spf1 include:amazonses.com ~all\"","proxiable":false,"proxied":false,"ttl":1,"settings":{},"meta":{},"comment":null,"tags":[],"created_on":"2026-12-08T13:41:14Z","modified_on":"2026-12-08T13:41:14Z"},
{"id":"a1","name":"mail.app.maix.ovh","type":"A","content":"192.0.2.1","proxiable":true,"proxied":false,"ttl":1,"settings":{},"meta":{},"comment":null,"tags":[],"created_on":"2026-12-08T13:41:14Z","modified_on":"2026-12-08T13:41:14Z"}
]}`

const emptyPage = `{"success":true,"errors":[],"messages":[],"result_info":{"page":2,"per_page":100,"count":0,"total_count":3,"total_pages":1},"result":[]}`

func TestRecordsReadsMXPriorityAndUnquotesTXT(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if page := r.URL.Query().Get("page"); page != "" && page != "1" {
			w.Write([]byte(emptyPage))
			return
		}
		w.Write([]byte(recordsPage))
	}))
	defer server.Close()
	client := &Client{api: cf.NewClient(option.WithAPIToken("test"), option.WithBaseURL(server.URL), option.WithMaxRetries(0))}

	got, err := client.Records(context.Background(), Zone{ID: "zone", Name: "maix.ovh"}, "mail.app.maix.ovh")
	if err != nil {
		t.Fatal(err)
	}
	want := []dnsplan.Existing{
		{ID: "mx1", Record: dnsplan.Record{Type: "MX", Name: "mail.app.maix.ovh", Content: "feedback-smtp.eu-west-3.amazonses.com", Priority: 10}},
		{ID: "txt1", Record: dnsplan.Record{Type: "TXT", Name: "mail.app.maix.ovh", Content: "v=spf1 include:amazonses.com ~all"}},
	}
	if len(got) != len(want) {
		t.Fatalf("records = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("record %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
