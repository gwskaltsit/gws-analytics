package platforms

import (
	"net/http"
	"net/url"
	"strings"
)

// ProxyTransport builds an *http.Transport with the given proxy (or a plain transport if proxy is empty).
func ProxyTransport(proxy string) *http.Transport {
	transport := &http.Transport{}
	if proxy == "" {
		return transport
	}

	proxyURL, err := ParseProxyURL(proxy)
	if err != nil {
		return transport
	}

	transport.Proxy = http.ProxyURL(proxyURL)
	return transport
}

// ParseProxyURL parses a proxy string in several formats:
//   - http://user:pass@host:port (standard URL)
//   - socks5://user:pass@host:port
//   - scheme://host:port:user:pass (alternative)
//   - user:pass@host:port (no scheme → http)
//   - host:port:user:pass
//   - host:port
func ParseProxyURL(proxy string) (*url.URL, error) {
	proxy = strings.TrimSpace(proxy)

	// user:pass@host:port without a scheme → prepend http://
	if strings.Contains(proxy, "@") && !strings.Contains(proxy, "://") {
		return url.Parse("http://" + proxy)
	}

	// Alternative format: scheme://host:port:user:pass
	if idx := strings.Index(proxy, "://"); idx != -1 {
		scheme := proxy[:idx]
		rest := proxy[idx+3:]
		parts := strings.SplitN(rest, ":", 4)
		if len(parts) == 4 && !strings.Contains(parts[0], "@") {
			host := parts[0]
			port := parts[1]
			user := parts[2]
			pass := parts[3]
			return &url.URL{
				Scheme: scheme,
				User:   url.UserPassword(user, pass),
				Host:   host + ":" + port,
			}, nil
		}
	}

	// host:port:user:pass without a scheme
	if !strings.Contains(proxy, "://") && !strings.Contains(proxy, "@") {
		parts := strings.SplitN(proxy, ":", 4)
		if len(parts) == 4 {
			return &url.URL{
				Scheme: "http",
				User:   url.UserPassword(parts[2], parts[3]),
				Host:   parts[0] + ":" + parts[1],
			}, nil
		}
		// host:port — proxy without authentication
		if len(parts) == 2 {
			return &url.URL{
				Scheme: "http",
				Host:   proxy,
			}, nil
		}
	}

	// Standard URL
	return url.Parse(proxy)
}
