package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// XML slices let us replace the intended nodes without reserializing unrelated
// container settings, libvirt namespaces, QEMU extensions or device metadata.
type powerXMLNode struct {
	start, body, closing, end int
	attrs                     []xml.Attr
	value                     string
}

func powerXML(data []byte, wanted ...string) (map[string][]powerXMLNode, error) {
	nodes := map[string][]powerXMLNode{}
	var stack []string
	var frames []powerXMLNode
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		offset := int(dec.InputOffset())
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch v := tok.(type) {
		case xml.StartElement:
			stack = append(stack, v.Name.Local)
			frames = append(frames, powerXMLNode{start: offset, body: int(dec.InputOffset()), attrs: v.Attr})
		case xml.CharData:
			if len(frames) > 0 && slices.Contains(wanted, strings.Join(stack, "/")) {
				frames[len(frames)-1].value += string(v)
			}
		case xml.EndElement:
			i := len(stack) - 1
			p := strings.Join(stack, "/")
			if slices.Contains(wanted, p) {
				node := frames[i]
				node.closing = offset
				node.end = int(dec.InputOffset())
				node.value = strings.TrimSpace(node.value)
				nodes[p] = append(nodes[p], node)
			}
			stack = stack[:i]
			frames = frames[:i]
		}
	}
	return nodes, nil
}

type powerXMLEdit struct {
	start, end int
	text       string
}

func powerXMLChanges(data []byte, edits []powerXMLEdit) ([]byte, error) {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	result := bytes.Clone(data)
	limit := len(data)
	for _, e := range edits {
		if e.start < 0 || e.end < e.start || e.end > limit {
			return nil, errTarget
		}
		result = slices.Replace(result, e.start, e.end, []byte(e.text)...)
		limit = e.start
	}
	return result, nil
}

const pinTemplateDir = "/boot/config/plugins/dockerMan/templates-user"

func (n NativeHardware) pinTemplate(name string) (powerFile, *powerXMLNode, int, error) {
	files, err := filepath.Glob(n.hwPath(pinTemplateDir + "/*.xml"))
	if err != nil {
		return powerFile{}, nil, 0, err
	}
	var chosen powerFile
	var cpu *powerXMLNode
	insert := 0
	for _, p := range files {
		f, err := readPowerFile(p, false)
		if err != nil {
			return chosen, nil, 0, err
		}
		nodes, err := powerXML(f.bytes, "Container", "Container/Name", "Container/CPUset")
		if err != nil {
			return chosen, nil, 0, err
		}
		names := nodes["Container/Name"]
		if len(names) == 0 || names[0].value != name {
			continue
		}
		roots, pins := nodes["Container"], nodes["Container/CPUset"]
		if chosen.exists || len(names) != 1 || len(roots) != 1 || len(pins) > 1 {
			return chosen, nil, 0, errors.New("ambiguous Docker Manager template")
		}
		chosen = f
		insert = roots[0].closing
		if len(pins) == 1 {
			cpu = &pins[0]
		}
	}
	return chosen, cpu, insert, nil
}

var ErrPinReplacementRequired = errors.New("managed container replacement required to clear CPU binding")

func (n NativeHardware) inheritedContainerMask(ctx context.Context, id string) (string, error) {
	engine := NewDocker(n.hwPath("/var/run/docker.sock"))
	defer engine.client.CloseIdleConnections()
	info, err := pinContainerDetails(ctx, engine, id)
	if err != nil {
		return "", err
	}
	configured, effective, err := n.pinCgroup(id, info.State.Pid)
	if err != nil || configured != "" || effective == "" {
		return "", errTarget
	}
	return effective, nil
}

const dockerPinFormat = "{{.Id}}|{{.Name}}|{{.HostConfig.CpusetCpus}}"

