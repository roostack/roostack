package node

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/sleep"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
	"roostack.cloud/roostack/internal/words"
)

// Bringing your own data into a service (SPEC.md §8.4): the server the
// service runs on mounts the person's copy read-only, keeps what they
// said about it (where it is, the old setup, where its folders are now,
// what they chose), checks it, and copies it into the service's folders'
// staging copies while everything runs. The controller drives the switch
// (manager/import.go) through SwitchImport's steps, holding this server's
// maintenance queue while it does. Its rules are internal/importer's.

// Imports is bringing data into a server's services.
type Imports interface {
	// Import is what's known about bringing data into a service, with
	// what goes where worked out afresh.
	Import(ctx context.Context, service string) (ImportView, error)
	// SetImportSource mounts the person's copy, read-only.
	SetImportSource(ctx context.Context, service string, src ImportSource) error
	// SetImportSetup keeps the old setup (nil forgets it), guessing where
	// its folders are now; SetImportPrefixes says so; SetImportChoices
	// keeps what the person chose by hand.
	SetImportSetup(ctx context.Context, service string, setup *importer.Setup) error
	SetImportPrefixes(ctx context.Context, service string, prefixes []importer.Prefix) error
	SetImportChoices(ctx context.Context, service string, ch importer.Choices) error
	// SetImportKeys keeps the old app's keys for the switch, by setting; an
	// empty one is forgotten, and Roostack's own used.
	SetImportKeys(ctx context.Context, service string, keys map[string]string) error
	// BrowseImport lists a folder of the person's copy.
	BrowseImport(ctx context.Context, service, rel string) (ImportListing, error)
	// CheckImport and CopyImport start the check and the copy in the
	// background (Import says how they're going); StopImportCopy stops
	// the copy, which carries on from there next time.
	CheckImport(ctx context.Context, service string) error
	CopyImport(ctx context.Context, service string) error
	StopImportCopy(ctx context.Context, service string) error
	// SwitchImport starts one step of the switch (SwitchStop…) in the
	// background; Import's Step says how it went, and what it set aside.
	SwitchImport(ctx context.Context, service, step string) error
	// CancelImport stops, unmounts and forgets the import, and deletes
	// what was copied.
	CancelImport(ctx context.Context, service string) error
}

// Steps of the switch, in order (SwitchImport).
const (
	SwitchStop   = "stop"   // stop the service, and keep it stopped (parked)
	SwitchCopy   = "copy"   // copy what changed, once more
	SwitchCommit = "commit" // the copy in place, its data set aside
	SwitchLoad   = "load"   // load the dumps (starting only the databases), and let it start
	SwitchStart  = "start"  // start what runs now
	SwitchUndo   = "undo"   // put the data set aside back, and let it start
	SwitchFinish = "finish" // unmount the copy, and note the switch
)

// ImportAgent is what roostack-agent does for an import.
type ImportAgent interface {
	MountImport(ctx context.Context, service string, l agent.Library) (string, error)
	UnmountImport(ctx context.Context, service string) error
}

// ImportSource is where the person's copy is.
type ImportSource struct {
	// Kind is drive, folder or share; Library is its place, as a media
	// library's (a share's password only on its way to the agent).
	Kind    string        `json:"kind"`
	Library agent.Library `json:"library"`
	// Title says where, for people: "T7 Shield › immich".
	Title string `json:"title"`
}

