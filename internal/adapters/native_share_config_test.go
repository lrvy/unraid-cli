package adapters

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func shareConfigFixture(t *testing.T) NativeShares {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeShares{configDir: filepath.Join(parent, "cfg"), stateDir: filepath.Join(parent, "state"), mountDir: filepath.Join(parent, "mount")}
	for _, dir := range []string{n.stateDir, n.configDir, filepath.Join(n.mountDir, "user", "Media"), filepath.Join(n.mountDir, "disk1", "Media")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	shareTable(t, n, "var", "fsState=Started\nshareUser=e\nshareSMBEnabled=yes\nshareNFSEnabled=yes\n")
	shareTable(t, n, "disks", "[disk1]\ntype=Data\nfsStatus=Mounted\nstatus=DISK_OK\n")
	shareTable(t, n, "shares", "[Media]\nname=Media\nallocator=highwater\ncomment=original\nuseCache=no\n")
	shareTable(t, n, "sec", "[Media]\nexport=e\nsecurity=private\ncaseSensitive=auto\n")
	shareTable(t, n, "sec_nfs", "[Media]\nexport=e\nsecurity=private\nhostList=192.0.2.1(ro)\n")
	fixtureFile(t, filepath.Join(n.configDir, "Media.cfg"), "shareComment=original\nshareAllocator=highwater\nshareExport=e\nshareSecurity=private\n")
	fixtureFile(t, filepath.Join(n.configDir, "Other.cfg"), "shareComment=sibling\n")
	return n
}
func shareTable(t *testing.T, n NativeShares, table, content string) {
	t.Helper()
	fixtureFile(t, filepath.Join(n.stateDir, table+".ini"), content)
}
func expectShareForm(t *testing.T, binary string, args []string) url.Values {
	t.Helper()
	if binary != emcmd || len(args) != 1 {
		t.Fatalf("unexpected native dispatch %s", binary)
	}
	form, err := url.ParseQuery(args[0])
	if err != nil {
		t.Fatal(err)
	}
	return form
}

func TestShareConfigPlacementAndSMB(t *testing.T) {
	n := shareConfigFixture(t)
	const action = "shares.config.update"
	input := map[string]string{"comment": "媒体共享 · 2026", "export": "hidden"}
	ctx := WithGrant(t.Context(), action, []string{"share:Media"})
	n.tool = func(context.Context, string, ...string) (string, error) {
		return "[global]\n[Media]\npath = " + filepath.Join(n.mountDir, "user", "Media"), nil
	}
	before, e := n.ShareConfigVersion(ctx, action, "share:Media", input)
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	n.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		if bin == shareTestparm {
			text := "[global]\n[Media]\npath = " + filepath.Join(n.mountDir, "user", "Media")
			if calls == 2 {
				text += "\nbrowseable = No"
			}
			return text, nil
		}
		form := expectShareForm(t, bin, args)
		calls++
		if form.Get("shareName") != "Media" {
			t.Fatal("wrong target")
		}
		switch calls {
		case 1:
			if form.Get("cmdEditShare") != "Apply" || form.Get("shareNameOrig") != "Media" || form.Get("shareComment") != "媒体共享 · 2026" || form.Get("shareAllocator") != "highwater" {
				t.Fatalf("incorrect placement form %v", form)
			}
			shareTable(t, n, "shares", "[Media]\nname=Media\nallocator=highwater\ncomment=媒体共享 · 2026\nuseCache=no\n")
		case 2:
			if form.Get("changeShareSecurity") != "Apply" || form.Get("shareExport") != "eh" || form.Get("shareSecurity") != "private" {
				t.Fatalf("incorrect SMB form %v", form)
			}
			shareTable(t, n, "sec", "[Media]\nexport=eh\nsecurity=private\ncaseSensitive=auto\n")
			fixtureFile(t, filepath.Join(n.configDir, "Media.cfg"), "shareComment=媒体共享 · 2026\nshareAllocator=highwater\nshareExport=eh\nshareSecurity=private\n")
		default:
			t.Fatal("extra command")
		}
		return "", nil
	}
	if _, e = n.Update(WithGrant(t.Context(), action, []string{"share:Other"}), "Media", input); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("sibling grant dispatched")
	}
	ref, e := n.Update(ctx, "Media", input)
	if e != nil || ref.Ref == "" || calls != 2 {
		t.Fatalf("update: %v (%d commands)", e, calls)
	}
	after, e := n.ShareConfigVersion(ctx, action, "share:Media", input)
	if e != nil || after == before {
		t.Fatal("unchanged generation")
	}
	cfg, e := n.Config(ctx, "Media")
	if e != nil || cfg.Values["export"] != "hidden" || cfg.Values["comment"] != "媒体共享 · 2026" {
		t.Fatal("wrong normalized config")
	}
	data, e := os.ReadFile(filepath.Join(n.configDir, "Other.cfg"))
	if e != nil || string(data) != "shareComment=sibling\n" {
		t.Fatal("sibling changed")
	}
}

