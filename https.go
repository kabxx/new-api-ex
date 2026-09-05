package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

const (
	defaultHTTPSPort     = "3001"
	defaultHTTPSCertFile = "/data/certs/server.crt"
	defaultHTTPSKeyFile  = "/data/certs/server.key"
)

// startHTTPSServer starts the optional local HTTPS endpoint. A nil server means
// HTTPS_ENABLED was explicitly disabled.
func startHTTPSServer(handler http.Handler) (*http.Server, error) {
	if !common.GetEnvOrDefaultBool("HTTPS_ENABLED", true) {
		return nil, nil
	}

	port := strings.TrimSpace(common.GetEnvOrDefaultString("HTTPS_PORT", defaultHTTPSPort))
	if port == "" {
		return nil, errors.New("HTTPS_PORT cannot be empty")
	}
	certFile := common.GetEnvOrDefaultString("HTTPS_CERT_FILE", defaultHTTPSCertFile)
	keyFile := common.GetEnvOrDefaultString("HTTPS_KEY_FILE", defaultHTTPSKeyFile)
	if err := ensureTLSCertificate(certFile, keyFile); err != nil {
		return nil, err
	}

	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		return nil, fmt.Errorf("listen on HTTPS port %s: %w", port, err)
	}

	srv := &http.Server{
		Addr:    ":" + port,
		Handler: handler,
	}
	go func() {
		if err := srv.ServeTLS(listener, certFile, keyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
			common.SysError("HTTPS server stopped: " + err.Error())
		}
	}()
	return srv, nil
}

func ensureTLSCertificate(certFile, keyFile string) error {
	certPEM, certErr := os.ReadFile(certFile)
	keyPEM, keyErr := os.ReadFile(keyFile)
	certExists := certErr == nil
	keyExists := keyErr == nil
	if certErr != nil && !errors.Is(certErr, os.ErrNotExist) {
		return fmt.Errorf("read HTTPS certificate %s: %w", certFile, certErr)
	}
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return fmt.Errorf("read HTTPS private key %s: %w", keyFile, keyErr)
	}

	if certExists || keyExists {
		if !certExists || !keyExists {
			return fmt.Errorf("HTTPS certificate and private key must both exist (%s, %s)", certFile, keyFile)
		}
		if err := validateTLSCertificate(certPEM, keyPEM); err != nil {
			return fmt.Errorf("validate existing HTTPS certificate: %w", err)
		}
		return nil
	}

	certDir := filepath.Dir(certFile)
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		return fmt.Errorf("create HTTPS certificate directory %s: %w", certDir, err)
	}
	keyDir := filepath.Dir(keyFile)
	if keyDir != certDir {
		if err := os.MkdirAll(keyDir, 0o700); err != nil {
			return fmt.Errorf("create HTTPS private key directory %s: %w", keyDir, err)
		}
	}

	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate HTTPS private key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serialNumber, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return fmt.Errorf("generate HTTPS certificate serial number: %w", err)
	}

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serialNumber,
		Subject:               pkix.Name{CommonName: "new-api local HTTPS"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	template.DNSNames, template.IPAddresses = httpsCertificateNames()
	derBytes, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return fmt.Errorf("create HTTPS certificate: %w", err)
	}
	keyBytes, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return fmt.Errorf("marshal HTTPS private key: %w", err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes})
	if err := os.WriteFile(certFile, certPEM, 0o644); err != nil {
		return fmt.Errorf("write HTTPS certificate %s: %w", certFile, err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return fmt.Errorf("write HTTPS private key %s: %w", keyFile, err)
	}
	common.SysLog("generated self-signed HTTPS certificate at " + certFile)
	return nil
}

func validateTLSCertificate(certPEM, keyPEM []byte) error {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return err
	}
	if len(pair.Certificate) == 0 {
		return errors.New("certificate chain is empty")
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return err
	}
	if time.Now().After(cert.NotAfter) {
		return fmt.Errorf("certificate expired on %s", cert.NotAfter.Format(time.RFC3339))
	}
	return nil
}

func httpsCertificateNames() ([]string, []net.IP) {
	dnsNames := []string{"localhost"}
	dnsSeen := map[string]struct{}{"localhost": {}}
	ipAddresses := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	ipSeen := map[string]struct{}{"127.0.0.1": {}, "::1": {}}
	for _, name := range strings.Split(os.Getenv("HTTPS_CERT_HOSTNAMES"), ",") {
		name = strings.TrimSpace(name)
		if name != "" {
			if _, exists := dnsSeen[name]; exists {
				continue
			}
			dnsNames = append(dnsNames, name)
			dnsSeen[name] = struct{}{}
		}
	}
	for _, value := range strings.Split(os.Getenv("HTTPS_CERT_IPS"), ",") {
		ip := net.ParseIP(strings.TrimSpace(value))
		if ip != nil {
			key := ip.String()
			if _, exists := ipSeen[key]; exists {
				continue
			}
			ipAddresses = append(ipAddresses, ip)
			ipSeen[key] = struct{}{}
		}
	}
	return dnsNames, ipAddresses
}
