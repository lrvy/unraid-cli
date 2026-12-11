package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	smartStart         = "storage.disk.smart.test.start"
	smartAbort         = "storage.disk.smart.test.abort"
	smartSettings      = "storage.disk.smart.settings.update"
	globalDiskSettings = "storage.disk.settings.global.update"
	nativeSmartctl     = "/usr/sbin/smartctl"
	smartAll           = "/boot/config/smart-all.cfg"
	smartOne           = "/boot/config/smart-one.cfg"
)

type diskAdminOp struct {
	state any
	apply func(context.Context) (Reference, error)
}

func (n NativeStorage) adminPath(p string) string { return filepath.Join(n.diskAdminRoot, p) }
func (n NativeStorage) DiskAdminVersion(ctx context.Context, action, key string, args map[string]any) (string, error) {
	op, err := n.diskAdminPlan(ctx, action, key, args)
	if err != nil {
		return "", errors.Join(ErrNotApplied, err)
	}
	return storageDigest([]any{action, key, op.state}), nil
}
func (n NativeStorage) ChangeDiskAdmin(ctx context.Context, action, key string, args map[string]any, expected ...string) (Reference, error) {
	keys := []string{key}
	if action == perDiskSettings {
		target, _ := args["target"].(string)
		scope, err := diskSettingsKeys(args)
		if err != nil || key != "disk:"+target {
			return Reference{}, errors.Join(ErrNotApplied, errTarget)
		}
		keys = scope
	}
	if err := authorize(ctx, action, keys...); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	op, err := n.diskAdminPlan(ctx, action, key, args)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if len(expected) != 0 && (len(expected) != 1 || expected[0] != storageDigest([]any{action, key, op.state})) {
		return Reference{}, ErrNotApplied
	}
	return op.apply(ctx)
}
func (n NativeStorage) diskAdminPlan(ctx context.Context, action, key string, args map[string]any) (diskAdminOp, error) {
	if action == perDiskSettings {
		return n.planDeviceSettings(key, args)
	}
	v := map[string]string{}
	for k, item := range args {
		if k == "target" {
			continue
		}
		s, ok := item.(string)
		if !ok {
			return diskAdminOp{}, errTarget
		}
		v[k] = s
	}
	switch action {
	case smartSettings:
		return n.planSMARTSettings(ctx, key, v)
	case globalDiskSettings:
		if key != "host" {
			return diskAdminOp{}, errTarget
		}
		return n.planGlobalDisk(v)
	case smartStart, smartAbort:
		id, ok := strings.CutPrefix(key, "disk:")
		if !ok || !safe(id) {
			return diskAdminOp{}, errTarget
		}
		test := v["test"]
		if action == smartStart && (len(v) != 1 || !slices.Contains([]string{"short", "long"}, test)) || action == smartAbort && len(v) != 0 {
			return diskAdminOp{}, errTarget
		}
		return n.planSelfTest(ctx, id, test)
	default:
		return diskAdminOp{}, errTarget
	}
}

func (n NativeStorage) smartRecords() (map[string]map[string]string, error) {
	rows, err := n.diskRecords()
	if err != nil {
		return nil, err
	}
	unassigned := n.adminPath("/var/local/emhttp/devs.ini")
	raw, err := os.ReadFile(unassigned)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for k, row := range parseINI(string(raw)) {
		if k != "" {
			rows["unassigned:"+k] = row
		}
	}
	return rows, nil
}

func (n NativeStorage) smartDisk(id string) (map[string]string, error) {
	rows, err := n.smartRecords()
	if err != nil {
		return nil, err
	}
	disk, err := matchDevice(rows, id)
	if err != nil || disk["type"] == "Boot" || disk["device"] == "" {
		return nil, errTarget
	}
	return disk, nil
}

var smartDev = regexp.MustCompile(`^(sd[a-z]+|hd[a-z]+|nvme[0-9]+(n[0-9]+)?|sg[0-9]+|bus/[0-9]+|csmi[0-9]+,[0-9]+|cciss/c[0-9]+d[0-9]+|twa[0-9]+|twe[0-9]+|twl[0-9]+)$`)
var smartTypeNames = []string{"ata", "nvme", "sat", "scsi", "3ware", "aacraid", "areca", "hpt", "cciss", "marvell", "megaraid", "usbcypress", "usbjmicron", "usbprolific", "usbsunplus", "sntasmedia", "sntjmicron", "sntrealtek"}

