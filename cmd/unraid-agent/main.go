package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/server"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

var version = "v0.1.0"

func main() {
	dir := flag.String("state-dir", "./state", "private agent state directory")
	v := flag.Bool("version", false, "print version")
	spec := flag.Bool("openapi", false, "print complete offline catalog")
	mode := flag.String("adapters", os.Getenv("UNRAID_ADAPTERS"), "backend: native (default) or fake")
	listen := flag.String("listen", "", "override listen address (default: state setting)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate path (requires --tls-key)")
	tlsKey := flag.String("tls-key", "", "TLS private key path (requires --tls-cert)")
	var approved []string
	flag.Func("approved-plugin", "approved absolute PLG, DockerMan template XML, or language XML/ZIP (repeat per file)", func(p string) error { approved = append(approved, p); return nil })
	flag.Parse()
	if *v || flag.Arg(0) == "version" {
		fmt.Println(version)
		return
	}
	if *spec {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if e := enc.Encode(catalog.OpenAPI(catalog.Actions, version)); e != nil {
			log.Fatal(e)
		}
		return
	}
	if flag.Arg(0) == "interface-rules-restore" {
		if flag.NArg() != 1 || *mode == "fake" {
			log.Fatal("invalid local interface rule recovery request")
		}
		ref, err := (adapters.NativeNetwork{}).RecoverInterfaceRules()
		if err != nil {
			log.Fatal("interface rule recovery failed: ", err)
		}
		if err = json.NewEncoder(os.Stdout).Encode(ref); err != nil {
			log.Fatal("unable to write recovery receipt")
		}
		return
	}
	if flag.Arg(0) == "route-restore" {
		if flag.NArg() != 2 || *mode == "fake" {
			log.Fatal("invalid local route recovery request")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		ref, err := (adapters.NativeNetwork{}).RecoverDefaultRoute(ctx, flag.Arg(1))
		if err != nil {
			log.Fatal("route recovery failed; inspect the route table at the console")
		}
		if err := json.NewEncoder(os.Stdout).Encode(ref); err != nil {
			log.Fatal("unable to write recovery receipt")
		}
		return
	}
	if flag.Arg(0) == "management-watch" {
		if flag.NArg() != 2 || *mode == "fake" {
			log.Fatal("invalid local management watchdog request")
		}
		if err := (adapters.NativeNetwork{}).WatchManagement(context.Background(), flag.Arg(1)); err != nil {
			log.Fatal("management watchdog failed; inspect console recovery state")
		}
		return
	}
	if flag.Arg(0) == "service-config" || flag.Arg(0) == "webui" {
		if flag.NArg() != 1 {
			log.Fatal("unexpected local administration arguments")
		}
		if err := localAdmin(flag.Arg(0), os.Stdin, os.Stdout); err != nil {
			if flag.Arg(0) == "webui" {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"error": err.Error()})
				os.Exit(1)
			}
			log.Fatal(err)
		}
		return
	}
	if flag.Arg(0) == "policy" {
		if e := policyCommand(*dir, flag.Args()[1:], os.Stdout); e != nil {
			log.Fatal(e)
		}
		return
	}
	if flag.Arg(0) == "token" {
		if e := tokenCommand(*dir, flag.Args()[1:], os.Stdout); e != nil {
			log.Fatal(e)
		}
		return
	}
	if flag.NArg() != 0 {
		log.Fatal("unknown agent command")
	}
	if e := serve(*dir, *mode, *listen, *tlsCert, *tlsKey, approved); e != nil {
		log.Fatal(e)
	}
}
func serve(dir, mode, listen, cert, key string, approved []string) error {
	var a adapters.Adapters
	switch mode {
	case "", "native":
		plugins, e := adapters.ApprovePlugins(approved)
		if e != nil {
			return errors.New("invalid approved plugin file")
		}
		if err := (adapters.NativeNetwork{}).RecoverManagementBoot(context.Background()); err != nil {
			return errors.New("cannot recover the previous management change; inspect console recovery state")
		}
		recovery, stopRecovery := context.WithCancel(context.Background())
		defer stopRecovery()
		adapters.ResumeQueuedSearches(recovery)
		a = adapters.NewNative(plugins)
	case "fake":
		a, _ = adapters.NewFake()
	default:
		return errors.New("invalid adapter mode")
	}
	s, e := server.NewWithAdapters(dir, version, a)
	if e != nil {
		return e
	}
	defer s.Close()
	state, e := config.Load(dir)
	if e != nil {
		return e
	}
	if (cert == "") != (key == "") {
		return errors.New("--tls-cert and --tls-key must be set together")
	}
	if listen != "" {
		state.Listen = listen
	}
	if cert != "" {
		state.Cert, state.Key = cert, key
	}
	httpd := &http.Server{Addr: state.Listen, Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: time.Minute, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	if state.Cert != "" {
		return httpd.ListenAndServeTLS(state.Cert, state.Key)
	}
	host, _, e := net.SplitHostPort(state.Listen)
	if e != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("TLS required outside loopback")
	}
	return httpd.ListenAndServe()
}
