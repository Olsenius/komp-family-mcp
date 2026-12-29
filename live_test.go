//go:build live

package main

// Read-only checks against the real Komp API. Nothing is posted, changed or
// deleted, and only counts are logged.
//
//	KOMP_EMAIL=... KOMP_PASSWORD=... go test -tags live -run Live -count=1 -v .
import (
	"context"
	"os"
	"testing"
)

func TestLiveReadOnly(t *testing.T) {
	email, password := os.Getenv("KOMP_EMAIL"), os.Getenv("KOMP_PASSWORD")
	if email == "" || password == "" {
		t.Skip("KOMP_EMAIL and KOMP_PASSWORD must be set")
	}
	name := env("KOMP_ENVIRONMENT", "production")
	ep, ok := environments[name]
	if !ok {
		t.Fatalf("unknown KOMP_ENVIRONMENT")
	}
	ctx := context.Background()
	c := newClient(ep, email, password)

	families, err := c.Families(ctx)
	if err != nil {
		t.Fatal(err)
	}
	komps, aspect := 0, 0
	models := map[string]int{}
	for _, f := range families {
		komps += len(f.Komps)
		for _, k := range f.Komps {
			models[k.Model]++
			if k.AspectRatios {
				aspect++
			}
		}
	}
	t.Logf("families: %d, Komp screens: %d, models %v, with aspect ratios: %d", len(families), komps, models, aspect)

	id, err := resolveFamily(ctx, c, Settings{FamilyID: os.Getenv("KOMP_FAMILY_ID")}, "")
	if err != nil {
		t.Fatal(err)
	}
	feed, err := c.Feed(ctx, id, 0, 5)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]int{}
	for _, s := range feed.Stories {
		types[s.Type]++
	}
	t.Logf("feed: count %d, first page %d, types %v", feed.Count, len(feed.Stories), types)

	// The refresh path, without logging any token.
	c.mu.Lock()
	err = c.renew(ctx)
	c.mu.Unlock()
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	t.Log("token refresh: ok")
}
