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
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/backup"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/fsutil"
	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/nodeid"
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
	// controllerEntry, in a replica only, is the controller's own record
	// (Source.Old as it is then), for the server promoted from it to list
	// it as one of the lab's servers.
	controllerEntry = "controller.json"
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
	// lab's servers from now on (store.HandOverServers), or in a replica
	// its record as it is (controllerEntry); Next is the server taking
	// over.
	Self string
	Next string
	Old  store.Server
	// Moved is the old controller's new address when it was the lab's
	// first controller (labnet.Handover.Moved), zero otherwise: backups
	// at its store follow it there.
	Moved netip.Addr
	// StoreMove, when its backups are on its own disk (PlanStoreMove).
	StoreMove *StoreMove
	// Note is what the next controller's Servers page will say happened.
	Note Note
	// Dials are the servers the next controller will dial, by ID
	// (labnet.PlanOptions.Dials): it keeps where.
	Dials map[string]string
	// Cross moves the lab between home and the internet, nil if not.
	Cross *Crossing
	// Replica makes a server's replica of the lab's state rather than a
	// hand-over's bundle (replica.go): as the lab is, with no next
	// controller yet, and without the history, sessions and sign-in
	// tokens (store.TrimForReplica). A promotion makes the changes a
	// hand-over makes here, once it knows who takes over.
	Replica bool
}

// Crossing is a hand-over between a server at home and one on the
// internet (docs/CONTROLLER-HANDOVER-PLAN.md, step 4; the maintainer's
// choices of 2026-12-05): the lab's kind of place changes with the job,
// with the setup wizard's questions answered on the getting-ready page.
type Crossing struct {
	// Network is where the lab will be: config.NetworkHome or
	// NetworkInternet.
	Network string
	// UITunnelOnly, on the internet: Roostack's own pages only through an
	// SSH tunnel.
	UITunnelOnly bool
	// At home, how visitors from outside reach public services: through
	// the router's port forward (neither set, the default), the lab's own
	// edge (a cloud server's ID), or Roostack Cloud's relay. On the
	// internet they come straight in: the edge and the relay go.
	Edge  string
	Relay bool
}

// RelayKey is the note a hand-over leaves the next controller to turn
// Roostack Cloud's relay "on" or "off" once it runs the lab, which asks
// Cloud.
const RelayKey = "handover.relay"

