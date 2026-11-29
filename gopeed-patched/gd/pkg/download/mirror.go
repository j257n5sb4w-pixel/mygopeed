package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	gohttp "net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GopeedLab/gopeed/internal/githubmirror"
	"github.com/GopeedLab/gopeed/pkg/base"
)

var ErrMirrorProviderNotFound = errors.New("mirror provider not found")
var ErrInvalidMirrorURL = errors.New("invalid mirror resource URL")

type mirrorCandidateProvider func(config *base.DownloaderStoreConfig, raw string) ([]string, error)

var mirrorCandidateProviders = map[string]mirrorCandidateProvider{
	"github": func(config *base.DownloaderStoreConfig, raw string) ([]string, error) {
		return githubResourceCandidates(config.GithubMirror, raw)
	},
}

// GetMirrorCandidates returns every URL a provider can serve the resource from,
// official first. It never fetches anything.
func (d *Downloader) GetMirrorCandidates(provider, raw string) ([]string, error) {
	generate, ok := mirrorCandidateProviders[provider]
	if !ok {
		return nil, ErrMirrorProviderNotFound
	}
	cfg, err := d.GetConfig()
	if err != nil {
		return nil, err
	}
	return generate(cfg, raw)
}

// githubResourceCandidates only accepts canonical GitHub HTTPS resources.
func githubResourceCandidates(config *base.GithubMirrorConfig, raw string) ([]string, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return nil, ErrInvalidMirrorURL
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || strings.Contains(raw, "#") {
		return nil, ErrInvalidMirrorURL
	}
	if u.Host != "github.com" && u.Host != "raw.githubusercontent.com" {
		return nil, ErrInvalidMirrorURL
	}
	return githubmirror.Candidates(config, raw, githubmirror.Resource), nil
}

// fetchPublicResource downloads a URL that must resolve to a public address.
// It is used by protocol jobs so a subscription can not probe the LAN.
func (d *Downloader) fetchPublicResource(ctx context.Context, raw string, limit int64, validate func([]byte) error) ([]byte, error) {
	cfg, err := d.GetConfig()
	if err != nil {
		return nil, err
	}
	client := &gohttp.Client{
		Timeout: 30 * time.Second,
		Transport: &gohttp.Transport{
			Proxy:                 cfg.Proxy.ToHandler(),
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
				host, port, splitErr := net.SplitHostPort(address)
				if splitErr != nil {
					return nil, splitErr
				}
				ips, resolveErr := net.DefaultResolver.LookupIPAddr(dialCtx, host)
				if resolveErr != nil {
					return nil, resolveErr
				}
				for _, ip := range ips {
					if !isPublicIP(ip.IP) {
						return nil, fmt.Errorf("private or local resource target is not allowed")
					}
				}
				dialer := &net.Dialer{Timeout: 10 * time.Second}
				return dialer.DialContext(dialCtx, network, net.JoinHostPort(host, port))
			},
		},
	}
	req, err := gohttp.NewRequestWithContext(ctx, gohttp.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "gopeed")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != gohttp.StatusOK {
		return nil, fmt.Errorf("unexpected resource status: %d", resp.StatusCode)
	}
	reader := io.Reader(resp.Body)
	if limit > 0 {
		reader = io.LimitReader(resp.Body, limit+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if limit > 0 && int64(len(body)) > limit {
		return nil, fmt.Errorf("resource exceeds the %d byte limit", limit)
	}
	if validate != nil {
		if err := validate(body); err != nil {
			return nil, err
		}
	}
	return body, nil
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast())
}
