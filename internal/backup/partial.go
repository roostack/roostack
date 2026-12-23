package backup

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// One service's failure doesn't stop the others' backups (SPEC.md §6.9): a
// database that can't be dumped leaves its service out of the run, whose
// last good backup stays, and a file that can't be read leaves only that
// file out. The run then ends with a PartialError. A failure of the
// repository or the network does stop it, as every service after it would
// fail the same way.

// PartialError is a run that reached its repository and carried on past
// services whose backup failed or is incomplete. Trying again wouldn't
// help (retry.go), and the run's Summary lists the services that were
// backed up in full.
type PartialError struct{ Failed []ServiceFailure }

// ServiceFailure is why one service's backup failed.
type ServiceFailure struct {
	// Service is its name ("" for the server's own snapshot).
	Service string
	// Err is an UnreadableError if it was backed up without some files,
	// else why its database couldn't be copied.
	Err error
}

// Error is one line, as the UI shows a backup error's first.
func (e *PartialError) Error() string {
	var out []string
	for _, f := range e.Failed {
		if u, ok := f.Err.(*UnreadableError); ok {
			out = append(out, fmt.Sprintf("the backup of %s is missing %s", snapshotTitle(f.Service), u.what()))
		} else {
			out = append(out, fmt.Sprintf("%s wasn't backed up because its database couldn't be copied (%s)",
				f.Service, strings.Join(strings.Fields(f.Err.Error()), " ")))
		}
	}
	return strings.Join(out, "; ")
}

// partial adds failures to a run's result. An error that stopped the run
// stands alone, as it decides whether the run is tried again.
func partial(err error, failures []ServiceFailure) error {
	if len(failures) == 0 {
		return err
	}
	if err == nil {
		return &PartialError{Failed: failures}
	}
	if p, ok := err.(*PartialError); ok {
		return &PartialError{Failed: slices.Concat(failures, p.Failed)}
	}
	return err
}

// UnreadableError is a snapshot that was made without some files, because
// restic couldn't read them (its exit code 3).
type UnreadableError struct {
	// Files are the files and folders, with why each couldn't be read.
	Files []UnreadableFile
}

// UnreadableFile is a file or folder restic couldn't read.
type UnreadableFile struct{ Path, Why string }

func (e *UnreadableError) Error() string { return "the backup is missing " + e.what() }

// what names the first few of the files.
func (e *UnreadableError) what() string {
	const show = 3
	var paths []string
	for _, f := range e.Files[:min(show, len(e.Files))] {
		paths = append(paths, f.Path)
	}
	switch n := len(e.Files); {
	case n == 0:
		return "files that couldn't be read"
	case n == 1:
		return "1 file or folder that couldn't be read: " + paths[0]
	case n > show:
		return fmt.Sprintf("%d files or folders that couldn't be read: %s, and %d more", n, strings.Join(paths, ", "), n-show)
	default:
		return fmt.Sprintf("%d files or folders that couldn't be read: %s", n, strings.Join(paths, ", "))
	}
}

// unreadableFiles reads the files restic backup --json reports on stderr
// that it couldn't read, each once (it says so when it counts a file and
// again when it backs it up).
func unreadableFiles(stderr string) []UnreadableFile {
	var out []UnreadableFile
	for line := range strings.Lines(stderr) {
		var msg struct {
			Type  string `json:"message_type"`
			Item  string `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || msg.Type != "error" || msg.Item == "" ||
			slices.ContainsFunc(out, func(f UnreadableFile) bool { return f.Path == msg.Item }) {
			continue
		}
		out = append(out, UnreadableFile{Path: msg.Item, Why: msg.Error.Message})
	}
	return out
}
