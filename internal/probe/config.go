package probe

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func ValidID(s string) bool { return validID.MatchString(s) }

func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Config{}, err
	}
	if info.Size() > 1<<20 {
		return Config{}, errors.New("config exceeds 1 MiB")
	}
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	var c Config
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("read config: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return c, errors.New("config must contain exactly one JSON object")
	}
	return c, c.Normalize()
}

func (c *Config) Normalize() error {
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 60
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 8
	}
	if c.Concurrency == 0 {
		c.Concurrency = 4
	}
	if c.Retention == 0 {
		c.Retention = 2000
	}
	if c.IntervalSeconds < 5 || c.IntervalSeconds > 86400 {
		return errors.New("interval_seconds must be 5..86400")
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 60 {
		return errors.New("timeout_seconds must be 1..60")
	}
	if c.Concurrency < 1 || c.Concurrency > 32 {
		return errors.New("concurrency must be 1..32")
	}
	if c.Retention < 100 || c.Retention > 10000 {
		return errors.New("retention must be 100..10000")
	}
	if len(c.Checks) == 0 || len(c.Checks) > 128 {
		return errors.New("configure between 1 and 128 checks")
	}
	seen := map[string]bool{}
	for i := range c.Checks {
		p := &c.Checks[i]
		if !ValidID(p.ID) || seen[p.ID] {
			return fmt.Errorf("invalid or duplicate check id %q", p.ID)
		}
		seen[p.ID] = true
		if p.Name == "" {
			p.Name = p.ID
		}
		if len(p.Name) > 160 || len(p.Target) > 2048 || len(p.ExpectedValue) > 1024 {
			return fmt.Errorf("check %s: name, target or expectation too long", p.ID)
		}
		if p.TimeoutSeconds == 0 {
			p.TimeoutSeconds = c.TimeoutSeconds
		}
		if p.TimeoutSeconds < 1 || p.TimeoutSeconds > 60 {
			return fmt.Errorf("check %s: timeout must be 1..60 seconds", p.ID)
		}
		if p.ExpectedStatus != 0 && (p.ExpectedStatus < 100 || p.ExpectedStatus > 599) {
			return fmt.Errorf("check %s: invalid expected_status", p.ID)
		}
		switch p.Kind {
		case "http":
			if _, err := ValidateURL(p.Target); err != nil {
				return fmt.Errorf("check %s: %w", p.ID, err)
			}
		case "tcp", "tls":
			if _, _, err := SplitEndpoint(p.Target); err != nil {
				return fmt.Errorf("check %s: %w", p.ID, err)
			}
			if p.TLSMinDays == 0 {
				p.TLSMinDays = 14
			}
			if p.TLSMinDays < 1 || p.TLSMinDays > 3650 {
				return fmt.Errorf("check %s: tls_min_days must be 1..3650", p.ID)
			}
		case "dns":
			if !validHostname(p.Target) {
				return fmt.Errorf("check %s: DNS target must be a hostname", p.ID)
			}
			p.DNSRecord = strings.ToUpper(p.DNSRecord)
			if p.DNSRecord == "" {
				p.DNSRecord = "A"
			}
			switch p.DNSRecord {
			case "A", "AAAA", "CNAME", "MX", "NS", "TXT":
			default:
				return fmt.Errorf("check %s: unsupported DNS record", p.ID)
			}
			if p.DNSServer != "" {
				host, _, err := SplitEndpoint(p.DNSServer)
				if err != nil {
					return fmt.Errorf("check %s: invalid dns_server", p.ID)
				}
				if _, err := netip.ParseAddr(host); err != nil {
					return fmt.Errorf("check %s: dns_server must be a literal IP:port", p.ID)
				}
			}
		default:
			return fmt.Errorf("check %s: kind must be http, dns, tcp or tls", p.ID)
		}
	}
	return nil
}

func ValidateURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return nil, errors.New("invalid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("use an http(s) URL without user credentials or fragment")
	}
	if _, err := netip.ParseAddr(u.Hostname()); err != nil && !validHostname(u.Hostname()) {
		return nil, errors.New("invalid URL hostname")
	}
	if u.Port() != "" {
		if _, _, err := SplitEndpoint(u.Host); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func SplitEndpoint(target string) (string, string, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", "", errors.New("target must be host:port (IPv6: [address]:port)")
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", "", errors.New("port must be 1..65535")
	}
	if _, err := netip.ParseAddr(host); err != nil && !validHostname(host) {
		return "", "", errors.New("invalid hostname")
	}
	return host, port, nil
}

func validHostname(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}
