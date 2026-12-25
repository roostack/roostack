// Package machine runs Home Assistant in a virtual machine (SPEC.md §8.7,
// docs/HOME-ASSISTANT-PLAN.md): the supervisor that downloads Home
// Assistant OS, starts it through roostack-agent, looks after it, and
// shuts it down properly; and the copy a backup takes of it.
//
// The supervisor (Supervisor.Run, `roostack machine run`) is a unit in the
// roostack user's own systemd, like a container's, so everything that
// starts and stops services starts and stops it. QEMU itself is a system
// unit the agent starts, as a user of its own (internal/agent/machine.go).
//
// Its folder holds the machine's disk and firmware settings, QEMU's
// sockets, and status.json, which says how it is.
package machine

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/usb"
)

// Image is the Home Assistant OS a new machine starts from. It updates
// itself from then on, so a newer one here only makes a new machine's
// first start shorter. The checksum is GitHub's, for the release's file.
var Image = struct {
	Version, URL, SHA256 string
	Size                 int64
}{
	Version: "18.4",
	URL:     "https://github.com/home-assistant/operating-system/releases/download/18.4/haos_ova-18.4.qcow2.xz",
	SHA256:  "756ec485b1b153099ca53e88a5eebd63a801d56b791afe5c6d63ef94a35dc02d",
	Size:    508539728,
}

// DiskSize is the most the machine's disk can grow to, and FreeForNew what
// has to be free for a new one.
const (
	DiskSize   = 32 << 30
	FreeForNew = 10 << 30
)

// Files of the supervisor's own, beside agent.MachineDisk and the others.
const (
	statusFile = "status.json"
	macFile    = "mac"
	lockFile   = "lock"
	download   = "download"
)

// NotBackedUp are the files in the machine's folder that a backup leaves
// out: the live disk, whose copy it takes, and what's made again at every
// start.
var NotBackedUp = []string{agent.MachineDisk, agent.MachineVars, agent.MachineQMP, agent.MachineBackupQMP, agent.MachineGuest,
	statusFile, lockFile, download}

// Stage is what the machine is doing.
type Stage string

const (
	Downloading Stage = "downloading" // Home Assistant OS
	Installing  Stage = "installing"  // QEMU, from Debian
	Starting    Stage = "starting"
	SettingUp   Stage = "setting-up" // Home Assistant's own first set-up
	Running     Stage = "running"
	Stopping    Stage = "stopping"
	Stopped     Stage = "stopped" // shut down from inside
	Failed      Stage = "failed"
)

// Status is how the machine is, as its supervisor last wrote it.
type Status struct {
	Stage Stage `json:"stage"`
	// Percent is how far a download has got.
	Percent int `json:"percent,omitempty"`
	// Error is why it failed, and is being tried again.
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at"`
	// HomeIP is its address on the home network.
	HomeIP string `json:"home_ip,omitempty"`
	// Version is Home Assistant's, and Latest the newest there is.
	Version string `json:"version,omitempty"`
	Latest  string `json:"latest,omitempty"`
	// NoAccount: nobody has made the first account in it yet.
	NoAccount bool `json:"no_account,omitempty"`
	// USB is which of its USB devices it has now, by their place in the
	// supervisor's list.
	USB []USBStatus `json:"usb,omitempty"`
	// Disk is what its disk takes on the server.
	Disk int64 `json:"disk,omitempty"`
}

// USBStatus is one of its USB devices.
type USBStatus struct {
	usb.Device
	Connected bool `json:"connected"`
	// Error is why it couldn't be handed over.
	Error string `json:"error,omitempty"`
}

// maxStatus is more than a status file ever holds.
const maxStatus = 64 << 10

// ReadStatus reads the status of the machine in dir. The zero Status, with
// no error, is one that has never started. The folder is writable by QEMU,
// so nothing there is trusted to be a plain file.
func ReadStatus(dir string) (Status, error) {
	var st Status
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	defer root.Close()
	data, _, err := fsutil.ReadRegularInRoot(root, statusFile, maxStatus)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(data, &st)
}

// lock takes the machine's folder for the supervisor, or for a backup of a
// machine that isn't running. It reports false while someone else has it.
func lock(dir string) (release func(), ok bool, err error) {
	f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { f.Close() }, true, nil
}

// free is the space free for the roostack user where path is.
func free(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// takes is the space a file takes, which for a disk with room to grow is
// less than its size.
func takes(path string) int64 {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return fi.Size()
}
