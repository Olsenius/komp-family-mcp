package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const instructions = `Tools for Komp (komp.family), the family screen for older relatives.
list_families shows the families on the account and their Komp screens (frame_id). get_feed reads what has been shared.
post_photo and post_message put a photo or a message on a Komp screen; delete_story removes one.
family_id and frame_id can be left empty when the account has one family and one Komp, or defaults are set.
Always confirm with the user before post_photo, post_message or delete_story: they show up on a real person's screen.`

func ptr[T any](v T) *T { return &v }

var (
	readOnly = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(true)}
	changes  = &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)}
	removes  = &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(true)}
)

type familiesOut struct {
	Families []Family `json:"families"`
}

type feedIn struct {
	FamilyID string `json:"family_id,omitempty" jsonschema:"family id from list_families; empty means the default family"`
	Offset   int    `json:"offset,omitempty" jsonschema:"number of stories to skip, for paging (default 0)"`
	Limit    int    `json:"limit,omitempty" jsonschema:"max stories to return, 1-50 (default 10)"`
}

type feedOut struct {
	FamilyID string  `json:"family_id"`
	Offset   int     `json:"offset"`
	Count    int     `json:"count"`
	Stories  []Story `json:"stories"`
}

type postCommon struct {
	FrameID        string `json:"frame_id,omitempty" jsonschema:"Komp screen from list_families; empty means the default screen"`
	HoursVisible   int    `json:"hours_visible,omitempty" jsonschema:"how many hours the story stays on the screen (default 48)"`
	DisplaySeconds int    `json:"display_seconds,omitempty" jsonschema:"seconds the story is shown each time it comes round (default 20)"`
	Private        bool   `json:"private,omitempty" jsonschema:"show only on the Komp screen, not to the rest of the family in the app"`
}

type photoIn struct {
	postCommon
	ImageURL     string `json:"image_url,omitempty" jsonschema:"public https URL of a JPEG, PNG, GIF or WebP photo"`
	ImageBase64  string `json:"image_base64,omitempty" jsonschema:"the photo as base64 (or a data: URL), instead of image_url"`
	Filename     string `json:"filename,omitempty" jsonschema:"file name to upload as (optional)"`
	Text         string `json:"text,omitempty" jsonschema:"caption shown on the photo (optional)"`
	TextPosition string `json:"text_position,omitempty" jsonschema:"which corner the caption goes in: top-left, top-right, bottom-left or bottom-right (default bottom-left)"`
	Crop         string `json:"crop,omitempty" jsonschema:"how the photo is fitted to the screen. original keeps the photo's shape and 16:9 or 5:4 crop to that shape, like the app's choice, on screens that support it (aspect_ratios in list_families); center fills the screen's own format and cuts the edges; fit shows the whole photo in the screen's format with black bars; none uploads it unchanged. Default: original where supported, else center"`
}

type messageIn struct {
	postCommon
	Text string `json:"text" jsonschema:"the message to show"`
}

type postOut struct {
	Posted  bool   `json:"posted"`
	FrameID string `json:"frame_id"`
	StoryID string `json:"story_id,omitempty"`
	Type    string `json:"type"`
	Image   string `json:"image,omitempty"`
	Note    string `json:"note,omitempty"`
}

type deleteIn struct {
	StoryID string `json:"story_id" jsonschema:"story id from get_feed"`
	FrameID string `json:"frame_id,omitempty" jsonschema:"the frame_id of the Komp screen the story is on, from list_families; empty means the default screen"`
}

type deleteOut struct {
	Deleted string `json:"deleted"`
}

// resolveFamily picks the family: the argument, KOMP_FAMILY_ID, or the only one.
func resolveFamily(ctx context.Context, c *client, s Settings, id string) (string, error) {
	if id = strings.TrimSpace(id); id != "" {
		return id, nil
	}
	if s.FamilyID != "" {
		return s.FamilyID, nil
	}
	families, err := c.Families(ctx)
	if err != nil {
		return "", err
	}
	switch len(families) {
	case 0:
		return "", errors.New("this Komp account is not in any family")
	case 1:
		return families[0].ID, nil
	}
	return "", errors.New("the account is in several families: pass family_id from list_families")
}