func (n NativeHardware) containerPinState(ctx context.Context, id string) (name, cpus string, err error) {
	reply, err := n.tool.run(ctx, "/usr/bin/docker", "--host", "unix:///var/run/docker.sock", "container", "inspect", "--format", dockerPinFormat, id)
	if err != nil {
		return "", "", err
	}
	parts := strings.Split(strings.TrimSpace(reply), "|")
	if len(parts) != 3 || parts[0] != id || !strings.HasPrefix(parts[1], "/") {
		return "", "", errTarget
	}
	name = strings.TrimPrefix(parts[1], "/")
	if !safe(name) {
		return "", "", errTarget
	}
	parsed, err := cpuList(parts[2])
	return name, canonicalCPUs(parsed), err
}
func (n NativeHardware) preparePin(ctx context.Context, target string, args map[string]string) (powerOperation, error) {
	raw, ok := args["cpus"]
	if !ok || len(args) != 1 {
		return powerOperation{}, errTarget
	}
	cpus, online, err := n.desiredCPUs(raw, false)
	if err != nil {
		return powerOperation{}, err
	}
	want := canonicalCPUs(cpus)
	if strings.HasPrefix(target, "vm:") {
		return n.prepareVMPin(ctx, strings.TrimPrefix(target, "vm:"), cpus, online)
	}
	if !fullContainerID.MatchString(target) {
		return powerOperation{}, errTarget
	}
	name, live, err := n.containerPinState(ctx, target)
	if err != nil {
		return powerOperation{}, err
	}
	if want == "" && live != "" {
		return powerOperation{}, ErrPinReplacementRequired
	}
	inherited := ""
	if want == "" {
		inherited, err = n.inheritedContainerMask(ctx, target)
		if err != nil {
			return powerOperation{}, err
		}
	}
	cfg, pin, insert, err := n.pinTemplate(name)
	if err != nil {
		return powerOperation{}, err
	}
	var next []byte
	if cfg.exists {
		node := "  <CPUset>" + want + "</CPUset>\n"
		end := insert
		if pin != nil {
			insert = pin.start
			end = pin.end
			node = "<CPUset>" + want + "</CPUset>"
		}
		next, err = powerXMLChanges(cfg.bytes, []powerXMLEdit{{insert, end, node}})
		if err != nil {
			return powerOperation{}, err
		}
	}
	return powerOperation{[]any{name, live, online, inherited, cfg.path, hash(string(cfg.bytes))}, func(ctx context.Context) (map[string]any, error) {
		if live != want {
			if _, err := n.tool.run(ctx, "/usr/bin/docker", "--host", "unix:///var/run/docker.sock", "container", "update", "--cpuset-cpus", want, target); err != nil {
				return nil, err
			}
		}
		actualName, actual, err := n.containerPinState(ctx, target)
		if err != nil || actualName != name || actual != want {
			return nil, errors.New("container CPU set read-back mismatch")
		}
		if cfg.exists {
			if err := cfg.write(next); err != nil {
				return nil, err
			}
			found, updated, _, err := n.pinTemplate(name)
			if err != nil || found.path != cfg.path || updated == nil || updated.value != want {
				return nil, errors.New("saved Docker CPU set differs")
			}
		}
		evidence := map[string]any{"target": target, "saved": actual, "live": actual, "template_managed": cfg.exists}
		if want == "" {
			effective, err := n.inheritedContainerMask(ctx, target)
			if err != nil || effective != inherited {
				return nil, errTarget
			}
			evidence["inherited"] = true
			evidence["effective_cpus"] = effective
		}
		return evidence, nil
	}}, nil
}

type vmCPUView struct {
	nodes map[string][]powerXMLNode
	count int
	pins  map[int]string
}

