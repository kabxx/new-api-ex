package service

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

func parseSystemProxyURL(proxySpec string, requestScheme string) (*url.URL, error) {
	proxySpec = strings.TrimSpace(proxySpec)
	if proxySpec == "" {
		return nil, nil
	}

	requestScheme = strings.ToLower(strings.TrimSpace(requestScheme))
	genericProxy := ""
	for _, entry := range strings.Split(proxySpec, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, value, hasKey := strings.Cut(entry, "=")
		if !hasKey {
			genericProxy = entry
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), requestScheme) {
			genericProxy = strings.TrimSpace(value)
			break
		}
	}
	if genericProxy == "" {
		return nil, nil
	}

	if !strings.Contains(genericProxy, "://") {
		genericProxy = "http://" + genericProxy
	}
	proxyURL, err := url.Parse(genericProxy)
	if err != nil {
		return nil, fmt.Errorf("invalid system proxy %q: %w", genericProxy, err)
	}
	if proxyURL.Scheme != "http" && proxyURL.Scheme != "https" {
		return nil, fmt.Errorf("unsupported system proxy scheme %q", proxyURL.Scheme)
	}
	if proxyURL.Host == "" {
		return nil, fmt.Errorf("system proxy %q has no host", genericProxy)
	}
	return proxyURL, nil
}

func systemProxyBypassesHost(host string, bypassSpec string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}

	for _, entry := range strings.Split(bypassSpec, ";") {
		pattern := strings.ToLower(strings.TrimSpace(entry))
		if pattern == "" {
			continue
		}
		if pattern == "<local>" && !strings.Contains(host, ".") {
			return true
		}
		if strings.EqualFold(pattern, host) || windowsProxyPatternMatches(pattern, host) {
			return true
		}
	}
	return false
}

func windowsProxyPatternMatches(pattern string, value string) bool {
	if !strings.ContainsAny(pattern, "*?") {
		return false
	}
	matched, err := path.Match(pattern, value)
	return err == nil && matched
}
