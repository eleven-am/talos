package usesend

import (
	"encoding/json"
	"testing"
)

func TestRecordPriorityAcceptsStringNumberAndNull(t *testing.T) {
	var records []DNSRecord
	raw := `[{"type":"MX","priority":"10"},{"type":"MX","priority":20},{"type":"TXT","priority":null},{"type":"TXT"}]`
	if err := json.Unmarshal([]byte(raw), &records); err != nil {
		t.Fatal(err)
	}
	want := []Priority{"10", "20", "", ""}
	for i, record := range records {
		if record.Priority != want[i] {
			t.Fatalf("record %d priority = %q, want %q", i, record.Priority, want[i])
		}
	}
}
