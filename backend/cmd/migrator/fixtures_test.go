package main

import (
	"os"
	"regexp"
	"testing"
)

// B-74: fixtures.sql is tracked in git, so it must never carry an API key.
// Endpoint rows (and their keys) are created through the /endpoints UI only.
func TestFixturesContainNoAPIKeys(t *testing.T) {
	data, err := os.ReadFile("../../fixtures.sql")
	if err != nil {
		t.Fatalf("read fixtures.sql: %v", err)
	}
	keyRe := regexp.MustCompile(`sk-[A-Za-z0-9_.-]{16,}`)
	if n := len(keyRe.FindAll(data, -1)); n > 0 {
		t.Fatalf("fixtures.sql contains %d API-key-shaped literal(s); keys never go into the repo", n)
	}
	if regexp.MustCompile(`(?i)insert\s+into\s+llm_endpoints`).Match(data) {
		t.Fatalf("fixtures.sql seeds llm_endpoints; endpoint rows carry keys and are created via the /endpoints UI")
	}
}
