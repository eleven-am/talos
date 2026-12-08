package usesend

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eleven-am/talos/internal/mail/dnsplan"
)

const (
	DefaultURL = "https://usesend.horus.maix.ovh"
	Region     = "eu-west-3"
)

type Status string

const (
	StatusNotStarted Status = "NOT_STARTED"
	StatusPending    Status = "PENDING"
	StatusSuccess    Status = "SUCCESS"
	StatusFailed     Status = "FAILED"
)

type DNSRecord struct {
	Type     string   `json:"type"`
	Name     string   `json:"name"`
	Value    string   `json:"value"`
	Priority Priority `json:"priority"`
}

type Priority string

func (p *Priority) UnmarshalJSON(raw []byte) error {
	text := strings.Trim(string(raw), `"`)
	if text == "null" {
		text = ""
	}
	*p = Priority(text)
	return nil
}

type Domain struct {
	ID         int         `json:"id"`
	Name       string      `json:"name"`
	Status     Status      `json:"status"`
	DNSRecords []DNSRecord `json:"dnsRecords"`
}

func (d Domain) RequiredRecords(zone string) ([]dnsplan.Record, error) {
	records := make([]dnsplan.Record, 0, len(d.DNSRecords))
	for _, r := range d.DNSRecords {
		record := dnsplan.Record{Type: r.Type, Name: r.Name + "." + zone, Content: r.Value}
		if r.Priority != "" {
			priority, err := strconv.ParseUint(string(r.Priority), 10, 16)
			if err != nil {
				return nil, fmt.Errorf("useSend record %s has invalid priority %q", r.Name, r.Priority)
			}
			record.Priority = uint16(priority)
		}
		records = append(records, record)
	}
	return records, nil
}

type APIError struct {
	Method string
	Path   string
	Code   int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("useSend %s %s -> %d: %s", e.Method, e.Path, e.Code, e.Body)
}

type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/") + "/api/v1",
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 60 * time.Second},
	}
}

func (c *Client) FindDomain(ctx context.Context, name string) (*Domain, error) {
	var domains []Domain
	if err := c.do(ctx, http.MethodGet, "/domains", nil, &domains); err != nil {
		return nil, err
	}
	for i := range domains {
		if domains[i].Name == name {
			return &domains[i], nil
		}
	}
	return nil, nil
}

func (c *Client) CreateDomain(ctx context.Context, name string) (*Domain, error) {
	var domain Domain
	body := map[string]string{"name": name, "region": Region}
	if err := c.do(ctx, http.MethodPost, "/domains", body, &domain); err != nil {
		return nil, err
	}
	return &domain, nil
}

func (c *Client) GetDomain(ctx context.Context, id int) (*Domain, error) {
	var domain Domain
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/domains/%d", id), nil, &domain); err != nil {
		return nil, err
	}
	return &domain, nil
}

func (c *Client) VerifyDomain(ctx context.Context, id int) error {
	return c.do(ctx, http.MethodPut, fmt.Sprintf("/domains/%d/verify", id), nil, nil)
}

func (c *Client) DeleteDomain(ctx context.Context, id int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/domains/%d", id), nil, nil)
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+c.apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "talos-operator/1")
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode >= 300 {
		return &APIError{Method: method, Path: path, Code: response.StatusCode, Body: truncate(string(raw), 300)}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
