package probe

import "time"

// Check is a single, explicitly configured synthetic test, not a scan range.
type Check struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Target         string `json:"target"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	ExpectedStatus int    `json:"expected_status,omitempty"`
	DNSRecord      string `json:"dns_record,omitempty"`
	DNSServer      string `json:"dns_server,omitempty"`
	ExpectedValue  string `json:"expected_value,omitempty"`
	TLSMinDays     int    `json:"tls_min_days,omitempty"`
}

type Config struct {
	IntervalSeconds int     `json:"interval_seconds"`
	TimeoutSeconds  int     `json:"timeout_seconds"`
	Concurrency     int     `json:"concurrency"`
	Retention       int     `json:"retention"`
	AllowPrivate    bool    `json:"allow_private"`
	Checks          []Check `json:"checks"`
}

type Timings struct {
	DNSMS     float64 `json:"dns_ms,omitempty"`
	ConnectMS float64 `json:"connect_ms,omitempty"`
	TLSMS     float64 `json:"tls_ms,omitempty"`
	TTFBMS    float64 `json:"ttfb_ms,omitempty"`
}

type Certificate struct {
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	ExpiresAt time.Time `json:"expires_at"`
	DaysLeft  int       `json:"days_left"`
}

type Result struct {
	ID          string       `json:"id"`
	Node        string       `json:"node"`
	CheckID     string       `json:"check_id"`
	Kind        string       `json:"kind"`
	Target      string       `json:"target"`
	StartedAt   time.Time    `json:"started_at"`
	ReceivedAt  time.Time    `json:"received_at"`
	Success     bool         `json:"success"`
	DurationMS  float64      `json:"duration_ms"`
	Error       string       `json:"error,omitempty"`
	StatusCode  int          `json:"status_code,omitempty"`
	RemoteAddr  string       `json:"remote_addr,omitempty"`
	Answers     []string     `json:"answers,omitempty"`
	Timings     Timings      `json:"timings"`
	Certificate *Certificate `json:"certificate,omitempty"`
}
