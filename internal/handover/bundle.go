// Package handover moves the lab's state from one controller to the next
// (docs/CONTROLLER-HANDOVER-PLAN.md): the old controller makes a bundle
// of what's the lab's (its database's lab part, lab.yaml's, the services'
// files, the certificate authority, the link to Roostack Cloud, the
// controller's own secrets), the next one installs it beside what's its
// own, and the old one then drops it. Each server keeps its own records
// and settings (store.OwnSetting, config.Lab.ServerOwn).
//
// The same bundle, encrypted with the recovery key, will be a server's
// replica of the lab's state, for promotion.
package handover

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/store"
)

// The lab's files in the state folder, besides lab.yaml, the database and
// the services' files, which change on the way.
var (
	labDirs  = []string{"packages", "local-packages", "labca", "cloud", "sso"}
	labFiles = []string{"mail-password", "s3-checks.json"}
)

// Names inside a bundle.
const (
	labEntry      = "lab.yaml"
	dbEntry       = "roostack.db"
	servicesEntry = "services"
	secretsEntry  = "secrets.json"
	// recoveryEntry is the recovery key, which on the controller is its
	// backup key (backup.KeyFile) and nowhere else (SPEC.md §10.8).
	recoveryEntry = "recovery-key"
)

// MaxBundle is the most a bundle may hold, unpacked: the database's
// readings and monitoring are the bulk of it.
const MaxBundle = 2 << 30

// Secrets is the roostack user's Podman secrets (podman.Secrets).
type Secrets interface {
	List(ctx context.Context) (map[string]bool, error)
	Read(ctx context.Context, name string) ([]byte, error)
	Replace(ctx context.Context, name string, value []byte) error
	Remove(ctx context.Context, name string) error
}

// LabSecret reports whether a Podman secret is the controller's own for
// the lab: the DNS provider's login, and each service's single sign-on
// client secret and password for the mail server, which the controller
// checks.
func LabSecret(name string) bool {
	return strings.HasPrefix(name, "roostack-caddy-dns-") ||
		strings.HasPrefix(name, "roostack-") && (strings.HasSuffix(name, "-sso-client-secret") || strings.HasSuffix(name, "-mail-password"))
}

// dnsSecret reports whether a secret is the DNS provider's login, which
// only the controller uses: the old controller deletes it, while it keeps
// its own services' other secrets.
func dnsSecret(name string) bool { return strings.HasPrefix(name, "roostack-caddy-dns-") }

// Source is what the old controller makes a bundle from.
type Source struct {
	Paths   config.Paths
	LabFile string
	Store   *store.Store
	Secrets Secrets
	// Self is the old controller's ID, and Old its record as one of the
	// lab's servers from now on (store.HandOverServers); Next is the
	// server taking over.
	Self string
	Next string
	Old  store.Server
}

