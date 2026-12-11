package server

import (
	"context"
	"errors"
)

func (s *Server) readContainer(ctx context.Context, op operation) (any, error) {
	id := op.targets[0]
	switch op.a.ID {
	case "docker.container.logs.get":
		tail := 100
		if n, ok := op.input["tail"].(float64); ok {
			tail = int(n)
		}
		v, err := s.Docker.Logs(ctx, id, tail)
		if err == nil && v.ID == id {
			return v, nil
		}
	case "docker.container.stats.get":
		v, err := s.Docker.Stats(ctx, id)
		if err == nil && v.ID == id {
			return v, nil
		}
	case "docker.container.size.get":
		v, err := s.Docker.Size(ctx, id)
		if err == nil && v.ID == id {
			return v, nil
		}
	}
	return nil, errors.New("container read failed or returned a different ID")
}
