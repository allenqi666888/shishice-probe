package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/allenqi666888/shishice-probe/internal/probe"
	"github.com/allenqi666888/shishice-probe/internal/storage"
)

func Schedule(ctx context.Context, c probe.Config, node string, save func([]probe.Result) error) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		start := time.Now()
		batch := probe.Round(ctx, c, node)
		if ctx.Err() != nil {
			return nil
		}
		if err := save(batch); err != nil {
			return err
		}
		delay := time.Duration(c.IntervalSeconds)*time.Second - time.Since(start)
		if delay < time.Second {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

type Agent struct {
	Node   string
	Token  string
	Server string
	Client *http.Client
	Spool  *storage.Store
}

func NewAgent(node, token, endpoint string, spool *storage.Store, allowHTTP bool) (*Agent, error) {
	if !probe.ValidID(node) || len(token) < 24 {
		return nil, errors.New("valid --node and PROBE_AGENT_TOKEN (at least 24 characters) required")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return nil, errors.New("--server must be an origin URL, e.g. https://probe.example.com")
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && (local || allowHTTP)) {
		return nil, errors.New("remote agent connections require HTTPS; use --allow-insecure-http only on a trusted private network")
	}
	return &Agent{Node: node, Token: token, Server: strings.TrimRight(endpoint, "/"), Spool: spool,
		Client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("agent endpoint must not redirect") }}}, nil
}

func (a *Agent) Save(ctx context.Context, batch []probe.Result) error {
	dropped, err := a.Spool.Add(batch)
	if err != nil {
		return fmt.Errorf("persist agent spool: %w", err)
	}
	if dropped > 0 {
		log.Printf("agent spool full: dropped %d oldest unacknowledged results", dropped)
	}
	return nil
}

// Upload is independent of the probe scheduler. Control-plane outages do not
// add network timeouts to the measurement interval.
func (a *Agent) Upload(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.Flush(ctx); err != nil && ctx.Err() == nil {
			log.Printf("upload delayed; %d results retained locally: %v", len(a.Spool.List()), err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *Agent) Flush(ctx context.Context) error {
	// Bound each upload cycle and keep cancellation responsive during outages.
	flushCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for attempts := 0; attempts < 4; attempts++ {
		batch := a.Spool.List()
		if len(batch) == 0 {
			return nil
		}
		if len(batch) > 128 {
			batch = batch[:128]
		}
		body, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		// Keep request size below the server limit even for large DNS responses.
		for len(body) > 900<<10 && len(batch) > 1 {
			batch = batch[:len(batch)/2]
			body, err = json.Marshal(batch)
			if err != nil {
				return err
			}
		}
		req, err := http.NewRequestWithContext(flushCtx, http.MethodPost, a.Server+"/api/v1/results", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+a.Token)
		req.Header.Set("X-Probe-Node", a.Node)
		resp, err := a.Client.Do(req)
		if err != nil {
			return err
		}
		var ack struct {
			Accepted int `json:"accepted"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&ack)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("control server returned HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil || ack.Accepted != len(batch) {
			return errors.New("invalid acknowledgement; keeping local results")
		}
		if err := a.Spool.Remove(batch); err != nil {
			return fmt.Errorf("persist acknowledgement: %w", err)
		}
	}
	return nil
}
