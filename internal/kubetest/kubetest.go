// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kubetest runs a real kube-apiserver and etcd for tests, from the
// binaries the envtest project publishes. There is no controller manager,
// scheduler or kubelet: what a controller would do, a test does itself.
//
// Only tests import it.
package kubetest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Server is a running API server.
type Server struct {
	// Config reaches the server as a cluster administrator.
	Config *rest.Config
	procs  []*exec.Cmd
}

// Start runs etcd and kube-apiserver from the binaries in assets, keeping
// their state and logs in dir, and returns once the server is ready. The
// children get an explicit, empty environment.
func Start(ctx context.Context, assets, dir string) (s *Server, err error) {
	s = &Server{}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Stop())
		}
	}()
	certs, err := writeCerts(dir)
	if err != nil {
		return nil, err
	}
	etcdPort, peerPort, apiPort, err := freePorts()
	if err != nil {
		return nil, err
	}
	etcdURL := "http://127.0.0.1:" + strconv.Itoa(etcdPort)
	if err := s.run(filepath.Join(assets, "etcd"), filepath.Join(dir, "etcd.log"),
		"--data-dir="+filepath.Join(dir, "etcd"),
		"--listen-client-urls="+etcdURL,
		"--advertise-client-urls="+etcdURL,
		"--listen-peer-urls=http://127.0.0.1:"+strconv.Itoa(peerPort),
		"--unsafe-no-fsync=true",
	); err != nil {
		return nil, err
	}
	if err := s.run(filepath.Join(assets, "kube-apiserver"), filepath.Join(dir, "apiserver.log"),
		"--etcd-servers="+etcdURL,
		"--bind-address=127.0.0.1",
		"--secure-port="+strconv.Itoa(apiPort),
		"--cert-dir="+dir,
		"--tls-cert-file="+certs.serverCert,
		"--tls-private-key-file="+certs.serverKey,
		"--client-ca-file="+certs.ca,
		"--service-account-issuer=https://kubetest.invalid",
		"--service-account-key-file="+certs.saKey,
		"--service-account-signing-key-file="+certs.saKey,
		"--service-cluster-ip-range=10.0.0.0/24",
		"--authorization-mode=RBAC",
		"--disable-admission-plugins=ServiceAccount",
		"--allow-privileged=true",
	); err != nil {
		return nil, err
	}
	s.Config = &rest.Config{
		Host:            "https://127.0.0.1:" + strconv.Itoa(apiPort),
		TLSClientConfig: rest.TLSClientConfig{CAData: certs.caPEM, CertData: certs.clientCert, KeyData: certs.clientKey},
		QPS:             1000,
		Burst:           2000,
	}
	if err := s.waitReady(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) run(bin, logPath string, args ...string) error {
	logFile, err := os.Create(logPath) //nolint:gosec // a path the test chose
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, args...) //nolint:gosec,noctx // the test's own binaries; Stop ends them
	cmd.Env = []string{}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return errors.Join(fmt.Errorf("kubetest: starting %s: %w", filepath.Base(bin), err), logFile.Close())
	}
	s.procs = append(s.procs, cmd)
	return nil
}

func (s *Server) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cs, err := kubernetes.NewForConfig(s.Config)
	if err != nil {
		return err
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		body, rerr := cs.Discovery().RESTClient().Get().AbsPath("/readyz").DoRaw(ctx)
		if rerr == nil && string(body) == "ok" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("kubetest: the API server never became ready: %w", errors.Join(ctx.Err(), rerr))
		case <-tick.C:
		}
	}
}

// Stop ends the server and etcd, newest first.
func (s *Server) Stop() error {
	var errs []error
	for i := len(s.procs) - 1; i >= 0; i-- {
		p := s.procs[i]
		if err := p.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, err)
		}
		_ = p.Wait() //nolint:errcheck // a killed process always reports an error
	}
	s.procs = nil
	return errors.Join(errs...)
}

func freePorts() (a, b, c int, err error) {
	ports := make([]int, 0, 3)
	for range 3 {
		l, lerr := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // a port probe
		if lerr != nil {
			return 0, 0, 0, lerr
		}
		addr, ok := l.Addr().(*net.TCPAddr)
		if !ok {
			return 0, 0, 0, errors.Join(errors.New("kubetest: not a TCP address"), l.Close())
		}
		ports = append(ports, addr.Port)
		if cerr := l.Close(); cerr != nil {
			return 0, 0, 0, cerr
		}
	}
	return ports[0], ports[1], ports[2], nil
}

type certFiles struct {
	ca, serverCert, serverKey, saKey string
	caPEM, clientCert, clientKey     []byte
}

// writeCerts makes a CA, a serving certificate for 127.0.0.1, an
// administrator's client certificate and a service account key.
func writeCerts(dir string) (*certFiles, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubetest-ca"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, caKey.Public(), caKey)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	f := &certFiles{caPEM: pemBlock("CERTIFICATE", caDER)}
	serverCert, serverKey, err := leaf(ca, caKey, 2, &x509.Certificate{
		Subject: pkix.Name{CommonName: "kube-apiserver"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames: []string{"localhost"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return nil, err
	}
	f.clientCert, f.clientKey, err = leaf(ca, caKey, 3, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "admin", Organization: []string{"system:masters"}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return nil, err
	}
	_, saKey, err := newKey()
	if err != nil {
		return nil, err
	}
	files := map[*string]struct {
		name string
		data []byte
	}{
		&f.ca: {"ca.crt", f.caPEM}, &f.serverCert: {"server.crt", serverCert},
		&f.serverKey: {"server.key", serverKey}, &f.saKey: {"sa.key", saKey},
	}
	for dst, file := range files {
		*dst = filepath.Join(dir, file.name)
		if err := os.WriteFile(*dst, file.data, 0o600); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func leaf(
	ca *x509.Certificate,
	caKey crypto.Signer,
	serial int64,
	tmpl *x509.Certificate,
) (certPEM, keyPEM []byte, err error) {
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	tmpl.SerialNumber = big.NewInt(serial)
	tmpl.NotBefore, tmpl.NotAfter = ca.NotBefore, ca.NotAfter
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, key.Public(), caKey)
	if err != nil {
		return nil, nil, err
	}
	return pemBlock("CERTIFICATE", der), keyPEM, nil
}

func newKey() (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return key, pemBlock("EC PRIVATE KEY", der), nil
}

func pemBlock(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}
