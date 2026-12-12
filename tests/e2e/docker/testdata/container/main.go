// This image exposes fixed, read-only programs used by the Engine acceptance test.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	fixturePrintf   = "/usr/bin/printf"
	fixtureCheck    = "/usr/bin/fixture-check"
	fixtureArgument = "one argument"
)

func main() {
	switch os.Args[0] {
	case "/fixture":
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
		fmt.Println("fixture-ready")
		fmt.Fprintln(os.Stderr, "fixture-stderr")
		<-stop
	case "/usr/bin/timeout", fixturePrintf, fixtureCheck:
		if os.Geteuid() != 65534 || os.Getegid() != 65534 {
			os.Exit(1)
		}
		if os.Args[0] == fixtureCheck && len(os.Args) == 2 {
			switch os.Args[1] {
			case "nonzero":
				fmt.Fprint(os.Stderr, "fixture exit seven")
				os.Exit(7)
			case "large-output":
				fmt.Fprint(os.Stdout, strings.Repeat("x", 96<<10))
				return
			case "deadline":
				fmt.Fprint(os.Stdout, "fixture started")
				time.Sleep(20 * time.Second)
				os.Exit(8)
			}
			os.Exit(1)
		}
		if os.Args[0] == fixturePrintf {
			if !slices.Equal(os.Args[1:], []string{"%s", fixtureArgument}) {
				os.Exit(1)
			}
			if _, err := io.WriteString(os.Stdout, fixtureArgument); err != nil {
				os.Exit(1)
			}
			return
		}
		os.Exit(runFixtureTimeout(os.Args[1:]))
	default:
		os.Exit(1)
	}
}

func runFixtureTimeout(args []string) int {
	duration := 15 * time.Second
	switch {
	case slices.Equal(args, []string{"-s", "KILL", "15", fixturePrintf, "%s", fixtureArgument}),
		slices.Equal(args, []string{"-s", "KILL", "15", fixtureCheck, "nonzero"}),
		slices.Equal(args, []string{"-s", "KILL", "15", fixtureCheck, "large-output"}):
	case slices.Equal(args, []string{"-s", "KILL", "5", fixtureCheck, "deadline"}):
		duration = 5 * time.Second
	default:
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()

	// CommandContext kills and waits for this one child on expiry. No shell,
	// executable path, or duration can be selected by the caller.
	cmd := exec.CommandContext(ctx, args[3], args[4:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return 124
		}
		if exited, ok := err.(*exec.ExitError); ok && exited.ExitCode() > 0 {
			return exited.ExitCode()
		}
		return 1
	}
	return 0
}
