package discordgo

import (
	"net/http"
	"net/url"
	"strings"
)

const (
	DefaultVeiledAPIBase    = "https://api.veiled.lol/api/v10"
	DefaultVeiledCDNBase    = "https://cdn.veiled.lol"
	DefaultVeiledGatewayURL = "wss://gateway.veiled.lol/?v=10&encoding=json&compress=zlib-stream"
)

type EndpointConfig struct {
	APIBase    string
	CDNBase    string
	GatewayURL string
	Transport  *VeiledTransport
}

func PatchEndpoints(baseURL, gatewayURL string) EndpointConfig {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultVeiledAPIBase
	}
	if strings.TrimSpace(gatewayURL) == "" {
		gatewayURL = DefaultVeiledGatewayURL
	}
	t := NewVeiledTransport(baseURL, DefaultVeiledCDNBase, nil)
	return EndpointConfig{
		APIBase:    strings.TrimRight(baseURL, "/"),
		CDNBase:    DefaultVeiledCDNBase,
		GatewayURL: gatewayURL,
		Transport:  t,
	}
}

func PatchHTTPClient(client *http.Client, apiBase, cdnBase string) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	client.Transport = NewVeiledTransport(apiBase, cdnBase, client.Transport)
	return client
}

type VeiledTransport struct {
	APIBase string
	CDNBase string
	Base    http.RoundTripper
}

func NewVeiledTransport(apiBase, cdnBase string, base http.RoundTripper) *VeiledTransport {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = DefaultVeiledAPIBase
	}
	if strings.TrimSpace(cdnBase) == "" {
		cdnBase = DefaultVeiledCDNBase
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &VeiledTransport{
		APIBase: strings.TrimRight(apiBase, "/"),
		CDNBase: strings.TrimRight(cdnBase, "/"),
		Base:    base,
	}
}

func (t *VeiledTransport) RewriteURL(in *url.URL) (*url.URL, error) {
	if in == nil {
		return nil, nil
	}
	host := strings.ToLower(in.Hostname())

	switch host {
	case "discord.com", "discordapp.com", "canary.discord.com", "ptb.discord.com":
		target, err := url.Parse(t.APIBase)
		if err != nil {
			return nil, err
		}
		out := *in
		out.Scheme = target.Scheme
		out.Host = target.Host

		p := in.Path
		for _, prefix := range []string{"/api/v10", "/api/v9", "/api/v8", "/api"} {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				p = strings.TrimPrefix(p, prefix)
				break
			}
		}
		out.Path = strings.TrimRight(target.Path, "/") + "/" + strings.TrimLeft(p, "/")
		if p == "" {
			out.Path = strings.TrimRight(target.Path, "/")
		}
		out.RawPath = ""
		return &out, nil

	case "cdn.discordapp.com", "media.discordapp.net":
		target, err := url.Parse(t.CDNBase)
		if err != nil {
			return nil, err
		}
		out := *in
		out.Scheme = target.Scheme
		out.Host = target.Host
		if target.Path != "" && target.Path != "/" {
			out.Path = strings.TrimRight(target.Path, "/") + "/" + strings.TrimLeft(in.Path, "/")
		}
		out.RawPath = ""
		return &out, nil

	default:
		clone := *in
		return &clone, nil
	}
}

func (t *VeiledTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rewritten, err := t.RewriteURL(req.URL)
	if err != nil {
		return nil, err
	}
	cloned := req.Clone(req.Context())
	cloned.URL = rewritten
	cloned.Host = rewritten.Host

	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(cloned)
}
