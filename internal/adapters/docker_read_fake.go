package adapters

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
)

// Containers projects the same state that Inspect and Change use, including
// stopped containers. Names and images are synthetic in the in-memory Engine.
func (f *FakeDocker) Containers(context.Context) (List[DockerContainer], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := List[DockerContainer]{Items: make([]DockerContainer, 0, len(f.States))}
	for _, id := range slices.Sorted(maps.Keys(f.States)) {
		c := f.States[id]
		if c.ID != id || !fullContainerID.MatchString(id) {
			return List[DockerContainer]{}, ErrInvalidDockerInventory
		}
		out.Items = append(out.Items, DockerContainer{
			ID: id, Name: "fake-" + id, Image: "fake:latest", State: c.State, Status: c.State,
		})
	}
	return out, nil
}

func (f *FakeDocker) Logs(_ context.Context, id string, tail int) (ContainerLogs, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.States[id]; !ok || tail < 1 || tail > 1000 {
		return ContainerLogs{}, errors.New("invalid container or tail")
	}
	lines := strings.SplitAfter(f.LogData[id], "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	data := strings.Join(lines[max(0, len(lines)-tail):], "")
	out, err := readDockerLogs(strings.NewReader(data), true, 64<<10)
	out.ID = id
	return out, err
}

func (f *FakeDocker) Stats(_ context.Context, id string) (ContainerStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row, ok := f.StatsData[id]; ok {
		return row, nil
	}
	return ContainerStats{}, errors.New("no stats sample")
}

func (f *FakeDocker) Size(_ context.Context, id string) (ContainerSize, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row, ok := f.SizeData[id]; ok {
		return row, nil
	}
	return ContainerSize{}, errors.New("no container size observation")
}
