package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLoginReusesAndRenewsTokens(t *testing.T) {
	f := newFakeKomp(t)
	c := f.client()
	ctx := context.Background()

	for range 2 {
		if _, err := c.Families(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if f.logins != 1 || f.refreshes != 0 {
		t.Fatalf("want one login, got %d logins, %d refreshes", f.logins, f.refreshes)
	}

	// Close to expiry the refresh token is used, not the password.
	f.ttl = 2 * time.Hour
	c.now = func() time.Time { return time.Now().Add(59*time.Minute + 30*time.Second) }
	if _, err := c.Families(ctx); err != nil {
		t.Fatal(err)
	}
	if f.logins != 1 || f.refreshes != 1 {
		t.Fatalf("want a refresh, got %d logins, %d refreshes", f.logins, f.refreshes)
	}

	// A refused refresh falls back to a new login.
	f.failRenew = true
	f.ttl = 4 * time.Hour
	c.now = func() time.Time { return time.Now().Add(3 * time.Hour) }
	if _, err := c.Families(ctx); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Fatalf("want a second login, got %d", f.logins)
	}
}

func TestRetryOnceAfter401(t *testing.T) {
	f := newFakeKomp(t)
	c := f.client()
	ctx := context.Background()
	if _, err := c.Families(ctx); err != nil {
		t.Fatal(err)
	}
	f.force401 = true
	if _, err := c.Families(ctx); err != nil {
		t.Fatalf("401 was not retried: %v", err)
	}
	if f.refreshes != 1 {
		t.Fatalf("want the token renewed after 401, got %d refreshes", f.refreshes)
	}
}

func TestWrongPassword(t *testing.T) {
	f := newFakeKomp(t)
	c := newClient(f.endpoints(), testEmail, "private-wrong")
	_, err := c.Families(context.Background())
	if err == nil || !strings.Contains(err.Error(), "wrong e-mail or password") || strings.Contains(err.Error(), "private-") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestFamiliesReadsScreens(t *testing.T) {
	f := newFakeKomp(t)
	families, err := f.client().Families(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 1 || families[0].ID != testFamilyID || families[0].Role != "admin" ||
		len(families[0].Komps) != 1 || families[0].Komps[0].FrameID != testFrameID || families[0].Komps[0].Name != "Stua" {
		t.Fatalf("families: %+v", families)
	}
}

func TestDecodeFamiliesShapes(t *testing.T) {
	for _, raw := range []string{
		`[{"id":"a","komps":[]}]`,
		`{"families":[{"id":"a","komps":[]}]}`,
		`{"items":[{"id":"a","komps":[]}]}`,
		`{"data":[{"id":"a","komps":[]}]}`,
	} {
		list, err := decodeFamilies([]byte(raw))
		if err != nil || len(list) != 1 || list[0].family().ID != "a" {
			t.Fatalf("%s: %v %+v", raw, err, list)
		}
	}
}

func TestEnvironments(t *testing.T) {
	for name, ep := range environments {
		if !strings.HasPrefix(ep.API, "https://") || !strings.HasPrefix(ep.Stories, ep.API+"/") || len(ep.ClientID) != 36 {
			t.Fatalf("%s: %+v", name, ep)
		}
	}
}
