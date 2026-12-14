package service

import (
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/allenqi666888/shishice-probe/internal/probe"
	"github.com/allenqi666888/shishice-probe/internal/storage"
)

//go:embed web/*
var assets embed.FS

type Server struct {
	Config         probe.Config
	Store          *storage.Store
	Node           string
	Local          bool
	DashboardToken string
	AgentTokens    map[string]string
}

type Entry struct {
	Check       probe.Check   `json:"check"`
	Node        string        `json:"node"`
	Latest      *probe.Result `json:"latest"`
	Stale       bool          `json:"stale"`
	Samples     int           `json:"samples"`
	SuccessRate float64       `json:"success_rate"`
}

func ParseAgentTokens(raw string) (map[string]string, error) {
	tokens := map[string]string{}
	if raw == "" {
		return tokens, nil
	}
	if err := json.Unmarshal([]byte(raw), &tokens); err != nil {
		return nil, errors.New("PROBE_AGENT_TOKENS must be a JSON object mapping node IDs to tokens")
	}
	seen := map[string]bool{}
	if len(tokens) > 128 {
		return nil, errors.New("at most 128 agents are supported")
	}
	for node, token := range tokens {
		if !probe.ValidID(node) || len(token) < 24 || seen[token] {
			return nil, errors.New("agent IDs must be valid, tokens unique and at least 24 characters long")
		}
		seen[token] = true
	}
	return tokens, nil
}

func LoopbackAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("GET /api/v1/state", s.dashboard(http.HandlerFunc(s.state)))
	mux.Handle("GET /api/v1/results", s.dashboard(http.HandlerFunc(s.results)))
	mux.HandleFunc("POST /api/v1/results", s.ingest)
	sub, _ := fs.Sub(assets, "web")
	mux.Handle("GET /", http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if s.DashboardToken == "" && !loopbackHost(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "a dashboard token is required for this Host"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func loopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func hasToken(r *http.Request, expected string) bool {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(header, "Bearer ")), []byte(expected)) == 1
}

func (s *Server) dashboard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.DashboardToken != "" && !hasToken(r, s.DashboardToken) {
			writeJSON(w, 401, map[string]string{"error": "dashboard token required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	nodes := make([]string, 0, len(s.AgentTokens)+1)
	if s.Local {
		nodes = append(nodes, s.Node)
	}
	for node := range s.AgentTokens {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)
	history := s.Store.List()
	entries := make([]Entry, 0, len(nodes)*len(s.Config.Checks))
	now := time.Now().UTC()
	for _, check := range s.Config.Checks {
		for _, node := range nodes {
			entry := Entry{Check: check, Node: node, Stale: true}
			successes := 0
			for i := range history {
				item := &history[i]
				if item.Node != node || item.CheckID != check.ID || item.Target != check.Target || item.Kind != check.Kind {
					continue
				}
				entry.Samples++
				if item.Success {
					successes++
				}
				if entry.Latest == nil || item.StartedAt.After(entry.Latest.StartedAt) {
					entry.Latest = item
				}
			}
			if entry.Samples > 0 {
				entry.SuccessRate = float64(successes) * 100 / float64(entry.Samples)
			}
			if entry.Latest != nil {
				entry.Stale = now.Sub(entry.Latest.StartedAt) > time.Duration(s.Config.IntervalSeconds*3+check.TimeoutSeconds)*time.Second
			}
			entries = append(entries, entry)
		}
	}
	writeJSON(w, 200, map[string]any{"entries": entries, "nodes": nodes, "checks": len(s.Config.Checks), "interval_seconds": s.Config.IntervalSeconds, "retention": s.Config.Retention, "observations": len(history), "server_time": now})
}

func (s *Server) results(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			writeJSON(w, 400, map[string]string{"error": "limit must be 1..500"})
			return
		}
		limit = n
	}
	history := s.Store.List()
	items := make([]probe.Result, 0, limit)
	for i := len(history) - 1; i >= 0 && len(items) < limit; i-- {
		item := history[i]
		if node := r.URL.Query().Get("node"); node != "" && item.Node != node {
			continue
		}
		if check := r.URL.Query().Get("check_id"); check != "" && item.CheckID != check {
			continue
		}
		items = append(items, item)
	}
	writeJSON(w, 200, items)
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	node := r.Header.Get("X-Probe-Node")
	if !hasToken(r, s.AgentTokens[node]) {
		writeJSON(w, 401, map[string]string{"error": "valid node credentials required"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	defer r.Body.Close()
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	var batch []probe.Result
	if err := d.Decode(&batch); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid JSON batch (maximum 1 MiB)"})
		return
	}
	if err := d.Decode(new(any)); err != io.EOF || len(batch) == 0 || len(batch) > 128 {
		writeJSON(w, 400, map[string]string{"error": "provide one array with 1..128 results"})
		return
	}
	checks := map[string]probe.Check{}
	for _, check := range s.Config.Checks {
		checks[check.ID] = check
	}
	now := time.Now().UTC()
	for i := range batch {
		result := &batch[i]
		check, ok := checks[result.CheckID]
		if !ok || result.Node != node || result.Kind != check.Kind || result.Target != check.Target {
			writeJSON(w, 400, map[string]string{"error": "node or check does not match server configuration"})
			return
		}
		if err := validateResult(*result, now); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		result.ReceivedAt = now
	}
	if _, err := s.Store.Add(batch); err != nil {
		writeJSON(w, 500, map[string]string{"error": "could not persist results"})
		return
	}
	writeJSON(w, 200, map[string]int{"accepted": len(batch)})
}

func validateResult(r probe.Result, now time.Time) error {
	if b, err := hex.DecodeString(r.ID); err != nil || len(b) != 16 {
		return errors.New("invalid result id")
	}
	if r.StartedAt.Before(now.Add(-30*24*time.Hour)) || r.StartedAt.After(now.Add(5*time.Minute)) {
		return errors.New("result time must be within the past 30 days, with at most 5 minutes of clock skew")
	}
	for _, v := range []float64{r.DurationMS, r.Timings.DNSMS, r.Timings.ConnectMS, r.Timings.TLSMS, r.Timings.TTFBMS} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 120000 {
			return errors.New("invalid duration")
		}
	}
	if len(r.Error) > 2048 || len(r.RemoteAddr) > 256 || len(r.Answers) > 64 || r.Success && r.Error != "" || !r.Success && r.Error == "" {
		return errors.New("invalid result details")
	}
	for _, answer := range r.Answers {
		if len(answer) > 1024 {
			return errors.New("DNS answer too long")
		}
	}
	if r.Certificate != nil && (len(r.Certificate.Subject) > 4096 || len(r.Certificate.Issuer) > 1024) {
		return errors.New("certificate details too long")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}

func ValidateListen(address, token string) error {
	if _, _, err := net.SplitHostPort(address); err != nil {
		return err
	}
	if token != "" && len(token) < 24 {
		return errors.New("PROBE_DASHBOARD_TOKEN must be at least 24 characters")
	}
	if !LoopbackAddress(address) && len(token) < 24 {
		return fmt.Errorf("listening outside loopback requires PROBE_DASHBOARD_TOKEN (at least 24 characters)")
	}
	return nil
}
