package id

import (
	"regexp"
	"testing"
)

func TestUUIDFormat(t *testing.T) {
	pattern := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := make(map[string]struct{}, 1000)
	for range 1000 {
		got, err := NewUUID()
		if err != nil {
			t.Fatalf("NewUUID: %v", err)
		}
		if !pattern.MatchString(got) {
			t.Fatalf("invalid UUID: %s", got)
		}
		if _, dup := seen[got]; dup {
			t.Fatalf("duplicate UUID: %s", got)
		}
		seen[got] = struct{}{}
	}
}
