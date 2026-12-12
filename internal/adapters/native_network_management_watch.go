package adapters

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const managementDir = "/boot/config/plugins/unraid-cli/recovery/management"
const managementProbeDir = "/usr/local/emhttp/plugins/unraid-cli/management-confirm"
const managementProofFile = "/run/unraid-cli-management-proof.json"
const managementTTL = 120 * time.Second

// The proof never appears in a URL or in a file under the web root. Nginx
// requires the normal WebUI session for this plugin page. Bind the response
// to the actual server port and transport as well as the requested authority.
const managementPage = `<?php
header('Cache-Control: no-store');
header('Referrer-Policy: no-referrer');
header('X-Content-Type-Options: nosniff');
header('Content-Type: text/plain; charset=utf-8');
$name = session_name();
if (!str_starts_with($name, 'unraid_') || !isset($_COOKIE[$name]) ||
    (session_status() !== PHP_SESSION_ACTIVE && !session_start(['read_and_close' => true])) ||
    empty($_SESSION['unraid_login'])) {
    http_response_code(403);
    exit;
}
$state = json_decode((string) @file_get_contents('/run/unraid-cli-management-proof.json'), true);
$scheme = (($_SERVER['HTTPS'] ?? '') === 'on') ? 'https' : 'http';
if (!is_array($state) || ($_SERVER['REQUEST_METHOD'] ?? '') !== 'GET' ||
    $state['id'] !== basename(__FILE__, '.php') || time() >= $state['expires'] ||
    $state['port'] !== (string) ($_SERVER['SERVER_PORT'] ?? '') || $state['scheme'] !== $scheme ||
    $state['host'] !== strtolower($_SERVER['HTTP_HOST'] ?? '')) {
    http_response_code(404);
    exit;
}
echo $state['proof'];
`

type managementJournal struct {
	ID, Owner, Boot, Origin, ProofHash, Status, Ref string
	ExpiresAt                                       time.Time
	Before, After, Update                           map[string]string
}

func (n NativeNetwork) mgmtPath(file string) string {
	return n.path(filepath.Join(managementDir, file))
}
func (n NativeNetwork) proofPage(id string) string {
	return n.path(filepath.Join(managementProbeDir, id+".php"))
}

func ensureMgmtDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errTarget
	}
	return nil
}

