package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNativeSystemTaskCancellation(t *testing.T) {
	n := systemFixture(t)
	const id = "a01bc"
	key := "task:" + id
	action := "system.tasks.cancel"
	p := n.path(filepath.Join(taskDir, id+".json"))
	state := func(status string, abort bool) {
		extra := ""
		if abort {
			extra = ",\"abort_requested\":9"
		}
		systemFixtureFile(t, p, "{\"id\":\""+id+"\",\"type\":\"docker\",\"status\":\""+status+"\",\"created\":4"+extra+"}")
	}
	state("running", false)
	ctx := WithGrant(t.Context(), action, []string{key})
	n.tool = func(_ context.Context, tool string, args ...string) (string, error) {
		if tool != "/usr/bin/php" || !slices.Equal(args[:len(args)-1], []string{"-d", "short_open_tag=1", "-r", taskControlPHP, "--", id}) {
			t.Fatal("unexpected task dispatch")
		}
		switch args[len(args)-1] {
		case "cancel":
			state("aborting", true)
			return "aborting", nil
		case "observe":
			return "cancelled", nil
		}
		t.Fatal("invalid operation")
		return "", nil
	}
	if _, e := n.Manage(WithGrant(t.Context(), action, []string{"task:bbbb"}), action, key, nil); e == nil {
		t.Fatal("sibling task grant accepted")
	}
	ref, e := n.Manage(ctx, action, key, nil)
	if !errors.Is(e, ErrSystemTaskPending) || ref.Ref != id+":aborting" {
		t.Fatal("accepted cancellation was incorrectly finalized")
	}
	if ok, e := n.TaskCancelled(t.Context(), id); ok || e != nil {
		t.Fatal("unfinished cancellation reported complete")
	}
	state("error", true)
	if ok, e := n.TaskCancelled(t.Context(), id); e != nil || !ok {
		t.Fatal("terminal native state not observed")
	}
	state("queued", false)
	n.tool = func(context.Context, string, ...string) (string, error) { return "removed", os.Remove(p) }
	if ref, e := n.Manage(ctx, action, key, nil); e != nil || ref.Ref != id+":absent" {
		t.Fatal("queued cancellation was not verified")
	}
}
func TestNativeSystemTaskLogAndScope(t *testing.T) {
	n := systemFixture(t)
	dir := n.path(taskDir)
	systemFixtureFile(t, filepath.Join(dir, "a1.json"), "{\"id\":\"a1\",\"type\":\"plugins\",\"status\":\"done\",\"created\":9,\"cmd\":\"private fixture\"}")
	systemFixtureFile(t, filepath.Join(dir, "b2.json"), "{\"id\":\"b2\",\"type\":\"docker\",\"status\":\"queued\",\"created\":3}")
	systemFixtureFile(t, filepath.Join(dir, "a1.log"), strings.Repeat("x", 128<<10)+"last")
	tasks, e := n.Tasks(t.Context(), "")
	if e != nil || len(tasks.Items) != 2 || tasks.Items[0].ID != "b2" {
		t.Fatal("missing queue ordering")
	}
	log, e := n.TaskLog(t.Context(), "a1")
	if e != nil || !log.Truncated || !strings.HasSuffix(log.Text, "last") {
		t.Fatal("bounded log missing")
	}
	if _, e := n.TaskLog(t.Context(), "../a1"); e == nil {
		t.Fatal("outside task log opened")
	}
	p := filepath.Join(dir, "a1.json")
	n.tool = func(context.Context, string, ...string) (string, error) { return "removed", os.Remove(p) }
	id := "system.tasks.dismiss"
	if _, e := n.Manage(WithGrant(t.Context(), id, []string{"task:a1"}), id, "task:a1", nil); e != nil {
		t.Fatal(e)
	}
}