// locationKey is where a server is in the lab's settings
// (manager.LocationKey).
const locationKey = "server-location."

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
	lab0, err := config.Load(src.LabFile)
	if err != nil {
		return err
	}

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
	if src.Replica {
		err = cp.TrimForReplica(ctx)
	} else {
		err = cp.HandOverServers(ctx, src.Next, src.Old)
	}
	if err == nil && !src.Note.At.IsZero() {
		err = SaveNote(ctx, cp, src.Note)
	}
	for id, d := range src.Dials {
		if err == nil {
			err = cp.SetServerDial(ctx, id, d)
		}
	}
	if err == nil && src.Cross != nil {
		err = src.Cross.record(ctx, cp, src.Self, src.Next, lab0)
	}
	if err == nil && src.StoreMove != nil {
		err = src.StoreMove.record(ctx, cp)
	}
	if err == nil && src.Moved.IsValid() {
		err = cp.RewriteRepositories(ctx, func(repo string) string { return labnet.MovedStore(repo, src.Moved) })
	}
	if err == nil && !src.Replica {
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
	lab := lab0
	if !src.Replica {
		lab = pinToOld(lab0, src.Self)
	}
	// Where it is on its home network is each controller's own: the next
	// one finds its own.
	lab.DNS.LANIP = ""
	if src.Cross != nil {
		lab = src.Cross.apply(lab)
	}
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

	if src.Replica {
		data, err := json.Marshal(src.Old)
		if err != nil {
			return err
		}
		if err := addBytes(tw, controllerEntry, data); err != nil {
			return err
		}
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
		return top == labEntry || top == dbEntry || top == secretsEntry || top == recoveryEntry || top == controllerEntry ||
			slices.Contains(labFiles, top)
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
	// A server that joined has made no SSH choice of its own, which on a
	// controller means first-run setup hasn't finished (its firewall and
	// Roostack's own DNS server wait for one): it takes the lab's.
	if own.Firewall.SSH == "" {
		own.Firewall = lab.Firewall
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
// settings, lab.yaml's server settings, and its own services' secrets.
// The DNS provider's login is deleted, and so are the single sign-on
// client secrets and mail passwords it kept for services on other servers
// (elsewhere), which only the server running the lab checks. ownKey
// replaces the recovery key as its backup key: a key of its own, already
// added to its repositories ("" for a server without backups, whose
// recovery key is deleted).
func Drop(ctx context.Context, paths config.Paths, labFile string, st *store.Store, sec Secrets, ownKey string, move *StoreMove) error {
	// Read before the services' folder is deleted below.
	others, err := elsewhere(paths)
	if err != nil {
		return err
	}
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
	if move != nil {
		if err := move.apply(labFile); err != nil {
			return fmt.Errorf("moving this server's backups into its store: %w", err)
		}
	}
	names, err := sec.List(ctx)
	if err != nil {
		return err
	}
	for name := range names {
		if dnsSecret(name) || others[name] {
			if err := sec.Remove(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// elsewhere is the names of the single sign-on client secrets and mail
// passwords for services that don't run on this server: placed on another
// one, or waiting to be restored. A service with no host yet runs on the
// controller, so its secrets are kept, as is any secret for a service the
// lab doesn't list (the server's assignment will say).
func elsewhere(paths config.Paths) (map[string]bool, error) {
	self, err := nodeid.LoadOrCreate(paths.StateDir)
	if err != nil {
		return nil, err
	}
	dir := paths.InstancesDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		in, err := instance.Load(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		if in.Waiting || in.Host != "" && in.Host != self.ID {
			out[generate.SSOSecretName(in.ID())] = true
			out[generate.MailSecretName(in.ID())] = true
		}
	}
	return out, nil
}

// StoreMove turns the old controller's backups on its own disk into a
// backup store on it, as every other server's own disk is (SPEC.md
// §10.10): a repository folder only the controller could reach becomes
// one the next controller reaches over Roostack's network, to prune and
// restore from. The same files move into the store's folder.
type StoreMove struct {
	// From is the repository's folder now, and To its folder in the store
	// (config.Paths.BackupStoreDir, then the server's ID and the lab's).
	From, To string
	// Target is its record for the next controller (store.BackupTarget):
	// at the old controller's store, with its password's hash.
	Target store.BackupTarget
	// Env is the old controller's own credentials for its store, for its
	// lab.yaml.
	Env []string
	// AdminPassword and AdminHash are the next controller's access to the
	// store, "" when it has one already.
	AdminPassword, AdminHash string
}

// PlanStoreMove says how the old controller's backups carry on as one of
// the lab's servers: nil when they need nothing (online storage, another
// server's disk, or none), a StoreMove for a folder on its own disk, or an
// error saying what to change first for a drive or a folder elsewhere,
// which only the server running the lab can use.
func PlanStoreMove(ctx context.Context, paths config.Paths, st *store.Store, self, addr string) (*StoreMove, error) {
	copies, err := st.BackupCopies(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range copies {
		if c.ServerID == self && strings.HasPrefix(c.Repository, "/") {
			return nil, fmt.Errorf("a copy of this server's backups is on a drive or folder on it (%s), which only the server running the lab "+
				"can use for now: remove that copy from its backup plan first", c.Repository)
		}
	}
	targets, err := st.BackupTargets(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(targets, func(t store.BackupTarget) bool { return t.ServerID == self })
	if i < 0 || !strings.HasPrefix(targets[i].Repository, "/") {
		return nil, nil
	}
	from := filepath.Clean(targets[i].Repository)
	root := filepath.Clean(paths.BackupStoreDir())
	if !strings.HasPrefix(from, root+string(filepath.Separator)) {
		return nil, fmt.Errorf("this server's backups go to a drive or folder on it (%s), which only the server running the lab can use "+
			"for now: choose another place for them first (its own disk, another server's, or online storage)", from)
	}
	labID, err := st.LabID(ctx)
	if err != nil {
		return nil, err
	}
	pw, hash, err := labnet.NewPassword()
	if err != nil {
		return nil, err
	}
	path := "/" + self + "/" + labID
	m := &StoreMove{From: from, To: filepath.Join(root, self, labID),
		Target: store.BackupTarget{ServerID: self, Provider: "server:" + self, Repository: fmt.Sprintf("rest:http://%s:%d%s", addr, storagePort, path),
			StoreHost: self, StoreHash: hash, Created: time.Now()},
		Env: []string{"RESTIC_REST_USERNAME=" + self, "RESTIC_REST_PASSWORD=" + pw}}
	if _, _, ok, err := st.StoreAdmin(ctx, self); err != nil {
		return nil, err
	} else if !ok {
		if m.AdminPassword, m.AdminHash, err = labnet.NewPassword(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// storagePort is the backup store's port on Roostack's network
// (generate.StoragePort).
const storagePort = generate.StoragePort

// record puts the store's records in the copy of the database.
func (m *StoreMove) record(ctx context.Context, cp *store.Store) error {
	if err := cp.SetBackupTarget(ctx, m.Target); err != nil {
		return err
	}
	if m.AdminHash != "" {
		return cp.SetStoreAdmin(ctx, m.Target.ServerID, m.AdminPassword, m.AdminHash)
	}
	return nil
}

// apply moves the repository into the store and points lab.yaml at it,
// on the old controller once the next one runs the lab.
func (m *StoreMove) apply(labFile string) error {
	if err := os.MkdirAll(filepath.Dir(m.To), 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(m.To); err == nil {
		return fmt.Errorf("%s is there already, so the backups at %s weren't moved into the store", m.To, m.From)
	}
	if err := os.Rename(m.From, m.To); err != nil {
		return err
	}
	// The folders it was in, now empty (the controller's own-disk layout).
	for dir := filepath.Dir(m.From); strings.HasPrefix(dir, filepath.Dir(filepath.Dir(m.To))+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return config.Update(labFile, func(l *config.Lab) {
		l.Backup.Repository, l.Backup.Env, l.Backup.Drive, l.Backup.PrunedByController = m.Target.Repository, m.Env, config.BackupDrive{}, true
	})
}

// NoteKey is the lab's setting that says what the last hand-over did,
// for Servers' notice on the server running the lab afterwards.
const NoteKey = "handover.last"

// NoteFor is how long that notice shows at most (the maintainer,
// 2026-12-01): a hand-over's ends sooner once a visitor from outside
// reaches the lab through the new controller (Note.Reached).
const NoteFor = 24 * time.Hour

// Note is what the last hand-over did: From handed the lab to To at At.
// Router is the address the router's port forward has to point at now
// ("" when nothing goes through it). TookBack is set when To didn't take
// over and From runs the lab again, with Why.
type Note struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	At       time.Time `json:"at"`
	Router   string    `json:"router,omitempty"`
	TookBack bool      `json:"took_back,omitempty"`
	Why      string    `json:"why,omitempty"`
	// Detail is the error behind Why, for Technical details.
	Detail string `json:"detail,omitempty"`
	// Promoted is when the replica To took over from was made, when the
	// controller was gone and To was promoted (promote.go); Old is the old
	// controller's ID then.
	Promoted time.Time `json:"promoted,omitzero"`
	Old      string    `json:"old,omitempty"`
	// Reached is when a visitor from outside first reached the lab
	// through To (VisitScan), which ends the notice before its day is up
	// (the maintainer, 2026-12-01).
	Reached time.Time `json:"reached,omitzero"`
}

// Watched reports whether the notice waits for a visitor from outside:
// a hand-over that finished, not one taken back or a take-over from a
// copy of the lab.
func (n Note) Watched() bool { return !n.TookBack && n.Promoted.IsZero() }

// SaveNote keeps the note in a database (the lab's settings).
func SaveNote(ctx context.Context, st *store.Store, n Note) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return st.SetSetting(ctx, NoteKey, string(data))
}

// LoadNote is the last hand-over's note while it shows (NoteFor, and
// Reached for a hand-over that finished).
func LoadNote(ctx context.Context, st interface {
	Setting(context.Context, string) (string, error)
}) (Note, bool) {
	v, err := st.Setting(ctx, NoteKey)
	if err != nil || v == "" {
		return Note{}, false
	}
	var n Note
	if json.Unmarshal([]byte(v), &n) != nil || time.Since(n.At) > NoteFor || n.Watched() && !n.Reached.IsZero() {
		return Note{}, false
	}
	return n, true
}

// apply is the lab's settings in its new kind of place.
func (c *Crossing) apply(lab config.Lab) config.Lab {
	lab.Network = c.Network
	if c.Network == config.NetworkInternet {
		lab.Public.UITunnelOnly, lab.Public.Edge = c.UITunnelOnly, ""
	} else {
		lab.Public.UITunnelOnly, lab.Public.Edge = false, c.Edge
	}
	return lab
}

// record notes, in the next controller's copy of the database, where the
// two servers are and whether the relay changes.
func (c *Crossing) record(ctx context.Context, cp *store.Store, self, next string, before config.Lab) error {
	nextLoc, selfLoc := "home", "away"
	if c.Network == config.NetworkInternet {
		nextLoc, selfLoc = "away", "home"
	}
	if err := cp.SetSetting(ctx, locationKey+next, nextLoc); err != nil {
		return err
	}
	if err := cp.SetSetting(ctx, locationKey+self, selfLoc); err != nil {
		return err
	}
	relay := c.Network == config.NetworkHome && c.Relay
	switch {
	case relay && !before.Public.Relay:
		return cp.SetSetting(ctx, RelayKey, "on")
	case !relay && before.Public.Relay:
		return cp.SetSetting(ctx, RelayKey, "off")
	}
	return nil
}
