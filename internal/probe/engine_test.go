package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPStatusRedirectAndPrivateAddresses(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(204)
		case "/redirect":
			http.Redirect(w, r, "/ok", 302)
		case "/loop":
			http.Redirect(w, r, "/loop", 302)
		default:
			w.WriteHeader(503)
		}
	}))
	defer s.Close()
	e := Engine{AllowPrivate: true}
	for _, tc := range []struct {
		path    string
		status  int
		success bool
	}{{"/ok", 204, true}, {"/ok", 200, false}, {"/bad", 0, false}, {"/redirect", 204, true}, {"/loop", 0, false}} {
		r := e.Run(context.Background(), "test", Check{ID: "web", Kind: "http", Target: s.URL + tc.path, ExpectedStatus: tc.status, TimeoutSeconds: 2})
		if r.Success != tc.success {
			t.Errorf("%s: %+v", tc.path, r)
		}
		if r.ID == "" || r.DurationMS <= 0 {
			t.Errorf("missing measurement: %+v", r)
		}
	}
	r := (Engine{}).Run(context.Background(), "test", Check{ID: "blocked", Kind: "http", Target: s.URL, TimeoutSeconds: 2})
	if r.Success || !strings.Contains(r.Error, "non-public address") {
		t.Fatalf("private endpoint was not blocked: %+v", r)
	}
	r = (Engine{}).Run(context.Background(), "test", Check{ID: "blocked", Kind: "http", Target: strings.Replace(s.URL, "127.0.0.1", "localhost", 1), TimeoutSeconds: 2})
	if r.Success {
		t.Fatal("hostname resolving to loopback was not blocked")
	}
}

func TestHTTPTimeout(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	r := (Engine{AllowPrivate: true}).Run(context.Background(), "test", Check{ID: "timeout", Kind: "http", Target: s.URL, TimeoutSeconds: 1})
	if r.Success || r.DurationMS < 900 || r.DurationMS > 2500 {
		t.Fatalf("timeout not enforced: %+v", r)
	}
}

func TestTCPAndTLS(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "local test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	s.StartTLS()
	defer s.Close()
	target := s.Listener.Addr().String()
	e := Engine{AllowPrivate: true, RootCAs: roots}
	for _, kind := range []string{"tcp", "tls"} {
		r := e.Run(context.Background(), "test", Check{ID: kind, Kind: kind, Target: target, TimeoutSeconds: 2, TLSMinDays: 1})
		if !r.Success {
			t.Fatalf("%s: %+v", kind, r)
		}
	}
	r := e.Run(context.Background(), "test", Check{ID: "expires", Kind: "tls", Target: target, TimeoutSeconds: 2, TLSMinDays: 3})
	if r.Success || r.Certificate == nil || r.Certificate.DaysLeft > 2 {
		t.Fatalf("expiry threshold failed: %+v", r)
	}
	r = (Engine{AllowPrivate: true}).Run(context.Background(), "test", Check{ID: "untrusted", Kind: "tls", Target: target, TimeoutSeconds: 2})
	if r.Success {
		t.Fatal("untrusted certificate was accepted")
	}
}

func TestDNSWithLocalResolver(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, peer, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}
			q := append([]byte{}, buffer[:n]...)
			if len(q) < 17 {
				continue
			}
			end := 12
			for end < len(q) && q[end] != 0 {
				end += int(q[end]) + 1
			}
			end += 5
			if end > len(q) {
				continue
			}
			qtype := binary.BigEndian.Uint16(q[end-4 : end-2])
			var data []byte
			switch qtype {
			case 1:
				data = []byte{203, 0, 113, 9}
			case 16:
				data = append([]byte{5}, []byte("hello")...)
			default:
				continue
			}
			response := make([]byte, 12)
			copy(response[:2], q[:2])
			binary.BigEndian.PutUint16(response[2:4], 0x8180)
			binary.BigEndian.PutUint16(response[4:6], 1)
			binary.BigEndian.PutUint16(response[6:8], 1)
			response = append(response, q[12:end]...)
			response = append(response, 0xc0, 0x0c, byte(qtype>>8), byte(qtype), 0, 1, 0, 0, 0, 30, byte(len(data)>>8), byte(len(data)))
			response = append(response, data...)
			conn.WriteTo(response, peer)
		}
	}()
	for _, tc := range []struct {
		record, expected string
		success          bool
	}{{"A", "203.0.113.9", true}, {"TXT", "hello", true}, {"TXT", "wrong", false}} {
		r := (Engine{AllowPrivate: true}).Run(context.Background(), "test", Check{ID: "dns", Kind: "dns", Target: "probe.test", DNSRecord: tc.record, DNSServer: conn.LocalAddr().String(), ExpectedValue: tc.expected, TimeoutSeconds: 2})
		if r.Success != tc.success {
			t.Errorf("%s: %+v", tc.record, r)
		}
	}
}

func TestRoundBoundsConcurrency(t *testing.T) {
	var active, maximum atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			m := maximum.Load()
			if n <= m || maximum.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(200)
	}))
	defer s.Close()
	c := Config{Concurrency: 2, AllowPrivate: true}
	for i := 0; i < 8; i++ {
		c.Checks = append(c.Checks, Check{ID: "test", Kind: "http", Target: s.URL, TimeoutSeconds: 2})
	}
	results := Round(context.Background(), c, "node")
	if len(results) != 8 || maximum.Load() > 2 || maximum.Load() < 2 {
		t.Fatalf("concurrency=%d, results=%d", maximum.Load(), len(results))
	}
	for _, r := range results {
		if !r.Success {
			t.Fatal(r.Error)
		}
	}
}

func TestPublicIP(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1", "10.0.0.1", "169.254.169.254", "100.64.1.2", "192.0.2.1", "198.18.0.1", "224.0.0.1", "240.0.0.1", "::ffff:127.0.0.1", "2001:db8::1", "64:ff9b::7f00:1", "fc00::1", "fe80::1"} {
		if PublicIP(mustAddr(address)) {
			t.Errorf("accepted %s", address)
		}
	}
	for _, address := range []string{"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"} {
		if !PublicIP(mustAddr(address)) {
			t.Errorf("blocked %s", address)
		}
	}
}
