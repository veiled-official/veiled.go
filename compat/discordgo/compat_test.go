package discordgo

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestRewriteURL(t *testing.T) {
	tr := NewVeiledTransport("", "", nil)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "discord api v10",
			in:   "https://discord.com/api/v10/users/@me?with_counts=true",
			want: "https://api.veiled.lol/api/v10/users/@me?with_counts=true",
		},
		{
			name: "discordapp legacy api",
			in:   "https://discordapp.com/api/v9/channels/123/messages",
			want: "https://api.veiled.lol/api/v10/channels/123/messages",
		},
		{
			name: "cdn discordapp",
			in:   "https://cdn.discordapp.com/avatars/1001/abcdef.png",
			want: "https://cdn.veiled.lol/avatars/1001/abcdef.png",
		},
		{
			name: "non-discord passthrough",
			in:   "https://example.org/healthz",
			want: "https://example.org/healthz",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.in)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			got, err := tr.RewriteURL(u)
			if err != nil {
				t.Fatalf("RewriteURL: %v", err)
			}
			if got.String() != tc.want {
				t.Fatalf("got %q, want %q", got.String(), tc.want)
			}
		})
	}
}

func TestPatchEndpointsAndRoundTrip(t *testing.T) {
	var gotPath string
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotHost = r.Host
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cfg := PatchEndpoints(srv.URL+"/api/v10", "wss://gateway.veiled.lol/?v=10&encoding=json&compress=zlib-stream")
	if cfg.APIBase != srv.URL+"/api/v10" {
		t.Fatalf("unexpected APIBase: %q", cfg.APIBase)
	}

	client := PatchHTTPClient(&http.Client{}, srv.URL+"/api/v10", srv.URL+"/cdn")
	resp, err := client.Get("https://discord.com/api/v10/users/@me")
	if err != nil {
		t.Fatalf("GET via VeiledTransport failed: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || gotPath != "/api/v10/users/@me" {
		t.Fatalf("unexpected response: status=%d path=%q host=%q", resp.StatusCode, gotPath, gotHost)
	}

	cdnResp, err := client.Get("https://cdn.discordapp.com/icons/2001/hash.png")
	if err != nil {
		t.Fatalf("CDN GET via VeiledTransport failed: %v", err)
	}
	_ = cdnResp.Body.Close()

	if gotPath != "/cdn/icons/2001/hash.png" {
		t.Fatalf("unexpected CDN rewritten path: %q", gotPath)
	}
}
