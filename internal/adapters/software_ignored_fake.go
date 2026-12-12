package adapters

import (
	"context"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (f FakeSoftware) ignoredFixture() (softwareCacheSnapshot, ignoredDocument, error) {
	data, present := f.Configs["software:release-ignore"]["json"]
	file := softwareCacheSnapshot{raw: []byte(data), present: present, generation: hash("ignored:" + data)}
	doc, err := parseIgnoredDocument(file.raw, present)
	return file, doc, err
}

func (f FakeSoftware) IgnoredReleases(_ context.Context, target string) (List[string], error) {
	defer f.locked("ignoredReleases")()
	_, doc, err := f.ignoredFixture()
	if err != nil {
		return List[string]{}, err
	}
	return ignoredList(doc, target)
}
func (f FakeSoftware) IgnoredVersion(ctx context.Context, action string, versions []string) (string, error) {
	if err := ignoredGrant(ctx, action, versions); err != nil {
		return "", err
	}
	defer f.locked("ignoredVersion")()
	file, doc, err := f.ignoredFixture()
	if err != nil {
		return "", err
	}
	if _, _, err = doc.change(action, versions, file.raw); err != nil {
		return "", err
	}
	return file.generation, nil
}
func (f FakeSoftware) ChangeIgnored(ctx context.Context, action string, versions []string, expected string) (Reference, error) {
	if err := ignoredGrant(ctx, action, versions); err != nil {
		return Reference{}, err
	}
	defer f.locked("ignoredChange")()
	file, doc, err := f.ignoredFixture()
	if err != nil || file.generation != expected || !catalog.IgnoredReleaseWrite(action) {
		return Reference{}, ErrNotApplied
	}
	after, remove, err := doc.change(action, versions, file.raw)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if remove {
		delete(f.Configs, "software:release-ignore")
	} else {
		f.Configs["software:release-ignore"] = map[string]string{"json": string(after)}
	}
	return ignoredReceipt(action, versions), nil
}
