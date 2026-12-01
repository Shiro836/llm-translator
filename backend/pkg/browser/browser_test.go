package browser

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
)

// B-59: a browser that is gone must make the fetch fail with an error, never
// panic — the job worker has no recover, a panic would take the server down.
// Needs a Chromium binary; skips cleanly without one. No network: data: URL.
func TestFetchAfterCloseReturnsErrorNotPanic(t *testing.T) {
	if _, ok := launcher.LookPath(); !ok {
		t.Skip("no chromium on this machine")
	}
	b := New()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	doc, err := b.FetchDoc(ctx, "data:text/html,<p id=x>hello</p>")
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if got := strings.TrimSpace(doc.Find("#x").Text()); got != "hello" {
		t.Fatalf("rendered text = %q", got)
	}

	b.Close()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("fetch after Close panicked: %v", r)
		}
	}()
	if _, err := b.FetchDoc(ctx, "data:text/html,<p>again</p>"); err == nil {
		t.Fatal("fetch after Close returned no error")
	}
}
