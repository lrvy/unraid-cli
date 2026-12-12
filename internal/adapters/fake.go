package adapters

import (
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"sync"
	"time"
)

type FakeDocker struct {
	mu          sync.Mutex
	States      map[string]Container
	Errors      map[string]error
	Calls       []string
	Inspections int
	LogData     map[string]string
	StatsData   map[string]ContainerStats
	SizeData    map[string]ContainerSize
}

func (f *FakeDocker) Inspect(_ context.Context, id string) (Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Inspections++
	s, ok := f.States[id]
	if !ok {
		return Container{}, ErrContainerNotFound
	}
	return s, nil
}
func (f *FakeDocker) Change(_ context.Context, id, op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, op+":"+id)
	if e := f.Errors[id]; e != nil {
		return e
	}
	s, ok := f.States[id]
	if !ok {
		return errors.New("container not found")
	}
	s.Version = disk.ID()
	switch op {
	case "remove":
		if s.State != "exited" && s.State != "created" {
			return errors.New("container must be stopped")
		}
		delete(f.States, id)
		return nil
	case "stop":
		s.State = "exited"
	case "start", "restart":
		s.State, s.Started = "running", s.Version
	case "pause":
		if s.State != "running" {
			return errors.New("container is not running")
		}
		s.State = "paused"
	case "unpause":
		if s.State != "paused" {
			return errors.New("container is not paused")
		}
		s.State = "running"
	default:
		return errors.New("unsupported engine operation")
	}
	f.States[id] = s
	return nil
}

type FakeExecer struct {
	mu     sync.Mutex
	Calls  [][]string
	Result ExecResult
	Err    error
}

func (f *FakeExecer) Run(_ context.Context, argv []string, _ time.Duration, _ [][]string) (ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, argv)
	return f.Result, f.Err
}
