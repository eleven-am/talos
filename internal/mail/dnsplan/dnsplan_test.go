package dnsplan

import (
	"errors"
	"reflect"
	"testing"
)

var (
	mx    = Record{Type: "MX", Name: "mail.app.maix.ovh", Content: "feedback-smtp.eu-west-3.amazonses.com", Priority: 10}
	dkim  = Record{Type: "TXT", Name: "usesend._domainkey.app.maix.ovh", Content: "p=KEY"}
	spf   = Record{Type: "TXT", Name: "mail.app.maix.ovh", Content: "v=spf1 include:amazonses.com ~all"}
	dmarc = Record{Type: "TXT", Name: "_dmarc.maix.ovh", Content: "v=DMARC1; p=none;"}
)

func existing(records ...Record) []Existing {
	out := make([]Existing, len(records))
	for i, r := range records {
		out[i] = Existing{ID: string(rune('a' + i)), Record: r}
	}
	return out
}

func requireConflict(t *testing.T, err error) {
	t.Helper()
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected ConflictError, got %v", err)
	}
}

func TestEmptyZoneCreatesEveryRecord(t *testing.T) {
	plan, err := Build([]Record{mx, dkim, spf, dmarc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.ToCreate, []Record{mx, dkim, spf, dmarc}) {
		t.Fatalf("to create = %v", plan.ToCreate)
	}
}

func TestIdenticalRecordsAreKept(t *testing.T) {
	plan, err := Build([]Record{mx, dkim, spf}, map[string][]Existing{
		mx.Name:   existing(mx, spf),
		dkim.Name: existing(dkim),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ToCreate) != 0 || !reflect.DeepEqual(plan.AlreadyPresent, []Record{mx, dkim, spf}) {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestInheritedDMARCWithAnotherPolicyIsKept(t *testing.T) {
	strict := Record{Type: "TXT", Name: dmarc.Name, Content: "v=DMARC1; p=reject;"}
	plan, err := Build([]Record{dmarc}, map[string][]Existing{dmarc.Name: existing(strict)})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ToCreate) != 0 || !reflect.DeepEqual(plan.AlreadyPresent, []Record{strict}) {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestForeignMXStopsTheRun(t *testing.T) {
	foreign := Record{Type: "MX", Name: mx.Name, Content: "inbound.example.net", Priority: 10}
	_, err := Build([]Record{mx}, map[string][]Existing{mx.Name: existing(foreign)})
	requireConflict(t, err)
}

func TestStaleDKIMKeyStopsTheRun(t *testing.T) {
	stale := Record{Type: "TXT", Name: dkim.Name, Content: "p=OLD"}
	_, err := Build([]Record{dkim}, map[string][]Existing{dkim.Name: existing(stale)})
	requireConflict(t, err)
}

func TestHandWrittenDKIMWithVersionTagStopsTheRun(t *testing.T) {
	stale := Record{Type: "TXT", Name: dkim.Name, Content: "v=DKIM1; k=rsa; p=OLD"}
	_, err := Build([]Record{dkim}, map[string][]Existing{dkim.Name: existing(stale)})
	requireConflict(t, err)
}

func TestChunkedCloudflareTXTMatchesTheJoinedValue(t *testing.T) {
	if got := Unquote(`"p=AAA" "BBB"`); got != "p=AAABBB" {
		t.Fatalf("chunked = %q", got)
	}
	if got := Unquote("p=AAA"); got != "p=AAA" {
		t.Fatalf("plain = %q", got)
	}
}

func TestUnrelatedTXTAtTheSameNameIsNotAConflict(t *testing.T) {
	verification := Record{Type: "TXT", Name: spf.Name, Content: "google-site-verification=abc"}
	plan, err := Build([]Record{spf}, map[string][]Existing{spf.Name: existing(verification)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.ToCreate, []Record{spf}) {
		t.Fatalf("to create = %v", plan.ToCreate)
	}
}

func TestOwnedForRemovalNeverIncludesDMARC(t *testing.T) {
	if got := OwnedForRemoval([]Record{mx, dkim, spf, dmarc}); !reflect.DeepEqual(got, []Record{mx, dkim, spf}) {
		t.Fatalf("owned = %v", got)
	}
}