// resolveFrame picks the Komp screen: the argument, KOMP_FRAME_ID, or the
// only screen in the default family.
func resolveFrame(ctx context.Context, c *client, s Settings, id string) (string, error) {
	if id = strings.TrimSpace(id); id != "" {
		return id, nil
	}
	if s.FrameID != "" {
		return s.FrameID, nil
	}
	familyID, err := resolveFamily(ctx, c, s, "")
	if err != nil {
		return "", err
	}
	f, err := c.Family(ctx, familyID)
	if err != nil {
		return "", err
	}
	switch len(f.Komps) {
	case 0:
		return "", errors.New("the family has no Komp screen")
	case 1:
		return f.Komps[0].FrameID, nil
	}
	return "", errors.New("the family has several Komp screens: pass frame_id from list_families")
}

func (p postCommon) options() (PostOptions, error) {
	if p.HoursVisible < 0 || p.HoursVisible > 24*365 {
		return PostOptions{}, errors.New("hours_visible must be between 1 and 8760")
	}
	if p.DisplaySeconds < 0 || p.DisplaySeconds > 600 {
		return PostOptions{}, errors.New("display_seconds must be between 1 and 600")
	}
	return PostOptions{TTLSeconds: p.HoursVisible * 3600, DisplaySeconds: p.DisplaySeconds, Private: p.Private}, nil
}

const maxTextLength = 500

func checkText(text string, required bool) (string, error) {
	text = strings.TrimSpace(text)
	if required && text == "" {
		return "", errors.New("text is required")
	}
	if n := len([]rune(text)); n > maxTextLength {
		return "", fmt.Errorf("text is %d characters; keep it under %d", n, maxTextLength)
	}
	return text, nil
}

