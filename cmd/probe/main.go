package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/allenqi666888/shishice-probe/internal/probe"
	"github.com/allenqi666888/shishice-probe/internal/service"
	"github.com/allenqi666888/shishice-probe/internal/storage"
)

var version = "0.1.0-dev"

func main() { os.Exit(execute()) }

func execute() int {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if len(os.Args) < 2 {
		usage()
		return 2
	}
	if os.Args[1] == "version" {
		fmt.Println("shishice-probe", version)
		return 0
	}
	if os.Args[1] == "help" || os.Args[1] == "--help" || os.Args[1] == "-h" {
		usage()
		return 0
	}
	command := os.Args[1]
	if command != "run" && command != "serve" && command != "agent" {
		usage()
		return 2
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	configPath := flags.String("config", "examples/checks.json", "path to JSON check configuration")
	node := flags.String("node", "local", "unique node ID")
	var listen, data, server *string
	var jsonOutput, noLocal, once, allowHTTP *bool
	switch command {
	case "run":
		jsonOutput = flags.Bool("json", false, "emit machine-readable JSON")
	case "serve":
		listen = flags.String("listen", "127.0.0.1:8080", "dashboard and ingestion listen address")
		data = flags.String("data", "data/results.json", "persistent bounded history file")
		noLocal = flags.Bool("no-local", false, "only collect results from remote agents")
	case "agent":
		server = flags.String("server", "", "control server origin URL")
		data = flags.String("spool", "data/pending.json", "persistent pending-upload queue")
		once = flags.Bool("once", false, "probe once and flush pending results")
		allowHTTP = flags.Bool("allow-insecure-http", false, "allow HTTP on a trusted private network")
	}
	if err := flags.Parse(os.Args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		log.Print("unexpected positional arguments")
		return 2
	}
	if !probe.ValidID(*node) {
		log.Print("invalid node ID")
		return 2
	}
	config, err := probe.LoadConfig(*configPath)
	if err != nil {
		log.Print(err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if command == "run" {
		results := probe.Round(ctx, config, *node)
		if *jsonOutput {
			if err := json.NewEncoder(os.Stdout).Encode(results); err != nil {
				log.Print(err)
				return 2
			}
		} else {
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "CHECK\tKIND\tRESULT\tDURATION\tDETAIL")
			for _, r := range results {
				status := "PASS"
				if !r.Success {
					status = "FAIL"
				}
				detail := r.Target
				if r.Error != "" {
					detail = r.Error
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%.1f ms\t%s\n", r.CheckID, r.Kind, status, r.DurationMS, detail)
			}
			w.Flush()
		}
		for _, r := range results {
			if !r.Success {
				return 1
			}
		}
		return 0
	}
	state, err := storage.Open(*data, config.Retention)
	if err != nil {
		log.Print(err)
		return 2
	}
	if command == "agent" {
		agent, err := service.NewAgent(*node, os.Getenv("PROBE_AGENT_TOKEN"), *server, state, *allowHTTP)
		if err != nil {
			log.Print(err)
			return 2
		}
		if *once {
			if err := agent.Save(ctx, probe.Round(ctx, config, *node)); err != nil {
				log.Print(err)
				return 1
			}
			if err := agent.Flush(ctx); err != nil {
				log.Print(err)
				return 1
			}
			if len(state.List()) > 0 {
				log.Printf("%d observations still queued", len(state.List()))
				return 1
			}
			return 0
		}
		go agent.Upload(ctx)
		log.Printf("agent %s running %d checks; pending results: %s", *node, len(config.Checks), *data)
		err = service.Schedule(ctx, config, *node, func(batch []probe.Result) error { return agent.Save(ctx, batch) })
		if err != nil {
			log.Print(err)
			return 1
		}
		return 0
	}
	token := os.Getenv("PROBE_DASHBOARD_TOKEN")
	if err := service.ValidateListen(*listen, token); err != nil {
		log.Print(err)
		return 2
	}
	tokens, err := service.ParseAgentTokens(os.Getenv("PROBE_AGENT_TOKENS"))
	if err != nil {
		log.Print(err)
		return 2
	}
	if _, exists := tokens[*node]; exists && !*noLocal {
		log.Print("local node ID must differ from remote node IDs")
		return 2
	}
	app := &service.Server{Config: config, Store: state, Node: *node, Local: !*noLocal, DashboardToken: token, AgentTokens: tokens}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Print(err)
		return 1
	}
	httpServer := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	errorsCh := make(chan error, 2)
	if !*noLocal {
		go func() {
			errorsCh <- service.Schedule(child, config, *node, func(batch []probe.Result) error { _, err := state.Add(batch); return err })
		}()
	}
	go func() { errorsCh <- httpServer.Serve(listener) }()
	log.Printf("dashboard http://%s | %d checks | history %s", listener.Addr(), len(config.Checks), *data)
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errorsCh:
	}
	cancel()
	shutdown, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	httpServer.Shutdown(shutdown)
	if runErr != nil && !errors.Is(runErr, http.ErrServerClosed) {
		log.Print(runErr)
		return 1
	}
	return 0
}

func usage() {
	fmt.Fprintln(os.Stdout, `Shishice Probe / 时时测拨测

Usage:
  probe run   --config examples/checks.json [--json]
  probe serve --config examples/checks.json [--listen 127.0.0.1:8080]
  probe agent --config examples/checks.json --server https://probe.example.com --node tokyo
  probe version

Each command accepts --help. Credentials are read from environment variables;
see README.md for remote agent and dashboard authentication.`)
}