// Make writes a bundle of the lab's state to w.
func Make(ctx context.Context, w io.Writer, src Source) (err error) {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	defer func() {
		if cerr := tw.Close(); err == nil {
			err = cerr
		}
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	}()
	tmp, err := os.MkdirTemp(src.Paths.StateDir, "handover-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	// The database, with the old controller as one of the servers and the
	// next one as none.
	db := filepath.Join(tmp, dbEntry)
	if err := src.Store.Backup(ctx, db); err != nil {
		return fmt.Errorf("copying the database: %w", err)
	}
	cp, err := store.Open(db)
	if err != nil {
		return err
	}
	err = cp.HandOverServers(ctx, src.Next, src.Old)
	if err == nil {
		// Other labs' backups, if this server stores any, stay with it.
		var guests []store.Guest
		if guests, err = cp.Guests(ctx, time.Time{}); err == nil && len(guests) > 0 {
			err = pinSetting(ctx, cp, guestsServerKey, src.Self)
		}
	}
	if cerr := cp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the servers, for the next controller: %w", err)
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		os.Remove(db + sfx)
	}
	if err := addFile(tw, dbEntry, db); err != nil {
		return err
	}
	// What home devices and the router reach at this server's address
	// stays here (docs/CONTROLLER-HANDOVER-PLAN.md): the lab's VPN and
	// Roostack's own DNS server at home, which "" meant was the
	// controller's job.
	lab, err := config.Load(src.LabFile)
	if err != nil {
		return err
	}
	lab = pinToOld(lab, src.Self)
	labCopy := filepath.Join(tmp, labEntry)
	if err := lab.Save(labCopy); err != nil {
		return err
	}
	if err := addFile(tw, labEntry, labCopy); err != nil {
		return err
	}

	// The services: one with no host ran on the controller, which it now
	// names.
	entries, err := os.ReadDir(src.Paths.InstancesDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		in, err := instance.Load(filepath.Join(src.Paths.InstancesDir(), e.Name()))
		if err != nil {
			return err
		}
		in.Host = in.HostOr(src.Self)
		data, err := in.Marshal()
		if err != nil {
			return err
		}
		if err := addBytes(tw, servicesEntry+"/"+e.Name(), data); err != nil {
			return err
		}
	}

	for _, d := range labDirs {
		if err := addTree(tw, src.Paths.StateDir, d); err != nil {
			return err
		}
	}
	for _, f := range labFiles {
		if err := addFile(tw, f, filepath.Join(src.Paths.StateDir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := addFile(tw, recoveryEntry, backup.KeyFile(src.Paths)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	secrets := map[string][]byte{}
	names, err := src.Secrets.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the controller's secrets: %w", err)
	}
	for name := range names {
		if !LabSecret(name) {
			continue
		}
		v, err := src.Secrets.Read(ctx, name)
		if err != nil {
			return fmt.Errorf("reading the secret %s: %w", name, err)
		}
		secrets[name] = v
	}
	data, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	return addBytes(tw, secretsEntry, data)
}

// guestsServerKey names the server hosting other labs' backups
// (manager.Guests), "" meaning the controller: they're stored on its
// disk, so they stay with it.
const guestsServerKey = "guests.server"

// pinSetting sets a setting that's unset, in the copy of the database.
func pinSetting(ctx context.Context, st *store.Store, key, value string) error {
	v, err := st.Setting(ctx, key)
	if err != nil || v != "" {
		return err
	}
	return st.SetSetting(ctx, key, value)
}

// pinToOld names the old controller where lab.yaml left it to the
// controller and it should stay: the lab's VPN, whose devices and port
// forward know its address, and Roostack's own DNS server at home, which
// the router hands out by its address.
func pinToOld(lab config.Lab, self string) config.Lab {
	if lab.VPN.On && lab.VPN.Server == "" {
		lab.VPN.Server = self
	}
	if !lab.OnInternet() && lab.Resolver.Server == "" {
		lab.Resolver.Server = self
	}
	return lab
}

// addTree adds a folder of the state folder, if it's there: its plain
// files only.
func addTree(tw *tar.Writer, root, dir string) error {
	return filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == filepath.Join(root, dir) {
			return filepath.SkipDir
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return addFile(tw, filepath.ToSlash(rel), p)
	})
}

func addFile(tw *tar.Writer, name, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return addBytes(tw, name, data)
}

func addBytes(tw *tar.Writer, name string, data []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// allowed reports whether a name may be in a bundle, so that unpacking
// one writes only where the lab's state goes.
func allowed(name string) bool {
	if name != path.Clean(name) || path.IsAbs(name) || strings.HasPrefix(name, "../") || name == ".." {
		return false
	}
	top, rest, nested := strings.Cut(name, "/")
	switch {
	case !nested:
		return top == labEntry || top == dbEntry || top == secretsEntry || top == recoveryEntry || slices.Contains(labFiles, top)
	case top == servicesEntry:
		return !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".yaml")
	default:
		return slices.Contains(labDirs, top) && rest != ""
	}
}

// Stage unpacks a bundle into dir (a new folder), checking every name.
func Stage(r io.Reader, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("the bundle: %w", err)
	}
	tr := tar.NewReader(gz)
	var total int64
	seen := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the bundle: %w", err)
		}
		if h.Typeflag != tar.TypeReg || !allowed(h.Name) || seen[h.Name] {
			return fmt.Errorf("the bundle has %q, which isn't part of a lab's state", h.Name)
		}
		seen[h.Name] = true
		if total += h.Size; total > MaxBundle {
			return errors.New("the bundle is larger than a lab's state can be")
		}
		file := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, h.Size))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	for _, need := range []string{labEntry, dbEntry, secretsEntry} {
		if !seen[need] {
			return fmt.Errorf("the bundle has no %s", need)
		}
	}
	return nil
}

