package adapters

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// proxyRollbackFixture emulates set_proxy: it renders proxy.ini and proxy.sh
// from the active slot of outgoingproxy.cfg and records each invocation.
type proxyRollbackFixture struct {
	t   *testing.T
	n   NativeNetwork
	// failApply makes the first set_proxy call fail before the host follows
	// the new file.
	failApply error
	failCount int
	apply     int
	calls     []string
	// mismatchProbe makes the first apply render a wrong address so the
	// readback detects the inconsistency.
	mismatchProbe bool
}

func newProxyRollbackFixture(t *testing.T, cfg string) *proxyRollbackFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root}
	putServiceFixture(t, n, outgoingProxyPath, cfg)
	f := &proxyRollbackFixture{t: t, n: n}
	n.run = f.run
	f.n = n
	return f
}

func (f *proxyRollbackFixture) run(ctx context.Context, tool string, args ...string) (string, error) {
	if tool != "/usr/bin/php" || !slices.Equal(args, []string{"-d", "include_path=/usr/local/emhttp", proxyApplyScript}) {
		f.t.Fatalf("unexpected command %s %v", tool, args)
	}
	f.apply++
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	b, err := f.n.proxyConfig()
	if err != nil {
		f.t.Fatal(err)
	}
	if f.failApply != nil && f.failCount == 0 {
		f.failCount++
		return "", f.failApply
	}
	cur, _, _, err := proxyConfigLines(b)
	if err != nil {
		return "", errTarget
	}
	active := cur["proxy_active"]
	u, err := proxySelection(cur)
	if err != nil {
		return "", errTarget
	}
	want, noProxy := "", ""
	sh := "unset http_proxy\nunset https_proxy\nunset no_proxy\n"
	if u != nil {
		want = u.String()
		if f.mismatchProbe && f.apply == 1 {
			want = "http://mismatch.invalid:3128"
		}
		noProxy = "127.0.0.1,localhost"
		sh = "export http_proxy=" + want + "\nexport https_proxy=" + want + "\nexport no_proxy=" + noProxy + "\n"
	}
	f.calls = append(f.calls, active)
	putServiceFixture(f.t, f.n, "/etc/profile.d/proxy.sh", sh)
	putServiceFixture(f.t, f.n, "/usr/local/emhttp/state/proxy.ini", "http_proxy="+want+"\nhttps_proxy="+want+"\nno_proxy="+noProxy+"\n")
	return "", nil
}

func proxyProbeServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "http://www.msftncsi.com/ncsi.txt" {
			http.Error(w, "unexpected", 400)
			return
		}
		w.Write([]byte("Microsoft NCSI"))
	}))
	t.Cleanup(s.Close)
	return s
}

