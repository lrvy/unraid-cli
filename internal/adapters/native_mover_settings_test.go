package adapters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newMoverFixture(t *testing.T) moverSettingsBackend {
	t.Helper()
	dir := t.TempDir()
	n := NativeStorage{arrayINI: filepath.Join(dir, "var.ini"), disksINI: filepath.Join(dir, "disks.ini")}
	b := moverSettingsBackend{n, filepath.Join(dir, "share.cfg"), filepath.Join(dir, "mover.cron"), filepath.Join(dir, "root")}
	text := "shareMoverLogging=\"no\"\nshareMoverSchedule=\"\"\nshareMoverProgress=\"no\"\n"
	if e := os.WriteFile(n.arrayINI, []byte("shareUser=\"e\"\n"+text), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(b.saved, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	return b
}

func TestNativeMoverSettingsDispatchAndReadback(t *testing.T) {
	for _, test := range []struct {
		name                                    string
		changes                                 map[string]string
		wantSchedule, wantLogging, wantProgress string
	}{
		{"daily", map[string]string{"schedule": "15 3 * * *", "logging": "yes"}, "15 3 * * *", "yes", "no"},
		{"weekly", map[string]string{"schedule": "55 23 * * 6", "progress": "yes"}, "55 23 * * 6", "no", "yes"},
		{"monthly", map[string]string{"schedule": "0 0 31 * *"}, "0 0 31 * *", "no", "no"},
		{"hourly", map[string]string{"schedule": "0 */8 * * *"}, "0 */8 * * *", "no", "no"},
		{"disabled", map[string]string{"schedule": "disabled"}, "", "no", "no"},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := newMoverFixture(t)
			calls := 0
			b.storage.tool = func(ctx context.Context, bin string, args ...string) (string, error) {
				calls++
				if bin != emcmd || len(args) != 1 {
					t.Fatal("wrong native command")
				}
				query, err := url.ParseQuery(args[0])
				if err != nil || len(query) != 4 || query.Get("changeMover") != "Apply" || query.Get("shareMoverSchedule") != test.wantSchedule ||
					query.Get("shareMoverLogging") != test.wantLogging || query.Get("shareMoverProgress") != test.wantProgress {
					t.Fatalf("unexpected form: %v", query)
				}
				config := fmt.Sprintf("shareMoverSchedule=%q\nshareMoverLogging=%q\nshareMoverProgress=%q\n", test.wantSchedule, test.wantLogging, test.wantProgress)
				for _, p := range []string{b.storage.arrayINI, b.saved} {
					if err = os.WriteFile(p, []byte(config), 0600); err != nil {
						t.Fatal(err)
					}
				}
				// An unrelated administrator task can use the same executable.
				installed := "0 17 * * * /usr/local/sbin/mover start\n"
				if test.wantSchedule != "" {
					suffix := "> /dev/null 2> >(logger -t move)"
					if test.wantLogging == "yes" {
						suffix = "|& logger -t move"
					}
					fragment := "# Generated mover schedule:\n" + test.wantSchedule + " /usr/local/sbin/mover start " + suffix + "\n"
					if err = os.WriteFile(b.generated, []byte(fragment), 0600); err != nil {
						t.Fatal(err)
					}
					installed += fragment
				}
				return "", os.WriteFile(b.installed, []byte(installed), 0600)
			}
			if _, err := b.apply(t.Context(), test.changes); !errors.Is(err, ErrNotApplied) || calls != 0 {
				t.Fatal("missing grant dispatched")
			}
			ctx := WithGrant(t.Context(), moverSettingsAction, []string{"host"})
			ref, err := b.apply(ctx, test.changes)
			want := map[string]string{"shareMoverSchedule": test.wantSchedule, "shareMoverLogging": test.wantLogging, "shareMoverProgress": test.wantProgress}
			if test.wantSchedule == "" {
				want["cron_state"] = "disabled"
			} else {
				want["cron_state"] = "installed"
			}
			if err != nil || ref.Ref == "" || !maps.Equal(want, ref.Values) || calls != 1 {
				t.Fatalf("mover settings not verified: %v %v", ref, err)
			}
		})
	}
}

