// Package engine constructs independently owned Docker Engine clients.
package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	moby "github.com/moby/moby/client"
)

// Options is specific to one endpoint. Timeout bounds connection setup and
// waiting for response headers; the caller's context owns streaming operations.
type Options struct {
	Host        string
	APIVersion  string
	Timeout     time.Duration
	TLSConfig   *tls.Config
	DialContext func(context.Context, string, string) (net.Conn, error)
	Proxy       func(*http.Request) (*url.URL, error)
}

func New(opts Options) (*moby.Client, error) {
	if opts.Host == "" {
		return nil, errors.New("Docker endpoint is required")
	}
	u, err := moby.ParseHostURL(opts.Host)
	if err != nil {
		return nil, errors.New("invalid Docker endpoint")
	}
	switch u.Scheme {
	case "unix", "npipe":
		if opts.TLSConfig != nil {
			return nil, errors.New("Docker TLS requires a TCP endpoint")
		}
	case "tcp":
		addr, e := url.Parse(opts.Host)
		if e != nil || addr.User != nil || addr.Hostname() == "" || addr.RawQuery != "" || addr.Fragment != "" {
			return nil, errors.New("invalid Docker TCP endpoint")
		}
	default:
		return nil, fmt.Errorf("unsupported Docker endpoint transport %q", u.Scheme)
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	if timeout < 0 {
		return nil, errors.New("Docker timeout must be positive")
	}
	transport := &http.Transport{MaxIdleConns: 6, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: timeout, ResponseHeaderTimeout: timeout}
	scheme := "http"
	if opts.TLSConfig != nil {
		transport.TLSClientConfig = opts.TLSConfig.Clone()
		scheme = "https"
	}
	optsList := []moby.Opt{moby.WithHTTPClient(&http.Client{Transport: transport, CheckRedirect: moby.CheckRedirect}), moby.WithHost(opts.Host), moby.WithScheme(scheme)}
	if opts.APIVersion != "" {
		optsList = append(optsList, moby.WithAPIVersion(opts.APIVersion))
	}
	dial := opts.DialContext
	if dial == nil && u.Scheme == "tcp" {
		d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	if opts.DialContext != nil && (u.Scheme == "unix" || u.Scheme == "npipe") {
		// net/http supplies Docker's synthetic HTTP host for socket transports.
		// Give an injected dialer the real daemon socket selected by the caller.
		dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return opts.DialContext(ctx, u.Scheme, u.Host)
		}
	}
	if dial != nil {
		optsList = append(optsList, moby.WithDialContext(dial))
	}
	cli, err := moby.New(optsList...)
	if err != nil {
		return nil, err
	}
	// WithHost configures socket transport and the process proxy for TCP. An
	// endpoint owns its proxy policy, including an explicitly direct connection.
	if u.Scheme == "tcp" {
		transport.Proxy = opts.Proxy
	}
	return cli, nil
}