// ImportState is what a server keeps about bringing data into a service,
// in its runtime settings, until the import is cancelled or done.
type ImportState struct {
	Source   *ImportSource     `json:"source,omitempty"`
	Setup    *importer.Setup   `json:"setup,omitempty"`
	Prefixes []importer.Prefix `json:"prefixes,omitempty"`
	// Guessed: Prefixes are Roostack's guess, not yet the person's.
	Guessed bool `json:"guessed,omitempty"`
	// SetupDone: the person went on from the old setup (where its folders
	// are now said, or no setup given).
	SetupDone bool             `json:"setup_done,omitempty"`
	Choices   importer.Choices `json:"choices,omitzero"`
	// Keys are the settings the person gave the old app's key for (the
	// keys themselves are Podman secrets), KeysKept what the names of the
	// ones before end in since the switch.
	Keys     []string `json:"keys,omitempty"`
	KeysKept string   `json:"keys_kept,omitempty"`
	// Check is the last check; Checking while one runs, CheckErr if it
	// couldn't finish.
	Check    *importer.Report `json:"check,omitempty"`
	Checking bool             `json:"checking,omitempty"`
	CheckErr string           `json:"check_err,omitempty"`
	Copy     *ImportCopy      `json:"copy,omitempty"`
	// Step is the switch's last step on this server.
	Step *SwitchStep `json:"step,omitempty"`
	// Switched is when the data was switched in, Kept what it set aside
	// then, Brought what was brought (titles, for its page) and
	// BroughtLibraries the media libraries shown at old folders.
	Switched time.Time `json:"switched,omitzero"`
	Kept     []string  `json:"kept,omitempty"`
	// Swaps are the folders the switch replaces, from just before it does
	// until it's finished or undone.
	Swaps            []parked.Swap      `json:"swaps,omitempty"`
	Brought          []string           `json:"brought,omitempty"`
	BroughtLibraries []importer.Library `json:"brought_libraries,omitempty"`
}

// SwitchStep is a step of the switch, running or done.
type SwitchStep struct {
	Name    string `json:"name"`
	Running bool   `json:"running,omitempty"`
	Err     string `json:"err,omitempty"`
}

// ImportCopy is the copy into the service's staging folders.
type ImportCopy struct {
	Running  bool              `json:"running,omitempty"`
	Started  time.Time         `json:"started"`
	Finished time.Time         `json:"finished,omitzero"`
	Progress importer.Progress `json:"progress"`
	// Files and Bytes are all there is to copy (the check's count).
	Files int64 `json:"files"`
	Bytes int64 `json:"bytes"`
	// Err says why it stopped; Stopped: the person stopped it.
	Err     string `json:"err,omitempty"`
	Stopped bool   `json:"stopped,omitempty"`
	// Passes counts copies finished (a second copies only what changed).
	Passes int `json:"passes,omitempty"`
}

// ImportView is an import as its page shows it.
type ImportView struct {
	ImportState
	Plan importer.Plan `json:"plan"`
	// Mounted: the person's copy can be read now.
	Mounted bool `json:"mounted"`
}

// ImportListing is a folder of the person's copy.
type ImportListing struct {
	Path    string        `json:"path"`
	Folders []ImportEntry `json:"folders"`
	Files   []ImportEntry `json:"files"`
}

// ImportEntry is a file or folder in a listing.
type ImportEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size,omitempty"`
}

// Places, variables for tests.
var (
	importRoot  = config.ImportRoot
	libraryRoot = config.LibraryRoot
)

// importRuns is what this server's imports in progress share while it
// runs.
type importRuns struct {
	mu sync.Mutex
	// running cancels a service's check or copy.
	running map[string]context.CancelFunc
	// samples are file names old data names under an old container path
	// (service → path → names), for finding media libraries.
	samples map[string]map[string][]string
	resumed bool
}

// Imports is bringing data into this server's services; nil without an
// agent to mount the person's copy.
func (n *Local) Imports() Imports {
	if n.ImportAgent == nil || n.State == nil {
		return nil
	}
	return n.imports()
}

// localImports is bringing data into this server's services
// (Local.Imports): the server's own parts are n's, and what the imports
// share while it runs is n.imp.
type localImports struct{ n *Local }

func (n *Local) imports() localImports { return localImports{n} }

func importKey(service string) string { return "import." + service }

// loadImport reads a service's import (empty if none).
func (x localImports) loadImport(ctx context.Context, service string) ImportState {
	if x.n.State == nil {
		return ImportState{}
	}
	st, err := store.GetJSON[ImportState](ctx, x.n.State, importKey(service))
	if err != nil {
		x.n.Log.Error("reading a service's import", "service", service, "err", err)
	}
	return st
}

// updateImport changes a service's import and saves it.
func (x localImports) updateImport(ctx context.Context, service string, change func(*ImportState) error) error {
	x.n.imp.mu.Lock()
	defer x.n.imp.mu.Unlock()
	st := x.loadImport(ctx, service)
	if err := change(&st); err != nil {
		return err
	}
	return store.PutJSON(ctx, x.n.State, importKey(service), st)
}

