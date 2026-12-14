package probe

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Engine struct {
	AllowPrivate bool
	RootCAs      *x509.CertPool
}

var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

func PublicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func (e Engine) dialer() *net.Dialer {
	return &net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return err
		}
		// Control sees the actual resolved address for every connection attempt,
		// including redirect hosts. No separate check-then-resolve race.
		if !e.AllowPrivate && !PublicIP(ip) {
			return fmt.Errorf("non-public address %s blocked; explicitly set allow_private for internal monitoring", ip)
		}
		return nil
	}}
}

func (e Engine) Run(ctx context.Context, node string, check Check) Result {
	now := time.Now().UTC()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	r := Result{ID: hex.EncodeToString(id[:]), Node: node, CheckID: check.ID, Kind: check.Kind, Target: check.Target, StartedAt: now}
	timeout := check.TimeoutSeconds
	if timeout <= 0 {
		timeout = 8
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	var err error
	switch check.Kind {
	case "http":
		err = e.http(ctx, check, &r)
	case "dns":
		err = e.dns(ctx, check, &r)
	case "tcp":
		err = e.tcp(ctx, check, &r)
	case "tls":
		err = e.tls(ctx, check, &r)
	default:
		err = errors.New("unsupported check kind")
	}
	r.DurationMS = float64(time.Since(now).Microseconds()) / 1000
	r.ReceivedAt = time.Now().UTC()
	r.Success = err == nil
	if err != nil {
		r.Error = err.Error()
		if len(r.Error) > 2048 {
			r.Error = r.Error[:2048]
		}
	}
	return r
}

func (e Engine) http(ctx context.Context, c Check, result *Result) error {
	if _, err := ValidateURL(c.Target); err != nil {
		return err
	}
	var mu sync.Mutex
	var dnsStart, tlsStart time.Time
	connectStarts := map[string]time.Time{}
	var timings Timings
	start := time.Now()
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { mu.Lock(); dnsStart = time.Now(); mu.Unlock() },
		DNSDone: func(httptrace.DNSDoneInfo) {
			mu.Lock()
			if !dnsStart.IsZero() {
				timings.DNSMS += msSince(dnsStart)
			}
			mu.Unlock()
		},
		ConnectStart: func(network, addr string) { mu.Lock(); connectStarts[network+addr] = time.Now(); mu.Unlock() },
		ConnectDone: func(network, addr string, err error) {
			mu.Lock()
			if start, ok := connectStarts[network+addr]; ok && err == nil {
				timings.ConnectMS += msSince(start)
			}
			mu.Unlock()
		},
		TLSHandshakeStart: func() { mu.Lock(); tlsStart = time.Now(); mu.Unlock() },
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			mu.Lock()
			if !tlsStart.IsZero() {
				timings.TLSMS += msSince(tlsStart)
			}
			mu.Unlock()
		},
		GotFirstResponseByte: func() {
			mu.Lock()
			if timings.TTFBMS == 0 {
				timings.TTFBMS = msSince(start)
			}
			mu.Unlock()
		},
	}
	transport := &http.Transport{Proxy: nil, DialContext: e.dialer().DialContext, DisableKeepAlives: true, ForceAttemptHTTP2: true,
		MaxResponseHeaderBytes: 64 << 10, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: e.RootCAs}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("redirect limit reached (5)")
		}
		_, err := ValidateURL(req.URL.String())
		return err
	}}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, c.Target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Shishice-Probe/0.1 (+https://github.com/allenqi666888/shishice-probe)")
	resp, err := client.Do(req)
	mu.Lock()
	result.Timings = timings
	mu.Unlock()
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The HTTP check ends at response headers; it deliberately does not download a body.
	result.StatusCode = resp.StatusCode
	if c.ExpectedStatus != 0 && resp.StatusCode != c.ExpectedStatus {
		return fmt.Errorf("HTTP status %d, expected %d", resp.StatusCode, c.ExpectedStatus)
	}
	if c.ExpectedStatus == 0 && (resp.StatusCode < 200 || resp.StatusCode >= 400) {
		return fmt.Errorf("HTTP status %d is outside 200..399", resp.StatusCode)
	}
	return nil
}

