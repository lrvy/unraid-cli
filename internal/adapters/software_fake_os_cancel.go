package adapters

import (
	"context"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (f FakeSoftware) osCancelGeneration(from, to string) (string, error) {
	if from == to || !osReleaseNumber.MatchString(from) || !osReleaseNumber.MatchString(to) || f.OS["installed"] != from || f.OS["staged"] != to || !osBootUUID.MatchString(f.OS["boot_id"]) || !validPublisherSHA(f.OS["restored_sha256"]) || !validPublisherSHA(f.OS["registration_sha256"]) || len(f.Nextboot) != 0 {
		return "", ErrNotApplied
	}
	return hash(strings.Join([]string{catalog.OSCancel, from, to, f.OS["boot_id"], f.OS["restored_sha256"], f.OS["registration_sha256"], f.Versions["host"]}, "\x00")), nil
}

func (f FakeSoftware) OSCancelVersion(ctx context.Context, from, to string) (string, error) {
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return "", err
	}
	defer f.locked("osCancelVersion")()
	return f.osCancelGeneration(from, to)
}

func (f FakeSoftware) CancelOS(ctx context.Context, from, to, expected string, state ...string) (Reference, error) {
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return Reference{}, err
	}
	defer f.locked("cancelOS")()
	gen, err := f.osCancelGeneration(from, to)
	if err != nil || expected != gen || f.Fail[catalog.OSCancel] {
		return Reference{}, ErrNotApplied
	}
	delete(f.OS, "staged")
	return Reference{Ref: "os-cancel:" + gen, Values: map[string]string{"from_version": from, "to_version": to, "boot_id": f.OS["boot_id"], "restored_sha256": f.OS["restored_sha256"], "registration_sha256": f.OS["registration_sha256"]}}, nil
}

func (f FakeSoftware) RecoverOSCancel(ctx context.Context, state, runID string) (Reference, error) {
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return Reference{}, err
	}
	return Reference{}, ErrNotApplied
}