// importService is a service of this server's, for an import.
func (x localImports) importService(service string) (state.Service, error) {
	s, ok := x.n.service(service)
	if !ok {
		return s, ErrNotFound
	}
	return s, nil
}

// importFiles is the person's copy, mounted; nil when it isn't there.
func importFiles(service string, st ImportState) fs.FS {
	if st.Source == nil {
		return nil
	}
	dir := filepath.Join(importRoot, service)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	return os.DirFS(dir)
}

func (x localImports) Import(ctx context.Context, service string) (ImportView, error) {
	s, err := x.importService(service)
	if err != nil {
		return ImportView{}, err
	}
	st := x.loadImport(ctx, service)
	v := ImportView{ImportState: st}
	files := importFiles(service, st)
	if files != nil {
		_, err := fs.ReadDir(files, ".")
		v.Mounted = err == nil
	}
	v.Plan = importer.Match(s.Package, st.Setup, st.Prefixes, st.Choices, files, x.libraryFinder(s, files))
	return v, nil
}

func (x localImports) SetImportSource(ctx context.Context, service string, src ImportSource) error {
	if _, err := x.importService(service); err != nil {
		return err
	}
	if x.importBusy(service) {
		return usererr.New("Wait for the check or copy to finish, or stop it, first.")
	}
	if !slices.Contains([]string{"drive", "folder", "share"}, src.Kind) {
		return usererr.New("Choose a drive, a folder, or a share.")
	}
	if _, err := x.n.ImportAgent.MountImport(ctx, service, src.Library); err != nil {
		return usererr.New("Roostack couldn't open those files: %v.", strings.TrimSuffix(err.Error(), "."))
	}
	if src.Library.Share != nil {
		share := *src.Library.Share
		share.Password = "" // the agent keeps it, root's only
		src.Library.Share = &share
	}
	x.forgetSamples(service)
	return x.updateImport(ctx, service, func(st *ImportState) error {
		st.Source, st.Check = &src, nil
		if st.Setup != nil && (len(st.Prefixes) == 0 || st.Guessed) {
			x.guessPrefixes(service, st)
		}
		return nil
	})
}

// guessPrefixes guesses where the old folders are in the person's copy.
func (x localImports) guessPrefixes(service string, st *ImportState) {
	s, ok := x.n.service(service)
	if !ok {
		return
	}
	st.Prefixes = importer.GuessPrefixes(s.Package, st.Setup, nil, importFiles(service, *st))
	st.Guessed = len(st.Prefixes) > 0
}

func (x localImports) SetImportSetup(ctx context.Context, service string, setup *importer.Setup) error {
	if _, err := x.importService(service); err != nil {
		return err
	}
	if setup != nil {
		if err := setup.Clean(); err != nil {
			return usererr.New("%s.", words.Capitalise(strings.TrimSuffix(err.Error(), ".")))
		}
	}
	x.forgetSamples(service)
	return x.updateImport(ctx, service, func(st *ImportState) error {
		st.Setup, st.Check, st.SetupDone = setup, nil, setup == nil
		if len(st.Prefixes) == 0 || st.Guessed {
			st.Prefixes, st.Guessed = nil, false
			if setup != nil {
				x.guessPrefixes(service, st)
			}
		}
		return nil
	})
}

func (x localImports) SetImportPrefixes(ctx context.Context, service string, prefixes []importer.Prefix) error {
	if _, err := x.importService(service); err != nil {
		return err
	}
	var keep []importer.Prefix
	for _, p := range prefixes {
		p.Old, p.Now = strings.TrimSpace(p.Old), strings.Trim(strings.TrimSpace(p.Now), "/")
		if p.Old == "" {
			continue
		}
		if p.Now == "" {
			p.Now = "."
		}
		if !fs.ValidPath(p.Now) || len(p.Old) > 4096 || strings.ContainsAny(p.Old, "\x00\n") {
			return usererr.New("%q isn't a folder Roostack can use.", p.Old)
		}
		keep = append(keep, p)
	}
	x.forgetSamples(service)
	return x.updateImport(ctx, service, func(st *ImportState) error {
		st.Prefixes, st.Guessed, st.Check, st.SetupDone = keep, false, nil, true
		return nil
	})
}