func (n NativeStorage) smartArgs(row map[string]string) ([]string, error) {
	global, err := readPowerFile(n.adminPath(smartAll), true)
	if err != nil {
		return nil, err
	}
	per, err := readPowerFile(n.adminPath(smartOne), true)
	if err != nil {
		return nil, err
	}
	v := parseINI(string(global.bytes))[""]
	maps.Copy(v, row)
	maps.Copy(v, parseINI(string(per.bytes))[row["id"]])
	return smartDeviceArgs(row, v)
}
func smartDeviceArgs(row, v map[string]string) ([]string, error) {
	port := v["smDevice"]
	if port == "" {
		port = row["device"]
	}
	if !smartDev.MatchString(port) {
		return nil, errTarget
	}
	// Unraid sends namespace 1 to the NVMe controller node.
	if strings.HasPrefix(port, "nvme") && strings.HasSuffix(port, "n1") {
		port = strings.TrimSuffix(port, "n1")
	}
	var a []string
	kind := strings.TrimSpace(v["smType"])
	if kind != "" {
		controller, ok := strings.CutPrefix(kind, "-d ")
		if !ok || !slices.Contains(smartTypeNames, controller) {
			return nil, errTarget
		}
		var ports []string
		for _, k := range []string{"smPort1", "smPort2", "smPort3"} {
			if s := v[k]; s != "" {
				if !smartPort(s) {
					return nil, errTarget
				}
				ports = append(ports, s)
			}
		}
		if len(ports) > 0 {
			glue := v["smGlue"]
			if glue == "" {
				glue = ","
			}
			if glue != "," && glue != "/" {
				return nil, errTarget
			}
			controller += "," + strings.Join(ports, glue)
		}
		a = []string{"-d", controller}
	}
	return append(a, "/dev/"+port), nil
}

type smartCode struct {
	Value *int `json:"value"`
}
type smartLogRow struct {
	Type   smartCode `json:"type"`
	Status smartCode `json:"status"`
	Code   smartCode `json:"self_test_code"`
	Result smartCode `json:"self_test_result"`
}
type diskSelfTest struct {
	Serial, Kind, LastType, LastStatus, LogHash string
	Running                                     bool
}
type smartDocument struct {
	Serial string `json:"serial_number"`
	Device struct {
		Protocol string `json:"protocol"`
	} `json:"device"`
	ATA struct {
		SelfTest struct {
			Status smartCode `json:"status"`
		} `json:"self_test"`
		Caps struct {
			Tests *bool `json:"self_tests_supported"`
		} `json:"capabilities"`
	} `json:"ata_smart_data"`
	ATALog struct {
		Standard struct {
			Table []smartLogRow `json:"table"`
		} `json:"standard"`
		Extended struct {
			Table []smartLogRow `json:"table"`
		} `json:"extended"`
	} `json:"ata_smart_self_test_log"`
	NVMe struct {
		Current smartCode     `json:"current_self_test_operation"`
		Table   []smartLogRow `json:"table"`
	} `json:"nvme_self_test_log"`
	SCSI struct {
		Code   smartCode `json:"code"`
		Result smartCode `json:"result"`
	} `json:"scsi_self_test_0"`
	CLI struct {
		Output []string `json:"output"`
	} `json:"smartctl"`
}

