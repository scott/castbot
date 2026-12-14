package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	dockerCAValidYears     = 10
	dockerServerValidYears = 5
	dockerCertRenewWindow  = 30 * 24 * time.Hour
)

type dockerTLSBundle struct {
	CACertPath     string
	ServerCertPath string
	ServerKeyPath  string
	ServerCert     tls.Certificate
}

// ensureDockerTLS loads or generates a persisted local CA and a server certificate
// signed by that CA under caDir. Existing CA material is reused across restarts.
// If the server certificate is missing, near expiry, or does not cover the configured
// hostAddr SAN, a new server certificate is issued using the same persisted CA.
func ensureDockerTLS(caDir, hostAddr string, nowFn func() time.Time) (dockerTLSBundle, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	if err := os.MkdirAll(caDir, 0o700); err != nil {
		return dockerTLSBundle{}, fmt.Errorf("docker ca dir: %w", err)
	}

	caCertPath := filepath.Join(caDir, "ca.pem")
	caKeyPath := filepath.Join(caDir, "ca-key.pem")
	srvCertPath := filepath.Join(caDir, "server.pem")
	srvKeyPath := filepath.Join(caDir, "server-key.pem")

	caCert, caKey, caReused := loadValidCA(caCertPath, caKeyPath, now)
	if !caReused {
		var err error
		caCert, caKey, err = generateLocalCA(caCertPath, caKeyPath, now)
		if err != nil {
			return dockerTLSBundle{}, err
		}
	}

	dnsSANs, ipSANs, verifyHosts := requiredServerSANs(hostAddr)
	if caReused {
		if pair, ok := loadValidServerCert(srvCertPath, srvKeyPath, caCert, verifyHosts, now); ok {
			return dockerTLSBundle{
				CACertPath:     caCertPath,
				ServerCertPath: srvCertPath,
				ServerKeyPath:  srvKeyPath,
				ServerCert:     pair,
			}, nil
		}
	}

	pair, err := generateServerCert(srvCertPath, srvKeyPath, caCert, caKey, dnsSANs, ipSANs, now)
	if err != nil {
		return dockerTLSBundle{}, err
	}
	return dockerTLSBundle{
		CACertPath:     caCertPath,
		ServerCertPath: srvCertPath,
		ServerKeyPath:  srvKeyPath,
		ServerCert:     pair,
	}, nil
}

func requiredServerSANs(hostAddr string) (dnsNames []string, ips []net.IP, verifyHosts []string) {
	dnsSeen := map[string]bool{}
	ipSeen := map[string]bool{}
	addDNS := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		lower := strings.ToLower(name)
		if dnsSeen[lower] {
			return
		}
		dnsSeen[lower] = true
		dnsNames = append(dnsNames, name)
		verifyHosts = append(verifyHosts, name)
	}
	addIP := func(ip net.IP) {
		if ip == nil {
			return
		}
		key := ip.String()
		if ipSeen[key] {
			return
		}
		ipSeen[key] = true
		ips = append(ips, ip)
		verifyHosts = append(verifyHosts, key)
	}

	addDNS("host.docker.internal")
	addDNS("localhost")
	addIP(net.ParseIP("127.0.0.1"))
	addIP(net.ParseIP("::1"))

	trimmed := strings.Trim(strings.TrimSpace(hostAddr), "[]")
	if trimmed != "" {
		if ip := net.ParseIP(trimmed); ip != nil {
			addIP(ip)
		} else {
			addDNS(trimmed)
		}
	}
	return dnsNames, ips, verifyHosts
}

func loadValidCA(certPath, keyPath string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, bool) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || len(pair.Certificate) == 0 {
		return nil, nil, false
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !cert.IsCA {
		return nil, nil, false
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, false
	}
	if now.Before(cert.NotBefore) || !cert.NotAfter.After(now.Add(dockerCertRenewWindow)) {
		return nil, nil, false
	}
	_ = os.Chmod(keyPath, 0o600)
	_ = os.Chmod(certPath, 0o644)
	return cert, key, true
}