func (x localImports) SetImportChoices(ctx context.Context, service string, ch importer.Choices) error {
	s, err := x.importService(service)
	if err != nil {
		return err
	}
	for name, rel := range ch.Storage {
		if _, ok := s.Package.Storage[name]; !ok || (rel != importer.Leave && !fs.ValidPath(rel)) {
			return usererr.New("Choose a folder in your files for %s.", name)
		}
	}
	for name, rel := range ch.Dumps {
		if _, ok := s.Package.Databases[name]; !ok || (rel != importer.Leave && !fs.ValidPath(rel)) {
			return usererr.New("Choose a dump in your files for the database %s.", name)
		}
	}
	return x.updateImport(ctx, service, func(st *ImportState) error {
		st.Choices, st.Check = ch, nil
		return nil
	})
}

// maxListing caps a folder's listing.
const maxListing = 1000

func (x localImports) BrowseImport(ctx context.Context, service, rel string) (ImportListing, error) {
	if _, err := x.importService(service); err != nil {
		return ImportListing{}, err
	}
	files := importFiles(service, x.loadImport(ctx, service))
	rel = strings.Trim(rel, "/")
	if rel == "" {
		rel = "."
	}
	if files == nil || !fs.ValidPath(rel) {
		return ImportListing{}, ErrNotFound
	}
	entries, err := fs.ReadDir(files, rel)
	if err != nil {
		return ImportListing{}, usererr.New("Roostack can't open that folder: %v.", unwrapPathError(err))
	}
	l := ImportListing{Path: rel}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && e.Name() != ".env" || len(l.Folders)+len(l.Files) >= maxListing {
			continue
		}
		switch {
		case e.IsDir():
			l.Folders = append(l.Folders, ImportEntry{Name: e.Name()})
		case e.Type().IsRegular():
			ie := ImportEntry{Name: e.Name()}
			if info, err := e.Info(); err == nil {
				ie.Size = info.Size()
			}
			l.Files = append(l.Files, ie)
		}
	}
	return l, nil
}

// unwrapPathError keeps an error's reason, not its path.
func unwrapPathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// importBusy says whether a service's check or copy is running.
func (x localImports) importBusy(service string) bool {
	x.n.imp.mu.Lock()
	defer x.n.imp.mu.Unlock()
	return x.n.imp.running[service] != nil
}