// The service and the independent watchdog take the same file lock before
// dispatch, confirmation, rollback or changing the active journal pointer.
func (n NativeNetwork) mgmtLock() (func(), error) {
	dir := n.path(managementDir)
	if err := ensureMgmtDir(dir); err != nil {
		return nil, err
	}
	fd, err := syscall.Open(n.mgmtPath("lock"), syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return func() { syscall.Flock(fd, syscall.LOCK_UN); syscall.Close(fd) }, nil
}

func (n NativeNetwork) activeManagement() (string, error) {
	path := n.mgmtPath("active")
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	b, err := regular(path)
	if err != nil || !managementID.Match(b) {
		return "", errTarget
	}
	return string(b), nil
}

func (n NativeNetwork) journal(id string) (managementJournal, error) {
	var j managementJournal
	if !managementID.MatchString(id) {
		return j, errTarget
	}
	b, err := regular(n.mgmtPath(id + ".json"))
	if err != nil {
		return j, err
	}
	if json.Unmarshal(b, &j) != nil || j.ID != id || j.Boot == "" || j.Owner == "" || len(j.Before) != len(mgmtKeys) || len(j.After) != len(mgmtKeys) || len(j.Update) == 0 {
		return j, errTarget
	}
	for key, v := range j.Update {
		if !validManagementField(key, v) || v != j.After[key] || !validManagementField(key, j.Before[key]) {
			return j, errTarget
		}
	}
	return j, nil
}

func (n NativeNetwork) saveJournal(j managementJournal) error {
	return disk.Save(n.mgmtPath(j.ID+".json"), j)
}

func (n NativeNetwork) launchWatcher(ctx context.Context, id string) error {
	if n.launchManagement != nil {
		return n.launchManagement(ctx, id)
	}
	// No parent terminal, pipe, inherited descriptor, or request context.
	cmd := exec.Command("/usr/local/sbin/unraid-agent", "management-watch", id)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	ack, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		b, err := regular(n.mgmtPath(id + ".ready"))
		if err == nil && string(b) == id {
			return nil
		}
		select {
		case <-ack.Done():
			return errors.New("management watchdog did not start")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (n NativeNetwork) finishManagement(j managementJournal, status, ref string) error {
	j.Status, j.Ref = status, ref
	if err := n.saveJournal(j); err != nil {
		return err
	}
	for _, path := range []string{n.path(managementProofFile), n.proofPage(j.ID), n.mgmtPath(j.ID + ".ready"), n.mgmtPath("active")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func subsetManagement(all, keys map[string]string) map[string]string {
	selected := make(map[string]string)
	for k := range keys {
		selected[k] = all[k]
	}
	return selected
}

// Restore only this request's fields. An unrelated change made by a local
// administrator never permits the watchdog to overwrite those newer fields.
func (n NativeNetwork) rollbackManagement(ctx context.Context, j managementJournal) error {
	// The broken setting may have prevented nginx or its state file from
	// being rebuilt. Restoring it only needs the boot ID and saved values.
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return errTarget
	}
	b, err := regular(n.path(ident))
	if err != nil {
		return err
	}
	saved, err := managementFields(parseINI(string(b))[""], false)
	if err != nil {
		return errors.New("management restoration needs local review")
	}
	for k := range j.Update {
		if saved[k] != j.Before[k] && saved[k] != j.After[k] {
			return errors.New("management restoration conflicts with current configuration")
		}
	}
	prior := subsetManagement(j.Before, j.Update)
	want := maps.Clone(saved)
	maps.Copy(want, prior)
	if maps.Equal(saved, want) {
		current, e := n.mgmtState(ctx)
		if e == nil && current.ssh.boot == boot && current.matches(want) && !staleManagementListener(current, want, j.After) {
			if _, e = n.verifyManagement(ctx, want, j.After, boot); e == nil {
				return n.finishManagement(j, "rolled_back", hash(boot+managementForm(want)))
			}
		}
	}
	if _, err = n.run.run(ctx, emcmd, managementForm(prior)); err != nil {
		return errors.New("management restoration failed")
	}
	state, err := n.verifyManagement(ctx, want, j.After, boot)
	if err != nil {
		return err
	}
	return n.finishManagement(j, "rolled_back", hash(state.ssh.boot+managementForm(want)))
}

func (n NativeNetwork) StageManagement(ctx context.Context, owner, id string, updates map[string]string, origin string) (ManagementStage, error) {
	var empty ManagementStage
	if err := authorize(ctx, managementAction, "host"); err != nil {
		return empty, err
	}
	if owner == "" || !managementID.MatchString(id) {
		return empty, ErrNotApplied
	}
	unlock, err := n.mgmtLock()
	if err != nil {
		return empty, ErrNotApplied
	}
	defer unlock()
	active, err := n.activeManagement()
	if err != nil || active != "" {
		return empty, ErrNotApplied
	}
	if _, err = os.Lstat(n.mgmtPath(id + ".json")); !errors.Is(err, os.ErrNotExist) {
		return empty, ErrNotApplied
	}
	s, err := n.mgmtState(ctx)
	if err != nil {
		return empty, ErrNotApplied
	}
	want, u, err := n.managementUpdate(s, updates, origin)
	if err != nil {
		return empty, ErrNotApplied
	}
	if err = ensureMgmtDir(n.path(managementProbeDir)); err != nil {
		return empty, ErrNotApplied
	}
	page := n.proofPage(id)
	if _, err = os.Lstat(page); !errors.Is(err, os.ErrNotExist) {
		return empty, ErrNotApplied
	}
	secret := make([]byte, 32)
	rand.Read(secret)
	proof := hex.EncodeToString(secret)
	j := managementJournal{ID: id, Owner: owner, Boot: s.ssh.boot, Origin: u.String(), ProofHash: hash(proof), Status: "staging", ExpiresAt: time.Now().UTC().Add(managementTTL), Before: s.saved, After: want, Update: maps.Clone(updates)}
	restore := "#!/bin/sh\nexec " + emcmd + " '" + managementForm(subsetManagement(s.saved, updates)) + "'\n"
	if err = disk.Write(n.mgmtPath("restore.sh"), []byte(restore)); err != nil {
		return empty, ErrNotApplied
	}
	if err = n.saveJournal(j); err != nil {
		return empty, ErrNotApplied
	}
	if err = disk.Write(n.mgmtPath("active"), []byte(id)); err != nil {
		return empty, ErrNotApplied
	}
	if err = n.launchWatcher(ctx, id); err != nil {
		if e := n.finishManagement(j, "not_applied", ""); e != nil {
			return empty, e
		}
		return empty, ErrNotApplied
	}
	if _, err = n.run.run(ctx, emcmd, managementForm(updates)); err == nil {
		_, err = n.verifyManagement(ctx, want, j.Before, j.Boot)
	}
	if err == nil {
		port := want["PORT"]
		if u.Scheme == "https" {
			port = want["PORTSSL"]
		}
		state := map[string]any{"id": id, "proof": proof, "port": port, "scheme": u.Scheme, "host": u.Host, "expires": j.ExpiresAt.Unix()}
		if err = disk.Save(n.path(managementProofFile), state); err == nil {
			err = disk.Write(page, []byte(managementPage))
		}
	}
	if err == nil {
		j.Status = "pending"
		err = n.saveJournal(j)
	}
	if err != nil {
		recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if restoreErr := n.rollbackManagement(recoverCtx, j); restoreErr != nil {
			return empty, restoreErr
		}
		return empty, errors.New("management change failed and previous settings were restored")
	}
	u.Path = "/plugins/unraid-cli/management-confirm/" + id + ".php"
	return ManagementStage{id, u.String(), j.ExpiresAt}, nil
}

func (n NativeNetwork) ConfirmManagement(ctx context.Context, owner, id, proof string) (Reference, error) {
	if err := authorize(ctx, managementConfirm, "host"); err != nil {
		return Reference{}, err
	}
	if !managementID.MatchString(id) || len(proof) != 64 {
		return Reference{}, ErrNotApplied
	}
	unlock, err := n.mgmtLock()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer unlock()
	active, err := n.activeManagement()
	if err != nil || active != id {
		return Reference{}, ErrNotApplied
	}
	j, err := n.journal(id)
	if err != nil || j.Owner != owner || j.Status != "pending" || !time.Now().Before(j.ExpiresAt) || subtle.ConstantTimeCompare([]byte(hash(proof)), []byte(j.ProofHash)) != 1 {
		return Reference{}, ErrNotApplied
	}
	s, err := n.verifyManagement(ctx, j.After, j.Before, j.Boot)
	if err != nil || !time.Now().Before(j.ExpiresAt) {
		return Reference{}, ErrNotApplied
	}
	ref := hash(id + "\n" + s.ssh.boot + "\n" + managementForm(j.After) + "\n" + j.Origin)
	if err = n.finishManagement(j, "confirmed", ref); err != nil {
		return Reference{}, err
	}
	return Reference{Ref: ref}, nil
}

// WatchManagement runs in a separate local agent process, before the original
// process mutates emhttp. Killing the HTTP agent cannot cancel this watchdog.
func (n NativeNetwork) WatchManagement(ctx context.Context, id string) error {
	j, err := n.journal(id)
	if err != nil {
		return err
	}
	active, err := n.activeManagement()
	if err != nil || active != id || (j.Status != "pending" && j.Status != "staging") {
		return errTarget
	}
	if err = disk.Write(n.mgmtPath(id+".ready"), []byte(id)); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(j.ExpiresAt)):
	}
	unlock, err := n.mgmtLock()
	if err != nil {
		return err
	}
	defer unlock()
	active, err = n.activeManagement()
	if err != nil || active != id {
		return err
	}
	j, err = n.journal(id)
	if err != nil {
		return err
	}
	if j.Status != "pending" && j.Status != "staging" {
		return n.finishManagement(j, j.Status, j.Ref)
	}
	if e := n.rollbackManagement(ctx, j); e != nil {
		// An expired proof is rejected by the page even if cleanup fails.
		// Preserve the journal and console recovery command for review.
		os.Remove(n.path(managementProofFile))
		os.Remove(n.proofPage(j.ID))
		return e
	}
	return nil
}

// Called by the native service during startup. A new boot has lost its old
// watchdog, so an unconfirmed saved change is restored locally before serving.
func (n NativeNetwork) RecoverManagementBoot(ctx context.Context) error {
	if _, err := os.Lstat(n.mgmtPath("active")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	unlock, err := n.mgmtLock()
	if err != nil {
		return err
	}
	defer unlock()
	id, err := n.activeManagement()
	if err != nil || id == "" {
		return err
	}
	j, err := n.journal(id)
	if err != nil {
		return err
	}
	if j.Status != "pending" && j.Status != "staging" {
		return n.finishManagement(j, j.Status, j.Ref)
	}
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil {
		return err
	}
	if boot == j.Boot && time.Now().Before(j.ExpiresAt) {
		// The first agent might have crashed before spawning its watcher.
		// Duplicate watchers are harmless; only the active journal can roll back.
		return n.launchWatcher(ctx, id)
	}
	if e := n.rollbackManagement(ctx, j); e != nil {
		// An expired proof is rejected by the page even if cleanup fails.
		// Preserve the journal and console recovery command for review.
		os.Remove(n.path(managementProofFile))
		os.Remove(n.proofPage(j.ID))
		return e
	}
	return nil
}

func (n NativeNetwork) ManagementStageStatus(ctx context.Context, owner, id string) (string, Reference, error) {
	var ref Reference
	if !managementID.MatchString(id) || owner == "" {
		return "unknown", ref, errTarget
	}
	j, err := n.journal(id)
	if err != nil {
		return "unknown", ref, nil
	}
	if j.Owner != owner {
		return "unknown", ref, errTarget
	}
	switch j.Status {
	case "confirmed", "rolled_back":
		if j.Ref != "" {
			return j.Status, Reference{Ref: j.Ref}, nil
		}
	case "pending":
		if time.Now().Before(j.ExpiresAt) {
			exp := j.ExpiresAt
			return "pending", Reference{Ref: j.Origin + "/plugins/unraid-cli/management-confirm/" + id + ".php", ExpiresAt: &exp}, nil
		}
	}
	return "unknown", ref, nil
}
