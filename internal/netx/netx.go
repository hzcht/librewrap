// Package netx builds HTTP transports for upstream providers with explicit
// proxy routing.
package netx

import (
	"net/http"
	"net/url"
	"time"
)

// Transport returns an upstream transport configured for the proxy route:
// "" uses HTTP_PROXY/HTTPS_PROXY/NO_PROXY from the environment, "direct"
// disables proxying, and any other value is an explicit http(s)/socks5 URL.
// Config validation rejects malformed values before Transport is called.
func Transport(route string, responseHeaderTimeout time.Duration) *http.Transport {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: time.Second,
	}
	switch route {
	case "":
	case "direct":
		tr.Proxy = nil
	default:
		if u, err := url.Parse(route); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return tr
}
