package adapters

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeNetworkOutgoingProxy(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	var probes atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != "http://www.msftncsi.com/ncsi.txt" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected probe request")
			http.Error(w, "denied", 403)
			return
		}
		probes.Add(1)
		io.WriteString(w, "Microsoft NCSI")
	}))
	defer proxy.Close()
	sibling := "; administrator annotation\nproxy_name_2=\"Retain this\"\nproxy_url_2=\"http://other.example:3128\"\n"
	putServiceFixture(t, n, outgoingProxyPath, sibling)
	calls := 0
	wrong := false
	n.run = func(_ context.Context, tool string, args ...string) (string, error) {
		if tool != "/usr/bin/php" || !slices.Equal(args, []string{"-d", "include_path=/usr/local/emhttp", proxyApplyScript}) {
			t.Fatal("unexpected command")
		}
		calls++
		want := ""
		noProxy := ""
		sh := "unset http_proxy\nunset https_proxy\nunset no_proxy\n"
		b, err := n.proxyConfig()
		if err != nil {
			t.Fatal(err)
		}
		c, _, _, _ := proxyConfigLines(b)
		if active := c["proxy_active"]; active != "" && active != "0" {
			want = c["proxy_url_"+active]
			noProxy = "127.0.0.1,localhost"
			sh = "export http_proxy=" + want + "\nexport https_proxy=" + want + "\nexport no_proxy=" + noProxy + "\n"
		}
		if wrong {
			want = "http://mismatch.invalid:3128"
		}
		putServiceFixture(t, n, "/etc/profile.d/proxy.sh", sh)
		putServiceFixture(t, n, "/usr/local/emhttp/state/proxy.ini", "http_proxy="+want+"\nhttps_proxy="+want+"\nno_proxy="+noProxy+"\n")
		return "", nil
	}
	ctx := WithGrant(t.Context(), outgoingProxyAction, []string{"host"})
	fields := map[string]string{"name": "Test Proxy", "url": proxy.URL}
	if _, err := n.UpdateProxy(t.Context(), 1, fields, ""); err == nil {
		t.Fatal("missing grant accepted")
	}
	if _, err := n.UpdateProxy(ctx, 1, map[string]string{"url": "http://bad:input@example.test:3128"}, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatal("userinfo accepted")
	}
	secret := "{\"username\":\"example\",\"password\":\"fictional value only\"}"
	got, err := n.UpdateProxy(ctx, 1, fields, secret)
	if err != nil || calls != 0 || !strings.HasSuffix(got.Ref, ":stored") {
		t.Fatal(got, err, calls)
	}
	after, err := n.proxyConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), sibling) || strings.Contains(string(after), "fictional value only") || strings.Contains(got.Ref, "example") {
		t.Fatal("secret persisted in the clear or unrelated settings changed")
	}
	cfg, _, _, _ := proxyConfigLines(after)
	encrypted, err := base64.StdEncoding.DecodeString(cfg["proxy_pass_1"])
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher([]byte(cfg["key"]))
	if err != nil {
		t.Fatal(err)
	}
	cipher.NewCBCDecrypter(block, []byte(cfg["iv"])).CryptBlocks(encrypted, encrypted)
	if strings.TrimRight(string(encrypted), string(encrypted[len(encrypted)-1])) != "fictional value only" {
		t.Fatal("credential did not decrypt in native format")
	}
	if _, err = n.UpdateProxy(ctx, 0, map[string]string{"active": "1"}, ""); !errors.Is(err, ErrNotApplied) || calls != 0 || probes.Load() != 0 {
		t.Fatal("credential-bearing activation reached native apply", err)
	}
	if _, err = n.UpdateProxy(ctx, 1, map[string]string{"url": "http://another.test:3128"}, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatal("carried credentials to a different endpoint", err)
	}
	got, err = n.UpdateProxy(ctx, 1, map[string]string{"active": "1", "clear_credentials": "yes"}, "")
	if err != nil || calls != 1 || probes.Load() != 2 || !strings.HasSuffix(got.Ref, ":reachable") {
		t.Fatal("activation evidence", got, err, calls, probes.Load())
	}
	got, err = n.UpdateProxy(ctx, 0, map[string]string{"active": "0"}, "")
	if err != nil || calls != 2 || !strings.HasSuffix(got.Ref, ":disabled") {
		t.Fatal("disable", got, err, calls)
	}
	wrong = true
	_, err = n.UpdateProxy(ctx, 0, map[string]string{"active": "1"}, "")
	if err == nil || errors.Is(err, ErrNotApplied) || calls != 4 {
		t.Fatal("did not report ambiguous readback", err, "calls", calls)
	}
	// The observed selection was re-applied after the rollback.
	// The helper kept rendering an unconfirmed address, so the observed
	// selection is back on disk even though the rollback could not be proven.
	if got := proxyConfigOf(t, n); !strings.Contains(got, "\nproxy_url_1=\""+proxy.URL+"\"\n") {
		t.Fatal("unedited proxy selection not restored", got)
	}
}

func TestNativeNetworkOutgoingProxyRefusals(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	ctx, cancel := context.WithTimeout(WithGrant(t.Context(), outgoingProxyAction, []string{"host"}), time.Second)
	defer cancel()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(407) }))
	defer proxy.Close()
	in := map[string]string{"active": "1", "name": "Example", "url": proxy.URL}
	n.run = func(context.Context, string, ...string) (string, error) {
		t.Fatal("unexpected native dispatch")
		return "", nil
	}
	if _, err := n.UpdateProxy(ctx, 1, in, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatal("accepted unavailable proxy", err)
	}
	if _, err := os.Stat(n.path(outgoingProxyPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("saved unreachable active proxy")
	}
	for _, bad := range []string{"http://bad.invalid:0", "http://host.invalid:99999", "https://host.invalid:443", "http://x.invalid:8080/other", "http://x.invalid:8080#", "http://x_.invalid:8080", "http://x.invalid:80?", "http://x.invalid:080"} {
		if _, err := proxyEndpoint(bad); err == nil {
			t.Fatalf("invalid endpoint accepted %q", bad)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:3128", "http://[::1]:3128", "http://proxy.example.test:3128"} {
		if _, err := proxyEndpoint(ok); err != nil {
			t.Fatalf("rejected %q", ok)
		}
	}
}