func smartAllowedExit(e error) bool {
	var exit *exec.ExitError
	return e == nil || errors.As(e, &exit) && exit.ExitCode() >= 0 && exit.ExitCode()&7 == 0
}
func smartSerialMatches(row map[string]string, serial string) bool {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return false
	}
	expected := strings.TrimSpace(row["serial"])
	if expected == "" {
		expected = strings.TrimSpace(row["serialNumber"])
	}
	if expected != "" {
		return serial == expected
	}
	normalized := strings.ReplaceAll(serial, " ", "_")
	return row["id"] == normalized || strings.HasSuffix(row["id"], "_"+normalized)
}
func (n NativeStorage) readSelfTest(ctx context.Context, row map[string]string, device []string) (diskSelfTest, error) {
	var s diskSelfTest
	data, err := n.tool.run(ctx, nativeSmartctl, append([]string{"--json=o", "-i", "-c", "-l", "selftest"}, device...)...)
	if !smartAllowedExit(err) {
		return s, errors.New("SMART self-test inspection failed")
	}
	var doc smartDocument
	if err = json.Unmarshal([]byte(data), &doc); err != nil {
		return s, err
	}
	s.Serial = strings.TrimSpace(doc.Serial)
	// Controller overrides can point at another disk. Only proceed when the
	// native serial agrees with the authorized disk's emhttp identity.
	if !smartSerialMatches(row, s.Serial) {
		return s, errors.New("SMART serial differs from authorized disk")
	}
	var history []smartLogRow
	var code, result *int
	switch strings.ToUpper(doc.Device.Protocol) {
	case "ATA":
		status := doc.ATA.SelfTest.Status.Value
		if status == nil || doc.ATA.Caps.Tests == nil || !*doc.ATA.Caps.Tests {
			return s, errors.New("ATA self-tests unavailable")
		}
		s.Running = *status>>4 == 15
		history = doc.ATALog.Standard.Table
		if len(history) == 0 {
			history = doc.ATALog.Extended.Table
		}
		if len(history) > 0 {
			code, result = history[0].Type.Value, history[0].Status.Value
		}
		if result != nil {
			v := *result >> 4
			result = &v
		}
	case "NVME":
		op := doc.NVMe.Current.Value
		if op == nil {
			return s, errors.New("NVMe self-test log unavailable")
		}
		s.Running = *op != 0
		if *op == 1 {
			s.Kind = "short"
		} else if *op == 2 {
			s.Kind = "long"
		}
		history = doc.NVMe.Table
		if len(history) > 0 {
			code, result = history[0].Code.Value, history[0].Result.Value
		}
	case "SCSI":
		code, result = doc.SCSI.Code.Value, doc.SCSI.Result.Value
		text := strings.ToLower(strings.Join(doc.CLI.Output, "\n"))
		s.Running = result != nil && *result == 15 || strings.Contains(text, "self test in progress") || strings.Contains(text, "self-test in progress")
		if result == nil && !s.Running && !strings.Contains(text, "no self-tests have been logged") {
			return s, errors.New("SCSI self-test log unavailable")
		}
		if s.Running && result != nil && *result == 15 && code != nil {
			if *code == 1 {
				s.Kind = "short"
			} else if *code == 2 {
				s.Kind = "long"
			}
		}
	default:
		return s, errors.New("unsupported SMART self-test protocol")
	}
	if code != nil {
		switch *code {
		case 1, 129:
			s.LastType = "short"
		case 2, 130:
			s.LastType = "long"
		}
	}
	if result != nil {
		if *result == 1 {
			s.LastStatus = "aborted"
		} else {
			s.LastStatus = strconv.Itoa(*result)
		}
	}
	// Use the actual native log, including timestamps, to distinguish a newly
	// completed quick test from a previously observed record.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		return s, err
	}
	var nvme map[string]json.RawMessage
	_ = json.Unmarshal(raw["nvme_self_test_log"], &nvme)
	s.LogHash = storageDigest([]any{raw["ata_smart_self_test_log"], nvme["table"], raw["scsi_self_test_0"]})
	return s, nil
}
func (n NativeStorage) planSelfTest(ctx context.Context, id, test string) (diskAdminOp, error) {
	row, err := n.smartDisk(id)
	if err != nil {
		return diskAdminOp{}, err
	}
	if test == "long" && row["spindownDelay"] != "" && row["spindownDelay"] != "0" {
		state, err := n.arrayStatus()
		if err != nil || row["spindownDelay"] != "-1" || state["spindownDelay"] != "0" {
			return diskAdminOp{}, errors.New("extended test requires disabled disk spindown")
		}
	}
	device, err := n.smartArgs(row)
	if err != nil {
		return diskAdminOp{}, err
	}
	before, err := n.readSelfTest(ctx, row, device)
	if err != nil {
		return diskAdminOp{}, err
	}
	if (test == "") != before.Running {
		return diskAdminOp{}, errors.New("current self-test state does not permit this action")
	}
	return diskAdminOp{[]any{id, row["device"], device, before.Serial, before.Running, before.Kind, before.LastType, before.LastStatus, before.LogHash, row["spindownDelay"]}, func(ctx context.Context) (Reference, error) {
		command := []string{"-X"}
		if test != "" {
			command = []string{"-t", test}
		}
		if _, err := n.tool.run(ctx, nativeSmartctl, append(command, device...)...); !smartAllowedExit(err) {
			return Reference{}, err
		}
		poll, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for {
			current, err := n.smartDisk(id)
			if err != nil || current["device"] != row["device"] {
				return Reference{}, errors.New("disk identity changed")
			}
			after, err := n.readSelfTest(poll, current, device)
			if err != nil || after.Serial != before.Serial {
				return Reference{}, errors.New("self-test read-back failed")
			}
			state := ""
			switch {
			case test == "" && !after.Running && after.LastStatus == "aborted" && after.LogHash != before.LogHash:
				state = "aborted"
			case test != "" && after.Running && (after.Kind == "" || after.Kind == test):
				state = "running"
			case test != "" && !after.Running && after.LastType == test && after.LastStatus == "0" && after.LogHash != before.LogHash:
				state = "completed"
			}
			if state != "" {
				return Reference{Ref: after.LogHash, Values: map[string]string{"disk_id": id, "state": state, "test": test}}, nil
			}
			select {
			case <-poll.Done():
				return Reference{}, errors.New("SMART self-test transition not observed")
			case <-time.After(200 * time.Millisecond):
			}
		}
	}}, nil
}