// Install puts a staged bundle in place on the next controller, beside
// what's its own: the lab's part of the database, lab.yaml's lab settings,
// the services, the lab's folders and files, and the controller's secrets.
func Install(ctx context.Context, staged string, paths config.Paths, labFile string, st *store.Store, sec Secrets) error {
	// Checked first: nothing changes if lab.yaml doesn't load.
	lab, err := config.Load(filepath.Join(staged, labEntry))
	if err != nil {
		return fmt.Errorf("the old controller's lab.yaml: %w", err)
	}
	own, err := config.Load(labFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var secrets map[string][]byte
	data, err := os.ReadFile(filepath.Join(staged, secretsEntry))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &secrets); err != nil {
		return fmt.Errorf("the controller's secrets: %w", err)
	}
	for name := range secrets {
		if !LabSecret(name) {
			return fmt.Errorf("the bundle has the secret %q, which isn't the controller's", name)
		}
	}

	if err := st.TakeLab(ctx, filepath.Join(staged, dbEntry)); err != nil {
		return err
	}
	for _, d := range append([]string{servicesEntry}, labDirs...) {
		dst := filepath.Join(paths.StateDir, d)
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(staged, d), dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// The services' folder is there even for a lab with none yet, as the
	// package's installer leaves it (saving the first service needs it).
	if err := os.MkdirAll(paths.InstancesDir(), 0o750); err != nil {
		return err
	}
	for _, f := range labFiles {
		if err := os.Rename(filepath.Join(staged, f), filepath.Join(paths.StateDir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := lab.WithServerOwn(own).Save(labFile); err != nil {
		return err
	}
	// The recovery key becomes this server's backup key: its own
	// backups open with it too, since the controller made their
	// repositories with it. A lab without one has no backups yet. Its own
	// key is kept aside (OwnKeyFile) in case the hand-over is cancelled.
	if data, err := os.ReadFile(backup.KeyFile(paths)); err == nil {
		if err := fsutil.WritePrivate(OwnKeyFile(paths), data); err != nil {
			return err
		}
	}
	if key, err := os.ReadFile(filepath.Join(staged, recoveryEntry)); err == nil {
		if err := fsutil.WritePrivate(backup.KeyFile(paths), key); err != nil {
			return err
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		if err := os.Remove(backup.KeyFile(paths)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else {
		return err
	}
	for name, v := range secrets {
		if err := sec.Replace(ctx, name, v); err != nil {
			return fmt.Errorf("the secret %s: %w", name, err)
		}
	}
	return os.RemoveAll(staged)
}

// OwnKeyFile is where the server taking over keeps its own backup key
// while the recovery key is in its place, until the switch.
func OwnKeyFile(paths config.Paths) string { return backup.KeyFile(paths) + ".own" }

// OwnKey is that key, "" if it had none.
func OwnKey(paths config.Paths) string {
	data, _ := os.ReadFile(OwnKeyFile(paths))
	return strings.TrimSpace(string(data))
}

// Drop removes the lab's state from the old controller once the next one
// has it, keeping what's this server's own: its database's own records and
// settings, lab.yaml's server settings, and its services' secrets (the
// DNS provider's login goes). ownKey replaces the recovery key as its
// backup key: a key of its own, already added to its repositories
// ("" for a server without backups, whose recovery key just goes).
func Drop(ctx context.Context, paths config.Paths, labFile string, st *store.Store, sec Secrets, ownKey string) error {
	if ownKey != "" {
		if err := fsutil.WritePrivate(backup.KeyFile(paths), []byte(ownKey+"\n")); err != nil {
			return err
		}
	} else if err := os.Remove(backup.KeyFile(paths)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	os.Remove(OwnKeyFile(paths))
	if err := st.DropLab(ctx); err != nil {
		return err
	}
	for _, d := range append([]string{servicesEntry}, labDirs...) {
		if err := os.RemoveAll(filepath.Join(paths.StateDir, d)); err != nil {
			return err
		}
	}
	for _, f := range labFiles {
		if err := os.Remove(filepath.Join(paths.StateDir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	lab, err := config.Load(labFile)
	if err != nil {
		return err
	}
	if err := lab.ServerOwn().Save(labFile); err != nil {
		return err
	}
	names, err := sec.List(ctx)
	if err != nil {
		return err
	}
	for name := range names {
		if dnsSecret(name) {
			if err := sec.Remove(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}
