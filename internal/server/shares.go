package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func shareSettings(op operation) map[string]string {
	fields := make(map[string]string)
	for key, value := range op.input {
		if key != "target" && key != "confirm" {
			fields[key] = value.(string)
		}
	}
	return fields
}

func (s *Server) readShareFile(ctx context.Context, op operation) (any, error) {
	id := op.input["target"].(string)
	rel := op.input["path"].(string)
	file, err := s.Shares.ReadFile(ctx, id, rel)
	if err != nil {
		return nil, err
	}
	if file.Filename != path.Base(rel) || len(file.Bytes) > 16<<20 {
		return nil, errors.New("invalid share file response")
	}
	meta := artifacts.Meta{ID: disk.ID(), Owner: op.sub.ID, Filename: file.Filename, Action: op.a.ID, Target: "share:" + id, Expires: s.Now().Add(s.TTL)}
	if err = s.artifacts.Put(meta, file.Bytes); err != nil {
		return nil, err
	}
	return struct {
		artifacts.Meta
		SHA256 string `json:"sha256"`
		Size   int    `json:"size"`
	}{meta, disk.Hash(file.Bytes), len(file.Bytes)}, nil
}

func (s *Server) shareFileRequest(op operation) (adapters.ShareFileChange, error) {
	r := adapters.ShareFileChange{Share: op.input["target"].(string), Path: op.input["path"].(string)}
	r.DestinationShare, _ = op.input["destination_share"].(string)
	r.Destination, _ = op.input["destination"].(string)
	r.Mode, _ = op.input["mode"].(string)
	r.Move, _ = op.input["move"].(bool)
	r.Recursive, _ = op.input["recursive"].(bool)
	if uid, ok := op.input["uid"].(float64); ok {
		v := int(uid)
		r.UID = &v
	}
	if gid, ok := op.input["gid"].(float64); ok {
		v := int(gid)
		r.GID = &v
	}
	if op.a.ID != "shares.file.write" {
		return r, nil
	}
	id := op.input["artifact_id"].(string)
	meta, err := s.artifacts.Get(id)
	if err != nil || meta.ID != id || meta.Owner != op.sub.ID || meta.Target != "share:"+r.Share || meta.Action != op.a.ID || !s.Now().Before(meta.Expires) {
		return r, adapters.ErrNotApplied
	}
	f, err := os.Open(s.artifacts.BytesPath(id))
	if err != nil {
		return r, adapters.ErrNotApplied
	}
	defer f.Close()
	const limit = 16 << 20
	r.Data, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(r.Data) > limit {
		return r, adapters.ErrNotApplied
	}
	return r, nil
}

func (s *Server) shareFileVersion(ctx context.Context, op operation, key string) (string, error) {
	req, err := s.shareFileRequest(op)
	if err != nil {
		return "", err
	}
	v, err := s.Shares.FileVersion(ctx, key, op.a.ID, req)
	if err != nil || v == "" {
		return "", errors.New("cannot observe share file")
	}
	if op.a.ID == "shares.file.write" {
		// Bind the uploaded bytes as well as the destination, even after an agent restart.
		v += ":" + disk.Hash(req.Data)
	}
	return v, nil
}

func shareUsageReference(rows adapters.Fields) (adapters.Reference, error) {
	if len(rows.Values) == 0 {
		return adapters.Reference{}, errors.New("no share usage rows")
	}
	data, err := json.Marshal(rows.Values)
	if err != nil {
		return adapters.Reference{}, err
	}
	return adapters.Reference{Ref: disk.Hash(data), Values: rows.Values}, nil
}
