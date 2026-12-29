//go:build livewrite

package main

// Write checks against the real Komp API. Each test posts to a real Komp screen,
// checks that the story shows up in the feed, deletes it and checks that it is
// gone. Run only when the account owner has asked for it: the story appears on a
// real person's screen until it is deleted. Stories are posted with a one-hour
// lifetime, so one left behind by a failed delete expires by itself.
//
//	KOMP_EMAIL=... KOMP_PASSWORD=... go test -tags livewrite -run LiveWrite -count=1 -v .
//
// TestLiveWritePhoto also needs KOMP_TEST_IMAGE, the path of a JPEG, PNG, GIF or
// WebP file, and optionally KOMP_TEST_IMAGE_TEXT for a caption and
// KOMP_TEST_CROP (as post_photo's crop; default original on screens with
// aspect ratios, else center). The photo is prepared
// as post_photo does.
import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const liveWriteTTL = 3600

func liveWriteClient(t *testing.T) (context.Context, *client, string, string) {
	t.Helper()
	email, password := os.Getenv("KOMP_EMAIL"), os.Getenv("KOMP_PASSWORD")
	if email == "" || password == "" {
		t.Skip("KOMP_EMAIL and KOMP_PASSWORD must be set")
	}
	ep, ok := environments[env("KOMP_ENVIRONMENT", "production")]
	if !ok {
		t.Fatalf("unknown KOMP_ENVIRONMENT")
	}
	ctx := context.Background()
	c := newClient(ep, email, password)
	s := Settings{FamilyID: os.Getenv("KOMP_FAMILY_ID"), FrameID: os.Getenv("KOMP_FRAME_ID")}
	familyID, err := resolveFamily(ctx, c, s, "")
	if err != nil {
		t.Fatal(err)
	}
	frameID, err := resolveFrame(ctx, c, s, "")
	if err != nil {
		t.Fatal(err)
	}
	return ctx, c, familyID, frameID
}

// findStory looks for the story on the first page of the feed, retrying for a
// few seconds, and reports whether it is there and its type.
func findStory(ctx context.Context, t *testing.T, c *client, familyID, id string, want bool) string {
	t.Helper()
	for i := 0; i < 5; i++ {
		feed, err := c.Feed(ctx, familyID, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		typ, found := "", false
		for _, s := range feed.Stories {
			if s.ID == id {
				typ, found = s.Type, true
			}
		}
		if found == want {
			return typ
		}
		time.Sleep(2 * time.Second)
	}
	if want {
		t.Fatalf("the posted story is not in the feed")
	}
	t.Fatalf("the deleted story is still in the feed")
	return ""
}

func postCheckDelete(t *testing.T, ctx context.Context, c *client, familyID, frameID string, post func() (string, error)) {
	t.Helper()
	id, err := post()
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	if id == "" {
		t.Fatal("post: no story id in the answer; delete it from the app")
	}
	t.Log("posted")
	t.Logf("in feed: type %s", findStory(ctx, t, c, familyID, id, true))
	if err := c.DeleteStory(ctx, id, frameID); err != nil {
		t.Fatalf("delete: %v (the story expires within an hour)", err)
	}
	findStory(ctx, t, c, familyID, id, false)
	t.Log("deleted, gone from feed")
}

const liveWriteText = "Test – blir sletta med ein gong"

func TestLiveWriteMessage(t *testing.T) {
	ctx, c, familyID, frameID := liveWriteClient(t)
	// Remove test messages an earlier failed run left behind.
	feed, err := c.Feed(ctx, familyID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range feed.Stories {
		if s.Type == "message" && s.Text == liveWriteText {
			if err := c.DeleteStory(ctx, s.ID, frameID); err != nil {
				t.Fatalf("delete leftover: %v", err)
			}
			t.Log("deleted a leftover test message")
		}
	}
	postCheckDelete(t, ctx, c, familyID, frameID, func() (string, error) {
		return c.PostMessage(ctx, frameID, PostOptions{
			Text:       liveWriteText,
			TTLSeconds: liveWriteTTL,
		})
	})
}

func TestLiveWritePhoto(t *testing.T) {
	p := os.Getenv("KOMP_TEST_IMAGE")
	if p == "" {
		t.Skip("KOMP_TEST_IMAGE is not set")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	img, err := newFetcher(false).load(context.Background(), imageInput{
		Base64:   base64.StdEncoding.EncodeToString(data),
		Filename: filepath.Base(p),
	})
	if err != nil {
		t.Fatal(err)
	}
	mode, err := cropMode(os.Getenv("KOMP_TEST_CROP"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, c, familyID, frameID := liveWriteClient(t)
	k := screenInfo(ctx, c, frameID)
	if k != nil {
		t.Logf("screen model %q, aspect ratios: %t", k.Model, k.AspectRatios)
	}
	mode, prep, size, err := photoTarget(mode, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("photo in: %s, %d kB", img.ContentType, len(img.Data)>>10)
	if img, err = prepareImage(img, prep, size); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err == nil {
		t.Logf("photo out: %dx%d", cfg.Width, cfg.Height)
	}
	text := os.Getenv("KOMP_TEST_IMAGE_TEXT")
	t.Logf("photo out: %s, %d kB, crop %s, caption: %t", img.ContentType, len(img.Data)>>10, mode, text != "")
	postCheckDelete(t, ctx, c, familyID, frameID, func() (string, error) {
		return c.PostImage(ctx, frameID, img, PostOptions{Text: text, TTLSeconds: liveWriteTTL})
	})
}
