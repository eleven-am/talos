package provisioner

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/eleven-am/talos/internal/mail/cloudflare"
	"github.com/eleven-am/talos/internal/mail/dnsplan"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

const zoneName = "maix.ovh"

var (
	mx    = dnsplan.Record{Type: "MX", Name: "mail.app.maix.ovh", Content: "feedback-smtp.eu-west-3.amazonses.com", Priority: 10}
	dkim  = dnsplan.Record{Type: "TXT", Name: "usesend._domainkey.app.maix.ovh", Content: "p=KEY"}
	spf   = dnsplan.Record{Type: "TXT", Name: "mail.app.maix.ovh", Content: "v=spf1 include:amazonses.com ~all"}
	dmarc = dnsplan.Record{Type: "TXT", Name: "_dmarc.maix.ovh", Content: "v=DMARC1; p=none;"}
)

func useSendDomain(name string) usesend.Domain {
	return usesend.Domain{ID: 7, Name: name, Status: usesend.StatusNotStarted, DNSRecords: []usesend.DNSRecord{
		{Type: "MX", Name: "mail.app", Value: "feedback-smtp.eu-west-3.amazonses.com", Priority: "10"},
		{Type: "TXT", Name: "usesend._domainkey.app", Value: "p=KEY"},
		{Type: "TXT", Name: "mail.app", Value: "v=spf1 include:amazonses.com ~all"},
		{Type: "TXT", Name: "_dmarc", Value: "v=DMARC1; p=none;"},
	}}
}

type fakeUseSend struct {
	domains     map[int]*usesend.Domain
	statuses    []usesend.Status
	verifyCalls int
}

func newFakeUseSend(statuses ...usesend.Status) *fakeUseSend {
	return &fakeUseSend{domains: map[int]*usesend.Domain{}, statuses: statuses}
}

func (f *fakeUseSend) FindDomain(_ context.Context, name string) (*usesend.Domain, error) {
	for _, d := range f.domains {
		if d.Name == name {
			return d, nil
		}
	}
	return nil, nil
}

func (f *fakeUseSend) CreateDomain(_ context.Context, name string) (*usesend.Domain, error) {
	d := useSendDomain(name)
	f.domains[d.ID] = &d
	return &d, nil
}

func (f *fakeUseSend) GetDomain(_ context.Context, id int) (*usesend.Domain, error) {
	d, ok := f.domains[id]
	if !ok {
		return nil, &usesend.APIError{Code: 404}
	}
	if f.verifyCalls > 0 && len(f.statuses) > 0 {
		d.Status, f.statuses = f.statuses[0], f.statuses[1:]
	}
	copied := *d
	return &copied, nil
}

func (f *fakeUseSend) VerifyDomain(context.Context, int) error {
	f.verifyCalls++
	return nil
}

func (f *fakeUseSend) DeleteDomain(_ context.Context, id int) error {
	delete(f.domains, id)
	return nil
}

type fakeDNS struct {
	records map[string]dnsplan.Record
	nextID  int
}

func newFakeDNS(records ...dnsplan.Record) *fakeDNS {
	f := &fakeDNS{records: map[string]dnsplan.Record{}}
	for _, r := range records {
		f.add(r)
	}
	return f
}

func (f *fakeDNS) add(record dnsplan.Record) {
	f.nextID++
	f.records[fmt.Sprint(f.nextID)] = record
}