func TestShareConfigLifecycleAndCleanup(t *testing.T) {
	n := shareConfigFixture(t)
	create := "shares.create"
	grant := func(action, id string) context.Context {
		return WithGrant(t.Context(), action, []string{"share:" + id})
	}
	for _, id := range []string{"media", "Media", "cache.", "disk7", "1leading", "../new"} {
		if _, e := n.ShareConfigVersion(t.Context(), create, "share:"+id, nil); e == nil {
			t.Fatalf("accepted creation of %s", id)
		}
	}
	n.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		form := expectShareForm(t, bin, args)
		if form.Get("cmdEditShare") != "Add Share" || form.Get("shareName") != "Test" || form.Get("shareNameOrig") != "" || form.Get("shareCOW") != "no" {
			t.Fatalf("unexpected creation form %v", form)
		}
		shareTable(t, n, "shares", "[Media]\nname=Media\n[Test]\nname=Test\ncow=no\n")
		if err := os.Mkdir(filepath.Join(n.mountDir, "user", "Test"), 0700); err != nil {
			t.Fatal(err)
		}
		fixtureFile(t, filepath.Join(n.configDir, "Test.cfg"), "shareCOW=no\n")
		return "", nil
	}
	if _, e := n.ChangeShare(grant(create, "Test"), create, "Test", map[string]string{"cow": "no"}); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(n.mountDir, "user", "Test")
	file := filepath.Join(path, "keep")
	fixtureFile(t, file, "keep")
	del := "shares.delete"
	if _, e := n.ChangeShare(grant(del, "Test"), del, "Test", nil); !errors.Is(e, ErrNotApplied) {
		t.Fatal("nonempty deletion dispatched")
	}
	if e := os.Remove(file); e != nil {
		t.Fatal(e)
	}
	n.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		form := expectShareForm(t, bin, args)
		if form.Get("cmdEditShare") != "Delete" || form.Get("confirmDelete") != "on" || form.Get("shareNameOrig") != "Test" {
			t.Fatalf("wrong deletion %v", form)
		}
		shareTable(t, n, "shares", "[Media]\nname=Media\n")
		if e := os.Remove(path); e != nil {
			t.Fatal(e)
		}
		return "", os.Remove(filepath.Join(n.configDir, "Test.cfg"))
	}
	if _, e := n.ChangeShare(grant(del, "Test"), del, "Test", nil); e != nil {
		t.Fatal(e)
	}
	clean := "shares.cleanup"
	if _, e := n.ChangeShare(grant(clean, "Media"), clean, "Media", nil); !errors.Is(e, ErrNotApplied) {
		t.Fatal("active cleanup permitted")
	}
	if ref, e := n.ChangeShare(grant(clean, "Other"), clean, "Other", nil); e != nil || ref.Ref != "removed:Other" {
		t.Fatal("stale config retained", e)
	}
}

func TestShareConfigNFSKernelEvidence(t *testing.T) {
	n := shareConfigFixture(t)
	const action = "shares.nfs.export.update"
	const host = "198.51.100.2"
	grant := WithGrant(t.Context(), action, []string{"share:Media"})
	calls := 0
	n.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		switch bin {
		case emcmd:
			calls++
			f := expectShareForm(t, bin, args)
			if f.Get("changeShareAccessNFS") != "Apply" || f.Get("shareHostListNFS") != host+"(ro)" || f.Get("shareName") != "Media" {
				t.Fatalf("unexpected NFS form %v", f)
			}
			shareTable(t, n, "sec_nfs", "[Media]\nexport=e\nsecurity=private\nhostList="+host+"(ro)\n")
			fixtureFile(t, filepath.Join(n.configDir, "Media.cfg"), "shareExportNFS=e\nshareHostListNFS="+host+"(ro)\n")
		case "/usr/sbin/exportfs":
			if len(args) != 1 || args[0] != "-s" {
				t.Fatal("wrong exportfs invocation")
			}
			return filepath.Join(n.mountDir, "user", "Media") + " " + host + "(ro,sec=sys,sync)\n", nil
		default:
			t.Fatal("unknown command")
		}
		return "", nil
	}
	if _, e := n.ChangeShare(grant, action, "Media", map[string]string{"host_rules": host + "(ro)"}); e != nil || calls != 1 {
		t.Fatal("missing evidence", e)
	}
	n.tool = func(ctx context.Context, bin string, args ...string) (string, error) {
		return filepath.Join(n.mountDir, "user") + " *(rw,fsid=0)\n" + filepath.Join(n.mountDir, "user", "Media") + " 192.0.2.1(rw)", nil
	}
	if n.checkNFSExport(t.Context(), "Media") {
		t.Fatal("wrong client or pseudo-root accepted")
	}
}

