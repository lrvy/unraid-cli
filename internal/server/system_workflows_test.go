package server

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func init() {
	cases := map[string]M{
		"system.logs.list": {}, "system.logs.get": {"file": "runtime/syslog"}, "system.logs.delete": {"file": "tower-syslog-20260101-1200.zip"},
		"system.notifications.hide": {"target": "notice.notify"}, "system.notifications.archive": {"target": "notice.notify"}, "system.notifications.delete": {"target": "notice.notify"},
		"system.identification.update":         {"NAME": "lab"},
		"system.time.settings.update":          {"USE_NTP": "no"},
		"system.notifications.settings.update": {"position": "top-left"},
		"system.notifications.agents.update":   {"agent": "Sample", "enabled": "yes"},
		"system.smtp.update":                   {"port": "587"},
		"system.syslog.settings.update":        {"log_size": "10M"}, "system.php.settings.update": {"display_errors": "0"},
		"system.console.settings.update": {"screen_blank": "15"}, "system.display.settings.update": {"unit": "F"}, "system.language.update": {"locale": "de_DE"},
		"system.reboot": {"confirm": "reboot"}, "system.shutdown": {"confirm": "shutdown"},
	}
	for id, in := range cases {
		domainWorkflowTests[id] = func(t *testing.T) {
			f := setupDomains(t)
			f.model.ArrayState["mdState"] = "STOPPED"
			f.model.SystemLogs = map[string]string{"runtime/syslog": "example text", "tower-syslog-20260101-1200.zip": "ZIP"}
			f.model.Messages = []string{"notice.notify", "other.notify"}
			pre, act := paths(id)
			isRead := id == "system.logs.list" || id == "system.logs.get"
			body := M{"input": in}
			route := act
			if !isRead {
				route = pre
				body["action"] = id
			}
			f.state.Tokens[0].Targets = []string{"share:other"}
			f.save()
			check(t, f.req("POST", route, f.admin, "", body), 403)
			if len(f.model.Calls) != 0 {
				t.Fatal("denied request reached the adapter")
			}
			f.state.Tokens[0].Targets = nil
			f.save()
			invalid := maps.Clone(in)
			invalid["unrecognized"] = true
			bad := maps.Clone(body)
			bad["input"] = invalid
			check(t, f.req("POST", route, f.admin, "", bad), 422)
			if isRead {
				res := check(t, f.req("POST", act, f.admin, "", body), 200)
				b, _ := json.Marshal(res)
				want := "runtime/syslog"
				if id == "system.logs.get" {
					want = "example text"
				}
				if !strings.Contains(string(b), want) {
					t.Fatal("missing native log evidence")
				}
				return
			}
			plan := f.domainPlan(id, in)
			res := f.domainApply(id, in, plan, "system-test")
			expected := "succeeded"
			switch id {
			case "system.reboot", "system.shutdown":
				expected = "unknown"
				if f.model.RequestedPower != in["confirm"] {
					t.Fatal("wrong power request")
				}
			case "system.logs.delete":
				if _, ok := f.model.SystemLogs[in["file"].(string)]; ok {
					t.Fatal("download remained")
				}
			case "system.notifications.hide":
				if !f.model.HiddenMessages["notice.notify"] || f.model.HiddenMessages["other.notify"] {
					t.Fatal("notification visibility did not change for the scoped ID")
				}
			case "system.notifications.archive", "system.notifications.delete":
				if slices.Contains(f.model.Messages, "notice.notify") || !slices.Contains(f.model.Messages, "other.notify") || slices.Contains(f.model.ArchivedMessages, "notice.notify") != (id == "system.notifications.archive") {
					t.Fatal("wrong notification state")
				}
			default:
				for k, v := range in {
					if f.model.SystemSettings[id][k] != v {
						t.Fatal("saved field mismatch")
					}
				}
			}
			if res["status"] != expected {
				t.Fatalf("expected %s, got %v", expected, res["status"])
			}
			if !reflect.DeepEqual(res, f.domainApply(id, in, plan, "system-test")) || f.model.Calls[id] != 1 {
				t.Fatal("replay changed state")
			}
		}
	}
}
func TestNotificationScopedReads(t *testing.T) {
	f := setupDomains(t)
	f.model.Messages = []string{"first.notify", "other.notify"}
	f.state.Tokens[0].Targets = []string{"notification:first.notify"}
	f.save()
	_, route := paths("system.notifications.list")
	for _, in := range []M{{}, {"target": "other.notify"}} {
		check(t, f.req("POST", route, f.admin, "", M{"input": in}), 403)
	}
	res := check(t, f.req("POST", route, f.admin, "", M{"input": M{"target": "first.notify"}}), 200)
	b, _ := json.Marshal(res)
	if strings.Contains(string(b), "other.notify") || !strings.Contains(string(b), "first.notify") {
		t.Fatal("wrong notification scope")
	}
}
func TestSystemRebootObservedAfterBootChange(t *testing.T) {
	f := setupDomains(t)
	f.model.ArrayState["mdState"] = "STOPPED"
	id := "system.reboot"
	in := M{"confirm": "reboot"}
	plan := f.domainPlan(id, in)
	rec := f.domainApply(id, in, plan, "reboot-test")
	if rec["status"] != "unknown" {
		t.Fatal("power acknowledgement is not boot evidence")
	}
	get := func() M { return check(t, f.req("GET", "/runs/by-request/reboot-test", f.admin, "", nil), 200) }
	if get()["status"] != "unknown" {
		t.Fatal("same boot confirmed restart")
	}
	f.model.SystemBootID = "new-boot"
	if get()["status"] != "succeeded" || f.domainApply(id, in, plan, "reboot-test")["status"] != "succeeded" || f.model.Calls[id] != 1 {
		t.Fatal("unable to recover single observed reboot")
	}
}
func TestSystemSecretScopeAndReceipts(t *testing.T) {
	for _, id := range []string{"system.smtp.update", "system.notifications.agents.update"} {
		t.Run(id, func(t *testing.T) {
			f := setupDomains(t)
			input := M{}
			if id == "system.notifications.agents.update" {
				input["agent"] = "Sample"
				input["enabled"] = "no"
			}
			other := "system.smtp.update"
			if id == other {
				other = "system.notifications.agents.update"
			}
			submit := func(action string) string {
				return check(t, f.req("POST", "/credentials", f.admin, "", M{"action": action, "target": "host", "secret": mockSecret}), 200)["ref"].(string)
			}
			input["credential_ref"] = submit(other)
			plan := f.domainPlan(id, input)
			if f.domainApply(id, input, plan, "bad-secret-ref")["status"] != "failed" {
				t.Fatal("cross-action credential ref accepted")
			}
			kind := "password"
			if id == "system.notifications.agents.update" {
				kind = "json"
			}
			input["credential_ref"] = check(t, f.req("POST", "/credentials", f.admin, "", M{"action": id, "target": "host", "kind": kind, "value": mockSecret}), 200)["ref"]
			plan = f.domainPlan(id, input)
			result := f.domainApply(id, input, plan, "correct-ref")
			if result["status"] != "succeeded" || f.model.SystemSettings[id]["configured"] != "yes" {
				t.Fatal("configuration not applied")
			}
			stored := f.req("GET", "/runs/by-request/correct-ref", f.admin, "", nil)
			if stored.Code != 200 || strings.Contains(stored.Body.String(), mockSecret) || strings.Contains(stored.Body.String(), input["credential_ref"].(string)) {
				t.Fatal("protected value entered run receipt")
			}
		})
	}
}

