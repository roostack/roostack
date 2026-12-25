package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/machine"
	"roostack.cloud/roostack/internal/usb"
)

// machineCmd runs Home Assistant's virtual machine until it's told to stop
// (internal/machine): roostack machine run. Internal: its unit's command
// (generate's machine.go).
func machineCmd(args []string) error {
	if len(args) == 0 || args[0] != "run" {
		return errors.New("machine: usage: run -dir <folder> -memory <MB> [-usb <vendor>:<product>[:<serial>]]...")
	}
	fs := flag.NewFlagSet("machine run", flag.ExitOnError)
	s := &machine.Supervisor{Log: slog.New(slog.NewTextHandler(os.Stderr, nil)), Agent: agent.NewClient(agent.DefaultSocket)}
	fs.StringVar(&s.Dir, "dir", "", "the machine's folder")
	fs.IntVar(&s.MemoryMB, "memory", 4096, "its memory, in MB")
	fs.Func("usb", "a USB device to give it", func(v string) error {
		parts := strings.SplitN(v, ":", 3)
		if len(parts) < 2 {
			return fmt.Errorf("%q isn't <vendor>:<product>[:<serial>]", v)
		}
		d := usb.Device{Vendor: parts[0], Product: parts[1]}
		if len(parts) == 3 {
			d.Serial = parts[2]
		}
		s.USB = append(s.USB, d)
		return d.Validate()
	})
	fs.Parse(args[1:])
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return s.Run(ctx)
}