func TestShareGlobalAndReadbackFailure(t *testing.T) {
	n := shareConfigFixture(t)
	const action = "shares.global.settings.update"
	m := map[string]string{"user_shares": "yes", "exclusive": "yes"}
	ctx := WithGrant(t.Context(), action, []string{"host"})
	if _, e := n.ChangeShare(ctx, action, "", m); !errors.Is(e, ErrNotApplied) {
		t.Fatal("online global change permitted")
	}
	shareTable(t, n, "var", "fsState=Stopped\nshareUser=-\nshareUserExclusive=no\nshareDisk=auto\n")
	n.tool = func(_ context.Context, bin string, args ...string) (string, error) {
		f := expectShareForm(t, bin, args)
		if f.Get("changeShare") != "Apply" || f.Get("shareUser") != "e" || f.Get("shareUserExclusive") != "yes" || f.Get("shareDisk") != "auto" {
			t.Fatalf("unexpected global form %v", f)
		}
		return "", nil
	}
	short, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, e := n.ChangeShare(short, action, "", m); e == nil || errors.Is(e, ErrNotApplied) {
		t.Fatal("accepted success without readback")
	}
	n.tool = func(_ context.Context, _ string, _ ...string) (string, error) {
		shareTable(t, n, "var", "fsState=Stopped\nshareUser=e\nshareUserExclusive=yes\nshareDisk=auto\n")
		return "", nil
	}
	short, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, e := n.ChangeShare(short, action, "", m); e == nil {
		t.Fatal("accepted runtime-only settings before flash persistence")
	}
	fixtureFile(t, filepath.Join(filepath.Dir(n.configPath()), "share.cfg"), "shareUser=\"e\"\r\nshareUserExclusive=\"yes\"\r\n")
	if ref, e := n.ChangeShare(ctx, action, "", m); e != nil || ref.Values["shareUserExclusive"] != "yes" {
		t.Fatal("global readback failed", e)
	}
}
func TestShareComputeMeasuredDiskUsage(t *testing.T) {
	n := shareConfigFixture(t)
	dir := filepath.Join(n.mountDir, "disk1", "Media")
	fixtureFile(t, filepath.Join(dir, "data"), "1234567")
	if e := os.Link(filepath.Join(dir, "data"), filepath.Join(dir, "alias")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("../other", filepath.Join(dir, "link")); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(dir, "empty"), 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := n.ComputeUsage(t.Context(), "Media"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("ungranted computation accepted")
	}
	resp, e := n.ComputeUsage(WithGrant(t.Context(), "shares.usage.compute", []string{"share:Media"}), "Media")
	want := strconv.Itoa(7 + len("../other"))
	if e != nil || resp.Values["disk1"] != want || resp.Values["disk.total"] != want {
		t.Fatalf("usage %v want %s: %v", resp.Values, want, e)
	}
}

func TestShareDefaultsAndOrphanInspection(t *testing.T) {
	n := shareConfigFixture(t)
	if err := os.Remove(filepath.Join(n.configDir, "Media.cfg")); err != nil {
		t.Fatal(err)
	}
	names, err := n.Names(t.Context(), "")
	if err != nil || len(names.Items) != 2 || names.Items[0] != "Media" || names.Items[1] != "Other" {
		t.Fatalf("missing default or orphan share: %v %v", names, err)
	}
	fields, err := n.Config(t.Context(), "Media")
	if err != nil || fields.Values["comment"] != "original" || fields.Values["export"] != "yes" || fields.Values["security"] != "private" {
		t.Fatalf("missing effective defaults %v %v", fields, err)
	}
	if _, err := n.Version(t.Context(), "share:Media"); err != nil {
		t.Fatal(err)
	}
	fields, err = n.Config(t.Context(), "Other")
	if err != nil || fields.Values["comment"] != "sibling" {
		t.Fatal("missing persisted orphan settings", err)
	}
	for _, name := range []string{"media", "other", "Absent", "../Other"} {
		if _, err := n.Config(t.Context(), name); err == nil {
			t.Fatalf("read unintended share %s", name)
		}
	}
}

func TestShareNFSReadbackRejectsStaleRights(t *testing.T) {
	n := shareConfigFixture(t)
	p := filepath.Join(n.mountDir, "user", "Media")
	shareTable(t, n, "sec_nfs", "[Media]\nexport=e\nsecurity=private\nhostList=198.51.100.2(ro,no_root_squash)\n")
	for _, reported := range []string{"198.51.100.2(rw,no_root_squash)", "198.51.100.2(ro,root_squash)", "198.51.100.2(ro,no_root_squash) *(ro,no_root_squash)"} {
		n.tool = func(_ context.Context, _ string, _ ...string) (string, error) { return p + " " + reported, nil }
		if n.checkNFSExport(t.Context(), "Media") {
			t.Fatalf("accepted stale kernel rights %s", reported)
		}
	}
}

func TestShareNFSPrivateTransitionDisablesExportBeforeInstallingACL(t *testing.T) {
	n := shareConfigFixture(t)
	shareTable(t, n, "sec_nfs", "[Media]\nexport=e\nsecurity=public\nhostList=*\n")
	n.tool = func(ctx context.Context, bin string, args ...string) (string, error) {
		return filepath.Join(n.mountDir, "user", "Media") + " *(rw)", nil
	}
	input := map[string]string{"security": "private", "host_rules": "192.0.2.8(ro)"}
	edit, err := n.planShare(t.Context(), "shares.nfs.export.update", "share:Media", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(edit.forms) != 3 {
		t.Fatalf("got %d forms", len(edit.forms))
	}
	first, acl, last := edit.forms[0], edit.forms[1], edit.forms[2]
	if !first.transient || first.values.Get("shareExportNFS") != "-" || first.values.Get("shareSecurityNFS") != "private" || acl.values.Get("changeShareAccessNFS") != "Apply" || last.values.Get("shareExportNFS") != "e" || last.expect["export"] != "e" {
		t.Fatalf("unsafe NFS order %v", edit.forms)
	}
}

func TestShareDeleteChecksExclusivePoolIdentity(t *testing.T) {
	n := shareConfigFixture(t)
	n.exclusiveChecks = fixtureExclusiveChecks()
	path := filepath.Join(n.mountDir, "user", "Media")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	shareTable(t, n, "shares", "[Media]\nname=Media\nexclusive=yes\n")
	shareTable(t, n, "disks", "[cache]\ntype=Cache\nfsStatus=Mounted\n")
	if err := os.MkdirAll(filepath.Join(n.mountDir, "cache", "Media"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../cache/Media", path); err != nil {
		t.Fatal(err)
	}
	if _, err := n.ShareConfigVersion(t.Context(), "shares.delete", "share:Media", nil); err != nil {
		t.Fatal("valid exclusive pool directory rejected", err)
	}
	if err := os.MkdirAll(filepath.Join(n.mountDir, "cache", "Other"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../cache/Other", path); err != nil {
		t.Fatal(err)
	}
	if _, err := n.ShareConfigVersion(t.Context(), "shares.delete", "share:Media", nil); err == nil {
		t.Fatal("accepted sibling directory alias")
	}
}

func TestShareNFSRuleScope(t *testing.T) {
	n := shareConfigFixture(t)
	for _, rule := range []string{"*(rw,crossmnt)", "*(rw,fsid=0)", "*(rw,anonuid=not-a-number)", "192.0.2.3(ro) 192.0.2.3(rw)"} {
		if _, err := n.planShare(t.Context(), "shares.nfs.export.update", "share:Media", map[string]string{"host_rules": rule}); err == nil {
			t.Fatalf("accepted invalid per-share rule %s", rule)
		}
	}
	for _, rule := range []string{"192.0.2.0/24(ro,sec=sys,anonuid=99,anongid=100)", "2001:db8::/64(rw,sec=krb5p:krb5i)", "@storage(ro)", "*.example.invalid(rw,sync)"} {
		if !validShareNFSRule(rule) {
			t.Fatalf("rejected supported host rule %s", rule)
		}
	}
}
