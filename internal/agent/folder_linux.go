package agent

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// ownedFolder makes the folder name inside parent (if it isn't there) and
// gives it to uid:gid. It opens it without following a symlink and changes
// its owner through that handle. A folder already there that someone else
// owns is taken over only when it's empty.
func ownedFolder(parent *os.File, name string, uid, gid int, mode uint32, fresh bool) error {
	pfd := int(parent.Fd())
	made := true
	if err := syscall.Mkdirat(pfd, name, mode); errors.Is(err, syscall.EEXIST) {
		made = false
	} else if err != nil {
		return err
	}
	fd, err := syscall.Openat(pfd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return refuse("it exists and isn't a folder")
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if int(st.Uid) == uid {
		return nil
	}
	if fresh && !made {
		return refuse("it already exists and belongs to someone else")
	}
	if made {
		// Made just now, so umask can't have narrowed it.
		if err := f.Chmod(os.FileMode(mode)); err != nil {
			return err
		}
	}
	if _, err := f.Readdirnames(1); !errors.Is(err, io.EOF) {
		return refuse("it already exists and belongs to someone else")
	}
	return f.Chown(uid, gid)
}
