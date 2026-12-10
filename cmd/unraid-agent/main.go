package main

import (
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
	flag.Func("approved-plugin", "approved absolute local .plg file (repeatable; none by default)", func(p string) error { approved = append(approved, p); return nil })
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
