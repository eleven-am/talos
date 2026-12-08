package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	cf "github.com/cloudflare/cloudflare-go/v7"
	"github.com/cloudflare/cloudflare-go/v7/dns"
	"github.com/cloudflare/cloudflare-go/v7/option"
	"github.com/cloudflare/cloudflare-go/v7/zones"

	"github.com/eleven-am/talos/internal/mail/dnsplan"
)

type Zone struct {
	ID   string
	Name string
}

type Client struct {
	api *cf.Client
}

func NewClient(apiToken string) *Client {
	return &Client{api: cf.NewClient(option.WithAPIToken(apiToken))}
}

func (c *Client) ZoneFor(ctx context.Context, domain string) (Zone, error) {
	labels := strings.Split(domain, ".")
	for start := 0; start < len(labels)-1; start++ {
		candidate := strings.Join(labels[start:], ".")
		page, err := c.api.Zones.List(ctx, zones.ZoneListParams{Name: cf.F(candidate)})
		if err != nil {
			return Zone{}, fmt.Errorf("list Cloudflare zones named %s: %w", candidate, err)
		}
		if len(page.Result) > 0 {
			return Zone{ID: page.Result[0].ID, Name: candidate}, nil
		}
	}
	return Zone{}, fmt.Errorf("no Cloudflare zone found for %s", domain)
}

func (c *Client) Records(ctx context.Context, zone Zone, name string) ([]dnsplan.Existing, error) {
	params := dns.RecordListParams{
		ZoneID: cf.F(zone.ID),
		Name:   cf.F(dns.RecordListParamsName{Exact: cf.F(name)}),
	}
	var records []dnsplan.Existing
	pager := c.api.DNS.Records.ListAutoPaging(ctx, params)
	for pager.Next() {
		r := pager.Current()
		recordType := string(r.Type)
		if recordType != "MX" && recordType != "TXT" {
			continue
		}
		priority, err := mxPriority(r)
		if err != nil {
			return nil, fmt.Errorf("read priority of %s record %s: %w", recordType, r.Name, err)
		}
		records = append(records, dnsplan.Existing{ID: r.ID, Record: dnsplan.Record{
			Type:     recordType,
			Name:     r.Name,
			Content:  dnsplan.Unquote(r.Content),
			Priority: priority,
		}})
	}
	if err := pager.Err(); err != nil {
		return nil, fmt.Errorf("list Cloudflare records named %s: %w", name, err)
	}
	return records, nil
}

func mxPriority(r dns.RecordResponse) (uint16, error) {
	var raw struct {
		Priority float64 `json:"priority"`
	}
	if err := json.Unmarshal([]byte(r.JSON.RawJSON()), &raw); err != nil {
		return 0, err
	}
	return uint16(raw.Priority), nil
}

func (c *Client) Create(ctx context.Context, zone Zone, record dnsplan.Record) error {
	var body dns.RecordNewParamsBodyUnion
	switch record.Type {
	case "MX":
		body = dns.MXRecordParam{
			Name: cf.F(record.Name), Type: cf.F(dns.MXRecordTypeMX), Content: cf.F(record.Content),
			Priority: cf.F(float64(record.Priority)), TTL: cf.F(dns.TTL1), Proxied: cf.F(false),
		}
	case "TXT":
		body = dns.TXTRecordParam{
			Name: cf.F(record.Name), Type: cf.F(dns.TXTRecordTypeTXT), Content: cf.F(record.Content),
			TTL: cf.F(dns.TTL1), Proxied: cf.F(false),
		}
	default:
		return fmt.Errorf("unsupported record type %s for %s", record.Type, record.Name)
	}
	if _, err := c.api.DNS.Records.New(ctx, dns.RecordNewParams{ZoneID: cf.F(zone.ID), Body: body}); err != nil {
		return fmt.Errorf("create %s %s: %w", record.Type, record.Name, err)
	}
	return nil
}

func (c *Client) Delete(ctx context.Context, zone Zone, recordID string) error {
	if _, err := c.api.DNS.Records.Delete(ctx, recordID, dns.RecordDeleteParams{ZoneID: cf.F(zone.ID)}); err != nil {
		return fmt.Errorf("delete record %s: %w", recordID, err)
	}
	return nil
}