func (e Engine) tcp(ctx context.Context, c Check, r *Result) error {
	if _, _, err := SplitEndpoint(c.Target); err != nil {
		return err
	}
	conn, err := e.dialer().DialContext(ctx, "tcp", c.Target)
	if err != nil {
		return err
	}
	r.RemoteAddr = conn.RemoteAddr().String()
	return conn.Close()
}

func (e Engine) tls(ctx context.Context, c Check, r *Result) error {
	host, _, err := SplitEndpoint(c.Target)
	if err != nil {
		return err
	}
	dialer := &tls.Dialer{NetDialer: e.dialer(), Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: e.RootCAs}}
	conn, err := dialer.DialContext(ctx, "tcp", c.Target)
	if err != nil {
		return err
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	cert := state.PeerCertificates[0]
	days := int(math.Floor(time.Until(cert.NotAfter).Hours() / 24))
	r.RemoteAddr = conn.RemoteAddr().String()
	r.Certificate = &Certificate{Subject: cert.Subject.String(), Issuer: cert.Issuer.CommonName, ExpiresAt: cert.NotAfter, DaysLeft: days}
	if days < c.TLSMinDays {
		return fmt.Errorf("certificate expires in %d days (minimum %d)", days, c.TLSMinDays)
	}
	return nil
}

func (e Engine) dns(ctx context.Context, c Check, r *Result) error {
	resolver := net.DefaultResolver
	if c.DNSServer != "" {
		resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return e.dialer().DialContext(ctx, network, c.DNSServer)
		}}
	}
	var err error
	switch c.DNSRecord {
	case "", "A", "AAAA":
		network := "ip4"
		if c.DNSRecord == "AAAA" {
			network = "ip6"
		}
		var ips []net.IP
		ips, err = resolver.LookupIP(ctx, network, c.Target)
		for _, ip := range ips {
			r.Answers = append(r.Answers, ip.String())
		}
	case "CNAME":
		var name string
		name, err = resolver.LookupCNAME(ctx, c.Target)
		if err == nil {
			r.Answers = []string{name}
		}
	case "TXT":
		r.Answers, err = resolver.LookupTXT(ctx, c.Target)
	case "MX":
		var records []*net.MX
		records, err = resolver.LookupMX(ctx, c.Target)
		for _, record := range records {
			r.Answers = append(r.Answers, fmt.Sprintf("%d %s", record.Pref, record.Host))
		}
	case "NS":
		var records []*net.NS
		records, err = resolver.LookupNS(ctx, c.Target)
		for _, record := range records {
			r.Answers = append(r.Answers, record.Host)
		}
	default:
		return errors.New("unsupported DNS record")
	}
	if err != nil {
		return err
	}
	if len(r.Answers) == 0 {
		return errors.New("DNS lookup returned no records")
	}
	sort.Strings(r.Answers)
	if len(r.Answers) > 64 {
		r.Answers = r.Answers[:64]
	}
	for i, answer := range r.Answers {
		if len(answer) > 1024 {
			r.Answers[i] = answer[:1024]
		}
	}
	if c.ExpectedValue != "" {
		for _, answer := range r.Answers {
			if strings.TrimSuffix(answer, ".") == strings.TrimSuffix(c.ExpectedValue, ".") {
				return nil
			}
		}
		return fmt.Errorf("DNS answer does not contain expected value %q", c.ExpectedValue)
	}
	return nil
}

func msSince(start time.Time) float64 { return float64(time.Since(start).Microseconds()) / 1000 }

func Round(ctx context.Context, config Config, node string) []Result {
	results := make([]Result, len(config.Checks))
	workers := config.Concurrency
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				results[index] = (Engine{AllowPrivate: config.AllowPrivate}).Run(ctx, node, config.Checks[index])
			}
		}()
	}
	for i := range config.Checks {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}
