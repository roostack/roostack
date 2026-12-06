package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
)

// Copying a media library to another server, when replacing this one
// (SPEC.md §10.1, "Replace this server"). Nothing here runs as root: the
// files are read as the roostack user at the library's mount point, so
// only what the services reading it can see goes, and written as the
// roostack user into a folder the agent makes for it (PrepareLibraryFolder),
// so on the new server they're Roostack's.

// ExportLibrary writes a library's files as a tar stream, leaving out
// those the roostack user can't read.
func (n *Local) ExportLibrary(ctx context.Context, name string, w io.Writer) error {
	if !agent.ValidLibraryName(name) {
		return fmt.Errorf("%q isn't a library's name", name)
	}
	at := filepath.Join(config.LibraryRoot, name)
	if _, err := os.Stat(at); err != nil {
		return fmt.Errorf("the library %s isn't here: %w", name, err)
	}
	cmd := n.Launch(ctx, nil, "tar", "-C", at, "-cf", "-", "--numeric-owner", "--ignore-failed-read", ".")
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("reading the library %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// LibrarySize adds up the library's files that the roostack user can read.
func (n *Local) LibrarySize(ctx context.Context, name string) (int64, error) {
	if !agent.ValidLibraryName(name) {
		return 0, fmt.Errorf("%q isn't a library's name", name)
	}
	// du still gives the total when it can't read a folder, and says so
	// with a failure.
	out, _ := n.Launch(ctx, nil, "du", "-sb", "--", filepath.Join(config.LibraryRoot, name)).Output()
	size, err := strconv.ParseInt(strings.Fields(string(out) + " x")[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("measuring the library %s: %w", name, err)
	}
	return size, nil
}

// ImportLibrary unpacks a library's files into folder, made new for the
// roostack user by the agent (or its own from an earlier try), as the
// roostack user's.
func (n *Local) ImportLibrary(ctx context.Context, folder string, r io.Reader) error {
	if n.Libraries == nil {
		return errors.New("this server can't have media libraries")
	}
	dir, err := n.Libraries.PrepareLibraryFolder(ctx, folder)
	if err != nil {
		return err
	}
	// Symbolic links left by an earlier try, which tar would follow
	// (checkStream).
	have, err := n.Launch(ctx, nil, "find", dir, "-mindepth", "1", "-type", "l", "-printf", "%P\\0").Output()
	if err != nil {
		return fmt.Errorf("listing links in %s: %w", dir, err)
	}
	links := map[string]bool{}
	for _, p := range strings.Split(string(have), "\x00") {
		if p != "" {
			links[p] = true
		}
	}
	cmd := n.Launch(ctx, nil, "tar", "-C", dir, "-xf", "-", "--no-same-owner", "--no-same-permissions")
	pr, pw := io.Pipe()
	cmd.Stdin = pr
	checked := make(chan error, 1)
	go func() {
		err := checkStream(r, pw, 0, links)
		pw.CloseWithError(err)
		checked <- err
	}()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	pr.Close()
	if cerr := <-checked; cerr != nil && !errors.Is(cerr, io.ErrClosedPipe) {
		return fmt.Errorf("unpacking into %s: %w", dir, cerr)
	}
	if err != nil {
		return fmt.Errorf("unpacking into %s: %w: %s", dir, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