func loadValidServerCert(certPath, keyPath string, caCert *x509.Certificate, verifyHosts []string, now time.Time) (tls.Certificate, bool) {
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || len(pair.Certificate) == 0 {
		return tls.Certificate{}, false
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.IsCA {
		return tls.Certificate{}, false
	}
	if now.Before(leaf.NotBefore) || !leaf.NotAfter.After(now.Add(dockerCertRenewWindow)) {
		return tls.Certificate{}, false
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:       roots,
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return tls.Certificate{}, false
	}
	for _, host := range verifyHosts {
		if err := leaf.VerifyHostname(host); err != nil {
			return tls.Certificate{}, false
		}
	}
	_ = os.Chmod(keyPath, 0o600)
	_ = os.Chmod(certPath, 0o644)
	return pair, true
}

func generateLocalCA(certPath, keyPath string, now time.Time) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ca key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, fmt.Errorf("ca serial: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal ca public key: %w", err)
	}
	ski := sha256.Sum256(pubDER)

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: "castbot local CA",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(dockerCAValidYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		SubjectKeyId:          ski[:20],
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("sign ca cert: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, nil, fmt.Errorf("parse ca cert: %w", err)
	}

	keyPEM, err := marshalECKeyPEM(key)
	if err != nil {
		return nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	if err := writeFileMode(keyPath, keyPEM, 0o600); err != nil {
		return nil, nil, fmt.Errorf("write ca key: %w", err)
	}
	if err := writeFileMode(certPath, certPEM, 0o644); err != nil {
		return nil, nil, fmt.Errorf("write ca cert: %w", err)
	}
	return cert, key, nil
}

func generateServerCert(certPath, keyPath string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, dnsNames []string, ips []net.IP, now time.Time) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate server key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("server serial: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("marshal server public key: %w", err)
	}
	ski := sha256.Sum256(pubDER)

	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: "castbot local control plane",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(dockerServerValidYears, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		SubjectKeyId:          ski[:20],
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("sign server cert: %w", err)
	}

	keyPEM, err := marshalECKeyPEM(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	if err := writeFileMode(keyPath, keyPEM, 0o600); err != nil {
		return tls.Certificate{}, fmt.Errorf("write server key: %w", err)
	}
	if err := writeFileMode(certPath, certPEM, 0o644); err != nil {
		return tls.Certificate{}, fmt.Errorf("write server cert: %w", err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load server key pair: %w", err)
	}
	return pair, nil
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	if n.Sign() <= 0 {
		return big.NewInt(1), nil
	}
	return n, nil
}

func marshalECKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

func writeFileMode(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, mode)
}

func startCastletTLS(addr string, cert tls.Certificate, handler http.Handler) (int, func(context.Context) error, error) {
	tcpLn, err := net.Listen("tcp", addr)
	if err != nil {
		return 0, nil, fmt.Errorf("listen castlet tls %s: %w", addr, err)
	}
	tcpAddr, ok := tcpLn.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		_ = tcpLn.Close()
		return 0, nil, errors.New("castlet tls listener has no tcp port")
	}
	tlsCfg := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
	}
	tlsLn := tls.NewListener(tcpLn, tlsCfg)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("castlet tls listener stopped: %v", err)
		}
	}()
	return tcpAddr.Port, srv.Shutdown, nil
}

func dockerExtraHost(hostAddr string) string {
	trimmed := strings.Trim(strings.TrimSpace(hostAddr), "[]")
	if trimmed == "" {
		trimmed = "host.docker.internal"
	}
	if net.ParseIP(trimmed) != nil {
		return "none"
	}
	return trimmed + ":host-gateway"
}

func dockerControlURL(hostAddr string, port int) string {
	trimmed := strings.Trim(strings.TrimSpace(hostAddr), "[]")
	if trimmed == "" {
		trimmed = "host.docker.internal"
	}
	return "https://" + net.JoinHostPort(trimmed, strconv.Itoa(port))
}
