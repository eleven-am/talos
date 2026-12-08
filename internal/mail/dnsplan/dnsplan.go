package dnsplan

import (
	"fmt"
	"regexp"
	"strings"
)

type Purpose int

const (
	PurposeOther Purpose = iota
	PurposeMX
	PurposeDKIM
	PurposeSPF
	PurposeDMARC
)

type Record struct {
	Type     string
	Name     string
	Content  string
	Priority uint16
}

func (r Record) Purpose() Purpose {
	if r.Type == "MX" {
		return PurposeMX
	}
	if strings.Contains("."+r.Name, "._domainkey.") {
		return PurposeDKIM
	}
	switch versionTag(r.Content) {
	case "v=spf1":
		return PurposeSPF
	case "v=dmarc1":
		return PurposeDMARC
	}
	return PurposeOther
}

func (r Record) SamePurpose(other Record) bool {
	return r.Type == other.Type && r.Name == other.Name && r.Purpose() == other.Purpose()
}

func versionTag(content string) string {
	first, _, _ := strings.Cut(content, ";")
	tag, _, _ := strings.Cut(first, " ")
	return strings.ToLower(strings.TrimSpace(tag))
}

var quotedChunk = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

func Unquote(content string) string {
	content = strings.TrimSpace(content)
	if len(content) < 2 || content[0] != '"' || content[len(content)-1] != '"' {
		return content
	}
	var joined strings.Builder
	for _, match := range quotedChunk.FindAllStringSubmatch(content, -1) {
		joined.WriteString(match[1])
	}
	return joined.String()
}

type Existing struct {
	ID     string
	Record Record
}

type Plan struct {
	ToCreate       []Record
	AlreadyPresent []Record
}

type ConflictError struct {
	Wanted Record
	Found  Record
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s already has a different %s record: %s", e.Wanted.Name, e.Wanted.Type, e.Found.Content)
}

func Build(required []Record, existingByName map[string][]Existing) (Plan, error) {
	var plan Plan
	for _, record := range required {
		samePurpose := recordsWithPurposeOf(record, existingByName[record.Name])
		switch {
		case contains(samePurpose, record):
			plan.AlreadyPresent = append(plan.AlreadyPresent, record)
		case record.Purpose() == PurposeDMARC && len(samePurpose) > 0:
			plan.AlreadyPresent = append(plan.AlreadyPresent, samePurpose[0])
		case len(samePurpose) > 0:
			return Plan{}, &ConflictError{Wanted: record, Found: samePurpose[0]}
		default:
			plan.ToCreate = append(plan.ToCreate, record)
		}
	}
	return plan, nil
}

func OwnedForRemoval(required []Record) []Record {
	var owned []Record
	for _, record := range required {
		if record.Purpose() != PurposeDMARC {
			owned = append(owned, record)
		}
	}
	return owned
}

func recordsWithPurposeOf(record Record, existing []Existing) []Record {
	var matches []Record
	for _, candidate := range existing {
		if record.SamePurpose(candidate.Record) {
			matches = append(matches, candidate.Record)
		}
	}
	return matches
}

func contains(records []Record, wanted Record) bool {
	for _, record := range records {
		if record == wanted {
			return true
		}
	}
	return false
}