type systemPowerProbe struct {
	adapters.System
	check func()
}

func (p systemPowerProbe) Manage(context.Context, string, string, map[string]string) (adapters.Reference, error) {
	p.check()
	return adapters.Reference{}, errors.New("agent disconnected before acknowledgement")
}

func TestSystemRebootIntentSurvivesInterruptedDispatch(t *testing.T) {
	f := setupDomains(t)
	f.model.ArrayState["mdState"] = "STOPPED"
	const id = "system.reboot"
	const request = "interrupted-reboot"
	before, err := f.s.System.BootFingerprint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	called := false
	f.s.System = systemPowerProbe{f.s.System, func() {
		called = true
		stored, e := f.s.runs.Get(runs.ID("operator", request))
		if e != nil || stored.Status != "unknown" || len(stored.Results) != 1 || stored.Results[0].Evidence.(M)["ref"] != "intent:"+before {
			t.Fatal("original boot was not persisted before dispatch")
		}
	}}
	input := M{"confirm": "reboot"}
	plan := f.domainPlan(id, input)
	if result := f.domainApply(id, input, plan, request); !called || result["status"] != "unknown" {
		t.Fatal("interrupted reboot lost its original intent")
	}
	f.model.SystemBootID = "unrelated-boot"
	result := check(t, f.req("GET", "/runs/by-request/"+request, f.admin, "", nil), 200)
	if result["status"] != "unknown" {
		t.Fatal("unacknowledged intent credited a future reboot")
	}
}
