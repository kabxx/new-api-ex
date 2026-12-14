//go:build !windows

package service

import (
	"net/http"
	"net/url"
)

func systemProxyFunc() func(*http.Request) (*url.URL, error) {
	return http.ProxyFromEnvironment
}