func newServer(a *app) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "komp-family", Title: "Komp family", Version: version}, &mcp.ServerOptions{Instructions: instructions})
	s.AddReceivingMiddleware(traceMCP)

	mcp.AddTool(s, &mcp.Tool{Name: "list_families", Description: "List the families on the Komp account and each family's Komp screens (frame_id).", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, familiesOut, error) {
			c, _, err := a.client()
			if err != nil {
				return nil, familiesOut{}, err
			}
			families, err := c.Families(ctx)
			return nil, familiesOut{Families: families}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_feed", Description: "Read the family feed: the photos and messages shared to the Komp screens, newest first.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, in feedIn) (*mcp.CallToolResult, feedOut, error) {
			c, st, err := a.client()
			if err != nil {
				return nil, feedOut{}, err
			}
			if in.Offset < 0 || in.Limit < 0 || in.Limit > 50 {
				return nil, feedOut{}, errors.New("offset must be 0 or more and limit between 1 and 50")
			}
			limit := in.Limit
			if limit == 0 {
				limit = 10
			}
			familyID, err := resolveFamily(ctx, c, st, in.FamilyID)
			if err != nil {
				return nil, feedOut{}, err
			}
			feed, err := c.Feed(ctx, familyID, in.Offset, limit)
			if err != nil {
				return nil, feedOut{}, err
			}
			return nil, feedOut{FamilyID: familyID, Offset: feed.Offset, Count: feed.Count, Stories: feed.Stories}, nil
		})

	a.writeTools = []string{"post_photo", "post_message", "delete_story"}
	a.addWrite = func() {
		mcp.AddTool(s, &mcp.Tool{Name: "post_photo", Description: "Put a photo, with an optional caption, on a Komp screen. Give image_url (https) or image_base64. Confirm with the user first.", Annotations: changes},
			func(ctx context.Context, _ *mcp.CallToolRequest, in photoIn) (*mcp.CallToolResult, postOut, error) {
				opts, err := in.options()
				if err != nil {
					return nil, postOut{}, err
				}
				if opts.Text, err = checkText(in.Text, false); err != nil {
					return nil, postOut{}, err
				}
				if opts.TextPosition, err = textPosition(in.TextPosition); err != nil {
					return nil, postOut{}, err
				}
				mode, err := cropMode(in.Crop)
				if err != nil {
					return nil, postOut{}, err
				}
				c, st, err := a.client()
				if err != nil {
					return nil, postOut{}, err
				}
				img, err := a.fetch.load(ctx, imageInput{URL: in.ImageURL, Base64: in.ImageBase64, Filename: in.Filename})
				if err != nil {
					return nil, postOut{}, err
				}
				frameID, err := resolveFrame(ctx, c, st, in.FrameID)
				if err != nil {
					return nil, postOut{}, err
				}
				mode, prep, size, err := photoTarget(mode, screenInfo(ctx, c, frameID))
				if err != nil {
					return nil, postOut{}, err
				}
				if img, err = prepareImage(img, prep, size); err != nil {
					return nil, postOut{}, err
				}
				id, err := c.PostImage(ctx, frameID, img, opts)
				if err != nil {
					return nil, postOut{}, err
				}
				typ := "image"
				if opts.Text != "" {
					typ = "image_with_text"
				}
				out := posted(frameID, id, typ)
				out.Image = mode
				if cfg, _, err := image.DecodeConfig(bytes.NewReader(img.Data)); err == nil && mode != cropNone {
					out.Image = fmt.Sprintf("%dx%d JPEG, %s", cfg.Width, cfg.Height, mode)
				}
				return nil, out, nil
			})

		mcp.AddTool(s, &mcp.Tool{Name: "post_message", Description: "Put a text message on a Komp screen. Confirm with the user first.", Annotations: changes},
			func(ctx context.Context, _ *mcp.CallToolRequest, in messageIn) (*mcp.CallToolResult, postOut, error) {
				opts, err := in.options()
				if err != nil {
					return nil, postOut{}, err
				}
				if opts.Text, err = checkText(in.Text, true); err != nil {
					return nil, postOut{}, err
				}
				c, st, err := a.client()
				if err != nil {
					return nil, postOut{}, err
				}
				frameID, err := resolveFrame(ctx, c, st, in.FrameID)
				if err != nil {
					return nil, postOut{}, err
				}
				id, err := c.PostMessage(ctx, frameID, opts)
				if err != nil {
					return nil, postOut{}, err
				}
				return nil, posted(frameID, id, "message"), nil
			})

		mcp.AddTool(s, &mcp.Tool{Name: "delete_story", Description: "Remove a photo or message from a Komp screen. Confirm with the user first.", Annotations: removes},
			func(ctx context.Context, _ *mcp.CallToolRequest, in deleteIn) (*mcp.CallToolResult, deleteOut, error) {
				if strings.TrimSpace(in.StoryID) == "" {
					return nil, deleteOut{}, errors.New("story_id is required")
				}
				c, st, err := a.client()
				if err != nil {
					return nil, deleteOut{}, err
				}
				frameID, err := resolveFrame(ctx, c, st, in.FrameID)
				if err != nil {
					return nil, deleteOut{}, err
				}
				if err := c.DeleteStory(ctx, strings.TrimSpace(in.StoryID), frameID); err != nil {
					return nil, deleteOut{}, err
				}
				return nil, deleteOut{Deleted: in.StoryID}, nil
			})
	}
	return s
}

// textPosition maps a caption corner to Komp's value. Komp accepts only
// topLeft, topRight, bottomLeft and bottomRight.
func textPosition(s string) (string, error) {
	k := strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(s)))
	switch k {
	case "":
		return "", nil
	case "topleft":
		return "topLeft", nil
	case "topright":
		return "topRight", nil
	case "bottomleft":
		return "bottomLeft", nil
	case "bottomright":
		return "bottomRight", nil
	}
	return "", errors.New("text_position must be top-left, top-right, bottom-left or bottom-right")
}

// screenInfo finds a Komp screen, or nil when the families cannot be read or
// the screen is not among them.
func screenInfo(ctx context.Context, c *client, frameID string) *Komp {
	families, err := c.Families(ctx)
	if err != nil {
		return nil
	}
	for _, f := range families {
		for _, k := range f.Komps {
			if k.FrameID == frameID {
				return &k
			}
		}
	}
	return nil
}

func posted(frameID, storyID, typ string) postOut {
	out := postOut{Posted: true, FrameID: frameID, StoryID: storyID, Type: typ}
	if storyID == "" {
		out.Note = "Komp accepted the story but returned no id; check get_feed"
	}
	return out
}
