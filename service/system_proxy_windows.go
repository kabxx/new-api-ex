//go:build windows

package service

import (
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winHTTPAccessTypeNoProxy        = 1
	winHTTPAutoProxyAutoDetect      = 1
	winHTTPAutoProxyConfigURL       = 2
	winHTTPAutoDetectTypeDHCP       = 1
	winHTTPAutoDetectTypeDNS        = 2
	winHTTPProxyAccessTypeNoProxy   = 1
	winHTTPProxyAccessTypeNamed     = 3
	winHTTPProxyAccessTypeAutomatic = 4
)

type winHTTPCurrentUserIEProxyConfig struct {
	fAutoDetect       int32
	lpszAutoConfigURL *uint16
	lpszProxy         *uint16
	lpszProxyBypass   *uint16
}

type winHTTPAutoProxyOptions struct {
	dwFlags                uint32
	dwAutoDetectFlags      uint32
	lpszAutoConfigURL      *uint16
	lpvReserved            unsafe.Pointer
	dwReserved             uint32
	fAutoLogonIfChallenged int32
}

type winHTTPProxyInfo struct {
	dwAccessType    uint32
	lpszProxy       *uint16
	lpszProxyBypass *uint16
}

var (
	winHTTPDLL                            = windows.NewLazySystemDLL("winhttp.dll")
	winHTTPOpen                           = winHTTPDLL.NewProc("WinHttpOpen")
	winHTTPGetIEProxyConfigForCurrentUser = winHTTPDLL.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	winHTTPGetProxyForURL                 = winHTTPDLL.NewProc("WinHttpGetProxyForUrl")
	kernel32DLL                           = windows.NewLazySystemDLL("kernel32.dll")
	globalFree                            = kernel32DLL.NewProc("GlobalFree")

	winHTTPSessionOnce sync.Once
	winHTTPSession     uintptr
	winHTTPSessionErr  error
)

func systemProxyFunc() func(*http.Request) (*url.URL, error) {
	return resolveWindowsSystemProxy
}

func resolveWindowsSystemProxy(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("cannot resolve system proxy for an empty request")
	}

	var config winHTTPCurrentUserIEProxyConfig
	result, _, callErr := winHTTPGetIEProxyConfigForCurrentUser.Call(uintptr(unsafe.Pointer(&config)))
	if result == 0 {
		if isWindowsNoProxyConfigError(callErr) {
			return nil, nil
		}
		return nil, fmt.Errorf("read Windows system proxy configuration: %w", callErr)
	}
	defer freeWindowsProxyString(config.lpszAutoConfigURL)
	defer freeWindowsProxyString(config.lpszProxy)
	defer freeWindowsProxyString(config.lpszProxyBypass)

	if config.fAutoDetect != 0 || config.lpszAutoConfigURL != nil {
		proxyURL, bypass, err := resolveWindowsAutoProxy(req, config)
		if err == nil {
			if systemProxyBypassesHost(req.URL.Hostname(), bypass) {
				return nil, nil
			}
			return proxyURL, nil
		}
		if config.lpszProxy == nil {
			return nil, err
		}
	}

	if config.lpszProxy == nil {
		return nil, nil
	}
	proxyURL, err := parseSystemProxyURL(
		windows.UTF16PtrToString(config.lpszProxy),
		req.URL.Scheme,
	)
	if err != nil {
		return nil, err
	}
	if systemProxyBypassesHost(req.URL.Hostname(), windows.UTF16PtrToString(config.lpszProxyBypass)) {
		return nil, nil
	}
	return proxyURL, nil
}

func resolveWindowsAutoProxy(req *http.Request, config winHTTPCurrentUserIEProxyConfig) (*url.URL, string, error) {
	session, err := getWinHTTPSession()
	if err != nil {
		return nil, "", err
	}

	options := winHTTPAutoProxyOptions{
		fAutoLogonIfChallenged: 1,
	}
	if config.fAutoDetect != 0 {
		options.dwFlags |= winHTTPAutoProxyAutoDetect
		options.dwAutoDetectFlags = winHTTPAutoDetectTypeDHCP | winHTTPAutoDetectTypeDNS
	}
	if config.lpszAutoConfigURL != nil {
		options.dwFlags |= winHTTPAutoProxyConfigURL
		options.lpszAutoConfigURL = config.lpszAutoConfigURL
	}

	requestURL, err := windows.UTF16PtrFromString(req.URL.String())
	if err != nil {
		return nil, "", fmt.Errorf("encode request URL for Windows proxy resolver: %w", err)
	}
	var info winHTTPProxyInfo
	result, _, callErr := winHTTPGetProxyForURL.Call(
		session,
		uintptr(unsafe.Pointer(requestURL)),
		uintptr(unsafe.Pointer(&options)),
		uintptr(unsafe.Pointer(&info)),
	)
	if result == 0 {
		return nil, "", fmt.Errorf("resolve Windows automatic proxy: %w", callErr)
	}
	defer freeWindowsProxyString(info.lpszProxy)
	defer freeWindowsProxyString(info.lpszProxyBypass)

	if info.dwAccessType == winHTTPProxyAccessTypeNoProxy || info.lpszProxy == nil {
		return nil, windows.UTF16PtrToString(info.lpszProxyBypass), nil
	}
	if info.dwAccessType != winHTTPProxyAccessTypeNamed && info.dwAccessType != winHTTPProxyAccessTypeAutomatic {
		return nil, "", fmt.Errorf("unsupported Windows proxy access type: %d", info.dwAccessType)
	}
	proxyURL, err := parseSystemProxyURL(windows.UTF16PtrToString(info.lpszProxy), req.URL.Scheme)
	if err != nil {
		return nil, "", err
	}
	return proxyURL, windows.UTF16PtrToString(info.lpszProxyBypass), nil
}

func getWinHTTPSession() (uintptr, error) {
	winHTTPSessionOnce.Do(func() {
		userAgent, err := windows.UTF16PtrFromString("new-api")
		if err != nil {
			winHTTPSessionErr = err
			return
		}
		handle, _, callErr := winHTTPOpen.Call(
			uintptr(unsafe.Pointer(userAgent)),
			winHTTPAccessTypeNoProxy,
			0,
			0,
			0,
		)
		if handle == 0 {
			winHTTPSessionErr = fmt.Errorf("open Windows proxy resolver: %w", callErr)
			return
		}
		winHTTPSession = handle
	})
	if winHTTPSessionErr != nil {
		return 0, winHTTPSessionErr
	}
	return winHTTPSession, nil
}

func freeWindowsProxyString(value *uint16) {
	if value != nil {
		_, _, _ = globalFree.Call(uintptr(unsafe.Pointer(value)))
	}
}

func isWindowsNoProxyConfigError(err error) bool {
	errno, ok := err.(windows.Errno)
	if !ok {
		return false
	}
	return errno == windows.ERROR_FILE_NOT_FOUND || errno == windows.ERROR_PATH_NOT_FOUND || errno == windows.ERROR_NOT_FOUND
}
