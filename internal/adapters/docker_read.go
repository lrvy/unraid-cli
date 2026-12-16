package adapters

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ContainerSummary keeps the Engine's field names but only decodes public
// identity and state. Even State can contain private errors and health logs.
type ContainerSummary struct {
	ID       string                `json:"Id"`
	Name     string                `json:"Name"`
	Image    string                `json:"Image"`
	State    ContainerSummaryState `json:"State"`
	Created  string                `json:"Created"`
	Platform string                `json:"Platform,omitempty"`
}

type ContainerSummaryState struct {
	Status     string `json:"Status"`
	Running    bool   `json:"Running"`
	Paused     bool   `json:"Paused"`
	Restarting bool   `json:"Restarting"`
	StartedAt  string `json:"StartedAt"`
	FinishedAt string `json:"FinishedAt"`
}

type ContainerLogs struct {
	ID        string `json:"id"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

type ContainerStats struct {
	ID          string    `json:"id"`
	Read        time.Time `json:"read_at"`
	CPUUsage    uint64    `json:"cpu_usage_ns"`
	MemoryUsage *uint64   `json:"memory_usage_bytes,omitempty"`
	MemoryLimit *uint64   `json:"memory_limit_bytes,omitempty"`
	NetworkRx   uint64    `json:"network_rx_bytes"`
	NetworkTx   uint64    `json:"network_tx_bytes"`
}

type ContainerSize struct {
	ID       string `json:"id"`
	Writable int64  `json:"writable_bytes"`
	RootFS   int64  `json:"root_fs_bytes"`
}

func (d *Docker) getJSON(ctx context.Context, id, endpoint string, out any) error {
	r, err := d.request(ctx, http.MethodGet, id, endpoint)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(out)
}

func (d *Docker) ContainerSummary(ctx context.Context, id string) (ContainerSummary, error) {
	var summary ContainerSummary
	if err := d.getJSON(ctx, id, "json", &summary); err != nil {
		return ContainerSummary{}, err
	}
	if summary.ID != id || summary.State.Status == "" {
		return ContainerSummary{}, errTarget
	}
	return summary, nil
}

func (d *Docker) Size(ctx context.Context, id string) (ContainerSize, error) {
	var v struct {
		ID                 string
		SizeRw, SizeRootFs *int64
	}
	if err := d.getJSON(ctx, id, "json?size=true", &v); err != nil {
		return ContainerSize{}, err
	}
	if v.ID != id || v.SizeRw == nil || v.SizeRootFs == nil || *v.SizeRw < 0 || *v.SizeRootFs < 0 {
		return ContainerSize{}, errors.New("invalid Engine size evidence")
	}
	return ContainerSize{ID: id, Writable: *v.SizeRw, RootFS: *v.SizeRootFs}, nil
}

func (d *Docker) Stats(ctx context.Context, id string) (ContainerStats, error) {
	var v struct {
		ID   string
		Read time.Time
		CPU  struct {
			Usage struct {
				Total *uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
		} `json:"cpu_stats"`
		Memory   struct{ Usage, Limit *uint64 } `json:"memory_stats"`
		Networks map[string]struct {
			Rx uint64 `json:"rx_bytes"`
			Tx uint64 `json:"tx_bytes"`
		}
	}
	if err := d.getJSON(ctx, id, "stats?stream=false&one-shot=true", &v); err != nil {
		return ContainerStats{}, err
	}
	if v.ID != id || v.Read.IsZero() || v.CPU.Usage.Total == nil {
		return ContainerStats{}, errors.New("invalid Engine stats sample")
	}
	result := ContainerStats{ID: id, Read: v.Read, CPUUsage: *v.CPU.Usage.Total, MemoryUsage: v.Memory.Usage, MemoryLimit: v.Memory.Limit}
	for _, iface := range v.Networks {
		result.NetworkRx += iface.Rx
		result.NetworkTx += iface.Tx
	}
	return result, nil
}

func (d *Docker) Logs(ctx context.Context, id string, tail int) (ContainerLogs, error) {
	if tail < 1 || tail > 1000 {
		return ContainerLogs{}, errors.New("invalid tail line count")
	}
	var v struct {
		ID     string
		Config struct{ TTY *bool }
	}
	if err := d.getJSON(ctx, id, "json", &v); err != nil {
		return ContainerLogs{}, err
	}
	if v.ID != id || v.Config.TTY == nil {
		return ContainerLogs{}, errors.New("missing Engine log stream identity or TTY mode")
	}
	op := fmt.Sprintf("logs?stdout=true&stderr=true&tail=%d&follow=false", tail)
	r, err := d.request(ctx, http.MethodGet, id, op)
	if err != nil {
		return ContainerLogs{}, err
	}
	defer r.Body.Close()
	logs, err := readDockerLogs(r.Body, *v.Config.TTY, 64<<10)
	logs.ID = id
	return logs, err
}

// A TTY combines stdout and stderr. Other containers use Docker's eight-byte
// multiplex headers, including on older Engines that label both formats raw.
func readDockerLogs(r io.Reader, tty bool, limit int) (ContainerLogs, error) {
	if tty {
		b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
		return ContainerLogs{Stdout: string(b[:min(len(b), limit)]), Truncated: len(b) > limit}, err
	}
	var stdout, stderr bytes.Buffer
	var header [8]byte
	var truncated bool
	for {
		_, err := io.ReadFull(r, header[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ContainerLogs{}, err
		}
		dest := &stdout
		switch header[0] {
		case 1:
		case 2:
			dest = &stderr
		default:
			return ContainerLogs{}, errors.New("invalid Docker log stream")
		}
		if header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return ContainerLogs{}, errors.New("invalid Docker log header")
		}
		size := int64(binary.BigEndian.Uint32(header[4:]))
		read := min(size, int64(limit-stdout.Len()-stderr.Len()))
		if _, err := io.CopyN(dest, r, read); err != nil {
			return ContainerLogs{}, err
		}
		if read < size {
			truncated = true
			break
		}
	}
	return ContainerLogs{Stdout: stdout.String(), Stderr: stderr.String(), Truncated: truncated}, nil
}
