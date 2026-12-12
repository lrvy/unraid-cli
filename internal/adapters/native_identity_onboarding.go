package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

type OnboardingState struct {
	OSVersion, CompletedAtVersion string
	Completed, ForceOpen          bool
}

func (n *NativeIdentity) OnboardingState(context.Context) (OnboardingState, error) {
	var out OnboardingState
	version, err := file(n.path("/etc/unraid-version"))
	if err != nil {
		return out, errTarget
	}
	out.OSVersion = parseINI(version)[""]["version"]
	if out.OSVersion == "" || strings.ContainsAny(out.OSVersion, " \r\n") {
		return out, errTarget
	}
	vars, err := file(n.path("/var/local/emhttp/var.ini"))
	if err != nil || !strings.EqualFold(parseINI(vars)[""]["fsState"], "Stopped") {
		return out, errTarget
	}
	path := n.path("/boot/config/plugins/dynamix.my.servers/configs/onboarding-tracker.json")
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil || json.Unmarshal(b, &out) != nil {
		return OnboardingState{}, errTarget
	}
	// Tracker content never supplies the OS release.
	out.OSVersion = parseINI(version)[""]["version"]
	return out, nil
}
func (f FakeIdentity) OnboardingState(context.Context) (OnboardingState, error) {
	defer f.locked("onboardingState")()
	return OnboardingState{OSVersion: "7.4.1", Completed: f.Versions["onboarding"] != "", CompletedAtVersion: f.Versions["onboarding"]}, nil
}
