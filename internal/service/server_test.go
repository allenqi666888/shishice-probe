package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/allenqi666888/shishice-probe/internal/probe"
	"github.com/allenqi666888/shishice-probe/internal/storage"
)

const agentToken = "test-agent-token-at-least-24-characters"
const dashboardToken = "test-dashboard-token-at-least-24-characters"

func fixture(t *testing.T) *Server {
	t.Helper()
	state, err := storage.Open("", 100)
	if err != nil {
		t.Fatal(err)
	}
	c := probe.Config{Checks: []probe.Check{{ID: "web", Name: "Website", Kind: "http", Target: "https://example.com"}}}
	if err := c.Normalize(); err != nil {
		t.Fatal(err)
	}
	return &Server{Config: c, Store: state, Node: "local", Local: true, DashboardToken: dashboardToken, AgentTokens: map[string]string{"tokyo": agentToken}}
}

func result() probe.Result {
	return probe.Result{ID: "00112233445566778899aabbccddeeff", Node: "tokyo", CheckID: "web", Kind: "http", Target: "https://example.com", StartedAt: time.Now().UTC(), DurationMS: 25, StatusCode: 200, Success: true}
}

func call(t *testing.T, h http.Handler, method, path, token, node string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data))
	req.Host = "localhost"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("X-Probe-Node", node)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestAuthenticationAndBatchValidation(t *testing.T) {
	s := fixture(t)
	h := s.Handler()
	if w := call(t, h, "GET", "/api/v1/state", "", "", nil); w.Code != 401 {
		t.Fatalf("dashboard is public: %d", w.Code)
	}
	if w := call(t, h, "GET", "/api/v1/state", agentToken, "", nil); w.Code != 401 {
		t.Fatal("agent token can read dashboard")
	}
	valid := result()
	if w := call(t, h, "POST", "/api/v1/results", dashboardToken, "tokyo", []probe.Result{valid}); w.Code != 401 {
		t.Fatal("dashboard token can ingest")
	}
	for _, mutation := range []func(*probe.Result){func(r *probe.Result) { r.Node = "forged" }, func(r *probe.Result) { r.Target = "http://other.test" }, func(r *probe.Result) { r.DurationMS = -1 }, func(r *probe.Result) { r.StartedAt = time.Now().Add(time.Hour) }, func(r *probe.Result) { r.ID = "bad" }, func(r *probe.Result) { r.Success = false }} {
		invalid := valid
		mutation(&invalid)
		w := call(t, h, "POST", "/api/v1/results", agentToken, "tokyo", []probe.Result{valid, invalid})
		if w.Code != 400 || len(s.Store.List()) != 0 {
			t.Fatalf("invalid batch partially accepted: %d %s", w.Code, w.Body.String())
		}
	}
	for i := 0; i < 2; i++ {
		if w := call(t, h, "POST", "/api/v1/results", agentToken, "tokyo", []probe.Result{valid}); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
	}
	if len(s.Store.List()) != 1 {
		t.Fatal("replayed upload duplicated result")
	}
	if w := call(t, h, "GET", "/api/v1/results?limit=9999", dashboardToken, "", nil); w.Code != 400 {
		t.Fatal("limit not bounded")
	}
}

func TestOutOfOrderAndStaleResults(t *testing.T) {
	s := fixture(t)
	old := result()
	old.StartedAt = time.Now().Add(-time.Hour)
	old.ID = "11112233445566778899aabbccddeeff"
	fresh := result()
	s.Store.Add([]probe.Result{fresh, old})
	w := call(t, s.Handler(), "GET", "/api/v1/state", dashboardToken, "", nil)
	var state struct {
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	for _, e := range state.Entries {
		if e.Node == "tokyo" && (e.Latest.ID != fresh.ID || e.Stale || e.Samples != 2) {
			t.Fatalf("older upload replaced latest: %+v", e)
		}
		if e.Node == "local" && (!e.Stale || e.Latest != nil) {
			t.Fatal("missing node must not appear healthy")
		}
	}
	s.Store.Remove([]probe.Result{fresh})
	w = call(t, s.Handler(), "GET", "/api/v1/state", dashboardToken, "", nil)
	json.Unmarshal(w.Body.Bytes(), &state)
	for _, e := range state.Entries {
		if e.Node == "tokyo" && !e.Stale {
			t.Fatal("old data must be stale")
		}
	}
}

func TestLocalHostGuardAndStaticAssets(t *testing.T) {
	s := fixture(t)
	s.DashboardToken = ""
	h := s.Handler()
	req := httptest.NewRequest("GET", "http://attacker.example/api/v1/state", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatal("DNS rebinding Host not blocked")
	}
	for _, path := range []string{"/", "/app.js", "/style.css", "/healthz"} {
		w := call(t, h, "GET", path, "", "", nil)
		if w.Code != 200 {
			t.Errorf("asset %s: %d", path, w.Code)
		}
		if w.Header().Get("Content-Security-Policy") == "" {
			t.Fatal("missing CSP")
		}
	}
	if err := ValidateListen("0.0.0.0:8080", ""); err == nil {
		t.Fatal("unauthenticated public bind accepted")
	}
	if err := ValidateListen("0.0.0.0:8080", dashboardToken); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAgentTokens(`{"a":"short"}`); err == nil {
		t.Fatal("short agent token accepted")
	}
}

func TestAgentOutageSpoolAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending.json")
	spool, err := storage.Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer broken.Close()
	a, err := NewAgent("tokyo", agentToken, broken.URL, spool, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Save(context.Background(), []probe.Result{result()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Flush(context.Background()); err == nil {
		t.Fatal("503 was acknowledged")
	}
	reopened, err := storage.Open(path, 100)
	if err != nil || len(reopened.List()) != 1 {
		t.Fatal("outage result did not survive restart")
	}
	s := fixture(t)
	healthy := httptest.NewServer(s.Handler())
	defer healthy.Close()
	a, err = NewAgent("tokyo", agentToken, healthy.URL, reopened, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(reopened.List()) != 0 || len(s.Store.List()) != 1 {
		t.Fatal("queue was not acknowledged after persistence")
	}
	if _, err := NewAgent("tokyo", agentToken, "http://public.example", spool, false); err == nil {
		t.Fatal("remote plaintext credentials allowed")
	}
}

func TestAgentRejectsMalformedAcknowledgement(t *testing.T) {
	spool, _ := storage.Open("", 100)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"accepted":0}`) }))
	defer s.Close()
	a, _ := NewAgent("tokyo", agentToken, s.URL, spool, false)
	a.Save(context.Background(), []probe.Result{result()})
	if err := a.Flush(context.Background()); err == nil || len(spool.List()) != 1 {
		t.Fatal("malformed acknowledgement lost data")
	}
}

func TestIngestBodyLimit(t *testing.T) {
	s := fixture(t)
	req := httptest.NewRequest("POST", "/api/v1/results", strings.NewReader(strings.Repeat(" ", 1<<20)+"[]"))
	req.Header.Set("Authorization", "Bearer "+agentToken)
	req.Header.Set("X-Probe-Node", "tokyo")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("oversized request: %d", w.Code)
	}
}
