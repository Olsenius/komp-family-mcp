package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetcherRefusesPrivateAddresses(t *testing.T) {
	img := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(pngBytes) }))
	defer img.Close()
	f := newFetcher(false)
	f.http.Transport.(*http.Transport).TLSClientConfig = img.Client().Transport.(*http.Transport).TLSClientConfig
	ctx := context.Background()

	if _, err := f.load(ctx, imageInput{URL: img.URL + "/a.png"}); err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("loopback over https was fetched: %v", err)
	}
	if _, err := f.load(ctx, imageInput{URL: strings.Replace(img.URL, "https://", "http://", 1)}); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("plain http was fetched: %v", err)
	}
	for _, host := range []string{"10.0.0.1:443", "192.168.1.1:443", "169.254.169.254:443", "[::1]:443", "[fd00::1]:443"} {
		if err := f.checkAddress("tcp", host, nil); err == nil {
			t.Fatalf("%s allowed", host)
		}
	}
	if err := f.checkAddress("tcp", "93.184.216.34:443", nil); err != nil {
		t.Fatalf("public address refused: %v", err)
	}
}

func TestFetcherLimitsSize(t *testing.T) {
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(pngBytes)
		w.Write(make([]byte, maxImageBytes))
	}))
	defer big.Close()
	if _, err := newFetcher(true).load(context.Background(), imageInput{URL: big.URL}); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized image accepted: %v", err)
	}
}