// startImportRun runs a service's check or copy in the background, one at
// a time.
func (x localImports) startImportRun(service string, run func(ctx context.Context)) error {
	x.n.imp.mu.Lock()
	defer x.n.imp.mu.Unlock()
	if x.n.imp.running[service] != nil {
		return usererr.New("Wait for the check or copy to finish, or stop it, first.")
	}
	if x.n.imp.running == nil {
		x.n.imp.running = map[string]context.CancelFunc{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	x.n.imp.running[service] = cancel
	go func() {
		defer func() {
			x.n.imp.mu.Lock()
			delete(x.n.imp.running, service)
			x.n.imp.mu.Unlock()
			cancel()
		}()
		run(ctx)
	}()
	return nil
}

func (x localImports) StopImportCopy(ctx context.Context, service string) error {
	x.n.imp.mu.Lock()
	cancel := x.n.imp.running[service]
	x.n.imp.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (x localImports) CancelImport(ctx context.Context, service string) error {
	if _, err := x.importService(service); err != nil {
		return err
	}
	x.StopImportCopy(ctx, service)
	for x.importBusy(service) {
		if !sleep.For(ctx, 100*time.Millisecond) {
			return ctx.Err()
		}
	}
	if err := x.n.ImportAgent.UnmountImport(ctx, service); err != nil {
		x.n.Log.Warn("unmounting the copy to bring data in from", "service", service, "err", err)
	}
	for _, d := range x.n.DataDirs(service) {
		if _, err := os.Stat(d + staging); err == nil {
			if out, err := x.n.unshare(ctx, "rm", "-rf", "--", d+staging).CombinedOutput(); err != nil {
				x.n.Log.Warn("deleting a copy", "dir", d+staging, "err", err, "out", string(out))
			}
		}
	}
	if err := x.n.removeSecretsEnding(ctx, service, keyStaging); err != nil {
		return err
	}
	x.forgetSamples(service)
	x.n.imp.mu.Lock()
	defer x.n.imp.mu.Unlock()
	return x.n.State.SetSetting(ctx, importKey(service), "")
}

// libraryFinder finds media libraries for the old media folders, for a
// package that reads them (nil otherwise): by the files the old data
// names there, sampled from SQLite databases in the person's copy, else by
// the old folder's name.
func (x localImports) libraryFinder(s state.Service, files fs.FS) importer.Libraries {
	if !s.Package.ReadsLibraries() {
		return nil
	}
	x.n.mu.Lock()
	var libs []string
	for _, l := range x.n.assignment.Libraries {
		libs = append(libs, l.Name)
	}
	x.n.mu.Unlock()
	return libFinder{imp: x, service: s.Name(), libs: libs, files: files}
}

type libFinder struct {
	imp     localImports
	service string
	libs    []string
	files   fs.FS
}

// librarySample is how many file names are looked up.
const librarySample = 40

func (f libFinder) Find(target, source string) (string, string, int, int) {
	samples := f.imp.samplesFor(f.service, f.files, target)
	best, found := "", 0
	for _, l := range f.libs {
		hits := 0
		for _, s := range samples {
			if _, err := os.Stat(filepath.Join(libraryRoot, l, filepath.FromSlash(s))); err == nil {
				hits++
			}
		}
		if hits > found {
			best, found = l, hits
		}
	}
	if best != "" {
		return best, importer.ByData, found, len(samples)
	}
	for _, name := range []string{path.Base(target), path.Base(source)} {
		slug := librarySlug(name)
		if slices.Contains(f.libs, slug) {
			return slug, importer.ByName, 0, len(samples)
		}
	}
	return "", "", 0, len(samples)
}

// librarySlug is a library's name for a folder's: lower case, digits, -.
func librarySlug(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, s)
	return strings.Trim(s, "-")
}

// samplesFor finds file names the old data names under target, from the
// SQLite databases in the person's copy (looked for once, then kept).
func (x localImports) samplesFor(service string, files fs.FS, target string) []string {
	x.n.imp.mu.Lock()
	if got, ok := x.n.imp.samples[service][target]; ok {
		x.n.imp.mu.Unlock()
		return got
	}
	x.n.imp.mu.Unlock()
	var out []string
	if files != nil {
		for _, db := range findSQLite(files, 50000) {
			f, err := files.Open(db)
			if err != nil {
				continue
			}
			got, _ := importer.SamplePaths(f, strings.TrimSuffix(target, "/")+"/", librarySample-len(out))
			f.Close()
			out = append(out, got...)
			if len(out) >= librarySample {
				break
			}
		}
	}
	x.n.imp.mu.Lock()
	if x.n.imp.samples == nil {
		x.n.imp.samples = map[string]map[string][]string{}
	}
	if x.n.imp.samples[service] == nil {
		x.n.imp.samples[service] = map[string][]string{}
	}
	x.n.imp.samples[service][target] = out
	x.n.imp.mu.Unlock()
	return out
}

// forgetSamples drops a service's samples (its copy or setup changed).
func (x localImports) forgetSamples(service string) {
	x.n.imp.mu.Lock()
	delete(x.n.imp.samples, service)
	x.n.imp.mu.Unlock()
}

// findSQLite finds SQLite databases in files by name and header, looking
// at up to limit entries.
func findSQLite(files fs.FS, limit int) []string {
	var out []string
	seen := 0
	fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > limit {
			return fs.SkipAll
		}
		if d.Type().IsRegular() && slices.ContainsFunc([]string{".db", ".sqlite", ".sqlite3", ".db3"}, func(e string) bool { return strings.HasSuffix(p, e) }) {
			if f, err := files.Open(p); err == nil {
				head := make([]byte, 16)
				n, _ := f.Read(head)
				f.Close()
				if n == 16 && string(head) == "SQLite format 3\x00" {
					out = append(out, p)
				}
			}
		}
		return nil
	})
	return out
}
