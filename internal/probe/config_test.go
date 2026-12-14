package probe

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		valid         bool
	}{
		{"defaults", `{"checks":[{"id":"web","kind":"http","target":"https://example.com"}]}`, true},
		{"unknown", `{"unknown":1,"checks":[]}`, false},
		{"empty", `{"checks":[]}`, false},
		{"duplicate", `{"checks":[{"id":"web","kind":"http","target":"https://example.com"},{"id":"web","kind":"dns","target":"example.com"}]}`, false},
		{"userinfo", `{"checks":[{"id":"web","kind":"http","target":"https://user:password@example.com"}]}`, false},
		{"range", `{"checks":[{"id":"port","kind":"tcp","target":"10.0.0.0/24:80"}]}`, false},
		{"record", `{"checks":[{"id":"dns","kind":"dns","target":"example.com","dns_record":"BOGUS"}]}`, false},
		{"trailing", `{"checks":[{"id":"dns","kind":"dns","target":"example.com"}]} {}`, false},
		{"interval", `{"interval_seconds":1,"checks":[{"id":"dns","kind":"dns","target":"example.com"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := LoadConfig(path)
			if (err == nil) != tc.valid {
				t.Fatalf("config=%+v, error=%v", c, err)
			}
			if tc.valid && c.Concurrency != 4 {
				t.Fatal("defaults missing")
			}
		})
	}
}
