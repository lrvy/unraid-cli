package adapters

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The WebGUI console helper resets bash history even for an unrelated keyboard
// or blanking change. Use its native commands individually for partial edits.
func (n NativeSystem) consoleUpdate(ctx context.Context, v, merged, prior map[string]string) error {
	keyboard := merged["keyboard_layout"]
	if keyboard == "" {
		keyboard = "us"
	}
	blank := merged["screen_blank"]
	if blank == "" {
		blank = "default"
	}
	var keys []vtKey
	if _, ok := v["keyboard_layout"]; ok {
		var err error
		keys, err = n.compiledKeyboard(ctx, keyboard)
		if err != nil {
			return err
		}
	}
	history := v["persist_bash_history"]
	oldHistory := prior["persist_bash_history"]
	if oldHistory == "" {
		oldHistory = "0"
	}
	if history != "" && history != oldHistory {
		_, e := n.tool.run(ctx, "/usr/local/emhttp/webGui/scripts/console", keyboard, blank, history)
		if e != nil {
			return e
		}
	} else {
		if len(keys) > 0 {
			if _, e := n.tool.run(ctx, "/usr/bin/loadkeys", "-q", "-C", "/dev/tty0", keyboard); e != nil {
				return e
			}
		}
		if _, ok := v["screen_blank"]; ok {
			if err := n.setConsoleBlank(ctx, blank); err != nil {
				return err
			}
		}
	}
	if history != "" {
		if err := n.verifyConsoleHistory(history); err != nil {
			return err
		}
	}
	if len(keys) > 0 {
		if err := verifyConsoleKeys(n.path("/dev/tty0"), keys); err != nil {
			return err
		}
	}
	if _, ok := v["screen_blank"]; ok {
		seconds := "0"
		if blank == "default" {
			seconds = "900"
		} else if blank != "disabled" {
			minutes, err := strconv.Atoi(blank)
			if err != nil {
				return err
			}
			seconds = strconv.Itoa(minutes * 60)
		}
		raw, err := os.ReadFile(n.path("/sys/module/kernel/parameters/consoleblank"))
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(raw)) != seconds {
			return errTarget
		}
	}
	return nil
}

func (n NativeSystem) setConsoleBlank(ctx context.Context, blank string) error {
	args := []string{"--term", "linux", "--blank=" + blank, "--powersave", "off"}
	switch blank {
	case "disabled":
		args[2] = "--blank=0"
	case "default":
		args = []string{"--term", "linux", "--blank", "15", "--powersave", "powerdown", "--powerdown", "60"}
	}
	if n.tool != nil {
		_, e := n.tool.run(ctx, "/usr/bin/setterm", args...)
		return e
	}
	f, e := os.OpenFile("/dev/tty0", os.O_RDWR|syscall.O_NOCTTY, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	run, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(run, "/usr/bin/setterm", args...)
	// setterm uses stdin for TIOCLINUX and stdout for VT escape sequences.
	cmd.Stdin = f
	cmd.Stdout = f
	return cmd.Run()
}

// Unraid's persistence switch uses a link from root's history to the boot
// config. Old or partially applied configuration is not proof of that link.
func (n NativeSystem) verifyConsoleHistory(mode string) error {
	const persistent = "/boot/config/history/bash_history"
	history := n.path("/root/.bash_history")
	onBoot, bootErr := os.Lstat(n.path(persistent))
	if mode == "1" {
		link, err := os.Readlink(history)
		if err == nil && link == persistent && bootErr == nil && onBoot.Mode().IsRegular() {
			return nil
		}
	} else if mode == "0" {
		local, err := os.Lstat(history)
		if err == nil && local.Mode().IsRegular() && errors.Is(bootErr, os.ErrNotExist) {
			return nil
		}
	}
	return errTarget
}
