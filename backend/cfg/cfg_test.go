package cfg_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/forsen/llm_translator/cfg"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cfg.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

const minimalConfig = `
database:
  url: "postgres://x@localhost:5432/x?sslmode=disable"
auth:
  jwt_secret: "s"
`

// The translation-site cookies live in the config file, keyed by the
// transfetcher site ID — there is no per-user cookie storage any more.
func TestLoadSiteCookies(t *testing.T) {
	path := writeConfig(t, minimalConfig+`
sites:
  cookies:
    ifreedom: "wordpress_logged_in_x=y; __ddg1_=z"
`)

	c, err := cfg.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := c.Sites.Cookies["ifreedom"]; got != "wordpress_logged_in_x=y; __ddg1_=z" {
		t.Errorf("sites.cookies.ifreedom = %q", got)
	}
	if _, ok := c.Sites.Cookies["nosuchsite"]; ok {
		t.Error("an unconfigured site has a cookie")
	}
}

// A config without the section is valid: the site import then refuses to fetch
// and says which key to set (no anonymous fetch, no fallback).
func TestLoadWithoutSiteCookies(t *testing.T) {
	c, err := cfg.Load(writeConfig(t, minimalConfig))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(c.Sites.Cookies) != 0 {
		t.Errorf("sites.cookies = %v, want empty", c.Sites.Cookies)
	}
}
