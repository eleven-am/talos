package provisioner

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/eleven-am/talos/internal/mail/cloudflare"
	"github.com/eleven-am/talos/internal/mail/dnsplan"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

type DomainAPI interface {
	FindDomain(ctx context.Context, name string) (*usesend.Domain, error)
	CreateDomain(ctx context.Context, name string) (*usesend.Domain, error)
	GetDomain(ctx context.Context, id int) (*usesend.Domain, error)
	VerifyDomain(ctx context.Context, id int) error
	DeleteDomain(ctx context.Context, id int) error
}

type DNSProvider interface {
	ZoneFor(ctx context.Context, domain string) (cloudflare.Zone, error)
	Records(ctx context.Context, zone cloudflare.Zone, name string) ([]dnsplan.Existing, error)
	Create(ctx context.Context, zone cloudflare.Zone, record dnsplan.Record) error
	Delete(ctx context.Context, zone cloudflare.Zone, recordID string) error
}

type Verification int

const (
	VerificationUnknown Verification = iota
	Verified
	VerificationFailed
	VerificationTimedOut
)

type Ensured struct {
	Domain  usesend.Domain
	Created []dnsplan.Record
	Kept    []dnsplan.Record
}

type Removed struct {
	Found   bool
	Domain  usesend.Domain
	Deleted []dnsplan.Record
}

type Provisioner struct {
	domains DomainAPI
	dns     DNSProvider
	sleep   func(context.Context, time.Duration) error
}

func New(domains DomainAPI, dns DNSProvider) *Provisioner {
	return &Provisioner{domains: domains, dns: dns, sleep: sleepContext}
}

func (p *Provisioner) Ensure(ctx context.Context, name string) (Ensured, error) {
	domain, err := p.findOrCreate(ctx, name)
	if err != nil {
		return Ensured{}, err
	}
	zone, required, err := p.requiredRecords(ctx, domain)
	if err != nil {
		return Ensured{}, err
	}
	existing, err := p.existingRecords(ctx, zone, required)
	if err != nil {
		return Ensured{}, err
	}
	plan, err := dnsplan.Build(required, existing)
	if err != nil {
		return Ensured{}, err
	}
	for _, record := range plan.ToCreate {
		if err := p.dns.Create(ctx, zone, record); err != nil {
			return Ensured{}, err
		}
	}
	return Ensured{Domain: *domain, Created: plan.ToCreate, Kept: plan.AlreadyPresent}, nil
}

func (p *Provisioner) RequestVerification(ctx context.Context, id int) error {
	return p.domains.VerifyDomain(ctx, id)
}

func (p *Provisioner) VerifyAndWait(ctx context.Context, id int, poll, timeout time.Duration) (Verification, error) {
	if err := p.RequestVerification(ctx, id); err != nil {
		return VerificationUnknown, err
	}
	deadline := time.Now().Add(timeout)
	for firstPoll := true; ; firstPoll = false {
		domain, err := p.domains.GetDomain(ctx, id)
		if err != nil {
			return VerificationUnknown, err
		}
		switch {
		case domain.Status == usesend.StatusSuccess:
			return Verified, nil
		case domain.Status == usesend.StatusFailed && !firstPoll:
			return VerificationFailed, nil
		case !time.Now().Before(deadline):
			return VerificationTimedOut, nil
		}
		if err := p.sleep(ctx, poll); err != nil {
			return VerificationUnknown, err
		}
	}
}

func (p *Provisioner) Remove(ctx context.Context, name string) (Removed, error) {
	found, err := p.domains.FindDomain(ctx, name)
	if err != nil || found == nil {
		return Removed{}, err
	}
	domain, err := p.domains.GetDomain(ctx, found.ID)
	if err != nil {
		return Removed{}, err
	}
	zone, required, err := p.requiredRecords(ctx, domain)
	if err != nil {
		return Removed{}, err
	}
	deleted, err := p.deleteOwnedRecords(ctx, zone, dnsplan.OwnedForRemoval(required))
	if err != nil {
		return Removed{}, err
	}
	if err := p.domains.DeleteDomain(ctx, domain.ID); err != nil {
		return Removed{}, err
	}
	return Removed{Found: true, Domain: *domain, Deleted: deleted}, nil
}

func (p *Provisioner) findOrCreate(ctx context.Context, name string) (*usesend.Domain, error) {
	found, err := p.domains.FindDomain(ctx, name)
	if err != nil {
		return nil, err
	}
	if found == nil {
		if found, err = p.domains.CreateDomain(ctx, name); err != nil {
			return nil, err
		}
	}
	return p.domains.GetDomain(ctx, found.ID)
}

func (p *Provisioner) requiredRecords(ctx context.Context, domain *usesend.Domain) (cloudflare.Zone, []dnsplan.Record, error) {
	zone, err := p.dns.ZoneFor(ctx, domain.Name)
	if err != nil {
		return cloudflare.Zone{}, nil, err
	}
	required, err := domain.RequiredRecords(zone.Name)
	if err != nil {
		return cloudflare.Zone{}, nil, err
	}
	return zone, required, nil
}

func (p *Provisioner) existingRecords(ctx context.Context, zone cloudflare.Zone, required []dnsplan.Record) (map[string][]dnsplan.Existing, error) {
	existing := map[string][]dnsplan.Existing{}
	for _, name := range uniqueNames(required) {
		records, err := p.dns.Records(ctx, zone, name)
		if err != nil {
			return nil, err
		}
		existing[name] = records
	}
	return existing, nil
}

func (p *Provisioner) deleteOwnedRecords(ctx context.Context, zone cloudflare.Zone, owned []dnsplan.Record) ([]dnsplan.Record, error) {
	ownedSet := map[dnsplan.Record]bool{}
	for _, record := range owned {
		ownedSet[record] = true
	}
	var deleted []dnsplan.Record
	for _, name := range uniqueNames(owned) {
		records, err := p.dns.Records(ctx, zone, name)
		if err != nil {
			return deleted, err
		}
		for _, existing := range records {
			if !ownedSet[existing.Record] {
				continue
			}
			if err := p.dns.Delete(ctx, zone, existing.ID); err != nil {
				return deleted, fmt.Errorf("after deleting %d records: %w", len(deleted), err)
			}
			deleted = append(deleted, existing.Record)
		}
	}
	return deleted, nil
}

func uniqueNames(records []dnsplan.Record) []string {
	seen := map[string]bool{}
	var names []string
	for _, record := range records {
		if !seen[record.Name] {
			seen[record.Name] = true
			names = append(names, record.Name)
		}
	}
	sort.Strings(names)
	return names
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