func proxyConfigOf(t *testing.T, n NativeNetwork) string {
	t.Helper()
	b, err := n.proxyConfig()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// P1#8 (native_network_proxy.go:362-373): set_proxy failing after the config
// file was replaced returned without restoring it; the enabled proxy stayed
// persisted although the native helper refused it.
func TestNativeNetworkProxyApplyFailureRestoresConfig(t *testing.T) {
	before := "proxy_active=\"0\"\nproxy_name_1=\"Old\"\nproxy_url_1=\"http://old.example:3128\"\n"
	f := newProxyRollbackFixture(t, before)
	live := proxyProbeServer(t)
	ctx, cancel := context.WithTimeout(WithGrant(t.Context(), outgoingProxyAction, []string{"host"}), 5*time.Second)
	defer cancel()
	f.failApply = errors.New("synthetic set_proxy failure")
	fields := map[string]string{"active": "1", "name": "New", "url": live.URL}
	if _, err := f.n.UpdateProxy(ctx, 1, fields, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("failed apply reported as applied: %v", err)
	}
	if got := proxyConfigOf(t, f.n); got != before {
		t.Fatalf("config not restored: %q", got)
	}
	// One failed apply plus one restore apply against the observed config.
	if f.apply != 2 || !slices.Equal(f.calls, []string{"0"}) {
		t.Fatalf("apply calls: %d %v", f.apply, f.calls)
	}
	// The host now follows the observed (disabled) proxy again.
	if ini, err := os.ReadFile(f.n.path("/usr/local/emhttp/state/proxy.ini")); err != nil || !strings.Contains(string(ini), "http_proxy=\n") {
		t.Fatalf("running state not restored: %q %v", string(ini), err)
	}
	// With the fault cleared the same change converges.
	f.failApply = nil
	f.calls = nil
	ref, err := f.n.UpdateProxy(ctx, 1, fields, "")
	if err != nil || !strings.HasSuffix(ref.Ref, ":reachable") || f.apply != 3 || !slices.Equal(f.calls, []string{"1"}) {
		t.Fatalf("retry: apply=%d calls=%v %v %v", f.apply, f.calls, ref, err)
	}
}

// P1#8: the helper succeeds but the readback shows the wrong proxy (a stale
// running state). The previous selection is restored and re-applied.
func TestNativeNetworkProxyReadbackMismatchRestoresConfig(t *testing.T) {
	old := proxyProbeServer(t)
	before := "proxy_active=\"1\"\nproxy_name_1=\"Old\"\nproxy_url_1=\"" + old.URL + "\"\n"
	f := newProxyRollbackFixture(t, before)
	live := proxyProbeServer(t)
	ctx, cancel := context.WithTimeout(WithGrant(t.Context(), outgoingProxyAction, []string{"host"}), 5*time.Second)
	defer cancel()
	f.mismatchProbe = true
	fields := map[string]string{"active": "1", "name": "New", "url": live.URL}
	if _, err := f.n.UpdateProxy(ctx, 1, fields, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("mismatched readback reported as applied: %v", err)
	}
	if got := proxyConfigOf(t, f.n); got != before {
		t.Fatalf("config not restored: %q", got)
	}
	// The new selection was applied, then the observed active slot 1.
	if f.apply != 2 || !slices.Equal(f.calls, []string{"1", "1"}) {
		t.Fatalf("apply calls: %d %v", f.apply, f.calls)
	}
	ini, err := os.ReadFile(f.n.path("/usr/local/emhttp/state/proxy.ini"))
	if err != nil || !strings.Contains(string(ini), old.URL) || strings.Contains(string(ini), "mismatch.invalid") {
		t.Fatalf("running state not restored to %s: %q %v", old.URL, string(ini), err)
	}
	// A second apply with a healthy helper succeeds.
	f.mismatchProbe = false
	f.calls = nil
	if ref, err := f.n.UpdateProxy(ctx, 1, fields, ""); err != nil || !strings.HasSuffix(ref.Ref, ":reachable") || f.apply != 3 || !slices.Equal(f.calls, []string{"1"}) {
		t.Fatalf("retry: apply=%d calls=%v %v %v", f.apply, f.calls, ref, err)
	}
}

// P1#8: a cancelled caller must not prevent the rollback: the restore writes
// and re-applies under a fresh WithoutCancel deadline.
func TestNativeNetworkProxyRestoreSurvivesCancelledContext(t *testing.T) {
	before := "proxy_active=\"0\"\nproxy_name_1=\"Old\"\nproxy_url_1=\"http://old.example:3128\"\n"
	f := newProxyRollbackFixture(t, before)
	live := proxyProbeServer(t)
	if proxyRollbackLimit <= 5*time.Second {
		t.Fatal("rollback deadline too short")
	}
	// The caller context expires right as set_proxy refuses.
	ctx, cancel := context.WithCancel(WithGrant(t.Context(), outgoingProxyAction, []string{"host"}))
	defer cancel()
	f.failApply = context.DeadlineExceeded
	fields := map[string]string{"active": "1", "name": "New", "url": live.URL}
	if _, err := f.n.UpdateProxy(ctx, 1, fields, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expired apply reported as applied: %v", err)
	}
	cancel()
	if got := proxyConfigOf(t, f.n); got != before {
		t.Fatalf("config not restored: %q", got)
	}
	if f.apply != 2 {
		t.Fatalf("restore apply did not run: %d", f.apply)
	}
}