func vmCPUXML(data []byte, id string) (vmCPUView, error) {
	var view vmCPUView
	nodes, err := powerXML(data, "domain", "domain/uuid", "domain/vcpu", "domain/vcpus", "domain/cpu/topology", "domain/cputune", "domain/cputune/vcpupin")
	if err != nil {
		return view, err
	}
	for _, path := range []string{"domain", "domain/uuid", "domain/vcpu"} {
		if len(nodes[path]) != 1 {
			return view, errTarget
		}
	}
	if nodes["domain/uuid"][0].value != id || len(nodes["domain/cputune"]) > 1 || len(nodes["domain/cpu/topology"]) > 1 {
		return view, errTarget
	}
	count, err := strconv.Atoi(nodes["domain/vcpu"][0].value)
	if err != nil || count < 1 || count > 8192 {
		return view, errTarget
	}
	view = vmCPUView{nodes: nodes, count: count, pins: map[int]string{}}
	for _, pin := range nodes["domain/cputune/vcpupin"] {
		attrs := map[string]string{}
		for _, a := range pin.attrs {
			attrs[a.Name.Local] = a.Value
		}
		vcpu, err := strconv.Atoi(attrs["vcpu"])
		if err != nil || vcpu < 0 || vcpu >= count || view.pins[vcpu] != "" {
			return view, errTarget
		}
		list, err := cpuList(attrs["cpuset"])
		if err != nil || len(list) == 0 {
			return view, errTarget
		}
		view.pins[vcpu] = canonicalCPUs(list)
	}
	return view, nil
}
func vmPinXML(src []byte, id string, cpus []int) ([]byte, error) {
	view, err := vmCPUXML(src, id)
	if err != nil {
		return nil, err
	}
	nodes := view.nodes
	for _, attr := range nodes["domain/vcpu"][0].attrs {
		if attr.Name.Local == "cpuset" && len(cpus) == 0 {
			return nil, errors.New("domain has a separate CPU affinity policy")
		}
	}
	edits := []powerXMLEdit{}
	// Resizing a hot-plug layout requires preserving its individual slots.
	// Keep special topologies on their explicit vCPU management path.
	if len(cpus) > 0 && view.count != len(cpus) {
		special := len(nodes["domain/vcpus"]) != 0
		for _, attr := range nodes["domain/vcpu"][0].attrs {
			if attr.Name.Local != "placement" || attr.Value != "static" {
				special = true
			}
		}
		if special {
			return nil, errors.New("explicit vCPU topology must be resized separately")
		}
		vcpu := nodes["domain/vcpu"][0]
		edits = append(edits, powerXMLEdit{vcpu.body, vcpu.closing, strconv.Itoa(len(cpus))})
		if t := nodes["domain/cpu/topology"]; len(t) > 0 {
			edits = append(edits, powerXMLEdit{t[0].start, t[0].end, fmt.Sprintf("<topology sockets='1' cores='%d' threads='1'/>", len(cpus))})
		}
	}
	for _, old := range nodes["domain/cputune/vcpupin"] {
		edits = append(edits, powerXMLEdit{old.start, old.end, ""})
	}
	var pins strings.Builder
	for i, cpu := range cpus {
		fmt.Fprintf(&pins, "<vcpupin vcpu='%d' cpuset='%d'/>", i, cpu)
	}
	if pins.Len() != 0 {
		tune := nodes["domain/cputune"]
		switch {
		case len(tune) == 0:
			pos := nodes["domain"][0].closing
			edits = append(edits, powerXMLEdit{pos, pos, "<cputune>" + pins.String() + "</cputune>"})
		case tune[0].closing == tune[0].end:
			edits = append(edits, powerXMLEdit{tune[0].start, tune[0].end, "<cputune>" + pins.String() + "</cputune>"})
		default:
			pos := tune[0].closing
			edits = append(edits, powerXMLEdit{pos, pos, pins.String()})
		}
	}
	return powerXMLChanges(src, edits)
}
func (n NativeHardware) readVMPin(ctx context.Context, id string, inactive bool) (string, vmCPUView, error) {
	args := []string{"dumpxml", id}
	if inactive {
		args = append(args, "--inactive")
	}
	data, err := n.tool.run(ctx, virsh, args...)
	if err != nil {
		return "", vmCPUView{}, err
	}
	view, err := vmCPUXML([]byte(data), id)
	return data, view, err
}
func pinMatches(v vmCPUView, cpus []int, online string, live bool) bool {
	if len(cpus) == 0 {
		for _, value := range v.pins {
			if !live || value != online {
				return false
			}
		}
		return true
	}
	if v.count != len(cpus) || len(v.pins) != len(cpus) {
		return false
	}
	for i, cpu := range cpus {
		if v.pins[i] != strconv.Itoa(cpu) {
			return false
		}
	}
	return true
}
func (n NativeHardware) prepareVMPin(ctx context.Context, id string, cpus []int, online string) (powerOperation, error) {
	if !(catalog.Action{Target: "vm"}).ValidScope("vm:" + id) {
		return powerOperation{}, errTarget
	}
	state, err := n.tool.run(ctx, virsh, "domstate", id)
	if err != nil || !slices.Contains([]string{"shut off", "running", "paused"}, state) {
		return powerOperation{}, errTarget
	}
	data, saved, err := n.readVMPin(ctx, id, true)
	if err != nil {
		return powerOperation{}, err
	}
	next, err := vmPinXML([]byte(data), id, cpus)
	if err != nil {
		return powerOperation{}, err
	}
	active := state != "shut off"
	var live vmCPUView
	var liveData string
	if active {
		liveData, live, err = n.readVMPin(ctx, id, false)
		if err != nil {
			return powerOperation{}, err
		}
		if len(cpus) > 0 && (live.count != len(cpus) || saved.count != len(cpus)) {
			return powerOperation{}, errors.New("vCPU resize requires a stopped VM")
		}
	}
	return powerOperation{[]any{state, online, hash(data), hash(liveData)}, func(ctx context.Context) (map[string]any, error) {
		if !pinMatches(saved, cpus, online, false) {
			f, err := os.CreateTemp(n.hwPath("/var/tmp"), "unraid-cli-cpupin-*.xml")
			if err != nil {
				return nil, err
			}
			defer os.Remove(f.Name())
			_, err = f.Write(next)
			closeErr := f.Close()
			if err != nil || closeErr != nil {
				return nil, errors.Join(err, closeErr)
			}
			if _, err = n.tool.run(ctx, virsh, "define", f.Name()); err != nil {
				return nil, err
			}
		}
		if active && !pinMatches(live, cpus, online, true) {
			for i := 0; i < live.count; i++ {
				mask := online
				if len(cpus) > 0 {
					mask = strconv.Itoa(cpus[i])
				}
				if _, err := n.tool.run(ctx, virsh, "vcpupin", id, strconv.Itoa(i), mask, "--live"); err != nil {
					return nil, err
				}
			}
		}
		_, after, err := n.readVMPin(ctx, id, true)
		if err != nil || !pinMatches(after, cpus, online, false) {
			return nil, errors.New("saved VM pinning differs")
		}
		evidence := map[string]any{"target": "vm:" + id, "saved": canonicalCPUs(cpus), "domain_state": state, "vcpus": after.count}
		actual, err := n.tool.run(ctx, virsh, "domstate", id)
		if err != nil || actual != state {
			return nil, errors.New("VM state changed during CPU pinning")
		}
		if active {
			_, afterLive, err := n.readVMPin(ctx, id, false)
			if err != nil || !pinMatches(afterLive, cpus, online, true) {
				return nil, errors.New("live VM pinning differs")
			}
			evidence["live"] = canonicalCPUs(cpus)
		}
		return evidence, nil
	}}, nil
}