func (f *fakeDNS) values() []dnsplan.Record {
	var out []dnsplan.Record
	for i := 1; i <= f.nextID; i++ {
		if r, ok := f.records[fmt.Sprint(i)]; ok {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeDNS) ZoneFor(context.Context, string) (cloudflare.Zone, error) {
	return cloudflare.Zone{ID: "zone", Name: zoneName}, nil
}

func (f *fakeDNS) Records(_ context.Context, _ cloudflare.Zone, name string) ([]dnsplan.Existing, error) {
	var out []dnsplan.Existing
	for i := 1; i <= f.nextID; i++ {
		id := fmt.Sprint(i)
		if r, ok := f.records[id]; ok && r.Name == name {
			out = append(out, dnsplan.Existing{ID: id, Record: r})
		}
	}
	return out, nil
}

func (f *fakeDNS) Create(_ context.Context, _ cloudflare.Zone, record dnsplan.Record) error {
	f.add(record)
	return nil
}

func (f *fakeDNS) Delete(_ context.Context, _ cloudflare.Zone, id string) error {
	delete(f.records, id)
	return nil
}

func newProvisioner(u *fakeUseSend, d *fakeDNS) *Provisioner {
	p := New(u, d)
	p.sleep = func(context.Context, time.Duration) error { return nil }
	return p
}

func sameRecords(t *testing.T, got, want []dnsplan.Record) {
	t.Helper()
	count := func(rs []dnsplan.Record) map[dnsplan.Record]int {
		m := map[dnsplan.Record]int{}
		for _, r := range rs {
			m[r]++
		}
		return m
	}
	if !reflect.DeepEqual(count(got), count(want)) {
		t.Fatalf("records = %v, want %v", got, want)
	}
}

func TestRequiredRecordsAreMadeAbsoluteAgainstTheZone(t *testing.T) {
	got, err := useSendDomain("app.maix.ovh").RequiredRecords(zoneName)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []dnsplan.Record{mx, dkim, spf, dmarc}) {
		t.Fatalf("required = %v", got)
	}
}

func TestEnsurePublishesRecordsAndVerifyAndWaitSucceeds(t *testing.T) {
	u, d := newFakeUseSend(usesend.StatusPending, usesend.StatusSuccess), newFakeDNS(dmarc)
	p := newProvisioner(u, d)
	ensured, err := p.Ensure(context.Background(), "app.maix.ovh")
	if err != nil {
		t.Fatal(err)
	}
	sameRecords(t, ensured.Created, []dnsplan.Record{mx, dkim, spf})
	sameRecords(t, d.values(), []dnsplan.Record{dmarc, mx, dkim, spf})
	result, err := p.VerifyAndWait(context.Background(), ensured.Domain.ID, time.Second, time.Hour)
	if err != nil || result != Verified || u.verifyCalls != 1 {
		t.Fatalf("result=%v err=%v verifyCalls=%d", result, err, u.verifyCalls)
	}
}

func TestVerifyAndWaitReportsFailedVerification(t *testing.T) {
	u := newFakeUseSend(usesend.StatusPending, usesend.StatusFailed)
	p := newProvisioner(u, newFakeDNS())
	ensured, _ := p.Ensure(context.Background(), "app.maix.ovh")
	if result, _ := p.VerifyAndWait(context.Background(), ensured.Domain.ID, time.Second, time.Hour); result != VerificationFailed {
		t.Fatalf("result = %v", result)
	}
}

func TestStaleFailedStatusOnFirstPollDoesNotEndVerification(t *testing.T) {
	u := newFakeUseSend(usesend.StatusFailed, usesend.StatusPending, usesend.StatusSuccess)
	p := newProvisioner(u, newFakeDNS())
	ensured, _ := p.Ensure(context.Background(), "app.maix.ovh")
	if result, _ := p.VerifyAndWait(context.Background(), ensured.Domain.ID, time.Second, time.Hour); result != Verified {
		t.Fatalf("result = %v", result)
	}
}

func TestEnsureWithConflictChangesNoDNS(t *testing.T) {
	foreign := dnsplan.Record{Type: "MX", Name: mx.Name, Content: "inbound.example.net", Priority: 10}
	u, d := newFakeUseSend(), newFakeDNS(foreign)
	_, err := newProvisioner(u, d).Ensure(context.Background(), "app.maix.ovh")
	var conflict *dnsplan.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("err = %v", err)
	}
	sameRecords(t, d.values(), []dnsplan.Record{foreign})
	if u.verifyCalls != 0 {
		t.Fatalf("verify called %d times", u.verifyCalls)
	}
}

func TestRemoveDeletesDomainRecordsButKeepsSharedDMARC(t *testing.T) {
	u, d := newFakeUseSend(), newFakeDNS(mx, dkim, spf, dmarc)
	u.CreateDomain(context.Background(), "app.maix.ovh")
	removed, err := newProvisioner(u, d).Remove(context.Background(), "app.maix.ovh")
	if err != nil || !removed.Found {
		t.Fatalf("removed=%+v err=%v", removed, err)
	}
	sameRecords(t, d.values(), []dnsplan.Record{dmarc})
	if len(u.domains) != 0 {
		t.Fatalf("domains left: %v", u.domains)
	}
}

func TestRemoveKeepsRecordsThatAreNotUseSends(t *testing.T) {
	foreignMX := dnsplan.Record{Type: "MX", Name: mx.Name, Content: "inbound.example.net", Priority: 20}
	siteCheck := dnsplan.Record{Type: "TXT", Name: spf.Name, Content: "google-site-verification=abc"}
	u, d := newFakeUseSend(), newFakeDNS(mx, foreignMX, siteCheck, dkim, spf)
	u.CreateDomain(context.Background(), "app.maix.ovh")
	if _, err := newProvisioner(u, d).Remove(context.Background(), "app.maix.ovh"); err != nil {
		t.Fatal(err)
	}
	sameRecords(t, d.values(), []dnsplan.Record{foreignMX, siteCheck})
}

func TestRemoveWithoutUseSendDomainTouchesNoDNS(t *testing.T) {
	d := newFakeDNS(mx, dkim, spf)
	removed, err := newProvisioner(newFakeUseSend(), d).Remove(context.Background(), "app.maix.ovh")
	if err != nil || removed.Found {
		t.Fatalf("removed=%+v err=%v", removed, err)
	}
	sameRecords(t, d.values(), []dnsplan.Record{mx, dkim, spf})
}
