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
}

func (f *FakeDocker) Inspect(_ context.Context, id string) (Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Inspections++
	s, ok := f.States[id]
	if !ok {
		return Container{}, errors.New("not found")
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
	s := f.States[id]
	s.Version = disk.ID()
	if op == "stop" {
		s.State = "exited"
	} else {
		s.State = "running"
		s.Started = s.Version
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