func TestNativeMoverSettingsRejectsUnsupportedForm(t *testing.T) {
	b := newMoverFixture(t)
	b.storage.tool = func(context.Context, string, ...string) (string, error) {
		t.Fatal("invalid form reached emhttp")
		return "", nil
	}
	ctx := WithGrant(t.Context(), moverSettingsAction, []string{"host"})
	for _, fields := range []map[string]string{
		nil, {"schedule": "*/2 * * * *"}, {"schedule": "0 */7 * * *"}, {"schedule": "5 2 1 * 1"}, {"schedule": "0 3 * * * extra"}, {"schedule": "0 24 * * *"}, {"logging": "true"}, {"progress": "1"}, {"command": "start"},
	} {
		if _, err := b.apply(ctx, fields); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("accepted invalid fields %v", fields)
		}
	}
	if err := os.WriteFile(b.storage.arrayINI, []byte("shareUser=\"-\"\nshareMoverLogging=\"no\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.storage.disksINI, []byte("[cache]\ntype=\"Cache\"\ndevices=\"nvme0n1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.apply(ctx, map[string]string{"logging": "yes"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("accepted disabled user shares with an assigned pool")
	}
}

func TestNativeMoverSettingsRequiresInstalledCron(t *testing.T) {
	b := newMoverFixture(t)
	ctx, cancel := context.WithTimeout(WithGrant(t.Context(), moverSettingsAction, []string{"host"}), 100*time.Millisecond)
	defer cancel()
	b.storage.tool = func(context.Context, string, ...string) (string, error) {
		text := "shareMoverSchedule=\"0 3 * * *\"\nshareMoverLogging=\"no\"\nshareMoverProgress=\"no\"\n"
		for _, p := range []string{b.storage.arrayINI, b.saved} {
			if err := os.WriteFile(p, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cron := "# Generated mover schedule:\n0 3 * * * /usr/local/sbin/mover start > /dev/null 2> >(logger -t move)\n"
		if err := os.WriteFile(b.generated, []byte(cron), 0600); err != nil {
			t.Fatal(err)
		}
		return "", nil
	}
	ref, err := b.apply(ctx, map[string]string{"schedule": "0 3 * * *"})
	if err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" {
		t.Fatal("uninstalled schedule reported as applied or safely retryable")
	}
}

func TestNativeMoverSettingsStoppedArrayWithoutCron(t *testing.T) {
	b := newMoverFixture(t)
	state := "mdState=\"STOPPED\"\r\nfsState=\"Stopped\"\r\nshareUser=\"e\"\r\n"
	fields := "shareMoverSchedule=\"40 3 * * *\"\r\nshareMoverProgress=\"no\"\r\n"
	if err := os.Remove(b.saved); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, b.storage.arrayINI, state+fields+"shareMoverLogging=\"no\"\r\n")
	calls := 0
	b.storage.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		calls++
		form := expectShareForm(t, bin, args)
		if form.Get("changeMover") != "Apply" || form.Get("shareMoverSchedule") != "40 3 * * *" {
			t.Fatal("wrong saved schedule")
		}
		config := fields + "shareMoverLogging=" + fmt.Sprintf("%q\r\n", form.Get("shareMoverLogging"))
		fixtureFile(t, b.saved, config)
		fixtureFile(t, b.storage.arrayINI, state+config)
		return "", nil
	}
	for _, logging := range []string{"yes", "no"} {
		ref, err := b.apply(WithGrant(t.Context(), moverSettingsAction, []string{"host"}), map[string]string{"logging": logging})
		if err != nil || ref.Ref == "" || ref.Values["shareMoverLogging"] != logging || ref.Values["cron_state"] != "inactive_array_stopped" {
			t.Fatalf("stopped readback %v %v", ref, err)
		}
	}
	if calls != 2 {
		t.Fatal("unexpected dispatch count")
	}
	// A single mismatched or missing lifecycle field cannot turn an active
	// scheduling failure into evidence of a deliberately dormant schedule.
	for _, state := range []string{"mdState=STARTED\nfsState=Started\n", "mdState=STOPPED\nfsState=Started\n", "fsState=Stopped\n"} {
		fixtureFile(t, b.storage.arrayINI, state+fields+"shareMoverLogging=\"no\"\n")
		s, err := b.observe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if s.matches(s.Runtime) {
			t.Fatal("missing active cron incorrectly accepted")
		}
	}
}
