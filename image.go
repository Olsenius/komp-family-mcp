package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"
)

// maxImageBytes caps a photo. Phone photos are a few MB.
const maxImageBytes = 20 << 20

// imageTypes are the formats accepted for upload, by sniffed content type.
var imageTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// imageInput is how a tool caller hands over a photo: a public https URL or
// the bytes as base64.
type imageInput struct {
	URL      string
	Base64   string
	Filename string
}

// fetcher downloads photos. allowPrivate is only set in tests: by default
// the server refuses to fetch from loopback, private or link-local
// addresses, so a tool call cannot reach the gateway's internal network.
type fetcher struct {
	http         *http.Client
	allowPrivate bool
}

func newFetcher(allowPrivate bool) *fetcher {
	f := &fetcher{allowPrivate: allowPrivate}
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: f.checkAddress}
	f.http = &http.Client{
		Timeout: 60 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" && !f.allowPrivate {
				return errors.New("redirect away from https")
			}
			return nil
		},
	}
	return f
}

// checkAddress runs for every connection, after DNS, so redirects and
// rebinding cannot reach internal addresses either.
func (f *fetcher) checkAddress(_, address string, _ syscall.RawConn) error {
	if f.allowPrivate {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return errors.New("the image URL points to a private address")
	}
	return nil
}

// load turns the input into an image ready for upload.
func (f *fetcher) load(ctx context.Context, in imageInput) (Image, error) {
	hasURL, hasData := strings.TrimSpace(in.URL) != "", strings.TrimSpace(in.Base64) != ""
	var (
		data []byte
		name = strings.TrimSpace(in.Filename)
		err  error
	)
	switch {
	case hasURL && hasData:
		return Image{}, errors.New("give either image_url or image_base64, not both")
	case hasURL:
		data, err = f.download(ctx, strings.TrimSpace(in.URL))
		if err != nil {
			return Image{}, err
		}
		if name == "" {
			if u, perr := url.Parse(in.URL); perr == nil {
				name = path.Base(u.Path)
			}
		}
	case hasData:
		raw := strings.TrimSpace(in.Base64)
		if _, after, ok := strings.Cut(raw, ";base64,"); ok && strings.HasPrefix(raw, "data:") {
			raw = after
		}
		data, err = base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return Image{}, errors.New("image_base64 is not valid base64")
		}
		if len(data) > maxImageBytes {
			return Image{}, fmt.Errorf("the image is larger than %d MB", maxImageBytes>>20)
		}
	default:
		return Image{}, errors.New("image_url or image_base64 is required")
	}
	ct := http.DetectContentType(data)
	ext, ok := imageTypes[ct]
	if !ok {
		return Image{}, fmt.Errorf("unsupported image format %q: use JPEG, PNG, GIF or WebP", ct)
	}
	if name == "" || name == "/" || name == "." {
		name = "photo"
	}
	if path.Ext(name) == "" {
		name += ext
	}
	return Image{Data: data, ContentType: ct, Filename: name}, nil
}

func (f *fetcher) download(ctx context.Context, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("image_url is not a valid URL")
	}
	if u.Scheme != "https" && !f.allowPrivate {
		return nil, errors.New("image_url must start with https://")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "image/*")
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not download the image: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not download the image: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("could not download the image: %w", err)
	}
	if len(data) > maxImageBytes {
		return nil, fmt.Errorf("the image is larger than %d MB", maxImageBytes>>20)
	}
	return data, nil
}
